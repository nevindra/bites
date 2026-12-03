//go:build ignore

package main

import (
	"context"
	"errors"
	"time"

	"bites.dev/bites"
	"bites.dev/bites/sign"
	"bites.dev/bites/storage"
)

type Images struct {
	store  storage.Store
	signer *sign.Signer
	show   *bites.Route[FileKey] // set by newApp once the route exists
}

type Meta struct {
	Key         string
	Title       string
	ContentType string
	Size        int64
}

// UploadImage: the Form section is multipart. MaxBody is derived from the
// files' maxsize plus a margin for the framing, so none is written here.
type UploadImage struct {
	Form struct {
		Title string `validate:"min=1,max=100"`
		// ContentType is sniffed from the bytes: the client's claim is ignored.
		Image bites.Upload `accept:"image/png,image/jpeg,image/webp" maxsize:"5MiB"`
	}
}

func (im *Images) upload(ctx context.Context, in UploadImage) (bites.Created[Meta], error) {
	img := in.Form.Image
	key := bites.NewID() + img.Extension() // ".png" for image/png, from the sniffed type
	r, err := img.Open()
	if err != nil {
		return bites.Created[Meta]{}, err
	}
	defer r.Close()
	err = im.store.Put(ctx, key, r, storage.PutOptions{
		ContentType: img.ContentType,
		Metadata:    map[string]string{"title": in.Form.Title},
	})
	if err != nil {
		return bites.Created[Meta]{}, err
	}
	loc, err := im.show.Path(FileKey{Key: key})
	return bites.Created[Meta]{
		Body:     Meta{Key: key, Title: in.Form.Title, ContentType: img.ContentType, Size: img.Size},
		Location: loc,
	}, err
}

type FileKey struct {
	Key string `path:"key" validate:"min=1,max=80"`
}

// download returns the object itself: ranges, If-None-Match and HEAD come
// with it. Key traversal is impossible, storage refuses a key with "..".
func (im *Images) download(ctx context.Context, in FileKey) (*storage.Object, error) {
	obj, err := im.store.Open(ctx, in.Key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, bites.NotFound("no file %q", in.Key)
	}
	return obj, err
}

type Link struct {
	URL       string
	ExpiresAt time.Time
}

func (im *Images) link(ctx context.Context, in FileKey) (Link, error) {
	if _, err := im.store.Stat(ctx, in.Key); errors.Is(err, storage.ErrNotFound) {
		return Link{}, bites.NotFound("no file %q", in.Key)
	} else if err != nil {
		return Link{}, err
	}
	path, err := im.show.Path(in)
	if err != nil {
		return Link{}, err
	}
	const ttl = 10 * time.Minute
	return Link{URL: im.signer.URL(ctx, path, ttl), ExpiresAt: bites.Now(ctx).Add(ttl)}, nil
}
