package storage_test

import (
	"context"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/nevindra/bites/storage"
)

// The rows of the boundary table (issue #215) for the MaxSize of each disk at its default and at
// its longest, and for the numbers a disk refuses. storagetest.TestStore holds a small MaxSize at
// it and one past it on every disk, and ListOptions.Limit at MaxListLimit and past it.

// LocalOptions.MaxSize: "the largest object accepted, 1 GiB when zero"; MemoryOptions.MaxSize,
// the same with 64 MiB. A size is checked "before a byte is read".
func TestDiskOptionsMaxSizeHoldsAtItsDefaultAndAtItsLongest(t *testing.T) {
	disks := map[string]func(t *testing.T, max int64) storage.Store{
		"Local": func(t *testing.T, max int64) storage.Store {
			return storage.NewLocalWith(t.TempDir(), storage.LocalOptions{MaxSize: max})
		},
		"Memory": func(_ *testing.T, max int64) storage.Store {
			return storage.NewMemory(storage.MemoryOptions{MaxSize: max})
		},
	}
	defaults := map[string]int64{"Local": storage.DefaultMaxSize, "Memory": storage.DefaultMemoryMaxSize}
	ctx := context.Background()
	for disk, open := range disks {
		for _, m := range []struct{ set, stated int64 }{{1, 1}, {0, defaults[disk]}, {math.MaxInt64, math.MaxInt64}} {
			t.Run(disk+" MaxSize "+strconv.FormatInt(m.stated, 10), func(t *testing.T) {
				s := open(t, m.set)
				// A body that states the whole of MaxSize is let in: what it lacks is the bytes.
				_, err := s.Put(ctx, "k", strings.NewReader("x"), storage.PutOptions{Size: m.stated})
				if m.stated == 1 && err != nil || m.stated > 1 && !errors.Is(err, storage.ErrSizeMismatch) {
					t.Fatalf("a Put of Size %d, all of MaxSize, returned %v", m.stated, err)
				}
				if m.stated < math.MaxInt64 {
					if _, err := s.Put(ctx, "k", unread{t}, storage.PutOptions{Size: m.stated + 1}); !errors.Is(err, storage.ErrTooLarge) {
						t.Fatalf("a Put of Size %d, one past MaxSize, returned %v", m.stated+1, err)
					}
				}
				if m.stated == 1 {
					if _, err := s.Put(ctx, "k", io.LimitReader(strings.NewReader("xx"), 2), storage.PutOptions{}); !errors.Is(err, storage.ErrTooLarge) {
						t.Fatalf("a body of 2 bytes with no size, one past MaxSize, returned %v", err)
					}
					return
				}
				if _, err := s.Put(ctx, "small", strings.NewReader("hello"), storage.PutOptions{}); err != nil {
					t.Fatalf("a body of 5 bytes with no size returned %v", err)
				}
				if _, err := s.List(ctx, storage.ListOptions{Limit: storage.MaxListLimit}); err != nil {
					t.Fatalf("List with Limit MaxListLimit returned %v", err)
				}
			})
		}
	}
}

// unread fails the test when it is read.
type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("a byte was read of a body over MaxSize")
	return 0, io.EOF
}

// S3Options.MaxSize: "S3 takes an object of at most 5 GiB in one request".
func TestS3OptionsMaxSizeIsRefusedPast5GiB(t *testing.T) {
	for _, m := range []struct {
		size    int64
		refused bool
	}{{5 << 30, false}, {5<<30 + 1, true}, {math.MaxInt64, true}, {-1, true}} {
		t.Run(strconv.FormatInt(m.size, 10), func(t *testing.T) {
			defer func() {
				if r := recover(); (r != nil) != m.refused {
					t.Fatalf("MaxSize %d: refused %v, want %v (%v)", m.size, r != nil, m.refused, r)
				}
			}()
			storage.NewS3(storage.S3Options{Region: "us-east-1", Bucket: "b", Credentials: storage.StaticCredentials("a", "b", ""), MaxSize: m.size})
		})
	}
}
