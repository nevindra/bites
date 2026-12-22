package storage_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/seal"
	"github.com/nevindra/bites/storage"
	"github.com/nevindra/bites/storage/storagetest"
)

const smallMax = 100 << 10

func newLocal(t *testing.T) storage.Store {
	t.Helper()
	l := storage.NewLocalWith(t.TempDir(), storage.LocalOptions{MaxSize: smallMax})
	t.Cleanup(func() { l.Close() })
	return l
}

func newMemory(t *testing.T) storage.Store {
	t.Helper()
	return storage.NewMemory(storage.MemoryOptions{MaxSize: smallMax})
}

// s3URL reads BITES_S3_URL, "http://access:secret@host:port", or skips the test saying so. In CI a
// missing one fails it.
func s3URL(t *testing.T) (endpoint, access, secret string) {
	t.Helper()
	raw := os.Getenv("BITES_S3_URL")
	if raw == "" {
		const msg = "BITES_S3_URL is not set: set it to an S3-compatible store, for example http://bites:bitesbites@127.0.0.1:59000, to run the tests of the S3 disk"
		if os.Getenv("CI") != "" {
			t.Fatal("CI is set, so a missing service is a failure and not a skip: " + msg)
		}
		t.Skip(msg)
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		t.Fatalf("BITES_S3_URL %q is not http://access:secret@host:port", raw)
	}
	secret, _ = u.User.Password()
	access = u.User.Username()
	u.User = nil
	return u.String(), access, secret
}

func newS3(max int64) func(t *testing.T) storage.Store {
	return func(t *testing.T) storage.Store {
		t.Helper()
		endpoint, access, secret := s3URL(t)
		var b [6]byte
		rand.Read(b[:])
		s := storage.NewS3(storage.S3Options{Endpoint: endpoint, Region: "us-east-1", Bucket: "t-" + hex.EncodeToString(b[:]),
			Credentials: storage.StaticCredentials(access, secret, ""), MaxSize: max})
		cleanup, err := s.MakeBucket(context.Background())
		if err != nil {
			t.Fatalf("making a bucket: %v", err)
		}
		t.Cleanup(cleanup)
		return s
	}
}

func TestLocalIsHeldToTheStoreInterface(t *testing.T) {
	storagetest.TestStore(t, newLocal, storagetest.Options{MaxSize: smallMax})
}

func TestMemoryIsHeldToTheStoreInterface(t *testing.T) {
	storagetest.TestStore(t, newMemory, storagetest.Options{MaxSize: smallMax})
}

func TestS3IsHeldToTheStoreInterface(t *testing.T) {
	storagetest.TestStore(t, newS3(smallMax), storagetest.Options{MaxSize: smallMax})
}

func TestS3WithTheDefaultMaxSizeStoresAMultipartUpload(t *testing.T) {
	storagetest.TestStore(t, newS3(0))
}

func TestLocalMemoryAndS3StoreAFormFileWithItsSniffedTypeAndSize(t *testing.T) {
	t.Run("local", func(t *testing.T) { storagetest.TestPutFile(t, newLocal) })
	t.Run("memory", func(t *testing.T) { storagetest.TestPutFile(t, newMemory) })
	t.Run("s3", func(t *testing.T) { storagetest.TestPutFile(t, newS3(smallMax)) })
}

func TestMemoryAndS3AndLocalGiveTemporaryURLsAsPresigners(t *testing.T) {
	t.Run("memory", func(t *testing.T) { storagetest.TestPresigner(t, newMemory) })
	t.Run("s3", func(t *testing.T) { storagetest.TestPresigner(t, newS3(smallMax)) })
	t.Run("local", func(t *testing.T) {
		storagetest.TestPresigner(t, func(t *testing.T) storage.Store {
			l := storage.NewLocalWith(t.TempDir(), storage.LocalOptions{MaxSize: smallMax,
				GetLink: func(key, _ string, exp time.Time) (string, error) {
					return "https://app.example.com/files/" + key + "?expires=" + exp.Format(time.RFC3339), nil
				},
				PutLink: func(key string, size int64, exp time.Time) (string, error) {
					return "https://app.example.com/files/" + key + "?size=" + strconv.FormatInt(size, 10), nil
				}})
			t.Cleanup(func() { l.Close() })
			return l
		})
	})
}

func testSigner() *seal.Signer { return seal.NewSigner(bitetest.Key()) }

