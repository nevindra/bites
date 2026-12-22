package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/jwt/jwttest"
)

var secret = []byte("0123456789abcdef0123456789abcdef")

// token signs a token of the claims the catalog reads, valid until exp.
func token(t testing.TB, scope string, exp time.Time) string {
	t.Helper()
	return jwttest.Token(t, secret, "k1", map[string]any{"sub": "ada", "scope": scope, "exp": exp.Unix()})
}

// newClient serves the catalog over memory; the client it returns holds no token.
func newClient(t *testing.T) *bitetest.Client {
	return bitetest.New(t, newApp(Settings{
		JWTSecret: bites.NewSecret(string(secret)),
		Origins:   []string{"http://localhost:5173"},
	}, NewMemStore()))
}

// newWriter is a client whose token holds the write scope.
func newWriter(t *testing.T) *bitetest.Client {
	return newClient(t).WithHeader("Authorization", "Bearer "+token(t, "write", time.Now().Add(time.Hour)))
}

func product(name, sku string, price float64) ProductBody {
	return ProductBody{Name: name, SKU: sku, Price: price}
}

func TestCreatingAProductAnswers201WithALocation(t *testing.T) {
	c := newWriter(t)
	r := c.Post("/products", product("Lamp", "LMP-0001", 19.5)).Expect(201).ExpectHeader("Location", "/products/1")
	if got := r.JSON[Product](); got.ID != 1 || got.SKU != "LMP-0001" {
		t.Fatalf("%+v", got)
	}
	c.Get("/products/1").Expect(200)
}

func TestABadSkuNameAndPriceAreAll400sNamingTheirFields(t *testing.T) {
	c := newWriter(t)
	c.Post("/products", product("L", "lmp1", 0)).ExpectInvalid("body.name", "body.sku", "body.price")
}

func TestAWriteWithoutATokenIs401WithAChallenge(t *testing.T) {
	c := newClient(t)
	r := c.Post("/products", product("Lamp", "LMP-0001", 19.5)).Expect(401)
	if got := r.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") || strings.Contains(got, "invalid_token") {
		t.Fatalf("the challenge of a request with no token is %q", got)
	}
}

func TestAnExpiredTokenIs401InvalidToken(t *testing.T) {
	c := newClient(t).WithHeader("Authorization", "Bearer "+token(t, "write", time.Now().Add(-time.Hour)))
	r := c.Delete("/products/1").Expect(401)
	if got := r.Get("WWW-Authenticate"); !strings.Contains(got, `error="invalid_token"`) {
		t.Fatalf("the challenge is %q", got)
	}
}

func TestATokenWithoutTheWriteScopeReadsTheCatalogAndCannotChangeIt(t *testing.T) {
	c := newClient(t).WithHeader("Authorization", "Bearer "+token(t, "read", time.Now().Add(time.Hour)))
	if r := c.Post("/products", product("Lamp", "LMP-0001", 19.5)).Expect(403); r.Text() == "" {
		t.Fatal("a 403 with no explanation")
	}
	c.Get("/products").Expect(200)
	newClient(t).Get("/products").Expect(200) // reading takes no token at all
}

func TestAMissingProductIs404AndAnIdThatIsNotANumberIsA400NamingPathId(t *testing.T) {
	c := newClient(t)
	c.Get("/products/99").Expect(404)
	c.Get("/products/abc").ExpectInvalid("path.id")
}

func TestADuplicateSkuIs409(t *testing.T) {
	c := newWriter(t)
	body := product("Lamp", "LMP-0001", 19.5)
	c.Post("/products", body).Expect(201)
	c.Post("/products", body).Expect(409)
}

func TestListingPagesAndFiltersByName(t *testing.T) {
	c := newWriter(t)
	for _, p := range []ProductBody{
		product("Desk lamp", "LMP-0001", 10),
		product("Floor lamp", "LMP-0002", 20),
		product("Chair", "CHR-0001", 30),
	} {
		c.Post("/products", p).Expect(201)
	}
	list := c.Get("/products?per_page=1&page=2").Expect(200).JSON[ProductList]()
	if list.Total != 3 || len(list.Items) != 1 || list.Items[0].SKU != "LMP-0002" {
		t.Fatalf("%+v", list)
	}
	if list := c.Get("/products?name=lamp").Expect(200).JSON[ProductList](); list.Total != 2 || list.PerPage != 20 {
		t.Fatalf("an absent per_page is 20: %+v", list)
	}
	c.Get("/products?page=0").ExpectInvalid("query.page")
	c.Get("/products?per_page=101").ExpectInvalid("query.per_page")
}

