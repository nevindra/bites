package main

import (
	"context"
	"errors"
	"strconv"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/pg"
	"github.com/nevindra/bites/realtime"
)

// Frame is what the server sends on a socket or an event stream: a message, or a request to read
// the history again.
type Frame struct {
	Kind    string // "message", or "resync" when notifications may have been missed
	Message *Message
}

// Chat owns the pool and the rooms; its methods are the handlers, registered as method values.
type Chat struct {
	db pg.DB
	// rooms is one realtime.Topics whose key is a room's id: a topic made when the room's first
	// socket or event stream joins and dropped when it is empty (ADR 0084). It publishes through
	// the Broker (ADR 0081), so a message posted on any instance reaches the sockets and event
	// streams of every instance, by one path, the poster's own included.
	rooms  *realtime.Topics[Frame]
	prefix string // the path the clients see in front of the app's own, from CHAT_PUBLIC_URL
	// history is the route of a room's messages, which the Location of a new room and of a new
	// message is built from (ADR 0107), assigned where the routes are registered.
	history bites.Route[ReadHistory]
}

func newChat(db pg.DB, broker realtime.Broker, prefix string) *Chat {
	return &Chat{db: db, prefix: prefix, rooms: realtime.NewTopics("room.", broker, realtime.TopicsOptions[Frame]{
		// When the broker reports that notifications may have been missed (the LISTEN connection
		// dropped and came back), each room on this instance sends this: a message committed
		// meanwhile is in the history, and the live path cannot replay it.
		GapNotice: func(string) Frame { return Frame{Kind: "resync"} },
	})}
}

func roomKey(id int64) string { return strconv.FormatInt(id, 10) }

// errNoRoom is what post answers for a room that does not exist.
var errNoRoom = bites.NotFound("no such room")

// ---- rooms

// CreateRoom is the Input of POST /rooms.
type CreateRoom struct {
	Body struct {
		Name string `validate:"min=3,max=40"`
	}
}

func (c *Chat) CreateRoom(ctx context.Context, in CreateRoom) (bites.Created[Room], error) {
	room, err := rooms.Insert(ctx, c.db, Room{Name: in.Body.Name})
	var ce *pg.ConstraintError
	if errors.As(err, &ce) && ce.Kind == pg.KindUnique {
		return bites.Created[Room]{}, bites.Conflict("a room with that name exists")
	}
	if err != nil {
		return bites.Created[Room]{}, err // a 500: the reason is logged and never sent
	}
	return createdIn(c, room.ID, room), nil
}

// firstPage is the limit a client that follows a Location reads the history with: the default of
// pg.FeedQuery.Limit, which Route.URL writes into the URL because the field is not an Opt.
const firstPage = 50

// createdIn is the 201 of something made in a room: its Location is the room's history, built from
// the route that serves it. The Location is a path the client follows, so it carries the prefix a
// proxy in front strips (ADR 0025): the app is told it by CHAT_PUBLIC_URL rather than by a header.
func createdIn[T any](c *Chat, room int64, body T) bites.Created[T] {
	return bites.Created[T]{Body: body, Location: c.prefix + c.history.URL(ReadHistory{ID: room, FeedQuery: pg.FeedQuery{Limit: firstPage}})}
}

// ListRooms is the Input of GET /rooms: ?after= is the next of the page before, and ?limit= is
// 1 to 100, 50 when absent.
type ListRooms struct {
	pg.FeedQuery
}

func (c *Chat) ListRooms(ctx context.Context, in ListRooms) (pg.FeedPage[Room], error) {
	return allRooms.Fetch(ctx, c.db, in.FeedQuery)
}

// ---- messages

// Say is what a client sends, on a socket or in a POST. A message of 1000 characters at most keeps
// a notification under Postgres's limit of 7999 bytes (4 bytes a character, 6 when JSON escapes
// it, is 6000 at most); one of only blanks is refused too.
type Say struct {
	Text string `validate:"min=1,max=1000" pattern:"[^ \\t\\n\\r\\f]"`
}

