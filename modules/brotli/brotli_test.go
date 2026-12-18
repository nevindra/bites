package brotli_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	abrotli "github.com/andybalholm/brotli"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/brotli"
)

type item struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Age   int    `json:"age"`
	Page  int    `json:"page"`
}

// list is the 4 KiB typed JSON answer of the core's budget test.
var list = func() []item {
	l := make([]item, 40)
	for i := range l {
		l[i] = item{ID: int64(i), Name: "Ada Lovelace", Email: "ada@example.com", Age: 36, Page: i}
	}
	return l
}()

func serve(t testing.TB, encs ...bites.Encoder) *bitetest.Client {
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Compression: &bites.Compression{Encoders: encs}})

	app.Public().Get("/list/{n}", func(_ context.Context, in struct {
		N int `path:"n"`
	}) ([]item, error) {
		return list[:in.N], nil
	})
	return bitetest.New(t, app)
}

// get sends one request on c and returns the answer's headers, lowercased, and its body.
func get(t testing.TB, br *bufio.Reader, c net.Conn, accept string) (map[string]string, []byte) {
	t.Helper()
	io.WriteString(c, "GET /list/40 HTTP/1.1\r\nHost: x\r\nAccept-Encoding: "+accept+"\r\n\r\n")
	if _, err := br.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	h := map[string]string{}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if l == "\r\n" {
			break
		}
		k, v, _ := strings.Cut(strings.TrimRight(l, "\r\n"), ": ")
		h[strings.ToLower(k)] = v
	}
	n, _ := strconv.Atoi(h["content-length"])
	b := make([]byte, n)
	if _, err := io.ReadFull(br, b); err != nil {
		t.Fatal(err)
	}
	return h, b
}

func TestAClientThatAcceptsBrGetsABrotliAnswerThatDecodesToTheJSON(t *testing.T) {
	srv := serve(t, brotli.Encoder())
	c := srv.Conn("203.0.113.9:4000")
	h, b := get(t, bufio.NewReader(c), c, "gzip, deflate, br, zstd")
	if h["content-encoding"] != "br" || h["vary"] != "Accept-Encoding" {
		t.Fatalf("headers %v", h)
	}
	plain, err := io.ReadAll(abrotli.NewReader(bytes.NewReader(b)))
	if err != nil {
		t.Fatal(err)
	}
	var got []item
	if err := json.Unmarshal(plain, &got); err != nil || len(got) != 40 || got[39] != list[39] {
		t.Fatalf("%v: %d items", err, len(got))
	}
	t.Logf("4 KiB of JSON: %d bytes plain, %d as br", len(plain), len(b))
}

func TestBrotliAndGzipAreChosenByWeightAndATieGoesToTheOrderTheAppGave(t *testing.T) {
	srv := serve(t, brotli.Encoder(), bites.GzipEncoder())
	c := srv.Conn("203.0.113.9:4000")
	br := bufio.NewReader(c)
	for accept, want := range map[string]string{
		"gzip, br":          "br",
		"gzip":              "gzip",
		"br;q=0.5, gzip":    "gzip",
		"br;q=0, *":         "gzip",
		"identity":          "",
		"*;q=0.1, gzip;q=0": "br",
	} {
		if h, _ := get(t, br, c, accept); h["content-encoding"] != want {
			t.Errorf("Accept-Encoding %q: %q, want %q", accept, h["content-encoding"], want)
		}
	}
}

