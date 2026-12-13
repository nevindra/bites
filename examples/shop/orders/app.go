package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/httpclient"
	"github.com/nevindra/bites/middleware"
	"github.com/nevindra/bites/observe"
	"github.com/nevindra/bites/realtime"
	"github.com/nevindra/bites/storage"
)

// Settings is what the orders service reads from its environment, once, in main.
type Settings struct {
	// CatalogURL is where the catalog service answers, without a trailing slash.
	CatalogURL string `env:"CATALOG_URL" default:"http://localhost:8081" validate:"url"`
	// InvoiceDir is the directory the invoices are kept in; it must exist.
	InvoiceDir string `env:"INVOICE_DIR" default:"invoices"`
	Listen     string `env:"LISTEN" default:":8082"`
}

// Status is where an order is in its life: pending, paid, shipped or cancelled.
type Status string

// Item is one line of an order.
type Item struct {
	ProductID int64 `validate:"min=1"`
	Qty       int   `validate:"min=1"`
}

// Order is an order as the wire shows it.
type Order struct {
	ID       int64
	Customer string
	Status   Status
	Lines    []OrderLine
	// Invoice is the key of the order's invoice, empty until one is uploaded.
	Invoice string
}

// OrderLine is a priced line.
type OrderLine struct {
	ProductID int64
	Qty       int
	Price     float64
}

// StatusChange is what a socket and the event stream receive.
type StatusChange struct {
	OrderID int64
	Status  Status
}

// allOrders is the key of the topic every status change is published to, beside the one of its order.
const allOrders = "all"

// Orders is the service whose methods are the handlers.
type Orders struct {
	catalog  *Catalog
	invoices *storage.Local
	watch    *realtime.Topics[StatusChange] // keyed by an order's id, and by allOrders

	mu     sync.Mutex
	next   int64
	orders map[int64]*Order

	show bites.Route[OrderID] // the route of one order, which Create's Location is built from
}

// CreateOrder is the Input of POST /orders.
type CreateOrder struct {
	Body struct {
		Customer string `validate:"min=1"`
		Items    []Item `validate:"min=1,max=50"`
	}
}

// Create prices each line with the catalog service. A product the catalog does not have is a 400
// naming the line, and a catalog that does not answer is a 502.
func (o *Orders) Create(ctx context.Context, in CreateOrder) (bites.Created[Order], error) {
	var lines []OrderLine
	for i, it := range in.Body.Items {
		price, err := o.catalog.Price(ctx, it.ProductID)
		switch {
		case errors.Is(err, errNoProduct):
			return bites.Created[Order]{}, bites.InvalidAt("body.items["+strconv.Itoa(i)+"].product_id", "names no product in the catalog")
		case err != nil:
			bites.Logger(ctx).WarnContext(ctx, "the catalog did not price a line", "product_id", it.ProductID, "err", err)
			return bites.Created[Order]{}, bites.BadGateway("catalog is not answering")
		}
		lines = append(lines, OrderLine{ProductID: it.ProductID, Qty: it.Qty, Price: price})
	}
	o.mu.Lock()
	order := &Order{ID: o.next, Customer: in.Body.Customer, Status: "pending", Lines: lines}
	o.next++
	o.orders[order.ID] = order
	o.mu.Unlock()
	return bites.NewCreated(*order, o.show.URL(OrderID{ID: order.ID})), nil
}

// OrderID is the Input of the routes of one order.
type OrderID struct {
	ID int64 `path:"id"`
}

// find answers a copy of an order, or a 404.
func (o *Orders) find(id int64) (Order, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	order, ok := o.orders[id]
	if !ok {
		return Order{}, bites.NotFound("no such order")
	}
	return *order, nil
}

// Get answers an order, or a 404.
func (o *Orders) Get(ctx context.Context, in OrderID) (Order, error) { return o.find(in.ID) }

// SetStatus is the Input of PUT /orders/{id}/status.
type SetStatus struct {
	ID   int64 `path:"id"`
	Body struct {
		Status Status `validate:"oneof=pending paid shipped cancelled"`
	}
}

// SetStatus changes the status and tells the sockets of the order and the event stream.
func (o *Orders) SetStatus(ctx context.Context, in SetStatus) (Order, error) {
	o.mu.Lock()
	order, ok := o.orders[in.ID]
	if !ok {
		o.mu.Unlock()
		return Order{}, bites.NotFound("no such order")
	}
	order.Status = in.Body.Status
	out := *order
	o.mu.Unlock()

	change := StatusChange{OrderID: out.ID, Status: out.Status}
	return out, errors.Join(o.watch.Publish(strconv.FormatInt(out.ID, 10), change), o.watch.Publish(allOrders, change))
}

