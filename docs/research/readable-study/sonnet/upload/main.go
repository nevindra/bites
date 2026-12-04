// Command upload stores images on a local disk and serves them back, with signed download links.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/storage"
)

// Config is what the program is set by.
type Config struct {
	Dir   string
	Token bites.Secret
	Key   bites.Key
}

// Upload is the input of POST /files.
type Upload struct {
	Form struct {
		Title string         `form:"title" validate:"min=1,max=100"`
		File  bites.FormFile `form:"file" validate:"accept=image/png image/jpeg image/webp,maxsize=5MiB"`
	}
}

// Stored is the answer of POST /files.
type Stored struct {
	Key         string
	Title       string
	ContentType string
	Size        int64
}

// FileKey is the input of the routes that name one file.
type FileKey struct {
	Key string `path:"key"`
}

// Link is the answer of GET /files/{key}/link.
type Link struct {
	URL     string
	Expires time.Time
}

// Files serves the file routes over a disk.
type Files struct {
	store    storage.Store
	signer   *bites.Signer
	download bites.Route[FileKey]
}

func (f *Files) upload(ctx context.Context, in Upload) (bites.Created[Stored], error) {
	key := bites.NewULID(ctx).String() + in.Form.File.Ext()
	obj, err := f.store.PutFile(ctx, key, in.Form.File)
	if err != nil {
		return bites.Created[Stored]{}, err
	}
	return bites.Created[Stored]{
		Body:     Stored{Key: key, Title: in.Form.Title, ContentType: obj.ContentType, Size: obj.Size},
		Location: f.download.URL(FileKey{Key: key}),
	}, nil
}

func (f *Files) get(ctx context.Context, in FileKey) (bites.File, error) {
	return storage.Serve(ctx, f.store, in.Key)
}

func (f *Files) link(ctx context.Context, in FileKey) (Link, error) {
	if _, err := f.store.Stat(ctx, in.Key); err != nil {
		return Link{}, err
	}
	expires := bites.Now(ctx).Add(10 * time.Minute)
	url, err := f.signer.SignURL(f.download, in, expires)
	if err != nil {
		return Link{}, err
	}
	return Link{URL: url, Expires: expires}, nil
}

// newApp is the whole service.
func newApp(cfg Config) *bites.App {
	app := bites.New(bites.Options{Compression: &bites.Compression{}})
	store := storage.NewLocal(cfg.Dir)
	f := &Files{store: store, signer: bites.NewSigner(cfg.Key)}
	token := bites.BearerToken(cfg.Token)

	app.Require(token).Post("/files", f.upload)
	f.download = app.Require(bites.AnyOf(bites.SignedURL(f.signer), token)).Get("/files/{key}", f.get)
	app.Require(token).Get("/files/{key}/link", f.link)
	app.Manage(store)
	return app
}

func main() {
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8080"
	}
	dir := os.Getenv("STORAGE_DIR")
	if dir == "" {
		log.Fatal("STORAGE_DIR is not set: give the directory the files live in")
	}
	if os.Getenv("TOKEN") == "" {
		log.Fatal("TOKEN is not set: give the bearer token every API caller sends")
	}
	key, err := bites.ParseKey(os.Getenv("SIGN_KEY"))
	if err != nil {
		log.Fatalf("SIGN_KEY: %v", err)
	}
	app := newApp(Config{Dir: dir, Token: bites.NewSecret(os.Getenv("TOKEN")), Key: key})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.ListenAndServe(ctx, addr); err != nil {
		log.Fatal(err)
	}
}
