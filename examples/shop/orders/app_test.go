package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

// fakeCatalog answers product 1 with a price, product 500 with a failure and any other with the
// 404 problem+json a bites service sends.
func fakeCatalog(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/products/1":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":1,"name":"Lamp","sku":"LMP-0001","price":19.5}`)
		case "/products/500":
			http.Error(w, "boom", 500)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			fmt.Fprint(w, `{"title":"Not Found","status":404}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newClient(t *testing.T) *bitetest.Client {
	t.Helper()
	return bitetest.New(t, newApp(Settings{CatalogURL: fakeCatalog(t).URL, InvoiceDir: t.TempDir()}))
}

// order is the Body of POST /orders.
func order(customer string, items ...Item) any {
	var in CreateOrder
	in.Body.Customer, in.Body.Items = customer, items
	if in.Body.Items == nil {
		in.Body.Items = []Item{}
	}
	return in.Body
}

// status is the Body of PUT /orders/{id}/status.
func status(s Status) any {
	var in SetStatus
	in.Body.Status = s
	return in.Body
}

func newOrder(t *testing.T, c *bitetest.Client) Order {
	t.Helper()
	return bitetest.JSON[Order](c.Post("/orders", order("Ada", Item{ProductID: 1, Qty: 2})).Expect(201))
}

func TestCreatingAnOrderChecksEachProductWithCatalog(t *testing.T) {
	c := newClient(t)
	r := c.Post("/orders", order("Ada", Item{ProductID: 1, Qty: 2})).Expect(201).ExpectHeader("Location", "/orders/1")
	o := bitetest.JSON[Order](r)
	if o.ID != 1 || o.Status != "pending" || len(o.Lines) != 1 || o.Lines[0].Price != 19.5 {
		t.Fatalf("%+v", o)
	}
}

func TestAProductCatalogDoesNotKnowIsRefusedNamingTheItem(t *testing.T) {
	c := newClient(t)
	r := c.Post("/orders", order("Ada", Item{ProductID: 1, Qty: 2}, Item{ProductID: 42, Qty: 1})).ExpectInvalid("body.items[1].product_id")
	if strings.Contains(r.Text(), "body.items[0]") {
		t.Fatalf("the priced line is named too: %s", r.Text())
	}
}

func TestACatalogFailureIs502(t *testing.T) {
	c := newClient(t)
	c.Post("/orders", order("Ada", Item{ProductID: 500, Qty: 2})).Expect(502)
}

func TestABadOrderBodyIsA400NamingEveryField(t *testing.T) {
	c := newClient(t)
	c.Post("/orders", order("", Item{ProductID: 1, Qty: 0})).ExpectInvalid("body.customer", "body.items[0].qty")
	c.Post("/orders", order("Ada")).ExpectInvalid("body.items")
}

func TestAMissingOrderIs404(t *testing.T) {
	c := newClient(t)
	c.Get("/orders/9").Expect(404)
	c.Put("/orders/9/status", status("paid")).Expect(404)
}

func TestAStatusThatIsNotOneOfTheValuesIsA400(t *testing.T) {
	c := newClient(t)
	newOrder(t, c)
	c.Put("/orders/1/status", status("lost")).ExpectInvalid("body.status")
}

func TestAStatusChangeReachesTheSocketsWatchingTheOrder(t *testing.T) {
	c := newClient(t)
	newOrder(t, c)
	ws, other := c.Dial("/orders/1/ws"), c.Dial("/orders/1/ws")

	c.Put("/orders/1/status", status("paid")).Expect(200)
	for _, w := range []*bitetest.WS{ws, other} {
		if got := bitetest.Read[StatusChange](w); got.OrderID != 1 || got.Status != "paid" {
			t.Fatalf("%+v", got)
		}
	}
	ws.Close(1000, "bye")
	ws.ExpectClose(1000)
}

func TestASocketThatSendsAnythingIsClosedBecauseItOnlyListens(t *testing.T) {
	c := newClient(t)
	newOrder(t, c)
	ws := c.Dial("/orders/1/ws")
	ws.Send(map[string]string{"hello": "there"})
	ws.ExpectClose(1003)
}

func TestWatchingAnOrderThatDoesNotExistIsRefusedBeforeTheUpgrade(t *testing.T) {
	c := newClient(t)
	_, resp := c.TryDial("/orders/9/ws")
	resp.Expect(404)
}

func TestTheEventStreamSendsEveryStatusChange(t *testing.T) {
	c := newClient(t)
	newOrder(t, c)
	events := c.Events("/events")

	c.Put("/orders/1/status", status("shipped")).Expect(200)
	// An event of a Topics stream has no event field, so a browser dispatches it as "message".
	if ev := events.Next(); ev.Name != "" || ev.Data != `{"order_id":1,"status":"shipped"}` {
		t.Fatalf("%+v", ev)
	}
}

func TestAnInvoiceCanBeUploadedAndDownloadedAgain(t *testing.T) {
	c := newClient(t)
	newOrder(t, c)
	c.Get("/orders/1/invoice").Expect(404)

	pdf := []byte("%PDF-1.4 hello")
	c.PostForm("/orders/1/invoice", bitetest.Form{"invoice": bitetest.File("inv.pdf", pdf)}).Expect(204)

	r := c.Get("/orders/1/invoice").Expect(200).ExpectHeader("Content-Type", "application/pdf")
	if string(r.Body) != string(pdf) || !strings.Contains(r.Get("Content-Disposition"), "invoice-1.pdf") {
		t.Fatalf("%v %q", r.Header, r.Body)
	}
	if got := bitetest.JSON[Order](c.Get("/orders/1").Expect(200)); got.Invoice != "invoice-1.pdf" {
		t.Fatalf("the order does not name its invoice: %+v", got)
	}
}

func TestAnInvoiceThatIsNotAPDFOrIsTooBigIsRefused(t *testing.T) {
	c := newClient(t)
	newOrder(t, c)
	c.PostForm("/orders/1/invoice", bitetest.Form{"invoice": bitetest.File("inv.pdf", []byte("just text"))}).ExpectInvalid("form.invoice")
	c.PostForm("/orders/1/invoice", bitetest.Form{"other": bitetest.File("x.txt", []byte("x"))}).ExpectInvalid("form.invoice")

	big := append([]byte("%PDF-1.4 "), make([]byte, 6<<20)...)
	c.PostForm("/orders/1/invoice", bitetest.Form{"invoice": bitetest.File("inv.pdf", big)}).Expect(413)
}

func TestHealth(t *testing.T) {
	c := newClient(t)
	c.Get("/livez").Expect(200)
	c.Get("/readyz").Expect(200)
}
