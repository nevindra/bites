// Package storagetest holds a disk to the promises of storage.Store (ADR 0106, in the manner of
// ADR 0086). A disk of an application's own calls TestStore from its test with a factory; the
// disks of this module call it against a temporary directory, memory and a MinIO.
package storagetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/storage"
)

// Options say what the disk under test cannot be asked.
type Options struct {
	// MaxSize is the disk's MaxSize when the factory set a small one, so the suite can test the limit
	// without writing a gigabyte. Zero skips the subtests about it, saying so.
	MaxSize int64
}

// TestStore runs one subtest for each promise of storage.Store. newStore is called once for each
// subtest and must return a disk with no object in it (a new directory, a new prefix or bucket),
// built with MaxSize as given in Options.
func TestStore(t *testing.T, newStore func(t *testing.T) storage.Store, opts ...Options) {
	t.Helper()
	if newStore == nil {
		t.Fatal("storagetest.TestStore: newStore is nil: give a function that returns an empty storage.Store")
	}
	if len(opts) > 1 {
		t.Fatal("storagetest.TestStore: give at most one Options")
	}
	var o Options
	if len(opts) == 1 {
		o = opts[0]
	}
	ctx := context.Background()
	run := func(name string, f func(t *testing.T, s storage.Store)) {
		t.Run(name, func(t *testing.T) { f(t, newStore(t)) })
	}
	put := func(t *testing.T, s storage.Store, key, data string) storage.Object {
		t.Helper()
		obj, err := s.Put(ctx, key, strings.NewReader(data), storage.PutOptions{Size: int64(len(data))})
		if err != nil {
			t.Fatalf("Put %q: %v", key, err)
		}
		return obj
	}
	read := func(t *testing.T, s storage.Store, key string) string {
		t.Helper()
		r, err := s.Open(ctx, key)
		if err != nil {
			t.Fatalf("Open %q: %v", key, err)
		}
		defer r.Close()
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read %q: %v", key, err)
		}
		return string(b)
	}

	run("an object put is read back whole with its size, ETag and time", func(t *testing.T, s storage.Store) {
		obj := put(t, s, "docs/a.txt", "hello world")
		if obj.Key != "docs/a.txt" || obj.Size != 11 || obj.ETag == "" || strings.Contains(obj.ETag, `"`) {
			t.Fatalf("Put returned %+v, want key, size 11 and an ETag without quotes", obj)
		}
		if got := read(t, s, "docs/a.txt"); got != "hello world" {
			t.Fatalf("read %q", got)
		}
		st, err := s.Stat(ctx, "docs/a.txt")
		if err != nil || st.Size != 11 || st.ETag != obj.ETag || !st.ModTime.After(time.Unix(0, 0)) {
			t.Fatalf("Stat = %+v, %v; want size 11, the ETag Put returned and a time", st, err)
		}
	})
	run("an empty object can be put and read", func(t *testing.T, s storage.Store) {
		put(t, s, "empty", "")
		if got := read(t, s, "empty"); got != "" {
			t.Fatalf("read %q", got)
		}
		if st, err := s.Stat(ctx, "empty"); err != nil || st.Size != 0 {
			t.Fatalf("Stat = %+v, %v", st, err)
		}
	})
	run("a key that holds nothing is ErrNotFound for Open, Stat and Copy, and Delete says nothing", func(t *testing.T, s storage.Store) {
		if _, err := s.Open(ctx, "no/such"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("Open: %v, want ErrNotFound", err)
		}
		if _, err := s.Stat(ctx, "no/such"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("Stat: %v, want ErrNotFound", err)
		}
		if err := storage.Copy(ctx, s, "no/such", "other"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("Copy: %v, want ErrNotFound", err)
		}
		if err := s.Delete(ctx, "no/such"); err != nil {
			t.Errorf("Delete of nothing: %v, want nil", err)
		}
	})
	run("ErrNotFound is a 404 that is also fs.ErrNotExist", func(t *testing.T, s storage.Store) {
		_, err := s.Stat(ctx, "gone")
		var hs bites.HasStatus
		if !errors.As(err, &hs) {
			t.Fatalf("%v has no HTTPError", err)
		}
		if st := hs.HTTPError().Status; st != 404 {
			t.Fatalf("status %d, want 404", st)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%v is not fs.ErrNotExist", err)
		}
	})
	run("a put over a key replaces the object and changes its ETag", func(t *testing.T, s storage.Store) {
		a := put(t, s, "k.txt", "one")
		b := put(t, s, "k.txt", "second")
		if got := read(t, s, "k.txt"); got != "second" {
			t.Fatalf("read %q", got)
		}
		if a.ETag == b.ETag {
			t.Fatalf("ETag is %q after a replace and before it", a.ETag)
		}
	})
	run("the ETag of an object is the same on every read of it", func(t *testing.T, s storage.Store) {
		put(t, s, "k.txt", "stable")
		a, _ := s.Stat(ctx, "k.txt")
		b, _ := s.Stat(ctx, "k.txt")
		if a.ETag == "" || a.ETag != b.ETag {
			t.Fatalf("ETags %q and %q", a.ETag, b.ETag)
		}
	})
	run("a reader seeks, so a range of the object is read from where it starts", func(t *testing.T, s storage.Store) {
		put(t, s, "r.bin", "0123456789")
		r, err := s.Open(ctx, "r.bin")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if end, err := r.Seek(0, io.SeekEnd); err != nil || end != 10 {
			t.Fatalf("Seek end = %d, %v", end, err)
		}
		if _, err := r.Seek(3, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(r, buf); err != nil || string(buf) != "3456" {
			t.Fatalf("read %q, %v", buf, err)
		}
		if _, err := r.Seek(-2, io.SeekCurrent); err != nil {
			t.Fatal(err)
		}
		rest, _ := io.ReadAll(r)
		if string(rest) != "56789" {
			t.Fatalf("rest %q, want 56789", rest)
		}
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		all, _ := io.ReadAll(r)
		if string(all) != "0123456789" {
			t.Fatalf("after a seek to the start: %q", all)
		}
	})
	run("a reader that was opened keeps reading the object it opened when the key is replaced", func(t *testing.T, s storage.Store) {
		put(t, s, "k.txt", strings.Repeat("a", 1000))
		r, err := s.Open(ctx, "k.txt")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		put(t, s, "k.txt", strings.Repeat("b", 1000))
		b, err := io.ReadAll(r)
		if err != nil {
			// A disk may refuse with ErrChanged; it must never mix the two.
			if !errors.Is(err, storage.ErrChanged) {
				t.Fatalf("read: %v", err)
			}
			return
		}
		if string(b) != strings.Repeat("a", 1000) {
			t.Fatalf("the read is a mix or the new object: %.20q...", b)
		}
	})
	run("an object is deleted and deleting it again is not an error", func(t *testing.T, s storage.Store) {
		put(t, s, "d.txt", "x")
		if err := s.Delete(ctx, "d.txt"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Stat(ctx, "d.txt"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Stat after Delete: %v", err)
		}
		if err := s.Delete(ctx, "d.txt"); err != nil {
			t.Fatalf("second Delete: %v", err)
		}
	})
	run("a copy has the bytes of the original and the original stays", func(t *testing.T, s storage.Store) {
		put(t, s, "from/a.txt", "payload")
		if err := storage.Copy(ctx, s, "from/a.txt", "to/b.txt"); err != nil {
			t.Fatal(err)
		}
		if read(t, s, "to/b.txt") != "payload" || read(t, s, "from/a.txt") != "payload" {
			t.Fatal("a copy and its original differ")
		}
	})
	run("a copy replaces what the destination held", func(t *testing.T, s storage.Store) {
		put(t, s, "a.txt", "new")
		put(t, s, "b.txt", "old content")
		if err := storage.Copy(ctx, s, "a.txt", "b.txt"); err != nil {
			t.Fatal(err)
		}
		if got := read(t, s, "b.txt"); got != "new" {
			t.Fatalf("read %q", got)
		}
	})

	run("a put with the size unknown stores the whole body", func(t *testing.T, s storage.Store) {
		data := strings.Repeat("0123456789abcdef", 1024)
		obj, err := s.Put(ctx, "u.bin", strings.NewReader(data), storage.PutOptions{})
		if err != nil || obj.Size != int64(len(data)) {
			t.Fatalf("Put = %+v, %v", obj, err)
		}
		if got := read(t, s, "u.bin"); got != data {
			t.Fatalf("read back %d bytes, want %d", len(got), len(data))
		}
	})
	run("a put with the size unknown stores a body longer than one part of a multipart upload", func(t *testing.T, s storage.Store) {
		if o.MaxSize != 0 && o.MaxSize < 20<<20 {
			t.Skip("the disk's MaxSize in Options is under 20 MiB, so a body of two parts cannot be tested")
		}
		part := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
		var body bytes.Buffer
		for i := range 18 {
			body.Write(part[:len(part)-i])
		}
		want := slices.Clone(body.Bytes())
		obj, err := s.Put(ctx, "big.bin", &body, storage.PutOptions{})
		if err != nil || obj.Size != int64(len(want)) {
			t.Fatalf("Put = %+v, %v", obj, err)
		}
		if got := read(t, s, "big.bin"); got != string(want) {
			t.Fatalf("read back %d bytes, want %d, and they differ", len(got), len(want))
		}
	})
	run("a reader shorter than the size is ErrSizeMismatch and leaves the old object", func(t *testing.T, s storage.Store) {
		put(t, s, "k.txt", "old")
		_, err := s.Put(ctx, "k.txt", strings.NewReader("abc"), storage.PutOptions{Size: 10})
		if !errors.Is(err, storage.ErrSizeMismatch) {
			t.Fatalf("Put: %v, want ErrSizeMismatch", err)
		}
		if got := read(t, s, "k.txt"); got != "old" {
			t.Fatalf("after a failed Put the object is %q, want the old one", got)
		}
	})
	run("a reader longer than the size is ErrSizeMismatch and stores nothing", func(t *testing.T, s storage.Store) {
		_, err := s.Put(ctx, "k.txt", strings.NewReader("abcdef"), storage.PutOptions{Size: 3})
		if !errors.Is(err, storage.ErrSizeMismatch) {
			t.Fatalf("Put: %v, want ErrSizeMismatch", err)
		}
		if _, err := s.Stat(ctx, "k.txt"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Stat after a refused Put: %v, want ErrNotFound", err)
		}
	})
	run("a size under Unknown is refused before the body is read", func(t *testing.T, s storage.Store) {
		r := &countingReader{}
		if _, err := s.Put(ctx, "k.txt", r, storage.PutOptions{Size: -5}); err == nil || r.n != 0 {
			t.Fatalf("Put(-5) = %v after reading %d bytes, want an error and no read", err, r.n)
		}
	})
	run("a failed put leaves no object under the key", func(t *testing.T, s storage.Store) {
		r := io.MultiReader(strings.NewReader("abc"), errReader{})
		if _, err := s.Put(ctx, "k.txt", r, storage.PutOptions{Size: 100}); err == nil {
			t.Fatal("Put with a failing reader returned nil")
		}
		if _, err := s.Stat(ctx, "k.txt"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Stat after a failed Put: %v, want ErrNotFound", err)
		}
	})
	run("a put whose context is done stores nothing", func(t *testing.T, s storage.Store) {
		c, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.Put(c, "k.txt", strings.NewReader("abc"), storage.PutOptions{Size: 3}); !errors.Is(err, context.Canceled) {
			t.Fatalf("Put: %v, want context.Canceled", err)
		}
		if _, err := s.Stat(ctx, "k.txt"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Stat: %v, want ErrNotFound", err)
		}
	})
	if o.MaxSize > 0 {
		run("a known size over MaxSize is ErrTooLarge before a byte is read", func(t *testing.T, s storage.Store) {
			r := &countingReader{}
			_, err := s.Put(ctx, "k.bin", r, storage.PutOptions{Size: o.MaxSize + 1})
			if !errors.Is(err, storage.ErrTooLarge) || r.n != 0 {
				t.Fatalf("Put = %v after reading %d bytes, want ErrTooLarge and no read", err, r.n)
			}
		})
		run("an unknown size that grows past MaxSize is ErrTooLarge and stores nothing", func(t *testing.T, s storage.Store) {
			_, err := s.Put(ctx, "k.bin", io.LimitReader(zeros{}, o.MaxSize+10), storage.PutOptions{})
			if !errors.Is(err, storage.ErrTooLarge) {
				t.Fatalf("Put: %v, want ErrTooLarge", err)
			}
			if _, err := s.Stat(ctx, "k.bin"); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("Stat: %v, want ErrNotFound", err)
			}
		})
		run("an object of exactly MaxSize is stored", func(t *testing.T, s storage.Store) {
			if _, err := s.Put(ctx, "k.bin", io.LimitReader(zeros{}, o.MaxSize), storage.PutOptions{}); err != nil {
				t.Fatalf("Put of MaxSize bytes with an unknown size: %v", err)
			}
			if _, err := s.Put(ctx, "k2.bin", io.LimitReader(zeros{}, o.MaxSize), storage.PutOptions{Size: o.MaxSize}); err != nil {
				t.Fatalf("Put of MaxSize bytes with the size given: %v", err)
			}
		})
	} else {
		t.Run("the limits of MaxSize", func(t *testing.T) {
			t.Skip("Options.MaxSize is 0: give the MaxSize the factory built the disk with to test ErrTooLarge")
		})
	}

	run("a key the rules refuse is ErrInvalidKey and a 400 for every call", func(t *testing.T, s storage.Store) {
		for _, key := range invalidKeys() {
			label := fmt.Sprintf("%q", key)
			if len(label) > 40 {
				label = label[:40]
			}
			check := func(call string, err error) {
				t.Helper()
				var hs bites.HasStatus
				if !errors.Is(err, storage.ErrInvalidKey) || !errors.As(err, &hs) {
					t.Errorf("%s %s: %v, want ErrInvalidKey", call, label, err)
				} else if st := hs.HTTPError().Status; st != 400 {
					t.Errorf("%s %s: status %d, want 400", call, label, st)
				}
			}
			_, err := s.Put(ctx, key, strings.NewReader("x"), storage.PutOptions{Size: 1})
			check("Put", err)
			_, err = s.Open(ctx, key)
			check("Open", err)
			_, err = s.Stat(ctx, key)
			check("Stat", err)
			check("Delete", s.Delete(ctx, key))
			check("Copy from", storage.Copy(ctx, s, key, "ok"))
			check("Copy to", storage.Copy(ctx, s, "ok", key))
		}
	})
	run("keys that are strange and allowed are stored under their own names", func(t *testing.T, s storage.Store) {
		for _, key := range []string{"a b.txt", "ü/日本語.txt", "a+b&c=d.txt", "100%.txt", "a/b/c/d/e.txt", "x'(y)!.txt", "a..b", "a.b/c", "~tilde", "q?mark"} {
			put(t, s, key, "v:"+key)
			if got := read(t, s, key); got != "v:"+key {
				t.Errorf("key %q read back %q", key, got)
			}
		}
	})
	run("a key of exactly MaxKeyLength bytes is stored", func(t *testing.T, s storage.Store) {
		key := strings.Repeat(strings.Repeat("c", 200)+"/", 5) + strings.Repeat("d", storage.MaxKeyLength-1005)
		if len(key) != storage.MaxKeyLength {
			t.Fatalf("test key is %d bytes", len(key))
		}
		put(t, s, key, "long")
		if got := read(t, s, key); got != "long" {
			t.Fatalf("read %q", got)
		}
	})
	run("a part of a key longer than a file name is stored whole or refused as ErrInvalidKey, and reading one that holds nothing is ErrNotFound", func(t *testing.T, s storage.Store) {
		for _, n := range []int{249, 250, 255, 256, 300} {
			for _, key := range []string{strings.Repeat("n", n), "dir/" + strings.Repeat("n", n), strings.Repeat("d", n) + "/file"} {
				if _, err := s.Stat(ctx, key); !errors.Is(err, storage.ErrNotFound) {
					t.Errorf("Stat of a part of %d bytes: %v, want ErrNotFound", n, err)
				}
				if _, err := s.Open(ctx, key); !errors.Is(err, storage.ErrNotFound) {
					t.Errorf("Open of a part of %d bytes: %v, want ErrNotFound", n, err)
				}
				if err := s.Delete(ctx, key); err != nil {
					t.Errorf("Delete of a part of %d bytes: %v, want nil", n, err)
				}
				_, err := s.Put(ctx, key, strings.NewReader("x"), storage.PutOptions{ContentType: "image/x-long"})
				var hs bites.HasStatus
				if err != nil {
					if !errors.Is(err, storage.ErrInvalidKey) || !errors.As(err, &hs) || hs.HTTPError().Status != 400 {
						t.Errorf("Put of a part of %d bytes: %v, want it stored or ErrInvalidKey, a 400", n, err)
					}
					if pg, err := s.List(ctx, storage.ListOptions{}); err != nil || len(pg.Objects) != 0 {
						t.Errorf("a refused Put of a part of %d bytes left %q, %v", n, keysOf(pg), err)
					}
					continue
				}
				if st, err := s.Stat(ctx, key); err != nil || st.ContentType != "image/x-long" || read(t, s, key) != "x" {
					t.Errorf("Stat of a part of %d bytes = %+v, %v; want the type given", n, st, err)
				}
				if err := s.Delete(ctx, key); err != nil {
					t.Errorf("Delete of a part of %d bytes: %v", n, err)
				}
			}
		}
	})

	run("a listing is in the order of the keys as bytes, with sizes and ETags", func(t *testing.T, s storage.Store) {
		keys := []string{"b/2", "a-b", "a/x", "a/y/z", "a.txt", "a0", "c", "ü"}
		for _, k := range keys {
			put(t, s, k, k)
		}
		pg, err := s.List(ctx, storage.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := keysOf(pg)
		want := slices.Clone(keys)
		slices.Sort(want)
		if !slices.Equal(got, want) || pg.Next != "" {
			t.Fatalf("listed %q (next %q), want %q", got, pg.Next, want)
		}
		for _, ob := range pg.Objects {
			if ob.Size != int64(len(ob.Key)) || ob.ETag == "" || ob.ModTime.IsZero() {
				t.Errorf("listed %+v: want size %d, an ETag and a time", ob, len(ob.Key))
			}
		}
	})
	run("a prefix lists keys that start with it, as bytes and not as folders", func(t *testing.T, s storage.Store) {
		for _, k := range []string{"a/b", "a/bc", "a/c", "ab", "b"} {
			put(t, s, k, "x")
		}
		for prefix, want := range map[string][]string{
			"a/b": {"a/b", "a/bc"}, "a/": {"a/b", "a/bc", "a/c"}, "a": {"a/b", "a/bc", "a/c", "ab"}, "zz": nil, "a/bc/": nil,
		} {
			pg, err := s.List(ctx, storage.ListOptions{Prefix: prefix})
			if err != nil || !slices.Equal(keysOf(pg), want) {
				t.Errorf("List(%q) = %q, %v; want %q", prefix, keysOf(pg), err, want)
			}
		}
	})
	run("a listing is paged with Limit and Next until Next is empty, with no key twice or missed", func(t *testing.T, s storage.Store) {
		var want []string
		for i := range 25 {
			k := fmt.Sprintf("p/%02d/f%d", i/5, i)
			want = append(want, k)
			put(t, s, k, "x")
		}
		slices.Sort(want)
		var got []string
		after := ""
		for pages := 0; ; pages++ {
			if pages > 10 {
				t.Fatal("more than 10 pages for 25 objects of limit 10")
			}
			pg, err := s.List(ctx, storage.ListOptions{Prefix: "p/", After: after, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if len(pg.Objects) > 10 {
				t.Fatalf("a page of %d with Limit 10", len(pg.Objects))
			}
			got = append(got, keysOf(pg)...)
			if pg.Next == "" {
				break
			}
			if len(pg.Objects) != 10 {
				t.Fatalf("a page of %d with a Next, want a full page", len(pg.Objects))
			}
			after = pg.Next
		}
		if !slices.Equal(got, want) {
			t.Fatalf("paged %q, want %q", got, want)
		}
	})
	run("a page that holds exactly the last objects has no Next", func(t *testing.T, s storage.Store) {
		for _, k := range []string{"a", "b", "c"} {
			put(t, s, k, "x")
		}
		pg, err := s.List(ctx, storage.ListOptions{Limit: 3})
		if err != nil || len(pg.Objects) != 3 || pg.Next != "" {
			t.Fatalf("List = %q next %q, %v; want 3 objects and no Next", keysOf(pg), pg.Next, err)
		}
	})
	run("a listing refuses a limit it cannot give and a prefix that is not a key", func(t *testing.T, s storage.Store) {
		put(t, s, "a", "x")
		// ListOptions.Limit: "a negative value or one over" MaxListLimit is refused, so
		// MaxListLimit itself is the largest page every disk gives.
		if pg, err := s.List(ctx, storage.ListOptions{Limit: storage.MaxListLimit}); err != nil || len(pg.Objects) != 1 {
			t.Errorf("a Limit of MaxListLimit listed %q, %v; want the one object", keysOf(pg), err)
		}
		if _, err := s.List(ctx, storage.ListOptions{Limit: storage.MaxListLimit + 1}); err == nil {
			t.Error("a Limit over MaxListLimit was accepted")
		}
		if _, err := s.List(ctx, storage.ListOptions{Limit: -1}); err == nil {
			t.Error("a negative Limit was accepted")
		}
		if _, err := s.List(ctx, storage.ListOptions{Prefix: "../"}); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("a prefix of ../ gave %v, want ErrInvalidKey", err)
		}
	})
	run("a deleted object is not listed and a listing of an empty store is empty", func(t *testing.T, s storage.Store) {
		if pg, err := s.List(ctx, storage.ListOptions{}); err != nil || len(pg.Objects) != 0 || pg.Next != "" {
			t.Fatalf("empty List = %+v, %v", pg, err)
		}
		put(t, s, "a", "1")
		put(t, s, "b", "2")
		s.Delete(ctx, "a")
		pg, _ := s.List(ctx, storage.ListOptions{})
		if !slices.Equal(keysOf(pg), []string{"b"}) {
			t.Fatalf("listed %q", keysOf(pg))
		}
	})
	run("a put stores the content type given, and Put and Stat both say it", func(t *testing.T, s storage.Store) {
		obj, err := s.Put(ctx, "page", strings.NewReader("<p>hi</p>"), storage.PutOptions{ContentType: "text/html; charset=utf-8"})
		if err != nil || obj.ContentType != "text/html; charset=utf-8" {
			t.Fatalf("Put = %+v, %v; want the type given", obj, err)
		}
		st, err := s.Stat(ctx, "page")
		if err != nil || !sameType(st.ContentType, "text/html; charset=utf-8") {
			t.Fatalf("Stat = %+v, %v; want the type given", st, err)
		}
	})
	run("a put with no content type stores the type of the key's extension, or application/octet-stream", func(t *testing.T, s storage.Store) {
		for key, want := range map[string]string{"a.png": "image/png", "noext": "application/octet-stream"} {
			obj, err := s.Put(ctx, key, strings.NewReader("x"), storage.PutOptions{})
			if err != nil || obj.ContentType != want {
				t.Fatalf("Put %q = %+v, %v; want type %q", key, obj, err, want)
			}
			if st, err := s.Stat(ctx, key); err != nil || st.ContentType != want {
				t.Fatalf("Stat %q = %+v, %v; want type %q", key, st, err, want)
			}
		}
	})
	run("a put stores Cache-Control and metadata, and Stat returns them", func(t *testing.T, s storage.Store) {
		want := map[string]string{"owner": "42", "kind-of-file": "avatar"}
		obj, err := s.Put(ctx, "m.png", strings.NewReader("x"), storage.PutOptions{CacheControl: "public, max-age=60", Metadata: want})
		if err != nil || obj.CacheControl != "public, max-age=60" || !maps.Equal(obj.Metadata, want) {
			t.Fatalf("Put = %+v, %v", obj, err)
		}
		st, err := s.Stat(ctx, "m.png")
		if err != nil || st.CacheControl != "public, max-age=60" || !maps.Equal(st.Metadata, want) {
			t.Fatalf("Stat = %+v, %v; want Cache-Control and metadata %v", st, err, want)
		}
		st.Metadata["owner"] = "changed"
		if again, _ := s.Stat(ctx, "m.png"); again.Metadata["owner"] != "42" {
			t.Fatal("changing the Metadata of an Object changed the stored one")
		}
	})
	run("a put over a key replaces the type, Cache-Control and metadata too", func(t *testing.T, s storage.Store) {
		s.Put(ctx, "k.png", strings.NewReader("one"), storage.PutOptions{ContentType: "image/x-first", CacheControl: "no-store", Metadata: map[string]string{"a": "1"}})
		if _, err := s.Put(ctx, "k.png", strings.NewReader("two"), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		st, err := s.Stat(ctx, "k.png")
		if err != nil || st.ContentType != "image/png" || st.CacheControl != "" || len(st.Metadata) != 0 {
			t.Fatalf("Stat = %+v, %v; want the extension's type and nothing else of the first", st, err)
		}
	})
	run("a content type, Cache-Control or metadata the rules refuse is an error that names the field, before the body is read", func(t *testing.T, s storage.Store) {
		bad := map[string]storage.PutOptions{
			"ContentType":         {ContentType: "not a media type"},
			"CacheControl":        {CacheControl: "a\r\nX-Evil: 1"},
			"Metadata":            {Metadata: map[string]string{"Upper": "x"}},
			"Metadata (a value)":  {Metadata: map[string]string{"ok": "café"}},
			"Metadata (its size)": {Metadata: map[string]string{"big": strings.Repeat("x", storage.MaxMetadataSize)}},
		}
		for field, po := range bad {
			r := &countingReader{}
			_, err := s.Put(ctx, "k.txt", r, po)
			if err == nil || r.n != 0 || !strings.Contains(err.Error(), "PutOptions."+strings.Fields(field)[0]) {
				t.Errorf("%s: Put = %v after reading %d bytes, want an error naming PutOptions.%s and no read", field, err, r.n, strings.Fields(field)[0])
			}
		}
		if _, err := s.Stat(ctx, "k.txt"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("Stat after refused puts: %v, want ErrNotFound", err)
		}
	})
	run("a put with IfNoneMatch creates the object, and over an existing one is ErrExists and a 409 that leaves it as it was", func(t *testing.T, s storage.Store) {
		if _, err := s.Put(ctx, "once.txt", strings.NewReader("first"), storage.PutOptions{IfNoneMatch: true, ContentType: "text/x-first"}); err != nil {
			t.Fatalf("create-only Put of a new key: %v", err)
		}
		_, err := s.Put(ctx, "once.txt", strings.NewReader("second"), storage.PutOptions{IfNoneMatch: true, ContentType: "text/x-second"})
		var hs bites.HasStatus
		if !errors.Is(err, storage.ErrExists) || !errors.As(err, &hs) {
			t.Fatalf("second create-only Put: %v, want ErrExists", err)
		}
		if st := hs.HTTPError().Status; st != 409 {
			t.Fatalf("status %d, want 409", st)
		}
		if got := read(t, s, "once.txt"); got != "first" {
			t.Fatalf("object is %q after a refused create-only Put", got)
		}
		if st, _ := s.Stat(ctx, "once.txt"); !sameType(st.ContentType, "text/x-first") {
			t.Fatalf("type is %q after a refused create-only Put", st.ContentType)
		}
		if _, err := s.Put(ctx, "once.txt", strings.NewReader("third"), storage.PutOptions{}); err != nil {
			t.Fatalf("a Put without IfNoneMatch over it: %v", err)
		}
	})
	run("of two create-only puts at once to one key exactly one wins", func(t *testing.T, s storage.Store) {
		results := make(chan error, 2)
		for _, d := range []string{"a", "b"} {
			go func() {
				_, err := s.Put(ctx, "race.txt", strings.NewReader(d), storage.PutOptions{IfNoneMatch: true, Size: 1})
				results <- err
			}()
		}
		var won, lost int
		for range 2 {
			switch err := <-results; {
			case err == nil:
				won++
			case errors.Is(err, storage.ErrExists):
				lost++
			default:
				t.Fatalf("Put: %v", err)
			}
		}
		if won != 1 || lost != 1 {
			t.Fatalf("%d won and %d lost, want one each", won, lost)
		}
	})
	run("the size Stat says is the bytes Open gives, for an object that is compressed too", func(t *testing.T, s storage.Store) {
		gz := "\x1f\x8b\x08\x00\x00\x00\x00\x00\x00\xff\xcb\x48\xcd\xc9\xc9\x07\x00\x86\xa6\x10\x36\x05\x00\x00\x00" // "hello"
		if _, err := s.Put(ctx, "a.txt.gz", strings.NewReader(gz), storage.PutOptions{ContentType: "application/gzip"}); err != nil {
			t.Fatal(err)
		}
		st, err := s.Stat(ctx, "a.txt.gz")
		if err != nil || st.Size != int64(len(gz)) || st.ContentEncoding != "" {
			t.Fatalf("Stat = %+v, %v; want %d bytes and no Content-Encoding", st, err, len(gz))
		}
		if got := read(t, s, "a.txt.gz"); got != gz {
			t.Fatalf("read %q, want the bytes that were put", got)
		}
	})
	run("a put whose reader fails and is made again with the bytes stores them", func(t *testing.T, s storage.Store) {
		for _, once := range []bool{false, true} {
			key := fmt.Sprintf("again-%v.txt", once)
			if _, err := s.Put(ctx, key, io.MultiReader(strings.NewReader("ab"), errReader{}), storage.PutOptions{IfNoneMatch: once}); err == nil || errors.Is(err, storage.ErrExists) {
				t.Fatalf("Put with a failing reader: %v, want its error", err)
			}
			if _, err := s.Put(ctx, key, strings.NewReader("abc"), storage.PutOptions{IfNoneMatch: once}); err != nil {
				t.Fatalf("the Put made again: %v", err)
			}
			if got := read(t, s, key); got != "abc" {
				t.Fatalf("read %q", got)
			}
		}
	})
	run("a copy keeps the content type, Cache-Control and metadata, with or without a disk that copies itself", func(t *testing.T, s storage.Store) {
		s.Put(ctx, "src.bin", strings.NewReader("payload"), storage.PutOptions{ContentType: "application/x-thing", CacheControl: "max-age=5", Metadata: map[string]string{"k": "v"}})
		for name, st := range map[string]storage.Store{"as-the-disk-is": s, "read-and-written": struct{ storage.Store }{s}} {
			dst := "dst-" + name
			if err := storage.Copy(ctx, st, "src.bin", dst); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			got, err := s.Stat(ctx, dst)
			if err != nil || !sameType(got.ContentType, "application/x-thing") || got.CacheControl != "max-age=5" || got.Metadata["k"] != "v" {
				t.Fatalf("%s: Stat = %+v, %v", name, got, err)
			}
			if read(t, s, dst) != "payload" {
				t.Fatalf("%s: the bytes differ", name)
			}
		}
	})
	run("a copy of a key that holds nothing is ErrNotFound with or without a disk that copies itself", func(t *testing.T, s storage.Store) {
		if err := storage.Copy(ctx, struct{ storage.Store }{s}, "no/such", "other"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Copy: %v, want ErrNotFound", err)
		}
	})
	run("two puts at once to one key leave one of the two whole", func(t *testing.T, s storage.Store) {
		a, b := strings.Repeat("a", 100000), strings.Repeat("b", 100000)
		done := make(chan error, 2)
		for _, d := range []string{a, b} {
			go func() {
				_, err := s.Put(ctx, "k.txt", strings.NewReader(d), storage.PutOptions{Size: int64(len(d))})
				done <- err
			}()
		}
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if got := read(t, s, "k.txt"); got != a && got != b {
			t.Fatalf("the object is a mix of the two: %d bytes starting %.10q", len(got), got)
		}
	})
}

// TestPresigner runs the promises of a storage.Presigner that do not depend on which disk it is
// (ADR 0106). newStore is as for TestStore; the store must implement storage.Presigner.
func TestPresigner(t *testing.T, newStore func(t *testing.T) storage.Store) {
	t.Helper()
	ctx := context.Background()
	run := func(name string, f func(t *testing.T, p storage.Presigner)) {
		t.Run(name, func(t *testing.T) {
			p, ok := newStore(t).(storage.Presigner)
			if !ok {
				t.Fatal("the store is not a storage.Presigner")
			}
			f(t, p)
		})
	}
	run("a download URL is for GET, expires after the default when none is given, and names no header", func(t *testing.T, p storage.Presigner) {
		before := time.Now()
		sg, err := p.PresignGet(ctx, "a/b.png", storage.GetURL{})
		if err != nil || sg.Method != "GET" || sg.URL == "" || len(sg.Header) != 0 {
			t.Fatalf("PresignGet = %+v, %v", sg, err)
		}
		if d := sg.Expires.Sub(before); d < storage.DefaultExpires-time.Minute || d > storage.DefaultExpires+time.Minute {
			t.Fatalf("expires in %s, want about %s", d, storage.DefaultExpires)
		}
	})
	run("an upload URL is for PUT and says the length the client must send", func(t *testing.T, p storage.Presigner) {
		sg, err := p.PresignPut(ctx, "a/b.png", storage.PutURL{Size: 1234, Expires: time.Hour})
		if err != nil || sg.Method != "PUT" || sg.URL == "" || sg.Header["Content-Length"] != "1234" {
			t.Fatalf("PresignPut = %+v, %v", sg, err)
		}
	})
	run("an Expires that is negative or over MaxExpires is refused", func(t *testing.T, p storage.Presigner) {
		for _, d := range []time.Duration{-time.Second, storage.MaxExpires + time.Second} {
			if _, err := p.PresignGet(ctx, "k", storage.GetURL{Expires: d}); err == nil {
				t.Errorf("PresignGet accepted Expires %s", d)
			}
			if _, err := p.PresignPut(ctx, "k", storage.PutURL{Expires: d, Size: 1}); err == nil {
				t.Errorf("PresignPut accepted Expires %s", d)
			}
		}
	})
	run("an upload URL for a negative size is refused", func(t *testing.T, p storage.Presigner) {
		if _, err := p.PresignPut(ctx, "k", storage.PutURL{Size: -1}); err == nil {
			t.Error("PresignPut accepted size -1")
		}
	})
	run("a URL for a key the rules refuse is ErrInvalidKey", func(t *testing.T, p storage.Presigner) {
		if _, err := p.PresignGet(ctx, "../x", storage.GetURL{}); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("PresignGet: %v", err)
		}
		if _, err := p.PresignPut(ctx, "/x", storage.PutURL{Size: 1}); !errors.Is(err, storage.ErrInvalidKey) {
			t.Errorf("PresignPut: %v", err)
		}
	})
}

func invalidKeys() []string {
	return []string{
		"", "/abs", "a//b", "a/", "../x", "a/../b", "./a", "a/.", "a/..", ".hidden", "a/.hidden", `a\b`, "a\x00b", "a\nb", "a\x7fb", "bad\xffutf8",
		strings.Repeat("k", storage.MaxKeyLength+1),
	}
}

// sameType compares two media types as a store may rewrite them: case and the space after a ";".
func sameType(got, want string) bool {
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "")) }
	return norm(got) == norm(want)
}

