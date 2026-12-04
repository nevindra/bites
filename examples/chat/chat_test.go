package main

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/config"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/modules/pg/pgtest"
)

// settings is what the process reads with nothing set: the defaults of Settings.
func settings(t *testing.T, env ...string) Settings {
	t.Helper()
	s, err := config.Load[Settings](config.Sources{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// database is a pool on a schema of its own with the chat tables; the test is skipped without
// BITES_PG_URL.
func database(t *testing.T) *pg.Pool {
	t.Helper()
	db := pgtest.Open(t)
	pgtest.Migrate(t, db, migrations)
	return db
}

// instance serves the app over db and the broker, as one process of a deployment would.
func instance(t *testing.T, s Settings, db pg.DB, broker *bitetest.Broker) *bitetest.Client {
	t.Helper()
	return bitetest.New(t, newApp(s, db, broker))
}

// start is one instance over a database of its own and an in-memory broker.
func start(t *testing.T) (*bitetest.Client, *bitetest.Broker) {
	t.Helper()
	broker := bitetest.NewBroker()
	return instance(t, settings(t), database(t), broker), broker
}

// as is the client signed in as name, with the toy token.
func as(c *bitetest.Client, name string) *bitetest.Client {
	return c.WithHeader("Authorization", "Bearer toy-"+name)
}

// waitSubscribed returns once the broker holds n subscriptions to name: a socket subscribes to its
// room when it joins, and an event stream when it opens.
func waitSubscribed(t *testing.T, broker *bitetest.Broker, name string, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); broker.Subscriptions(name) != n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the broker holds %d subscriptions to %s, want %d", broker.Subscriptions(name), name, n)
		}
	}
}

func newRoom(t *testing.T, c *bitetest.Client, name string) Room {
	t.Helper()
	return bitetest.JSON[Room](as(c, "ada").Post("/rooms", room(name)).Expect(201))
}

// room is the Body of POST /rooms.
func room(name string) any {
	var in CreateRoom
	in.Body.Name = name
	return in.Body
}

func TestEveryDeclarationFitsTheSchema(t *testing.T) {
	pgtest.Check(t, database(t))
}

func TestACreatedRoomAnswers201WithItsLocation(t *testing.T) {
	c, _ := start(t)
	r := as(c, "ada").Post("/rooms", room("general")).Expect(201).ExpectHeader("Location", "/rooms/1/messages?limit=50")
	if room := bitetest.JSON[Room](r); room.ID != 1 || room.Name != "general" || room.CreatedAt.IsZero() {
		t.Fatalf("%+v", room)
	}
}

func TestARoomNameThatIsTakenIs409(t *testing.T) {
	c, _ := start(t)
	newRoom(t, c, "general")
	r := as(c, "ada").Post("/rooms", room("general")).Expect(409)
	if !strings.Contains(r.Text(), "a room with that name exists") {
		t.Fatalf("%s", r.Text())
	}
}

func TestARoomNameThatIsTooShortIsA400NamingBodyName(t *testing.T) {
	c, _ := start(t)
	as(c, "ada").Post("/rooms", room("x")).ExpectInvalid("body.name")
}

func TestACallerWithoutATokenIs401AndATokenThatIsNotToyIs401(t *testing.T) {
	c, _ := start(t)
	r := c.Post("/rooms", room("general")).Expect(401)
	if r.Get("WWW-Authenticate") == "" {
		t.Fatalf("%v", r.Header)
	}
	r = c.WithHeader("Authorization", "Bearer nope").Post("/rooms", room("general")).Expect(401)
	if !strings.Contains(r.Get("WWW-Authenticate"), "invalid_token") {
		t.Fatalf("%v", r.Header)
	}
}

func TestRoomsArePagedWithACursor(t *testing.T) {
	c, _ := start(t)
	for _, n := range []string{"alpha", "bravo", "charlie"} {
		newRoom(t, c, n)
	}
	page := bitetest.JSON[pg.FeedPage[Room]](c.Get("/rooms?limit=2").Expect(200))
	next, ok := page.Next.Get()
	if len(page.Items) != 2 || page.Items[0].Name != "alpha" || !ok {
		t.Fatalf("%+v", page)
	}
	page = bitetest.JSON[pg.FeedPage[Room]](c.Get("/rooms?limit=2&after=" + string(next)).Expect(200))
	if len(page.Items) != 1 || page.Items[0].Name != "charlie" || page.Next.IsSet() {
		t.Fatalf("%+v", page)
	}
	if r := c.Get("/rooms?after=" + string(next)[:3]); r.Status != 400 {
		t.Fatalf("a cursor this list did not give: %d %s", r.Status, r.Text())
	}
}

