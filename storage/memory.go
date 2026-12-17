package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nevindra/bites"
)

// DefaultMemoryMaxSize is the largest object a Memory disk accepts when its options give no
// MaxSize: 64 MiB, since the object is held in memory.
const DefaultMemoryMaxSize int64 = 64 << 20

// MemoryOptions configure a Memory disk.
type MemoryOptions struct {
	// MaxSize is the largest object Put accepts, in bytes. Zero is DefaultMemoryMaxSize (64 MiB);
	// a negative value is refused.
	MaxSize int64
	// Clock gives the ModTime of an object and the expiry of a temporary URL. Nil is the system
	// clock; a test gives the bitetest.Clock it moves.
	Clock bites.Clock
}

// Memory is a disk that lives in the process: the disk of a test, the one an application's tests
// give in place of Local or S3 (Laravel's Storage::fake). It keeps the promises of Store, the key
// rules and the limits of the real disks, and it is as strict as the strictest of them: a key that
// is also the folder of another is ErrConflict, as on Local. It is a Presigner whose URLs have the
// scheme "memory:" and name the key, the method, the expiry and the size, so a test reads what a
// handler gave out, but nothing serves them. It keeps every object whole in memory: use it for
// tests, not for data.
type Memory struct {
	max   int64
	clock bites.Clock

	mu   sync.RWMutex
	objs map[string]*memObject
	seq  uint64
}

type memObject struct {
	data  []byte
	mod   time.Time
	etag  string
	ctype string
	cache string
	meta  map[string]string
}

// NewMemory returns an empty Memory disk. It panics, "storage.NewMemory: reason", when
// MaxSize is negative.
func NewMemory(o MemoryOptions) *Memory {
	if o.MaxSize < 0 {
		panic(fmt.Sprintf("storage.NewMemory: MaxSize %d is negative: give a number of bytes, or 0 for %d", o.MaxSize, DefaultMemoryMaxSize))
	}
	if o.MaxSize == 0 {
		o.MaxSize = DefaultMemoryMaxSize
	}
	return &Memory{max: o.MaxSize, clock: o.Clock, objs: map[string]*memObject{}}
}

func (m *Memory) now() time.Time {
	if m.clock != nil {
		return m.clock.Now()
	}
	return time.Now()
}

func (m *Memory) object(key string, o *memObject) Object {
	return Object{Key: key, Size: int64(len(o.data)), ModTime: o.mod, ETag: o.etag, ContentType: o.ctype, CacheControl: o.cache, Metadata: cloneMeta(o.meta)}
}

// PutFile implements Store.
func (m *Memory) PutFile(ctx context.Context, key string, f bites.FormFile) (Object, error) {
	return putFile(ctx, m, key, f)
}