func keysOf(p storage.Page) []string {
	var out []string
	for _, o := range p.Objects {
		out = append(out, o.Key)
	}
	return out
}

type countingReader struct{ n int }

func (c *countingReader) Read(p []byte) (int, error) { c.n += len(p); return len(p), nil }

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("the connection broke") }

// putFileIn is the Input of the route TestPutFile registers: a title and one file of any type.
type putFileIn struct {
	Key  string `query:"key"`
	Form struct {
		File bites.FormFile `validate:"maxsize=1MiB"`
	}
}

// TestPutFile holds a disk's PutFile to its promise: the file a form uploaded is stored whole,
// with the size the framework received and the type it sniffed from the bytes, never the type the
// client declared; the key rules and MaxSize are Put's; a file that cannot be read stores nothing.
// It serves a route of its own through bitetest, so it needs only the disk. newStore is called once
// for each subtest, as for TestStore.
func TestPutFile(t *testing.T, newStore func(t *testing.T) storage.Store) {
	t.Helper()
	if newStore == nil {
		t.Fatal("storagetest.TestPutFile: newStore is nil: give a function that returns an empty storage.Store")
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	run := func(name string, f func(t *testing.T, s storage.Store, c *bitetest.Client)) {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			app := bites.New()
			app.Public().Post("/put", func(ctx context.Context, in putFileIn) (bites.OK[storage.Object], error) {
				obj, err := s.PutFile(ctx, in.Key, in.Form.File)
				return bites.OK[storage.Object]{Body: obj}, err
			})
			f(t, s, bitetest.New(t, app))
		})
	}
	run("a file is stored whole with the type sniffed from its bytes and the size received", func(t *testing.T, s storage.Store, c *bitetest.Client) {
		r := c.PostForm("/put?key=up/a.dat", bitetest.Form{"file": bitetest.FileField{Name: "a.txt", ContentType: "text/plain", Data: png}}).Expect(200)
		got := r.JSON[storage.Object]()
		if got.Size != int64(len(png)) || got.ContentType != "image/png" {
			t.Fatalf("PutFile returned %+v, want size %d and image/png (the bytes say PNG, the client said text/plain)", got, len(png))
		}
		o, err := s.Stat(context.Background(), "up/a.dat")
		if err != nil || o.Size != int64(len(png)) || !sameType(o.ContentType, "image/png") {
			t.Fatalf("Stat = %+v, %v", o, err)
		}
		rc, err := s.Open(context.Background(), "up/a.dat")
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		if b, _ := io.ReadAll(rc); !bytes.Equal(b, png) {
			t.Fatalf("the stored bytes differ: %d of %d", len(b), len(png))
		}
	})
	run("an empty file is stored as an empty object", func(t *testing.T, s storage.Store, c *bitetest.Client) {
		c.PostForm("/put?key=up/empty.bin", bitetest.Form{"file": bitetest.File("e.bin", []byte{})}).Expect(200)
		if o, err := s.Stat(context.Background(), "up/empty.bin"); err != nil || o.Size != 0 {
			t.Fatalf("Stat = %+v, %v", o, err)
		}
	})
	run("a key the rules refuse is a 400 and stores nothing", func(t *testing.T, s storage.Store, c *bitetest.Client) {
		c.PostForm("/put?key=../x", bitetest.Form{"file": bitetest.File("x.png", png)}).Expect(400)
		if pg, err := s.List(context.Background(), storage.ListOptions{}); err != nil || len(pg.Objects) != 0 {
			t.Fatalf("List = %+v, %v", pg, err)
		}
	})
	run("a second file under one key replaces the first", func(t *testing.T, s storage.Store, c *bitetest.Client) {
		c.PostForm("/put?key=k.bin", bitetest.Form{"file": bitetest.File("a", []byte("one"))}).Expect(200)
		c.PostForm("/put?key=k.bin", bitetest.Form{"file": bitetest.File("a", []byte("three"))}).Expect(200)
		if o, err := s.Stat(context.Background(), "k.bin"); err != nil || o.Size != 5 {
			t.Fatalf("Stat = %+v, %v", o, err)
		}
	})
	run("a file that was never sent is an error that says so and stores nothing", func(t *testing.T, s storage.Store, _ *bitetest.Client) {
		_, err := s.PutFile(context.Background(), "k.bin", bites.FormFile{})
		if err == nil || !strings.Contains(err.Error(), "holds no file") {
			t.Fatalf("PutFile of the zero FormFile = %v, want an error naming it", err)
		}
		if _, err := s.Stat(context.Background(), "k.bin"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("Stat = %v, want ErrNotFound", err)
		}
	})
}