func TestAPagePastTheMaximumIsA400NamingQueryPage(t *testing.T) {
	c := newWriter(t)
	c.Post("/products", product("Lamp", "LMP-0001", 10)).Expect(201)
	// Both pages once overflowed (page-1)*per_page to a negative offset, a panic and a 500.
	for _, q := range []string{"page=100001", "page=9223372036854775807&per_page=100", "page=4611686018427387905&per_page=2"} {
		c.Get("/products?" + q).ExpectInvalid("query.page")
	}
}

func TestTheLastPageOfTheListIsEmptyAnd200(t *testing.T) {
	c := newWriter(t)
	c.Post("/products", product("Lamp", "LMP-0001", 10)).Expect(201)
	list := c.Get("/products?page=100000&per_page=100").Expect(200).JSON[ProductList]()
	if list.Total != 1 || len(list.Items) != 0 || list.Page != 100000 {
		t.Fatalf("%+v", list)
	}
}

func TestANegativeOffsetIsPastTheEndOfTheList(t *testing.T) {
	store := NewMemStore()
	if _, err := store.Create(t.Context(), Product{Name: "Lamp", SKU: "LMP-0001", Price: 10}); err != nil {
		t.Fatal(err)
	}
	items, total, err := store.List(t.Context(), "", -100, 100)
	if err != nil || total != 1 || len(items) != 0 {
		t.Fatalf("List at offset -100 = %v, %d, %v", items, total, err)
	}
}

func TestUpdatingAndDeletingAProduct(t *testing.T) {
	c := newWriter(t)
	c.Post("/products", product("Lamp", "LMP-0001", 19.5)).Expect(201)
	c.Post("/products", product("Chair", "CHR-0001", 30)).Expect(201)

	if got := c.Put("/products/1", product("Lamp 2", "LMP-0001", 25)).Expect(200).JSON[Product](); got.Name != "Lamp 2" {
		t.Fatalf("%+v", got)
	}
	c.Put("/products/1", product("Lamp 2", "CHR-0001", 25)).Expect(409)
	c.Put("/products/9", product("Lamp 2", "ZZZ-0001", 25)).Expect(404)
	c.Delete("/products/1").Expect(204)
	c.Get("/products/1").Expect(404)
}

func TestEveryAnswerCarriesARequestIDAndCORSForAListedOrigin(t *testing.T) {
	c := newClient(t).WithHeader("Origin", "http://localhost:5173")
	r := c.Get("/products").Expect(200).ExpectHeader("Access-Control-Allow-Origin", "http://localhost:5173")
	if r.Get("X-Request-ID") == "" {
		t.Fatalf("%v", r.Header)
	}
	pre := c.Do(bitetest.Request{Method: "OPTIONS", Target: "/products", Header: map[string][]string{
		"Access-Control-Request-Method": {"POST"}, "Access-Control-Request-Headers": {"authorization"}}})
	if pre.Expect(204).Get("Access-Control-Allow-Headers") == "" {
		t.Fatalf("%v", pre.Header)
	}
}

func TestTheRateLimiterAnswers429WhenTheBurstIsSpent(t *testing.T) {
	c := newClient(t)
	var last *bitetest.Response
	for range 150 {
		last = c.Get("/products")
	}
	if last.Expect(429).Get("Retry-After") == "" {
		t.Fatalf("%v", last.Header)
	}
}

func TestHealthReadinessTheDocumentAndTheDocsPageAreServed(t *testing.T) {
	c := newClient(t)
	for _, path := range []string{"/livez", "/readyz", "/docs"} {
		c.Get(path).Expect(200)
	}
	doc := c.Get("/openapi.json").Expect(200).Text()
	for _, want := range []string{"bearerAuth", "/products/{id}", `"pattern"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the API document has no %s", want)
		}
	}
}
