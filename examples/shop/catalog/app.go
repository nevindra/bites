package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/modules/docsui"
	"github.com/nevindra/bites/modules/jwt"
)

// ProductName is 2 to 80 characters.
type ProductName string

// SKU is three capital letters, a hyphen and four digits.
type SKU string

// Price is 0.01 to 100000.
type Price float64

// Claims are the claims of a token the catalog accepts.
type Claims struct {
	Subject string     `json:"sub"`
	Scope   jwt.Scopes `json:"scope"`
}

// Config is what the catalog needs from its environment.
type Config struct {
	Store     Store
	JWTSecret []byte
	Logger    *slog.Logger
	Origins   []string
}

// Products is the service whose methods are the handlers.
type Products struct {
	store Store
	show  bites.Route[GetProduct] // the route of one product, which Create's Location is built from (ADR 0107)
}

type ListProducts struct {
	Page    bites.Opt[int]    `query:"page" validate:"min=1"`
	PerPage bites.Opt[int]    `query:"per_page" validate:"min=1"`
	Name    bites.Opt[string] `query:"name"`
}

type ProductList struct {
	Items   []Product
	Page    int
	PerPage int
	Total   int
}

func (s *Products) List(ctx context.Context, in ListProducts) (ProductList, error) {
	page := int(in.Page.Or(1))
	per := int(in.PerPage.Or(20))
	items, total, err := s.store.List(ctx, in.Name.Or(""), (page-1)*per, per)
	if err != nil {
		return ProductList{}, err
	}
	return ProductList{Items: items, Page: page, PerPage: per, Total: total}, nil
}

type GetProduct struct {
	ID int64 `path:"id"`
}

func (s *Products) Get(ctx context.Context, in GetProduct) (Product, error) {
	p, err := s.store.Get(ctx, in.ID)
	return p, mapErr(err)
}

type CreateProduct struct {
	Caller Claims
	Body   struct {
		Name  ProductName `validate:"min=2,max=80"`
		SKU   SKU         `pattern:"^[A-Z]{3}-[0-9]{4}$"`
		Price Price       `validate:"min=0.01,max=100000"`
	}
}

func (s *Products) Create(ctx context.Context, in CreateProduct) (bites.Created[Product], error) {
	p, err := s.store.Create(ctx, Product{Name: string(in.Body.Name), SKU: string(in.Body.SKU), Price: float64(in.Body.Price)})
	if err != nil {
		return bites.Created[Product]{}, mapErr(err)
	}
	return bites.Created[Product]{Body: p, Location: s.show.URL(GetProduct{ID: p.ID})}, nil
}

type UpdateProduct struct {
	Caller Claims
	ID     int64 `path:"id"`
	Body   struct {
		Name  ProductName `validate:"min=2,max=80"`
		SKU   SKU         `pattern:"^[A-Z]{3}-[0-9]{4}$"`
		Price Price       `validate:"min=0.01,max=100000"`
	}
}

func (s *Products) Update(ctx context.Context, in UpdateProduct) (Product, error) {
	p, err := s.store.Update(ctx, Product{ID: in.ID, Name: string(in.Body.Name), SKU: string(in.Body.SKU), Price: float64(in.Body.Price)})
	return p, mapErr(err)
}

type DeleteProduct struct {
	Caller Claims
	ID     int64 `path:"id"`
}

func (s *Products) Delete(ctx context.Context, in DeleteProduct) (bites.NoContent, error) {
	return bites.NoContent{}, mapErr(s.store.Delete(ctx, in.ID))
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return bites.NotFound("no such product")
	case errors.Is(err, ErrDuplicateSKU):
		return bites.Conflict("a product with this sku exists")
	}
	return err
}

// newApp registers every route; main and the tests both call it.
func newApp(cfg Config) *bites.App {
	app := bites.New(bites.Options{Logger: cfg.Logger, Observers: []bites.Observer{bites.AccessLog()}})

	limiter := limit.NewRate(limit.RateOptions{Name: "catalog", Limit: 600, Period: time.Minute, Burst: 100})
	app.Use(
		bites.RequestID(),
		bites.CORS(bites.CORSOptions{
			Origins: cfg.Origins,
			Methods: []string{"GET", "POST", "PUT", "DELETE"},
			Headers: []string{"Content-Type", "Authorization"},
		}),
		limiter,
	)

	verifier := jwt.New[Claims](jwt.Config{
		Keys: jwt.Keys(jwt.HS256("k1", cfg.JWTSecret)),
	})
	app.Provide(func(ctx context.Context, tok bites.BearerCredential) (Claims, error) {
		return verifier.Verify(ctx, string(tok))
	})

	products := &Products{store: cfg.Store}
	public := app.Public()
	public.OpenAPI("/openapi.json", bites.Info{Title: "Catalog", Version: "1.0.0"})
	docsui.Mount(public, "/docs", docsui.Config{SpecURL: "/openapi.json", Title: "Catalog API"})

	// Every route states who may call it (ADR 0102). Anyone may read the catalog; changing it
	// takes a token with the write scope. The two Routers share the prefix and differ in policy.
	tag := bites.Tag("products")
	read := public.Group("/products")
	read.Get("", products.List, tag)
	products.show = read.Get("/{id}", products.Get, tag)
	write := app.Require(bites.Allow(canWrite)).Group("/products")
	write.Post("", products.Create, tag)
	write.Put("/{id}", products.Update, tag)
	write.Delete("/{id}", products.Delete, tag)
	return app
}

// canWrite is the policy of the routes that change the catalog: the caller's token must carry the
// write scope. A request with no token, or one that does not verify, is the 401 of the Provider of the
// Claims, which runs first because the policy asks for them.
func canWrite(_ context.Context, caller Claims) error {
	if !caller.Scope.Has("write") {
		return bites.Forbidden("changing the catalog needs a token with the write scope")
	}
	return nil
}