// Put implements Store.
func (m *Memory) Put(ctx context.Context, key string, r io.Reader, po PutOptions) (Object, error) {
	if err := checkKey("put", key); err != nil {
		return Object{}, err
	}
	po, err := checkPut(key, po, m.max)
	if err != nil {
		return Object{}, err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, refused("put", key, err)
	}
	if po.IfNoneMatch {
		m.mu.RLock()
		_, exists := m.objs[key]
		m.mu.RUnlock()
		if exists {
			return Object{}, newErr("put", key, ErrExists)
		}
	}
	size := sizeOf(po)
	b := newBody(ctx, r, size, m.max)
	var buf bytes.Buffer
	if size > 0 {
		buf.Grow(int(size))
	}
	if _, err := io.Copy(&buf, b); err != nil {
		return Object{}, newErr("put", key, err)
	}
	if err := b.verify(); err != nil {
		return Object{}, newErr("put", key, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if po.IfNoneMatch {
		if _, exists := m.objs[key]; exists {
			return Object{}, newErr("put", key, ErrExists)
		}
	}
	if err := m.conflict(key); err != nil {
		return Object{}, newErr("put", key, err)
	}
	m.seq++
	o := &memObject{data: buf.Bytes(), mod: m.now(), etag: strconv.FormatUint(m.seq, 36) + "-" + strconv.Itoa(buf.Len()),
		ctype: po.ContentType, cache: po.CacheControl, meta: po.Metadata}
	m.objs[key] = o
	return m.object(key, o), nil
}

// conflict reports a key that is also a folder, or inside an object; the caller holds the lock.
func (m *Memory) conflict(key string) error {
	for i := 0; i < len(key); i++ {
		if key[i] == '/' {
			if _, ok := m.objs[key[:i]]; ok {
				return fmt.Errorf("%w: %q is an object, so %q cannot be inside it", ErrConflict, key[:i], key)
			}
		}
	}
	for k := range m.objs {
		if strings.HasPrefix(k, key+"/") {
			return fmt.Errorf("%w: %q is a folder holding other objects", ErrConflict, key)
		}
	}
	return nil
}

// Open implements Store.
func (m *Memory) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	return m.open(ctx, key, "")
}

func (m *Memory) openIfMatch(ctx context.Context, key, wantETag string) (io.ReadSeekCloser, error) {
	return m.open(ctx, key, wantETag)
}

func (m *Memory) open(ctx context.Context, key, wantETag string) (io.ReadSeekCloser, error) {
	if err := checkKey("open", key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, refused("open", key, err)
	}
	m.mu.RLock()
	o := m.objs[key]
	m.mu.RUnlock()
	if o == nil {
		return nil, newErr("open", key, ErrNotFound)
	}
	if wantETag != "" && o.etag != wantETag {
		return nil, newErr("open", key, ErrChanged)
	}
	return nopCloser{Reader: bytes.NewReader(o.data), tag: o.etag}, nil // data is never changed, only replaced
}

type nopCloser struct {
	*bytes.Reader
	tag string
}

func (nopCloser) Close() error          { return nil }
func (n nopCloser) objectETag() string  { return n.tag }

// Stat implements Store.
func (m *Memory) Stat(ctx context.Context, key string) (Object, error) {
	if err := checkKey("stat", key); err != nil {
		return Object{}, err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, refused("stat", key, err)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	o := m.objs[key]
	if o == nil {
		return Object{}, newErr("stat", key, ErrNotFound)
	}
	return m.object(key, o), nil
}

// Delete implements Store.
func (m *Memory) Delete(ctx context.Context, key string) error {
	if err := checkKey("delete", key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return refused("delete", key, err)
	}
	m.mu.Lock()
	delete(m.objs, key)
	m.mu.Unlock()
	return nil
}

// Copy implements Store.
func (m *Memory) Copy(ctx context.Context, from, to string) error {
	if err := checkKey("copy", from); err != nil {
		return err
	}
	if err := checkKey("copy", to); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return refused("copy", from, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.objs[from]
	if src == nil {
		return newErr("copy", from, ErrNotFound)
	}
	if from != to {
		if err := m.conflict(to); err != nil {
			return newErr("copy", to, err)
		}
	}
	m.seq++
	m.objs[to] = &memObject{data: src.data, mod: m.now(), etag: strconv.FormatUint(m.seq, 36) + "-" + strconv.Itoa(len(src.data)),
		ctype: src.ctype, cache: src.cache, meta: src.meta}
	return nil
}

// List implements Store.
func (m *Memory) List(ctx context.Context, o ListOptions) (Page, error) {
	if err := checkList(o); err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, refused("list", "", err)
	}
	m.mu.RLock()
	keys := make([]string, 0, len(m.objs))
	for k := range m.objs {
		if strings.HasPrefix(k, o.Prefix) && k > o.After {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	limit := limitOf(o)
	var page Page
	if len(keys) > limit {
		keys = keys[:limit]
		page.Next = keys[limit-1]
	}
	for _, k := range keys {
		ob := m.object(k, m.objs[k])
		ob.ContentType, ob.CacheControl, ob.Metadata = "", "", nil // a listing fills no more than a store's does
		page.Objects = append(page.Objects, ob)
	}
	m.mu.RUnlock()
	return page, nil
}

// PresignGet implements Presigner. The URL is "memory://" and the key with the query method=GET
// and expires, as Unix seconds.
func (m *Memory) PresignGet(ctx context.Context, key string, o GetURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	exp := m.now().Add(d)
	q := url.Values{"method": {"GET"}, "expires": {strconv.FormatInt(exp.Unix(), 10)}}
	if name := attachmentName(o.Attachment); name != "" {
		q.Set("attachment", name)
	}
	return Signed{Method: "GET", URL: "memory://" + key + "?" + q.Encode(), Expires: exp}, nil
}

// PresignPut implements Presigner. The URL is "memory://" and the key with the query method=PUT,
// expires and size; the headers say the type and length to send.
func (m *Memory) PresignPut(ctx context.Context, key string, o PutURL) (Signed, error) {
	if err := checkKey("presign", key); err != nil {
		return Signed{}, err
	}
	d, err := checkExpires(o.Expires)
	if err != nil {
		return Signed{}, err
	}
	if o.Size < 0 || o.Size > m.max {
		return Signed{}, refused("presign", key, fmt.Errorf("%w: Size %d is outside 0 to %d (MaxSize): a direct upload states the exact size", ErrTooLarge, o.Size, m.max))
	}
	exp := m.now().Add(d)
	q := url.Values{"method": {"PUT"}, "expires": {strconv.FormatInt(exp.Unix(), 10)}, "size": {strconv.FormatInt(o.Size, 10)}}
	return Signed{
		Method:  "PUT",
		URL:     "memory://" + key + "?" + q.Encode(),
		Header:  map[string]string{"Content-Type": typeOf(key), "Content-Length": strconv.FormatInt(o.Size, 10)},
		Expires: exp,
	}, nil
}

// attachmentName is what is after the last "/" or "\" of a name, or "" for "." and "..".
func attachmentName(n string) string {
	if i := strings.LastIndexAny(n, `/\`); i >= 0 {
		n = n[i+1:]
	}
	if n == "." || n == ".." {
		return ""
	}
	return n
}

var _ Store = (*Memory)(nil)
var _ Presigner = (*Memory)(nil)
var _ Copier = (*Memory)(nil)
