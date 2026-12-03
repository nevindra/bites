//go:build ignore

package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/storage"
)

// Files holds the disk the handlers keep files on.
type Files struct {
	store  *storage.Local
	signer *bites.Signer
	show   bites.Route[Key]
}

// Title is 1 to 100 characters.
type Title string

func (Title) Length() (min, max int) { return 1, 100 }

// Image is a PNG, a JPEG or a WebP by its bytes, of at most 5 MiB.
type Image struct{ bites.FormFile }

func (Image) Accept() []string { return []string{"image/png", "image/jpeg", "image/webp"} }
func (Image) MaxSize() int64   { return 5 << 20 }

// T13: a Form section, multipart because it holds a file; no Multipart[T] and no .Value.
type UploadFile struct {
	Form struct {
		Title Title
		File  Image
	}
}

// Meta is what an upload answers.
type Meta struct {
	Key         string
	Title       string
	ContentType string
	Size        int64
}

func (f *Files) Upload(ctx context.Context, in UploadFile) (bites.Created[Meta], error) {
	file := in.Form.File
	r, err := file.Open()
	if err != nil {
		return bites.Created[Meta]{}, err
	}
	defer r.Close()
	key := bites.NewID(ctx).String()
	// T14: the content type is stored with the object, so the key needs no extension map.
	obj, err := f.store.Put(ctx, key, r, storage.PutOptions{Size: file.Size, ContentType: file.Sniffed})
	meta := Meta{Key: key, Title: string(in.Form.Title), ContentType: obj.ContentType, Size: obj.Size}
	return bites.CreatedAt(f.show, meta, func(in *Key) { in.Path.Key = key }), err
}

// Key names a stored file.
type Key struct {
	Path struct{ Key string }
}

func (f *Files) Download(ctx context.Context, in Key) (bites.File, error) {
	return storage.File(ctx, f.store, in.Path.Key)
}

type Link struct {
	URL     string
	Expires time.Time
}

func (f *Files) Link(ctx context.Context, in Key) (Link, error) {
	if _, err := f.store.Stat(ctx, in.Path.Key); err != nil { // a link to nothing is a 404 now
		return Link{}, err
	}
	exp := bites.Now(ctx).Add(10 * time.Minute)
	url, err := f.signer.SignURL(f.show, func(k *Key) { k.Path.Key = in.Path.Key }, exp)
	return Link{URL: url, Expires: exp}, err
}
