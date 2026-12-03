package main

import (
	"context"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/storage"
)

// Files holds the disk the handlers keep files on.
type Files struct {
	store *storage.Local
	show  bites.Route[Key]
}

// Title is 1 to 100 characters.
type Title string

func (Title) Length() (min, max int) { return 1, 100 }

// Image is a PNG, a JPEG or a WebP by its bytes, of at most 5 MiB.
type Image struct{ bites.FormFile }

func (Image) Accept() []string { return []string{"image/png", "image/jpeg", "image/webp"} }
func (Image) MaxSize() int64   { return 5 << 20 }

type UploadFile struct {
	Body bites.Multipart[struct {
		Title Title
		File  Image
	}]
}

// Meta is what an upload answers.
type Meta struct {
	Key         string
	Title       string
	ContentType string
	Size        int64
}

// extensions maps what a file is to the extension of its key, which is its content type when served.
var extensions = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}

func (f *Files) Upload(ctx context.Context, in UploadFile) (bites.Created[Meta], error) {
	form := in.Body.Value
	r, err := form.File.Open()
	if err != nil {
		return bites.Created[Meta]{}, err
	}
	defer r.Close()
	key := bites.NewID(ctx).String() + extensions[form.File.Sniffed]
	obj, err := f.store.Put(ctx, key, r, form.File.Size)
	if err != nil {
		return bites.Created[Meta]{}, err
	}
	loc, err := f.show.URL(func(in *Key) { in.Path.Key = key })
	if err != nil {
		return bites.Created[Meta]{}, err
	}
	return bites.Created[Meta]{
		Body:     Meta{Key: key, Title: string(form.Title), ContentType: form.File.Sniffed, Size: obj.Size},
		Location: loc,
	}, nil
}

// Key names a stored file; `{key...}` and `{key}` both fill it.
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
	s, err := f.store.PresignGet(ctx, in.Path.Key, storage.GetURL{Expires: 10 * time.Minute})
	return Link{URL: s.URL, Expires: s.Expires}, err
}