// PostMessage is the Input of POST /rooms/{id}/messages.
type PostMessage struct {
	User User
	ID   int64 `path:"id"`
	Body Say
}

func (c *Chat) PostMessage(ctx context.Context, in PostMessage) (bites.Created[Message], error) {
	m, err := c.post(ctx, in.ID, in.User.Name, in.Body)
	return createdIn(c, in.ID, m), err
}

// post stores a message and announces it to its room, on every instance. The sockets get it
// through the broker, this instance's too: one path delivers.
func (c *Chat) post(ctx context.Context, room int64, author string, say Say) (Message, error) {
	m, err := messages.Insert(ctx, c.db, Message{RoomID: room, Author: author, Text: say.Text})
	var ce *pg.ConstraintError
	if errors.As(err, &ce) && ce.Kind == pg.KindForeignKey { // the room is gone
		return Message{}, errNoRoom
	}
	if err != nil {
		return Message{}, err
	}
	// The message is stored, so a failed publish is not the poster's failure: the history has it.
	if err := c.rooms.Publish(roomKey(room), Frame{Kind: "message", Message: &m}); err != nil {
		bites.Logger(ctx).WarnContext(ctx, "the message is stored but was not announced to the sockets", "room", room, "err", err)
	}
	return m, nil
}

// ReadHistory is the Input of GET /rooms/{id}/messages: ?after= and ?limit= page it newest first.
type ReadHistory struct {
	ID int64 `path:"id"`
	pg.FeedQuery
}

func (c *Chat) History(ctx context.Context, in ReadHistory) (pg.FeedPage[Message], error) {
	if err := c.mustExist(ctx, in.ID); err != nil {
		return pg.FeedPage[Message]{}, err
	}
	return history.Fetch(ctx, c.db, in.FeedQuery, in.ID)
}

// mustExist is a 404 for a room that is not there.
func (c *Chat) mustExist(ctx context.Context, id int64) error {
	if ok, err := roomExists.One(ctx, c.db, id); err != nil {
		return err
	} else if !ok {
		return errNoRoom
	}
	return nil
}

// ---- the socket

// JoinRoom is the Input of the socket and the event stream of a room.
type JoinRoom struct {
	User User
	ID   int64 `path:"id"`
}

// Join runs after the Providers and before the 101: a caller with no token is a 401 and a room
// that does not exist a 404, both as ordinary problem+json, and neither opens a socket. A message
// that breaks Say's rules closes the socket with 1007, naming the field.
func (c *Chat) Join(ctx context.Context, in JoinRoom, s *bites.Socket[Frame]) (bites.Inbox[Say], error) {
	if err := c.mustExist(ctx, in.ID); err != nil {
		return bites.Inbox[Say]{}, err
	}
	room, author := in.ID, in.User.Name
	return bites.Inbox[Say]{
		// OnMessage stores the message and announces it. The sender sees it come back through the
		// broker like every other socket, so there is one path from a message to a socket.
		OnMessage: func(ctx context.Context, say Say) error {
			_, err := c.post(ctx, room, author, say)
			if errors.Is(err, errNoRoom) {
				return &bites.CloseError{Status: 4404, Reason: "the room is gone"}
			}
			return err // closes the socket with bites.CloseInternalError; the reason is not sent
		},
	}, c.rooms.Subscribe(roomKey(room), s)
}

// WatchRoom is the Input of the event stream of a room.
type WatchRoom struct {
	ID int64 `path:"id"`
}

// Watch is the room as Server-Sent Events, for a client that only reads: each message is one
// event of JSON, and a resync frame says to read the history again. A room that does not exist is
// a 404 before the stream opens.
func (c *Chat) Watch(ctx context.Context, in WatchRoom) (bites.Events[Frame], error) {
	if err := c.mustExist(ctx, in.ID); err != nil {
		return bites.Events[Frame]{}, err
	}
	return c.rooms.Events(roomKey(in.ID))
}
