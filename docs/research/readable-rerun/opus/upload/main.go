// Command upload stores images on the local disk and serves them back, to a
// caller with the bearer token or with a signed download link.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/storage"
)

// linkLifetime is how long a signed download link works.
const linkLifetime = 10 * time.Minute

// Config is what the app is built from.
type Config struct {
	Store   storage.Store
	Token   bites.Secret
	SignKey bites.Key
	Clock   bites.Clock // nil is the real clock
}

// UploadFile is the Input of POST /files.
type UploadFile struct {
	Form struct {
		Title string         `form:"title" validate:"min=1,max=100"`
		File  bites.FormFile `form:"file" validate:"accept=image/png image/jpeg image/webp,maxsize=5MiB"`
	}
}

// Stored is what POST /files answers.
type Stored struct {
	Key         string
	Title       string
	ContentType string
	Size        int64
}

// FileKey names a stored file.
type FileKey struct {
	Key string `path:"key"`
}

// Link is a download link that needs no token.
type Link struct {
	URL     string
	Expires time.Time
}

type files struct {
	store  storage.Store
	signer *bites.Signer
	show   bites.Route[FileKey]
}

func (f *files) upload(ctx context.Context, in UploadFile) (bites.Created[Stored], error) {
	key := bites.NewID(ctx).String() + in.Form.File.Ext()
	obj, err := f.store.PutFile(ctx, key, in.Form.File)
	if err != nil {
		return bites.Created[Stored]{}, err
	}
	return bites.Created[Stored]{
		Body:     Stored{Key: key, Title: in.Form.Title, ContentType: obj.ContentType, Size: obj.Size},
		Location: f.show.URL(FileKey{Key: key}),
	}, nil
}

func (f *files) download(ctx context.Context, in FileKey) (bites.File, error) {
	return storage.Serve(ctx, f.store, in.Key)
}

func (f *files) link(ctx context.Context, in FileKey) (Link, error) {
	if _, err := f.store.Stat(ctx, in.Key); err != nil {
		return Link{}, err // storage.ErrNotFound is a 404
	}
	expires := bites.Now(ctx).Add(linkLifetime)
	url, err := f.signer.SignURL(f.show, in, expires)
	if err != nil {
		return Link{}, err
	}
	return Link{URL: url, Expires: expires}, nil
}

// newApp builds the service.
func newApp(cfg Config) *bites.App {
	app := bites.New(bites.Options{Clock: cfg.Clock, Compression: &bites.Compression{}})
	f := &files{store: cfg.Store, signer: bites.NewSigner(cfg.SignKey)}
	withToken := app.Require(bites.BearerToken(cfg.Token))
	tokenOrLink := app.Require(bites.AnyOf(bites.SignedURL(f.signer), bites.BearerToken(cfg.Token)))
	f.show = tokenOrLink.Get("/files/{key}", f.download)
	withToken.Post("/files", f.upload)
	withToken.Get("/files/{key}/link", f.link)
	app.Manage(cfg.Store) // a Local's Check refuses to start on a directory that is missing or cannot be written
	return app
}

func main() {
	if err := run(); err != nil {
		slog.Error("upload stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	dir := os.Getenv("STORAGE_DIR")
	if dir == "" {
		return fmt.Errorf("STORAGE_DIR is not set: give the directory the files are stored in")
	}
	key, err := bites.ParseKey(os.Getenv("SIGN_KEY"))
	if err != nil {
		return fmt.Errorf("SIGN_KEY: %w", err)
	}
	token := os.Getenv("TOKEN")
	if token == "" {
		return fmt.Errorf("TOKEN is not set: give the bearer token API callers send")
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	store := storage.NewLocal(dir)
	app := newApp(Config{Store: store, Token: bites.NewSecret(token), SignKey: key})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return app.ListenAndServe(ctx, addr)
}
