package zstd_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"weak"

	kzstd "github.com/klauspost/compress/zstd"
	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/zstd"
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

func TestAClientThatAcceptsZstdGetsAZstdAnswerThatDecodesToTheJSON(t *testing.T) {
	srv := serve(t, zstd.Encoder())
	c := srv.Conn("203.0.113.9:4000")
	h, b := get(t, bufio.NewReader(c), c, "gzip, deflate, br, zstd")
	if h["content-encoding"] != "zstd" || h["vary"] != "Accept-Encoding" {
		t.Fatalf("headers %v", h)
	}
	d, _ := kzstd.NewReader(nil)
	plain, err := d.DecodeAll(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []item
	if err := json.Unmarshal(plain, &got); err != nil || len(got) != 40 || got[39] != list[39] {
		t.Fatalf("%v: %d items", err, len(got))
	}
	t.Logf("4 KiB of JSON: %d bytes plain, %d as zstd", len(plain), len(b))
}

func TestZstdAndGzipAreChosenByWeightAndATieGoesToTheOrderTheAppGave(t *testing.T) {
	srv := serve(t, zstd.Encoder(), bites.GzipEncoder())
	c := srv.Conn("203.0.113.9:4000")
	br := bufio.NewReader(c)
	for accept, want := range map[string]string{
		"gzip, zstd":        "zstd",
		"gzip":              "gzip",
		"zstd;q=0.5, gzip":  "gzip",
		"zstd;q=0, *":       "gzip",
		"identity":          "",
		"*;q=0.1, gzip;q=0": "zstd",
	} {
		if h, _ := get(t, br, c, accept); h["content-encoding"] != want {
			t.Errorf("Accept-Encoding %q: %q, want %q", accept, h["content-encoding"], want)
		}
	}
}

func TestOneEncoderCompressesFromManyGoroutinesAtOnce(t *testing.T) {
	e := zstd.Encoder()
	d, _ := kzstd.NewReader(nil)
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src := bytes.Repeat([]byte("goroutine "+strconv.Itoa(g)+" "), 300)
			for range 50 {
				out, err := d.DecodeAll(e.Encode(nil, src), nil)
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

func TestATypedJSONAnswerOf4KiBCompressedWithZstdAllocatesOnceAsAPlainOneDoes(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	srv := serve(t, zstd.Encoder())
	c := srv.Conn("203.0.113.9:4000")
	req := []byte("GET /list/40 HTTP/1.1\r\nHost: x\r\nAccept-Encoding: zstd\r\n\r\n")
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
	if !bytes.Contains(buf[:want], []byte("Content-Encoding: zstd")) {
		t.Fatalf("not compressed:\n%s", buf[:want])
	}
	for range 100 {
		do()
	}
	got := testing.AllocsPerRun(2000, do)
	t.Logf("a 4 KiB typed JSON answer as zstd: %v allocations per request", got)
	// The route's Input holds no text, so the request makes no slab: the context is the one
	// allocation, as with gzip and as without compression (ADR 0003, ADR 0061).
	if got != 1 {
		t.Errorf("allocs/request = %v, want exactly 1, as with gzip (ADR 0003, ADR 0061)", got)
	}
}

func TestAZstdBodyIsDecodedByARouteThatOptsInAndTheDecodedSizeIsHeldToMaxBody(t *testing.T) {
	app := bites.New(bites.Options{Clock: bitetest.NewClock(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	app.Public().Post("/paste", func(_ context.Context, in struct{ Body struct{ Cells []string } }) (int, error) {
		return len(in.Body.Cells), nil
	}, bites.Decompress(zstd.Decoder()), bites.MaxBody(1024))
	srv := bitetest.New(t, app)
	enc, _ := kzstd.NewWriter(nil)
	send := func(body string) *bitetest.Response {
		return srv.Do(bitetest.Request{Method: "POST", Target: "/paste", Body: enc.EncodeAll([]byte(body), nil),
			Header: map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {"zstd"}}})
	}
	if r := send(`{"cells":["a","b"]}`); r.Status != 200 || r.Text() != "2" {
		t.Fatalf("a zstd body: %d %s", r.Status, r.Text())
	}
	if r := send(`{"cells":["` + strings.Repeat("x", 5000) + `"]}`); r.Status != 413 {
		t.Fatalf("a bomb: %d %s", r.Status, r.Text())
	}
	if r := srv.Do(bitetest.Request{Method: "POST", Target: "/paste", Body: []byte("not zstd"),
		Header: map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {"zstd"}}}); r.Status != 400 {
		t.Fatalf("not zstd: %d %s", r.Status, r.Text())
	}
}

func TestAMaxBodyOfMaxInt64DecodesAZstdBodyAndOneByteOverASmallOneIsStillRefused(t *testing.T) {
	enc, _ := kzstd.NewWriter(nil)
	body := []byte("fourteen bytes")
	src := enc.EncodeAll(body, nil)
	for _, max := range []int64{math.MaxInt64, int64(len(body))} {
		if got, err := zstd.Decoder().Decode(nil, src, max); err != nil || string(got) != string(body) {
			t.Errorf("max %d: %q, %v; want the body", max, got, err)
		}
	}
	if _, err := zstd.Decoder().Decode(nil, src, int64(len(body))-1); !errors.Is(err, bites.ErrDecodedTooLarge) {
		t.Errorf("one byte over max: %v, want ErrDecodedTooLarge", err)
	}
}

func TestThePooledDecoderKeepsNoRequestBody(t *testing.T) {
	enc, _ := kzstd.NewWriter(nil)
	frame := enc.EncodeAll(bytes.Repeat([]byte("a"), 1<<10), nil)
	for name, corrupt := range map[string]bool{"a body that decodes": false, "a body cut short": true} {
		var body weak.Pointer[byte]
		func() {
			src := append(make([]byte, 0, 1<<20), frame...)
			if corrupt {
				src = src[:len(src)-3]
			}
			body = weak.Make(&src[0])
			if _, err := zstd.Decoder().Decode(nil, src, 1<<20); (err != nil) != corrupt {
				t.Fatalf("%s: %v", name, err)
			}
		}()
		// One collection moves what the pool holds to its victim cache, where it is still alive.
		runtime.GC()
		if body.Value() != nil {
			t.Errorf("%s is still held after it was decoded", name)
		}
	}
}