func TestAPageLimitOutsideTheBoundsIsA400NamingQueryLimit(t *testing.T) {
	c, _ := start(t)
	c.Get("/rooms?limit=101").ExpectInvalid("query.limit")
	c.Get("/rooms?limit=0").ExpectInvalid("query.limit")
	c.Get("/rooms?limit=abc").ExpectInvalid("query.limit")
}

func TestAMessageIsStoredWithItsAuthorFromTheToken(t *testing.T) {
	c, _ := start(t)
	newRoom(t, c, "general")
	r := as(c, "grace").Post("/rooms/1/messages", Say{Text: "hello"}).Expect(201).ExpectHeader("Location", "/rooms/1/messages?limit=50")
	if m := bitetest.JSON[Message](r); m.Author != "grace" || m.Text != "hello" || m.RoomID != 1 || m.ID == 0 {
		t.Fatalf("%s", r.Text())
	}
}

func TestABlankMessageIsA400NamingBodyText(t *testing.T) {
	c, _ := start(t)
	newRoom(t, c, "general")
	for _, text := range []string{"   ", "", strings.Repeat("x", 1001)} {
		as(c, "ada").Post("/rooms/1/messages", Say{Text: text}).ExpectInvalid("body.text")
	}
}

func TestAMessageOrAHistoryOfARoomThatDoesNotExistIs404(t *testing.T) {
	c, _ := start(t)
	as(c, "ada").Post("/rooms/7/messages", Say{Text: "hello"}).Expect(404)
	c.Get("/rooms/7/messages").Expect(404)
}

func TestHistoryIsNewestFirstAndPaged(t *testing.T) {
	c, _ := start(t)
	newRoom(t, c, "general")
	for _, text := range []string{"one", "two", "three"} {
		as(c, "ada").Post("/rooms/1/messages", Say{Text: text}).Expect(201)
	}
	page := bitetest.JSON[pg.FeedPage[Message]](c.Get("/rooms/1/messages?limit=2").Expect(200))
	next, ok := page.Next.Get()
	if len(page.Items) != 2 || page.Items[0].Text != "three" || page.Items[1].Text != "two" || !ok {
		t.Fatalf("%+v", page)
	}
	page = bitetest.JSON[pg.FeedPage[Message]](c.Get("/rooms/1/messages?limit=2&after=" + string(next)).Expect(200))
	if len(page.Items) != 1 || page.Items[0].Text != "one" || page.Next.IsSet() {
		t.Fatalf("%+v", page)
	}
}

func TestEverySocketInTheRoomHearsAMessageAndTheSenderToo(t *testing.T) {
	c, _ := start(t)
	newRoom(t, c, "general")
	newRoom(t, c, "random")
	ada, grace := as(c, "ada").Dial("/rooms/1/ws"), as(c, "grace").Dial("/rooms/1/ws")
	other := as(c, "linus").Dial("/rooms/2/ws")

	ada.Send(Say{Text: "hello"}) // inserted by the socket, announced, delivered to both
	for name, ws := range map[string]*bitetest.WS{"ada": ada, "grace": grace} {
		f := bitetest.Read[Frame](ws)
		if f.Kind != "message" || f.Message == nil || f.Message.Author != "ada" || f.Message.Text != "hello" || f.Message.RoomID != 1 {
			t.Fatalf("%s got %+v", name, f)
		}
	}

	as(c, "grace").Post("/rooms/1/messages", Say{Text: "from http"}).Expect(201) // the HTTP route reaches the sockets too
	for _, ws := range []*bitetest.WS{ada, grace} {
		if f := bitetest.Read[Frame](ws); f.Message == nil || f.Message.Text != "from http" || f.Message.Author != "grace" {
			t.Fatalf("%+v", f)
		}
	}
	other.ExpectNothing() // room 2 hears nothing of room 1
}

func TestAnInvalidSocketMessageClosesTheSocketWith1007AndStoresNothing(t *testing.T) {
	c, _ := start(t)
	newRoom(t, c, "general")
	for _, bad := range []string{`{"text":"   "}`, `{"text":""}`, `not json`} {
		ws := as(c, "ada").Dial("/rooms/1/ws")
		ws.SendText(bad)
		ws.ExpectClose(1007)
	}
	if page := bitetest.JSON[pg.FeedPage[Message]](c.Get("/rooms/1/messages?limit=50").Expect(200)); len(page.Items) != 0 {
		t.Fatalf("stored %+v", page)
	}
}

