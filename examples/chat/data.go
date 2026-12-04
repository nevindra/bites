package main

import (
	"time"

	"github.com/nevindra/bites/modules/pg"
)

// Room is a place messages are posted in. Its wire names are its field names in snake case, in the
// answers and in the OpenAPI document.
type Room struct {
	ID        int64 `db:",default"`
	Name      string
	CreatedAt time.Time `db:",default"`
}

// Message is one line said in a room. The same shape is the answer of the HTTP routes, the payload
// of the notification and what a WebSocket client receives.
type Message struct {
	ID        int64 `db:",default"`
	RoomID    int64
	Author    string
	Text      string    `db:"body"`
	CreatedAt time.Time `db:",default"`
}

var (
	rooms    = pg.NewTable[Room]("rooms")
	messages = pg.NewTable[Message]("messages")
	// allRooms is read in id order, a page at a time after a cursor.
	allRooms = pg.NewFeed[Room](`SELECT id, name, created_at FROM rooms`, pg.Asc("id"))
	// history is a room's messages, newest first.
	history    = pg.NewFeed[Message](`SELECT id, room_id, author, body, created_at FROM messages WHERE room_id = $1`, pg.Desc("id"))
	roomExists = pg.NewQuery[bool](`SELECT EXISTS (SELECT 1 FROM rooms WHERE id = $1)`)
)