func TestOneEncoderCompressesFromManyGoroutinesAtOnce(t *testing.T) {
	e := brotli.Encoder()
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src := bytes.Repeat([]byte("goroutine "+strconv.Itoa(g)+" "), 300)
			for range 50 {
				out, err := io.ReadAll(abrotli.NewReader(bytes.NewReader(e.Encode(nil, src))))
				if err != nil || !bytes.Equal(out, src) {
					t.Errorf("goroutine %d: %v", g, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if got := e.Encode([]byte("keep"), []byte("x")); !bytes.HasPrefix(got, []byte("keep")) {
		t.Fatal("Encode does not append to dst")
	}
}

func TestATypedJSONAnswerOf4KiBCompressedWithBrotliAllocatesOnceAsAPlainOneDoes(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	srv := serve(t, brotli.Encoder())
	c := srv.Conn("203.0.113.9:4000")
	req := []byte("GET /list/40 HTTP/1.1\r\nHost: x\r\nAccept-Encoding: br\r\n\r\n")
	buf := make([]byte, 16<<10)
	want := 0
	do := func() {
		c.Write(req)
		if want == 0 {
			want, _ = c.Read(buf)
			return
		}
		io.ReadFull(c, buf[:want])
	}
	do()
	if !bytes.Contains(buf[:want], []byte("Content-Encoding: br")) {
		t.Fatalf("not compressed:\n%s", buf[:want])
	}
	for range 100 {
		do()
	}
	got := testing.AllocsPerRun(2000, do)
	t.Logf("a 4 KiB typed JSON answer as br: %v allocations per request", got)
	// The route's Input holds no text, so the request makes no slab: the context is the one
	// allocation, as with gzip and as without compression (ADR 0003, ADR 0061).
	if got != 1 {
		t.Errorf("allocs/request = %v, want exactly 1, as with gzip (ADR 0003, ADR 0061)", got)
	}
}

func TestABrotliBodyIsDecodedByARouteThatOptsInAndTheDecodedSizeIsHeldToMaxBody(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Post("/paste", func(_ context.Context, in struct{ Body struct{ Cells []string } }) (int, error) {
		return len(in.Body.Cells), nil
	}, bites.Decompress(brotli.Decoder()), bites.MaxBody(1024))
	srv := bitetest.New(t, app)
	compress := func(s string) []byte {
		var b bytes.Buffer
		w := abrotli.NewWriter(&b)
		w.Write([]byte(s))
		w.Close()
		return b.Bytes()
	}
	send := func(body []byte) *bitetest.Response {
		return srv.Do(bitetest.Request{Method: "POST", Target: "/paste", Body: body,
			Header: map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {"br"}}})
	}
	if r := send(compress(`{"cells":["a","b"]}`)); r.Status != 200 || r.Text() != "2" {
		t.Fatalf("a brotli body: %d %s", r.Status, r.Text())
	}
	if r := send(compress(`{"cells":["` + strings.Repeat("x", 5000) + `"]}`)); r.Status != 413 {
		t.Fatalf("a bomb: %d %s", r.Status, r.Text())
	}
	if r := send([]byte("not brotli at all")); r.Status != 400 {
		t.Fatalf("not brotli: %d %s", r.Status, r.Text())
	}
}

func TestOneDecoderDecompressesConcurrentlyAndRecoversAfterCorruptInput(t *testing.T) {
	enc := brotli.Encoder()
	dec := brotli.Decoder()
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			plain := bytes.Repeat([]byte("goroutine "+strconv.Itoa(g)+" "), 200)
			compressed := enc.Encode(nil, plain)
			for i := range 50 {
				if i%7 == 0 {
					if _, err := dec.Decode(nil, []byte("corrupt brotli"), 1<<20); err == nil {
						t.Errorf("goroutine %d: corrupt input succeeded", g)
						return
					}
				}
				got, err := dec.Decode([]byte("pre:"), compressed, int64(len(plain)))
				if err != nil || !bytes.HasPrefix(got, []byte("pre:")) || !bytes.Equal(got[4:], plain) {
					t.Errorf("goroutine %d: err=%v len=%d", g, err, len(got))
					return
				}
				if _, err := dec.Decode(nil, compressed, int64(len(plain)-1)); err != bites.ErrDecodedTooLarge {
					t.Errorf("goroutine %d: max-1 err=%v, want ErrDecodedTooLarge", g, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkDecode4KiB(b *testing.B) {
	plain, _ := json.Marshal(list)
	compressed := brotli.Encoder().Encode(nil, plain)
	dec := brotli.Decoder()
	dst := make([]byte, 0, len(plain)+64)
	b.SetBytes(int64(len(plain)))
	b.ReportAllocs()
	for b.Loop() {
		out, err := dec.Decode(dst[:0], compressed, 1<<20)
		if err != nil || len(out) != len(plain) {
			b.Fatalf("decode: %v len=%d", err, len(out))
		}
	}
}