func TestASocketForARoomThatDoesNotExistOrWithoutATokenIsRefusedBeforeTheUpgrade(t *testing.T) {
	c, _ := start(t)
	newRoom(t, c, "general")
	_, r := as(c, "ada").TryDial("/rooms/9/ws")
	r.Expect(404)
	_, r = c.TryDial("/rooms/1/ws")
	r.Expect(401)
	if ws, r := as(c, "ada").TryDial("/rooms/1/ws"); ws == nil {
		t.Fatalf("a member of an existing room was refused: %d %s", r.Status, r.Text())
	}
}

func TestADroppedSocketLeavesNoSubscriptionBehind(t *testing.T) {
	c, broker := start(t)
	newRoom(t, c, "general")
	ws := as(c, "ada").Dial("/rooms/1/ws")
	waitSubscribed(t, broker, "room.1", 1)
	ws.Close(1000, "bye")
	ws.ExpectClose(1000)
	ws.ExpectEOF()
	waitSubscribed(t, broker, "room.1", 0)
	as(c, "ada").Post("/rooms/1/messages", Say{Text: "anyone?"}).Expect(201)
}

func TestTheOperationalRoutesAnswer(t *testing.T) {
	c, _ := start(t)
	c.Get("/livez").Expect(200)
	c.Get("/readyz").Expect(200)
	c.Get("/rooms").Expect(200)
	r := c.Get("/metrics").Expect(200)
	if !strings.Contains(r.Text(), `route="/rooms"`) {
		t.Fatalf("metrics %s", r.Text())
	}
	if r.Get("x-content-type-options") != "nosniff" || r.Get("x-request-id") == "" {
		t.Fatalf("headers %v", r.Header)
	}
}

func TestTheOpenAPIDocumentDescribesTheRoutesAndTheSocketsHandshake(t *testing.T) {
	c, _ := start(t)
	doc := bitetest.JSON[struct {
		Paths map[string]map[string]map[string]any
	}](c.Get("/openapi.json").Expect(200))
	for _, p := range []struct{ path, method string }{{"/rooms", "post"}, {"/rooms", "get"}, {"/rooms/{id}/messages", "get"}, {"/rooms/{id}/events", "get"}} {
		if _, ok := doc.Paths[p.path][p.method]; !ok {
			t.Errorf("the document has no %s %s", p.method, p.path)
		}
	}
	ws := doc.Paths["/rooms/{id}/ws"]["get"]
	if ws == nil {
		t.Fatalf("the socket route is the get of its handshake: %v", doc.Paths["/rooms/{id}/ws"])
	}
	if _, ok := ws["responses"].(map[string]any)["101"]; !ok || ws["x-websocket"] == nil {
		t.Fatalf("the socket answers 101 and states its messages: %v", ws)
	}
}

func TestBehindAProxyThatStripsAPrefixTheLocationAndTheDocumentsServersCarryThePublicURL(t *testing.T) {
	s := settings(t, "CHAT_PUBLIC_URL=https://example.com/chat")
	c := instance(t, s, database(t), bitetest.NewBroker())
	as(c, "ada").Post("/rooms", room("general")).Expect(201).ExpectHeader("Location", "/chat/rooms/1/messages?limit=50")
	doc := bitetest.JSON[struct{ Servers []struct{ URL string } }](c.Get("/openapi.json").Expect(200))
	if len(doc.Servers) != 1 || doc.Servers[0].URL != "https://example.com/chat" {
		t.Fatalf("%+v", doc)
	}
}

func TestTheRateLimitAnswers429WhenTheBucketIsEmpty(t *testing.T) {
	c := instance(t, settings(t, "CHAT_RATE_LIMIT=6"), database(t), bitetest.NewBroker()) // a bucket of 1
	c.Get("/rooms").Expect(200)
	if r := c.Get("/rooms").Expect(429); r.Get("retry-after") == "" {
		t.Fatalf("%v", r.Header)
	}
}

