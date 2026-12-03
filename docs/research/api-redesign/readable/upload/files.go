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
	show   bites.Route[FileKey]
}

// UploadFile is a multipart form: a title and a PNG, JPEG or WebP (by its bytes) of at most
// 5 MiB. The route's MaxBody is derived from these bounds.
type UploadFile struct {
	Form struct {
		Title string         `validate:"min=1,max=100"`
		File  bites.FormFile `validate:"accept=image/png image/jpeg image/webp,maxsize=5MiB"`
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
	key := bites.NewID(ctx).String()
	obj, err := f.store.PutFile(ctx, key, in.Form.File) // stores the sniffed type with the bytes
	meta := Meta{Key: key, Title: in.Form.Title, ContentType: obj.ContentType, Size: obj.Size}
	return bites.Created[Meta]{Body: meta, Location: f.show.URL(FileKey{Key: key})}, err
}

// FileKey names a stored file.
type FileKey struct {
	Key string `path:"key"`
}

func (f *Files) Download(ctx context.Context, in FileKey) (bites.File, error) {
	return storage.Serve(ctx, f.store, in.Key)
}

type Link struct {
	URL     string
	Expires time.Time
}

// Link answers a download link that works without the token for ten minutes.
func (f *Files) Link(ctx context.Context, in FileKey) (Link, error) {
	if _, err := f.store.Stat(ctx, in.Key); err != nil { // a link to nothing is a 404 now
		return Link{}, err
	}
	exp := bites.Now(ctx).Add(10 * time.Minute)
	url, err := f.signer.SignURL(f.show, in, exp)
	return Link{URL: url, Expires: exp}, err
}
