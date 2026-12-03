package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

// Status is where an order is in its life.
type Status string

// Item is one line of an order.
type Item struct {
	ProductID int64 `validate:"min=1"`
	Qty       int   `validate:"min=1"`
}

// Items is 1 to 50 lines.
type Items []Item

// Order is an order as the wire shows it.
type Order struct {
	ID       int64
	Customer string
	Status   Status `validate:"oneof=pending paid shipped cancelled"`
	Lines    []OrderLine
	Invoice  string
}

// OrderLine is a priced line.
type OrderLine struct {
	ProductID int64
	Qty       int
	Price     float64
}

// StatusChange is what a subscriber receives.
type StatusChange struct {
	OrderID int64
	Status  Status `validate:"oneof=pending paid shipped cancelled"`
}

// Config is what the orders service needs.
type Config struct {
	CatalogURL string
	HTTP       *http.Client
	Invoices   *os.Root
	Logger     *slog.Logger
}

// Orders is the service whose methods are the handlers.
type Orders struct {
	cfg Config

	mu     sync.Mutex
	next   int64
	orders map[int64]*Order
	watch  *realtime.Topics[StatusChange] // the sockets watching an order, keyed by its id
	subs   map[chan StatusChange]struct{}

	show bites.Route[GetOrder] // the route of one order, which Create's Location is built from (ADR 0107)
}

func newOrders(cfg Config) *Orders {
	if cfg.HTTP == nil {
		cfg.HTTP = http.DefaultClient
	}
	return &Orders{cfg: cfg, next: 1, orders: map[int64]*Order{}, watch: realtime.NewTopics("order.", realtime.NewLocalBroker(), realtime.TopicsOptions[StatusChange]{}), subs: map[chan StatusChange]struct{}{}}
}

type catalogProduct struct {
	ID    int64   `json:"id"`
	Price float64 `json:"price"`
}

// lookup asks catalog for a product: (price, found, error).
func (s *Orders) lookup(ctx context.Context, id int64) (float64, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.CatalogURL+"/products/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return 0, false, err
	}
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		var p catalogProduct
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
			return 0, false, err
		}
		return p.Price, true, nil
	case http.StatusNotFound:
		return 0, false, nil
	}
	return 0, false, fmt.Errorf("catalog answered %d", resp.StatusCode)
}

type CreateOrder struct {
	Body struct {
		Customer string `validate:"min=1"`
		Items    Items  `validate:"min=1,max=50"`
	}
}

func (s *Orders) Create(ctx context.Context, in CreateOrder) (bites.Created[Order], error) {
	var lines []OrderLine
	for i, it := range in.Body.Items {
		price, ok, err := s.lookup(ctx, int64(it.ProductID))
		switch {
		case err != nil:
			return bites.Created[Order]{}, bites.NewError(http.StatusBadGateway, "catalog is not answering")
		case !ok:
			return bites.Created[Order]{}, bites.InvalidAt(fmt.Sprintf("body.items[%d].product_id", i), "names no product in the catalog")
		}
		lines = append(lines, OrderLine{ProductID: int64(it.ProductID), Qty: int(it.Qty), Price: price})
	}
	s.mu.Lock()
	o := &Order{ID: s.next, Customer: string(in.Body.Customer), Status: "pending", Lines: lines}
	s.next++
	s.orders[o.ID] = o
	s.mu.Unlock()
	return bites.CreatedAt(s.show, *o, func(in *GetOrder) { in.ID = o.ID }), nil
}

type GetOrder struct {
	ID int64 `path:"id"`
}

func (s *Orders) get(id int64) (*Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return nil, bites.NotFound("no such order")
	}
	return o, nil
}