func TestTheSettingsHaveDefaultsAndNameEveryBadVariable(t *testing.T) {
	s := settings(t)
	if s.Listen != ":8080" || s.RateLimit != 600 || len(s.TrustedProxies) != 0 || s.ShutdownDelay != 2*time.Second || s.PublicURL.IsSet() {
		t.Fatalf("%+v", s)
	}
	s = settings(t, "CHAT_TRUSTED_PROXIES=10.0.0.0/8, 192.168.0.0/16", "CHAT_RATE_LIMIT=30", "CHAT_SHUTDOWN_DELAY=0s")
	if len(s.TrustedProxies) != 2 || s.RateLimit != 30 || s.ShutdownDelay != 0 {
		t.Fatalf("%+v", s)
	}
	_, err := config.Load[Settings](config.Sources{Env: []string{
		"CHAT_TRUSTED_PROXIES=10.0.0.0/99", "CHAT_RATE_LIMIT=many", "CHAT_SHUTDOWN_DELAY=soon", "CHAT_PUBLIC_URL=not a url"}})
	for _, name := range []string{"CHAT_TRUSTED_PROXIES", "CHAT_RATE_LIMIT", "CHAT_SHUTDOWN_DELAY", "CHAT_PUBLIC_URL"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%q not named in %v", name, err)
		}
	}
	if _, err = config.Load[Settings](config.Sources{Env: []string{"CHAT_PUBLIC_URL=https://example.com/chat/"}}); err == nil || !strings.Contains(err.Error(), "CHAT_PUBLIC_URL") {
		t.Fatalf("a trailing slash: %v", err)
	}
}

func TestTrustedProxiesFromTheEnvironmentRegister(t *testing.T) {
	instance(t, settings(t, "CHAT_TRUSTED_PROXIES=10.0.0.0/8"), database(t), bitetest.NewBroker())
}

func TestAGapInTheBrokerTellsTheSocketsOfThatInstanceToReadTheHistoryAgain(t *testing.T) {
	c, broker := start(t)
	newRoom(t, c, "general")
	ada := as(c, "ada").Dial("/rooms/1/ws")
	waitSubscribed(t, broker, "room.1", 1)
	broker.Gap()
	if f := bitetest.Read[Frame](ada); f.Kind != "resync" || f.Message != nil {
		t.Fatalf("%+v", f)
	}
}

func TestAMessagePostedOnAnotherInstanceReachesThisInstancesSocketsOnce(t *testing.T) {
	db, broker := database(t), bitetest.NewBroker()
	here, there := instance(t, settings(t), db, broker), instance(t, settings(t), db, broker.Peer())
	newRoom(t, here, "general")
	ada := as(here, "ada").Dial("/rooms/1/ws")
	waitSubscribed(t, broker, "room.1", 1)

	as(there, "grace").Post("/rooms/1/messages", Say{Text: "from afar"}).Expect(201)
	as(there, "grace").Post("/rooms/1/messages", Say{Text: "second"}).Expect(201)
	for _, want := range []string{"from afar", "second"} {
		if f := bitetest.Read[Frame](ada); f.Message == nil || f.Message.Text != want {
			t.Fatalf("got %+v, want %q", f, want)
		}
	}
	ada.ExpectNothing()
}

func TestAWatcherOfARoomGetsEachMessagePostedOnAnyInstanceAsAnEventAndAResyncAfterAGap(t *testing.T) {
	db, broker := database(t), bitetest.NewBroker()
	here, there := instance(t, settings(t), db, broker), instance(t, settings(t), db, broker.Peer())
	newRoom(t, here, "general")
	ev := here.Events("/rooms/1/events")
	if first, err := ev.TryNext(0); err != nil || first.Comment != "open" {
		t.Fatalf("the stream opened with %+v %v", first, err)
	}
	waitSubscribed(t, broker, "room.1", 1)

	as(there, "grace").Post("/rooms/1/messages", Say{Text: "from afar"}).Expect(201)
	// What an event carries is the wire, so the test reads it by the wire's names.
	var f struct {
		Kind    string `json:"kind"`
		Message *struct {
			Text string `json:"text"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(ev.Next().Data), &f); err != nil || f.Kind != "message" || f.Message == nil || f.Message.Text != "from afar" {
		t.Fatalf("%v %+v", err, f)
	}
	broker.Gap()
	if err := json.Unmarshal([]byte(ev.Next().Data), &f); err != nil || f.Kind != "resync" {
		t.Fatalf("%v %+v, want the resync after a gap", err, f)
	}
}

func TestWatchingARoomThatDoesNotExistIsA404AndOpensNoStream(t *testing.T) {
	c, broker := start(t)
	c.Get("/rooms/9/events").Expect(404)
	if n := broker.Subscriptions("room.9"); n != 0 {
		t.Fatalf("%d subscriptions", n)
	}
}
