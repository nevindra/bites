package main

import (
	"context"
	"errors"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/docsui"
	"github.com/nevindra/bites/jwt"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
)

// Settings is what the catalog reads from its environment, once, in main.
type Settings struct {
	// JWTSecret signs the tokens the catalog accepts: 32 bytes or more, HS256.
	JWTSecret bites.Secret `env:"JWT_SECRET"`
	// Origins are the pages that may call the API from a browser.
	Origins []string `env:"ORIGINS" default:"http://localhost:5173"`
	Listen  string   `env:"LISTEN" default:":8081"`
}

// Claims are the claims of a token the catalog accepts.
type Claims struct {
	Subject string     `json:"sub"`
	Scope   jwt.Scopes `json:"scope"`
}

// Products is the service whose methods are the handlers.
type Products struct {
	store Store
	show  bites.Route[ProductID] // the route of one product, which Create's Location is built from
}

// ListProducts takes ?page= (1 to 100000), ?per_page= (1 to 100) and ?name=, a part of a name that
// is matched without regard to case; an absent name keeps every product. Both numbers have a
// maximum, so the offset computed from them never overflows.
type ListProducts struct {
	Page    int               `query:"page" default:"1" validate:"min=1,max=100000"`
	PerPage int               `query:"per_page" default:"20" validate:"min=1,max=100"`
	Name    bites.Opt[string] `query:"name"`
}

// ProductList is one page of products and the numbers a client pages with.
type ProductList struct {
	Items   []Product
	Page    int
	PerPage int
	Total   int
}

// List answers one page of the products that match the filter, in the order they were made.
func (s *Products) List(ctx context.Context, in ListProducts) (ProductList, error) {
	items, total, err := s.store.List(ctx, in.Name.Or(""), (in.Page-1)*in.PerPage, in.PerPage)
	if err != nil {
		return ProductList{}, err
	}
	return ProductList{Items: items, Page: in.Page, PerPage: in.PerPage, Total: total}, nil
}

// ProductID is the Input of the routes of one product.
type ProductID struct {
	ID int64 `path:"id"`
}

// Get answers a product, or a 404.
func (s *Products) Get(ctx context.Context, in ProductID) (Product, error) {
	p, err := s.store.Get(ctx, in.ID)
	return p, mapErr(err)
}

// ProductBody is what a client sends to make or replace a product.
type ProductBody struct {
	Name string `validate:"min=2,max=80"`
	// SKU is three capital letters, a hyphen and four digits.
	SKU   string  `pattern:"^[A-Z]{3}-[0-9]{4}$" example:"LMP-0001"`
	Price float64 `validate:"min=0.01,max=100000"`
}

func (b ProductBody) product(id int64) Product {
	return Product{ID: id, Name: b.Name, SKU: b.SKU, Price: b.Price}
}

// CreateProduct is the Input of POST /products.
type CreateProduct struct {
	Body ProductBody
}

// Create stores a product and answers 201 with its path as the Location; a taken SKU is a 409.
func (s *Products) Create(ctx context.Context, in CreateProduct) (bites.Created[Product], error) {
	p, err := s.store.Create(ctx, in.Body.product(0))
	if err != nil {
		return bites.Created[Product]{}, mapErr(err)
	}
	return bites.NewCreated(p, s.show.URL(ProductID{ID: p.ID})), nil
}

// UpdateProduct is the Input of PUT /products/{id}: the body replaces the product.
type UpdateProduct struct {
	ID   int64 `path:"id"`
	Body ProductBody
}

// Update replaces a product; a SKU another product has is a 409.
func (s *Products) Update(ctx context.Context, in UpdateProduct) (Product, error) {
	p, err := s.store.Update(ctx, in.Body.product(in.ID))
	return p, mapErr(err)
}

// Delete removes a product, or answers 404.
func (s *Products) Delete(ctx context.Context, in ProductID) (bites.NoContent, error) {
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
func newApp(s Settings, store Store) *bites.App {
	app := bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog()}})
	app.Use(
		middleware.RequestID(),
		middleware.CORS(middleware.CORSOptions{
			Origins: s.Origins,
			Methods: []string{"GET", "POST", "PUT", "DELETE"},
			Headers: []string{"Content-Type", "Authorization"},
		}),
		limit.NewRate(limit.RateOptions{Name: "catalog", Limit: 600, Period: time.Minute, Burst: 100}),
	)

	// A request with no Bearer token is a 401 before the Provider runs; the Provider answers a
	// token that does not verify with a 401 that names the check that failed. The secret is private
	// to this app, so AnyAudience says no other audience exists; a token from a shared identity
	// provider names its API in Audiences instead.
	verifier := jwt.New[Claims](jwt.Config{AnyAudience: true, Keys: jwt.Keys(jwt.HS256("k1", []byte(s.JWTSecret.Reveal())))})
	app.Provide(func(ctx context.Context, token bites.BearerCredential) (Claims, error) {
		return verifier.Verify(ctx, string(token))
	})

	products := &Products{store: store}
	tag := bites.Tag("products")
	public := app.Public()
	public.OpenAPI("/openapi.json", bites.Info{Title: "Catalog", Version: "1.0.0"})
	docsui.Mount(public, "/docs", docsui.Config{SpecURL: "/openapi.json", Title: "Catalog API"})

	// Anyone may read the catalog; changing it takes a token with the write scope. The two Routers
	// share the prefix and differ in policy.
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
// write scope. It asks for the Claims, so a request with no token, or one that does not verify, is
// the 401 of their Provider before this runs.
func canWrite(_ context.Context, caller Claims) error {
	if !caller.Scope.Has("write") {
		return bites.Forbidden("changing the catalog needs a token with the write scope")
	}
	return nil
}
