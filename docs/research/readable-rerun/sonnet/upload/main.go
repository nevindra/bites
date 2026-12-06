package main

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
)

const linkLifetime = 10 * time.Minute

var contentTypes = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".webp": "image/webp"}

type UploadIn struct {
	Form struct {
		Title string         `form:"title" validate:"min=1,max=100"`
		File  bites.FormFile `form:"file" validate:"accept=image/png image/jpeg image/webp,maxsize=5MiB"`
	}
}

type Stored struct {
	Key         string
	Title       string
	ContentType string
	Size        int64
}

type KeyIn struct {
	Key string `path:"key"`
}

type Link struct {
	URL     string
	Expires time.Time
}

type service struct {
	root   *os.Root
	signer *bites.Signer
	show   bites.Route[KeyIn]
}

func (s *service) upload(ctx context.Context, in UploadIn) (bites.Created[Stored], error) {
	f := in.Form.File
	src, err := f.Open()
	if err != nil {
		return bites.Created[Stored]{}, err
	}
	defer src.Close()
	key := bites.NewID(ctx).String() + f.Ext()
	dst, err := s.root.OpenFile(key, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return bites.Created[Stored]{}, err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		s.root.Remove(key)
		return bites.Created[Stored]{}, err
	}
	if err := dst.Close(); err != nil {
		return bites.Created[Stored]{}, err
	}
	return bites.Created[Stored]{
		Body:     Stored{Key: key, Title: in.Form.Title, ContentType: f.ContentType, Size: f.Size},
		Location: s.show.URL(KeyIn{Key: key}),
	}, nil
}

func (s *service) download(ctx context.Context, in KeyIn) (bites.File, error) {
	f := bites.FileRoot(s.root, in.Key)
	f.ContentType = contentTypes[extOf(in.Key)]
	return f, nil
}

func extOf(key string) string {
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == '.' {
			return key[i:]
		}
	}
	return ""
}

func (s *service) link(ctx context.Context, in KeyIn) (Link, error) {
	if _, err := s.root.Stat(in.Key); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Link{}, bites.NotFound("no file %q", in.Key)
		}
		return Link{}, err
	}
	expires := bites.Now(ctx).Add(linkLifetime)
	url, err := s.signer.SignURL(s.show, in, expires)
	if err != nil {
		return Link{}, err
	}
	return Link{URL: url, Expires: expires}, nil
}

func newApp(root *os.Root, token bites.Secret, signKey bites.Key) *bites.App {
	app := bites.New(bites.Options{Compression: &bites.Compression{}})
	s := &service{root: root, signer: bites.NewSigner(signKey)}

	withToken := app.Require(bites.BearerToken(token))
	withToken.Post("/files", s.upload)
	withToken.Get("/files/{key}/link", s.link, bites.ErrorStatuses(404))

	download := app.Require(bites.AnyOf(bites.BearerToken(token), bites.SignedURL(s.signer)))
	s.show = download.Get("/files/{key}", s.download)
	return app
}

func main() {
	dir := os.Getenv("STORAGE_DIR")
	if dir == "" {
		log.Fatal("STORAGE_DIR is not set")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		log.Fatalf("STORAGE_DIR: %v", err)
	}
	defer root.Close()
	token := os.Getenv("TOKEN")
	if token == "" {
		log.Fatal("TOKEN is not set")
	}
	signKey, err := bites.ParseKey(os.Getenv("SIGN_KEY"))
	if err != nil {
		log.Fatalf("SIGN_KEY: %v", err)
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp(root, bites.NewSecret(token), signKey).ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
