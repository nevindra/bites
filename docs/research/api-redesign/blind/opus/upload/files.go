//go:build ignore

package main

import (
	"context"
	"crypto/rand"
	"time"

	"bites.dev/bites"
	"bites.dev/storage"
)

type Files struct {
	store          storage.Store
	signer         *bites.Signer
	show           bites.Route[FileKey]
	signedDownload bites.Route[FileKey]
}

type FileKey struct {
	Key string `path:"key" validate:"max=64"`
}

type Upload struct {
	Form struct {
		Title string `form:"title" validate:"min=1,max=200"`
		// The content type is sniffed from the bytes, never taken from the
		// client; the request's size limit is derived from maxsize.
		File bites.FormFile `form:"file" validate:"maxsize=5MiB,accept=image/png|image/jpeg|image/gif|image/webp"`
	}
}

type FileMeta struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

func (f *Files) upload(ctx context.Context, in Upload) (bites.Created[FileMeta], error) {
	file := in.Form.File

	// The key's extension comes from the sniffed type, so the type served
	// later is the type that was checked here.
	key := rand.Text() + file.Ext()

	r, err := file.Open()
	if err != nil {
		return bites.Created[FileMeta]{}, err
	}
	defer r.Close()

	err = f.store.Put(ctx, key, r, storage.PutOptions{
		ContentType: file.ContentType,
		Metadata:    map[string]string{"title": in.Form.Title},
	})
	if err != nil {
		return bites.Created[FileMeta]{}, err
	}

	meta := FileMeta{Key: key, Title: in.Form.Title, ContentType: file.ContentType, Size: file.Size}
	return bites.Created[FileMeta]{Body: meta, Location: f.show.URL(FileKey{Key: key})}, nil
}

// download serves both /files/{key} and the signed /dl/{key}. Range,
// If-None-Match and HEAD are answered from the Content it returns.
func (f *Files) download(ctx context.Context, in FileKey) (bites.Content, error) {
	return f.store.Open(ctx, in.Key) // storage.ErrNotFound answers 404
}

type Link struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (f *Files) link(ctx context.Context, in FileKey) (Link, error) {
	if _, err := f.store.Stat(ctx, in.Key); err != nil {
		return Link{}, err
	}
	expires := time.Now().Add(15 * time.Minute).Truncate(time.Second)
	return Link{
		URL:       f.signer.Sign(f.signedDownload.URL(in), expires),
		ExpiresAt: expires,
	}, nil
}
