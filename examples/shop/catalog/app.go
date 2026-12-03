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

func (ProductName) Length() (min, max int) { return 2, 80 }

// SKU is three capital letters, a hyphen and four digits.
type SKU string

func (SKU) Pattern() string { return `^[A-Z]{3}-[0-9]{4}$` }

// Price is 0.01 to 100000.
type Price float64

func (Price) Range() (min, max float64) { return 0.01, 100000 }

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
	Query struct {
		Page    bites.Opt[bites.PositiveInt]
		PerPage bites.Opt[bites.PositiveInt]
		Name    bites.Opt[string]
	}
}

type ProductList struct {
	Items   []Product
	Page    int
	PerPage int
	Total   int
}

func (s *Products) List(ctx context.Context, in ListProducts) (ProductList, error) {
	page := int(in.Query.Page.Or(1))
	per := int(in.Query.PerPage.Or(20))
	items, total, err := s.store.List(ctx, in.Query.Name.Or(""), (page-1)*per, per)
	if err != nil {
		return ProductList{}, err
	}
	return ProductList{Items: items, Page: page, PerPage: per, Total: total}, nil
}

type GetProduct struct {
	Path struct{ ID int64 }
}

func (s *Products) Get(ctx context.Context, in GetProduct) (Product, error) {
	p, err := s.store.Get(ctx, in.Path.ID)
	return p, mapErr(err)
}

type CreateProduct struct {
	Caller Claims
	Body   struct {
		Name  ProductName
		SKU   SKU
		Price Price
	}
}

func (s *Products) Create(ctx context.Context, in CreateProduct) (bites.Created[Product], error) {
	p, err := s.store.Create(ctx, Product{Name: string(in.Body.Name), SKU: string(in.Body.SKU), Price: float64(in.Body.Price)})
	if err != nil {
		return bites.Created[Product]{}, mapErr(err)
	}
	return bites.CreatedAt(s.show, p, func(in *GetProduct) { in.Path.ID = p.ID }), nil
}

type UpdateProduct struct {
	Caller Claims
	Path   struct{ ID int64 }
	Body   struct {
		Name  ProductName
		SKU   SKU
		Price Price
	}
}

func (s *Products) Update(ctx context.Context, in UpdateProduct) (Product, error) {
	p, err := s.store.Update(ctx, Product{ID: in.Path.ID, Name: string(in.Body.Name), SKU: string(in.Body.SKU), Price: float64(in.Body.Price)})
	return p, mapErr(err)
}

type DeleteProduct struct {
	Caller Claims
	Path   struct{ ID int64 }
}

func (s *Products) Delete(ctx context.Context, in DeleteProduct) (bites.NoContent, error) {
	return bites.NoContent{}, mapErr(s.store.Delete(ctx, in.Path.ID))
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
	opts := []bites.Option{
		bites.WithObserver(bites.AccessLog()),
		bites.WithHealth(bites.Health{Live: "/livez", Ready: "/readyz"}),
	}
	if cfg.Logger != nil {
		opts = append(opts, bites.WithLogger(cfg.Logger))
	}
	app := bites.New(opts...)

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
		Keys:  jwt.Keys(jwt.HS256("k1", cfg.JWTSecret)),
		Clock: app.Clock(),
	})
	app.Provide(bites.BearerAuth(verifier.Verify))

	products := &Products{store: cfg.Store}
	app.OpenAPI("/openapi.json", bites.Info{Title: "Catalog", Version: "1.0.0"}, bites.Public())
	docsui.Mount(app, "/docs", docsui.Config{SpecURL: "/openapi.json", Title: "Catalog API"}, bites.Public())

	// Every route states who may call it (ADR 0102). Anyone may read the catalog; changing it
	// takes a token with the write scope. The two groups share the prefix and differ in policy.
	read := app.Group("/products", bites.Public(), bites.Tag("products"))
	read.Get("", products.List)
	products.show = read.Get("/{id}", products.Get)
	write := app.Group("/products", bites.Policy(canWrite), bites.Tag("products"))
	write.Post("", products.Create)
	write.Put("/{id}", products.Update)
	write.Delete("/{id}", products.Delete)
	return app
}

// canWrite is the policy of the routes that change the catalog: the caller's token must carry the
// write scope. A request with no token, or one that does not verify, is the 401 of BearerAuth,
// which runs first because the policy asks for the Claims.
func canWrite(_ context.Context, _ bites.Request, d struct{ Caller Claims }) error {
	if !d.Caller.Scope.Has("write") {
		return bites.Forbidden("changing the catalog needs a token with the write scope")
	}
	return nil
}