// Watch is the WebSocket of one order. The socket only sends: a client that sends anything is
// closed with bites.CloseUnsupportedData, since SendOnly has no OnMessage.
func (o *Orders) Watch(ctx context.Context, in OrderID, s *bites.Socket[StatusChange]) (bites.SendOnly, error) {
	if _, err := o.find(in.ID); err != nil {
		return bites.SendOnly{}, err
	}
	return bites.SendOnly{}, o.watch.Subscribe(strconv.FormatInt(in.ID, 10), s)
}

// Events is the status changes of every order as Server-Sent Events.
func (o *Orders) Events(ctx context.Context, _ struct{}) (bites.Events[StatusChange], error) {
	return o.watch.Events(allOrders)
}

// UploadInvoice is the Input of POST /orders/{id}/invoice: a multipart form with one file, a PDF
// by its bytes, of at most 5 MiB. The route's MaxBody is derived from that bound.
type UploadInvoice struct {
	ID   int64 `path:"id"`
	Form struct {
		Invoice bites.FormFile `validate:"accept=application/pdf,maxsize=5MiB"`
	}
}

// UploadInvoice stores the PDF under a key of the order and says so in the order.
func (o *Orders) UploadInvoice(ctx context.Context, in UploadInvoice) (bites.NoContent, error) {
	if _, err := o.find(in.ID); err != nil {
		return bites.NoContent{}, err
	}
	key := "invoice-" + strconv.FormatInt(in.ID, 10) + ".pdf"
	if _, err := o.invoices.PutFile(ctx, key, in.Form.Invoice); err != nil {
		return bites.NoContent{}, err
	}
	o.mu.Lock()
	o.orders[in.ID].Invoice = key
	o.mu.Unlock()
	return bites.NoContent{}, nil
}

// DownloadInvoice answers the order's invoice as an attachment, or a 404 for an order with none.
func (o *Orders) DownloadInvoice(ctx context.Context, in OrderID) (bites.File, error) {
	order, err := o.find(in.ID)
	if err != nil {
		return bites.File{}, err
	}
	if order.Invoice == "" {
		return bites.File{}, bites.NotFound("this order has no invoice")
	}
	f, err := storage.Serve(ctx, o.invoices, order.Invoice)
	f.Attachment = order.Invoice
	return f, err
}

// newApp registers every route; main and the tests both call it.
func newApp(s Settings) *bites.App {
	orders := &Orders{
		catalog:  &Catalog{url: s.CatalogURL, client: httpclient.New(httpclient.Options{})},
		invoices: storage.NewLocal(s.InvoiceDir),
		watch:    realtime.NewTopics("order.", realtime.NewLocalBroker(), realtime.TopicsOptions[StatusChange]{}),
		next:     1,
		orders:   map[int64]*Order{},
	}
	app := bites.New(bites.Options{Observers: []bites.Observer{observe.AccessLog()}})
	app.Manage(orders.invoices) // its directory is checked at start
	app.Use(middleware.RequestID())

	// The orders service of this example has no sign-in, so every route is on the public Router;
	// the catalog shows a policy.
	public := app.Public()
	public.Post("/orders", orders.Create, bites.ErrorStatuses(502))
	orders.show = public.Get("/orders/{id}", orders.Get, bites.ErrorStatuses(404))
	public.Put("/orders/{id}/status", orders.SetStatus, bites.ErrorStatuses(404))
	public.WebSocket("/orders/{id}/ws", orders.Watch, bites.ErrorStatuses(404))
	public.Get("/events", orders.Events)
	public.Post("/orders/{id}/invoice", orders.UploadInvoice, bites.ErrorStatuses(404))
	public.Get("/orders/{id}/invoice", orders.DownloadInvoice, bites.ErrorStatuses(404))
	return app
}

// errNoProduct is what Price answers for a product the catalog does not have.
var errNoProduct = errors.New("the catalog has no such product")

// Catalog is the client of the catalog service.
type Catalog struct {
	url    string
	client httpclient.Doer
}

// Price asks the catalog for a product's price: errNoProduct for a 404, and any other failure as
// the httpclient reports it.
func (c *Catalog) Price(ctx context.Context, id int64) (float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/products/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return 0, err
	}
	p, err := httpclient.JSON[struct{ Price float64 }](c.client, req)
	var se *httpclient.StatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return 0, errNoProduct
	}
	return p.Price, err
}