// The example of AWS's documentation of a presigned GET (virtual-hosted style, so its host and path are used as they are).
func TestTheSignerGivesTheSignatureAWSDocumentsForItsExample(t *testing.T) {
	at := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	got := storage.Signature("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1",
		"GET", "/test.txt", nil, "examplebucket.s3.amazonaws.com", 86400*time.Second, at)
	const want = "aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if !strings.HasSuffix(got, "X-Amz-Signature="+want) {
		t.Fatalf("signed query %q does not end in the documented signature %s", got, want)
	}
}

func TestAnS3DiskRefusesItsOptionsNamingTheLine(t *testing.T) {
	ok := storage.S3Options{Region: "us-east-1", Bucket: "b", Credentials: storage.StaticCredentials("a", "s", "")}
	for name, mut := range map[string]func(*storage.S3Options){
		"Region":      func(o *storage.S3Options) { o.Region = "" },
		"Bucket":      func(o *storage.S3Options) { o.Bucket = "a/b" },
		"Credentials": func(o *storage.S3Options) { o.Credentials = nil },
		"MaxSize":     func(o *storage.S3Options) { o.MaxSize = 6 << 30 },
		"Endpoint":    func(o *storage.S3Options) { o.Endpoint = "ftp://x/y" },
		"a path":      func(o *storage.S3Options) { o.Endpoint = "https://x/bucket" },
	} {
		o := ok
		mut(&o)
		func() {
			defer func() {
				p, _ := recover().(string)
				if !strings.HasPrefix(p, "storage.NewS3: ") || !strings.Contains(p, "registered at storage/storage_test.go:") {
					t.Errorf("%s: panic %q, want storage.NewS3: reason and registered at storage/storage_test.go:N", name, p)
				}
			}()
			storage.NewS3(o)
		}()
	}
}

func TestAnS3DiskThatCannotReachTheStoreSaysTheRequestWasNotSent(t *testing.T) {
	s := storage.NewS3(storage.S3Options{Endpoint: "http://127.0.0.1:1", Region: "us-east-1", Bucket: "b", Credentials: storage.StaticCredentials("a", "s", "")})
	_, err := s.Stat(context.Background(), "k")
	var e *storage.Error
	if !errorsAs(err, &e) || e.Sent {
		t.Fatalf("Stat on a refused connection: %v, want an *Error with Sent false", err)
	}
	if !strings.Contains(err.Error(), "not sent") {
		t.Fatalf("the text %q does not say the request was not sent", err)
	}
}

func TestS3SaysWhatToCheckWhenTheCredentialsDoNotWork(t *testing.T) {
	endpoint, access, _ := s3URL(t)
	s := storage.NewS3(storage.S3Options{Endpoint: endpoint, Region: "us-east-1", Bucket: "any-bucket", Credentials: storage.StaticCredentials(access, "wrong-secret", "")})
	err := s.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "check Credentials and Region") {
		t.Fatalf("Check with a wrong secret: %v, want the advice to check them", err)
	}
}

func TestAPresignedURLOfS3WorksAgainstTheStoreAndNothingElseDoes(t *testing.T) {
	s := newS3(smallMax)(t).(*storage.S3)
	ctx := context.Background()
	put, err := s.PresignPut(ctx, "up/a.txt", storage.PutURL{Size: 5})
	if err != nil {
		t.Fatal(err)
	}
	if st := doURL(t, put, "hello"); st != 200 {
		t.Fatalf("PUT with the URL: %d", st)
	}
	if st := doURL(t, put, "hello!"); st != 403 {
		t.Fatalf("PUT of another length: %d, want 403", st)
	}
	r, err := s.Open(ctx, "up/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	r.Close()
	if string(b) != "hello" {
		t.Fatalf("the object is %q", b)
	}
	get, _ := s.PresignGet(ctx, "up/a.txt", storage.GetURL{Attachment: "dir/my file.txt"})
	body, status, head := fetch(t, get)
	if status != 200 || body != "hello" || !strings.Contains(head.Get("Content-Disposition"), "my file.txt") || !strings.HasPrefix(head.Get("Content-Type"), "text/plain") {
		t.Fatalf("GET with the URL: %d %q %v", status, body, head)
	}
	tampered := get
	tampered.URL = strings.Replace(get.URL, "up/a.txt", "up/b.txt", 1)
	if _, status, _ := fetch(t, tampered); status != 403 {
		t.Fatalf("GET of another key with the signature of this one: %d, want 403", status)
	}
}