func (s *Orders) Get(ctx context.Context, in GetOrder) (Order, error) {
	o, err := s.get(in.ID)
	if err != nil {
		return Order{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return *o, nil
}

type SetStatus struct {
	ID   int64 `path:"id"`
	Body struct {
		Status Status `validate:"oneof=pending paid shipped cancelled"`
	}
}

func (s *Orders) SetStatus(ctx context.Context, in SetStatus) (Order, error) {
	o, err := s.get(in.ID)
	if err != nil {
		return Order{}, err
	}
	s.mu.Lock()
	o.Status = in.Body.Status
	out := *o
	ch := StatusChange{OrderID: o.ID, Status: o.Status}
	for sub := range s.subs {
		select {
		case sub <- ch:
		default: // a slow event stream loses events rather than holding the others
		}
	}
	s.mu.Unlock()
	if err := s.watch.Publish(strconv.FormatInt(o.ID, 10), ch); err != nil {
		return Order{}, err
	}
	return out, nil
}

// Watch is the WebSocket route. The socket only sends, so its message type is struct{} and its
// Inbox has no OnMessage: a client that sends anything is closed with
// bites.CloseUnsupportedData.
type Watch struct {
	ID int64 `path:"id"`
}

func (s *Orders) Watch(ctx context.Context, in Watch, sock *bites.Socket[StatusChange]) (bites.Inbox[StatusChange, struct{}], error) {
	if _, err := s.get(in.ID); err != nil {
		return bites.Inbox[StatusChange, struct{}]{}, err
	}
	return bites.Inbox[StatusChange, struct{}]{}, s.watch.Subscribe(strconv.FormatInt(in.ID, 10), sock)
}

func (s *Orders) Events(ctx context.Context, in struct{}) (bites.Events[StatusChange], error) {
	return bites.Events[StatusChange]{Send: func(ctx context.Context, e bites.EventSender[StatusChange]) error {
		ch := make(chan StatusChange, 16)
		s.mu.Lock()
		s.subs[ch] = struct{}{}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(s.subs, ch)
			s.mu.Unlock()
		}()
		if err := e.Comment("open"); err != nil {
			return err
		}
		for {
			select {
			case <-ctx.Done():
				return nil
			case c := <-ch:
				if err := e.SendEvent(bites.Event{Name: "status"}, c); err != nil {
					return err
				}
			}
		}
	}}, nil
}

type UploadInvoice struct {
	ID   int64 `path:"id"`
	Body bites.Upload
}

func (s *Orders) UploadInvoice(ctx context.Context, in UploadInvoice) (bites.NoContent, error) {
	o, err := s.get(in.ID)
	if err != nil {
		return bites.NoContent{}, err
	}
	name := "invoice-" + strconv.FormatInt(o.ID, 10) + ".pdf"
	found := false
	for {
		part, err := in.Body.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return bites.NoContent{}, err
		}
		if part.Name != "invoice" {
			continue
		}
		if err := s.saveInvoice(name, part); err != nil {
			return bites.NoContent{}, err
		}
		found = true
	}
	if !found {
		return bites.NoContent{}, bites.BadRequest("the upload has no part named invoice")
	}
	s.mu.Lock()
	o.Invoice = name
	s.mu.Unlock()
	return bites.NoContent{}, nil
}

// saveInvoice writes the part to the invoice store under name.
func (s *Orders) saveInvoice(name string, part bites.Part) error {
	f, err := s.cfg.Invoices.Create(name)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, part)
	return err
}

func (s *Orders) DownloadInvoice(ctx context.Context, in GetOrder) (bites.File, error) {
	o, err := s.get(in.ID)
	if err != nil {
		return bites.File{}, err
	}
	s.mu.Lock()
	name := o.Invoice
	s.mu.Unlock()
	if name == "" {
		return bites.File{}, bites.NotFound("this order has no invoice")
	}
	f := bites.FileRoot(s.cfg.Invoices, name)
	f.ContentType, f.Attachment = "application/pdf", name
	return f, nil
}

// newApp registers every route; main and the tests both call it.
func newApp(cfg Config) *bites.App {
	app := bites.New(bites.Options{Logger: cfg.Logger, Observers: []bites.Observer{bites.AccessLog()}})
	// Every route states who may call it (ADR 0102). The orders service of this example has no
	// sign-in, so all of its routes are on the public Router; the catalog shows a policy.
	public := app.Public()

	app.Use(bites.RequestID())
	orders := newOrders(cfg)
	public.Post("/orders", orders.Create)
	orders.show = public.Get("/orders/{id}", orders.Get)
	public.Put("/orders/{id}/status", orders.SetStatus)
	public.WebSocket("/orders/{id}/ws", orders.Watch)
	public.Get("/events", orders.Events)
	public.Post("/orders/{id}/invoice", orders.UploadInvoice, bites.MaxBody(5<<20))
	public.Get("/orders/{id}/invoice", orders.DownloadInvoice)
	return app
}
