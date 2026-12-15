package bites_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/realtime"
)

// The rows of the refusal table of ADR 0007 for WebSocket routes, their origins and limits, and
// bites/realtime. The harness (here, at, the runner and the shared fixtures) is refusal_test.go.

// refusalBroker is a Broker that carries nothing, for the rows that are refused before it is used.
type refusalBroker struct{ reject string }

func (b refusalBroker) Accepts(string) error {
	if b.reject != "" {
		return errors.New(b.reject)
	}
	return nil
}
func (refusalBroker) Publish(context.Context, string, []byte) error { return nil }
func (refusalBroker) Subscribe(string, realtime.Subscriber) func()  { return func() {} }

func TestEveryMistakeInAWebSocketRouteIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_socket_test.go", []refusal{
		{"a WebSocket route with a nil handler", func(a *bites.App) { here(); a.Public().WebSocket[Empty, wsOut, wsMsg]("/x", nil) },
			"WebSocket /x: the handler is nil", false},
		{"a WebSocket route with a path param and no Path section", func(a *bites.App) { here(); a.Public().WebSocket("/x/{id}", wsOK) },
			"WebSocket /x/{id}: the pattern has {id}, but Empty has no field tagged path:\"id\": add one, as ID string `path:\"id\"`", false},
		{"a union message whose field is not an Opt of a struct", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, wsOut, plainVariantFrame]) },
			"WebSocket /x: the Inbox's message type cannot be read from JSON: plainVariantFrame.Say: a field of the union plainVariantFrame is string, but each is an Opt of a struct, the variant whose tag is \"say\"", false},
		{"a union message whose variant has the discriminator as a member", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, clashingFrame, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: typedVariant.Type: the variant typedVariant has a member \"type\", which is the discriminator of clashingFrame: rename the member, or return another name from Discriminator", false},
		{"a union that still declares a ServerOnly method", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, strayServerOnlyFrame, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: strayServerOnlyFrame: bites_test.strayServerOnlyFrame has a ServerOnly method, which is no longer read: remove it and write validate:\"readonly\" on the variant fields Rfe", false},
		{"a union whose every variant is readonly", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, allServerOnlyFrame, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: allServerOnlyFrame: allServerOnlyFrame marks every variant readonly (Join, Ref), so no client could be sent or send any: leave at least one without it", false},
		{"a variant field with a tag other than readonly", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, ruledVariantFrame, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: ruledVariantFrame.Ref: a variant of a union takes only validate:\"readonly\": the rules and examples of its values are tags of the variant struct's own fields", false},
		{"a WebSocket route whose Input has a Body", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[BodyOnGet, wsOut, wsMsg]) },
			"WebSocket /x: BodyOnGet.Body is the request body, but a GET route has no request body", false},
		{"a WebSocket route whose Input asks for a type no Provider covers", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[WithAuth, wsOut, wsMsg]) },
			"WebSocket /x: WithAuth.Auth has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide", false},
		{"a Socket that sends a status wrapper", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, bites.OK[wsOut], wsMsg]) },
			"WebSocket /x: the handler's Socket sends OK[github.com/nevindra/bites_test.wsOut], one of the framework's response types; a WebSocket message is a plain value, written as JSON (or []byte, written as a binary frame), and has no status or headers", false},
		{"a Socket that sends a channel", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, chan int, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: chan int: a field of kind chan cannot be encoded", false},
		{"an Inbox whose message has a Validate method", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, wsOut, validatedMsg]) },
			`WebSocket /x: the Inbox's message type validatedMsg has a Validate method, which is not run on a message: state a rule of one field in its validate or pattern tag (a message that breaks one is malformed, 1007), and check across fields in OnMessage, returning &bites.CloseError{Status: bites.CloseInvalidData, Reason: "..."} to close the socket or sending an answer to keep it`, false},
		{"an Inbox whose message is a number", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, wsOut, int]) },
			"WebSocket /x: the Inbox's message type is int; a message is a struct, slice or map (read as JSON), []byte or Raw[T]", false},
		{"an Inbox whose message holds an Upload", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, wsOut, UploadInJSON]) },
			"WebSocket /x: the Inbox's message type holds UploadInJSON, which is a kind of request body; a message is JSON, []byte or Raw[T]", false},
		{"an Inbox whose message has a channel field", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, wsOut, struct{ C chan int }]) },
			"WebSocket /x: the Inbox's message type cannot be read from JSON: struct { C chan int }.C: a field of kind chan cannot be decoded", false},
		{"AllowOrigins with *", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.AllowOrigins("*")) },
			`WebSocket /x: AllowOrigins("*") is refused: an Origin check that lets every site in is AllowAnyOrigin(), which says so in the code; use it if that is what you mean`, false},
		{"AllowOrigins with null", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.AllowOrigins("null")) },
			`WebSocket /x: AllowOrigins("null") is refused: a sandboxed iframe or a file:// page sends Origin: null, so every such page would pass; list the sites that may connect`, false},
		{"AllowOrigins with an entry that has no scheme", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.AllowOrigins("app.example.com")) },
			`WebSocket /x: AllowOrigins("app.example.com") has no scheme: an origin is scheme://host[:port], such as https://app.example.com`, false},
		{"AllowOrigins with a trailing slash", func(a *bites.App) {
			here()
			a.Public().WebSocket("/x", wsOK, bites.AllowOrigins("https://app.example.com/"))
		},
			`WebSocket /x: AllowOrigins("https://app.example.com/") has a path, a trailing slash, a userinfo or a space: an origin is scheme://host[:port] and nothing after it`, false},
		{"AllowOrigins with a path", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.AllowOrigins("https://a.io/chat")) },
			`WebSocket /x: AllowOrigins("https://a.io/chat") has a path, a trailing slash, a userinfo or a space: an origin is scheme://host[:port] and nothing after it`, false},
		{"AllowOrigins with a wildcard subdomain", func(a *bites.App) {
			here()
			a.Public().WebSocket("/x", wsOK, bites.AllowOrigins("https://*.example.com"))
		},
			`WebSocket /x: AllowOrigins("https://*.example.com") has a wildcard, which is not supported: list each origin in full`, false},
		{"AllowOrigins with no origin", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.AllowOrigins()) },
			"WebSocket /x: AllowOrigins is given no origin: list the sites that may connect, or use AllowAnyOrigin() to say any may", false},
		{"AllowAnyOrigin after AllowOrigins in one scope", func(a *bites.App) {
			a.Public().WebSocket("/x", wsOK, at(bites.AllowOrigins("https://a.io")), bites.AllowAnyOrigin())
		},
			"WebSocket /x: AllowAnyOrigin() and AllowOrigins are both given in this scope: AllowAnyOrigin lets every site in, so the list would mean nothing; keep one", false},
		{"AllowOrigins after AllowAnyOrigin in one scope", func(a *bites.App) {
			a.Public().WebSocket("/x", wsOK, bites.AllowAnyOrigin(), at(bites.AllowOrigins("https://a.io")))
		},
			"WebSocket /x: AllowOrigins and AllowAnyOrigin() are both given in this scope: AllowAnyOrigin lets every site in, so the list would mean nothing; keep one", false},
		{"Options.Origins with *", func(*bites.App) { here(); bites.New(bites.Options{Origins: []string{"*"}}) },
			`Options.Origins("*") is refused: an Origin check that lets every site in is AllowAnyOrigin(), which says so in the code; use it if that is what you mean`, false},
		{"Options.Origins with an entry that has no scheme", func(*bites.App) {
			here()
			bites.New(bites.Options{Origins: []string{"https://a.io", "b.example"}})
		},
			`Options.Origins("b.example") has no scheme: an origin is scheme://host[:port], such as https://app.example.com`, false},
		{"Options.Origins with an empty list", func(*bites.App) { here(); bites.New(bites.Options{Origins: []string{}}) },
			"Options.Origins is empty: list the sites that may connect, set AnyOrigin to say any may, or leave it nil for the route's own host only", false},
		{"AnyOrigin beside a Origins list", func(*bites.App) {
			bites.New(bites.Options{Origins: []string{at("https://a.io")}, AnyOrigin: true})
		},
			"Options.AnyOrigin: it is true and Origins lists origins: AnyOrigin lets every site in, so the list would mean nothing; keep one", false},
		{"MaxMessage of zero", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.MaxMessage(0)) },
			"WebSocket /x: MaxMessage(0) is not a limit: it must be a positive number of bytes", false},
		{"a MaxMessage above the reassembly budget", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.MaxMessage(128<<20)) },
			"WebSocket /x: MaxMessage is 134217728 bytes, above the app's reassembly budget of 67108864 bytes (Limits.ReassemblyBudget), so a message of that size could never be assembled: lower MaxMessage or raise the budget", false},
		{"a negative MaxMessage in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxMessage: -1}}) },
			"Options.Limits: Limits.MaxMessage is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 64 KiB", false},
		{"a negative MessageTimeout in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MessageTimeout: -1}}) },
			"Options.Limits: Limits.MessageTimeout is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative ReassemblyBudget in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{ReassemblyBudget: -1}}) },
			"Options.Limits: Limits.ReassemblyBudget is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 64 MiB", false},
		{"a negative SendQueue in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{SendQueue: -1}}) },
			"Options.Limits: Limits.SendQueue is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 1 MiB", false},
		{"a negative SendBudget in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{SendBudget: -1}}) },
			"Options.Limits: Limits.SendBudget is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 64 MiB", false},
		{"a negative MaxSocketsPerAddr in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxSocketsPerAddr: -1}}) },
			"Options.Limits: Limits.MaxSocketsPerAddr is -1, which is not a limit: a limit cannot be switched off, so give a positive number of sockets, or zero for the default of 64", false},
		{"a negative HeartbeatInterval in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{HeartbeatInterval: -1}}) },
			"Options.Limits: Limits.HeartbeatInterval is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 30 s", false},
		{"a negative MissedPongs in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MissedPongs: -1}}) },
			"Options.Limits: Limits.MissedPongs is -1, which is not a limit: a limit cannot be switched off, so give a positive number of pongs, or zero for the default of 2", false},
		{"realtime.NewSocketOwners with an empty name is refused at construction", func(*bites.App) {
			realtime.NewSocketOwners("", at(refusalBroker{}), realtime.SocketOwnersOptions{})
		},
			`realtime.NewSocketOwners: the name is empty: give the name every instance uses for these orders, such as "signout"`, false},
		{"realtime.NewSocketOwners with a nil broker is refused at construction", func(*bites.App) {
			here()
			realtime.NewSocketOwners("signout", nil, realtime.SocketOwnersOptions{})
		},
			`realtime.NewSocketOwners "signout": the broker is nil: give the Broker the orders travel through, realtime.NewLocalBroker() for an application of one process`, false},
		{"realtime.NewSocketOwners with a name the broker does not carry is refused at construction", func(*bites.App) {
			here()
			realtime.NewSocketOwners("signout", refusalBroker{reject: "the name is over 63 bytes"}, realtime.SocketOwnersOptions{})
		},
			`realtime.NewSocketOwners "signout": the broker does not carry this name: the name is over 63 bytes`, false},
		{"realtime.NewTopics with an empty prefix is refused at construction", func(*bites.App) {
			realtime.NewTopics[User]("", at(refusalBroker{}), realtime.TopicsOptions[User]{})
		},
			`realtime.NewTopics: the prefix is empty: give the start every instance puts before a key, such as "room.", so the names of this family are not those of another`, false},
		{"realtime.NewTopics with a prefix that begins another family's on the same broker is refused at construction", func(*bites.App) {
			broker := realtime.NewLocalBroker()
			realtime.NewTopics[User]("room.lobby.", broker, realtime.TopicsOptions[User]{})
			realtime.NewTopics[User]("room.", at(broker), realtime.TopicsOptions[User]{})
		},
			`realtime.NewTopics "room.": the prefix "room." and the prefix "room.lobby." of another Topics on this Broker begin one with the other, so a key of one family is a name of the other: give each family a prefix that no other family's prefix begins with, such as "room." and "lobby.", or make the family once and share it`, false},
		{"realtime.NewTopics with a nil broker is refused at construction", func(*bites.App) {
			here()
			realtime.NewTopics[User]("room.", nil, realtime.TopicsOptions[User]{})
		},
			`realtime.NewTopics "room.": the broker is nil: give the Broker this family publishes through, realtime.NewLocalBroker() for an application of one process`, false},
		{"realtime.NewTopics with a negative MaxPayload is refused at construction", func(*bites.App) {
			here()
			realtime.NewTopics[User]("room.", refusalBroker{}, realtime.TopicsOptions[User]{MaxPayload: -1})
		},
			`realtime.NewTopics "room.": MaxPayload is -1, which is not a limit: give a positive number of bytes, or zero for 1 MiB`, false},
		{"realtime.NewTopics with a negative MaxKeys is refused at construction", func(*bites.App) {
			here()
			realtime.NewTopics[User]("room.", refusalBroker{}, realtime.TopicsOptions[User]{MaxKeys: -1})
		},
			`realtime.NewTopics "room.": MaxKeys is -1, which is not a limit: give a positive number of keys, or zero for 1,000,000`, false},
		{"realtime.NewTopics with a negative MaxKeysPerSocket is refused at construction", func(*bites.App) {
			here()
			realtime.NewTopics[User]("room.", refusalBroker{}, realtime.TopicsOptions[User]{MaxKeysPerSocket: -1})
		},
			`realtime.NewTopics "room.": MaxKeysPerSocket is -1, which is not a limit: give a positive number of keys, or zero for 256`, false},
		{"realtime.NewTopics with a message type that cannot be encoded is refused at construction", func(*bites.App) {
			here()
			realtime.NewTopics[struct{ C chan int }]("room.", refusalBroker{}, realtime.TopicsOptions[struct{ C chan int }]{})
		},
			`realtime.NewTopics "room.": the message type struct { C chan int } cannot be sent through a broker: struct { C chan int }.C: a field of kind chan cannot be encoded: use a type a Socket can send, without channel or function fields`, false},
		{"Options.WebSocketCompression with a negative MinSize", func(*bites.App) {
			here()
			bites.New(bites.Options{WebSocketCompression: &bites.WebSocketCompression{MinSize: -1}})
		},
			"Options.WebSocketCompression: MinSize is -1, which is not a size: give a number of bytes, or zero for the default of 256", false},
		{"a WebSocket route listing an origin outside the app's list is refused", func(*bites.App) {
			a := bites.New(bites.Options{Origins: []string{atFirst("https://app.example.com")}})

			a.Public().WebSocket("/x", wsOK, at(bites.AllowOrigins("https://other.example")))
			checked(a)
		},
			`WebSocket /x: AllowOrigins("https://other.example") is not in the app's list (Options.Origins at refusal_socket_test.go:%[2]d): add it there, or give the app no list and list origins per route
	registered at refusal_socket_test.go:%[1]d`, true},
		{"Options.Origins with an origin that is not http or https", func(*bites.App) { here(); bites.New(bites.Options{Origins: []string{"ftp://files.example"}}) },
			`Options.Origins("ftp://files.example") is not a full origin: it must start with http:// or https://`, false},
		{"a Socket that sends a OneOf", func(a *bites.App) {
			here()
			a.Public().WebSocket("/x", wsHandler[Empty, bites.OneOf2[wsOut, Empty], wsMsg])
		},
			"WebSocket /x: the handler's Socket sends OneOf2[github.com/nevindra/bites_test.wsOut,github.com/nevindra/bites_test.Empty], one of the framework's response types; a WebSocket message is a plain value, written as JSON (or []byte, written as a binary frame), and has no status or headers", false},
		{"a Socket that sends a value holding a OneOf", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, oneOfHolder, wsMsg]) },
			"WebSocket /x: the handler's Socket sends oneOfHolder, which holds a OneOf2; a OneOf is a handler's return type, not a WebSocket message", false},
		{"an Inbox whose message holds a OneOf", func(a *bites.App) {
			here()
			a.Public().WebSocket("/x", wsHandler[Empty, wsOut, []bites.OneOf2[wsMsg, Empty]])
		},
			"WebSocket /x: the Inbox's message type holds a OneOf2; a OneOf is a handler's return type, not a WebSocket message", false},
	})
}

type joinVariant struct{ Room int64 }
type typedVariant struct{ Type string }

type plainVariantFrame struct {
	Join bites.Opt[joinVariant]
	Say  string
}

func (plainVariantFrame) Discriminator() string { return "type" }

type clashingFrame struct {
	Join  bites.Opt[joinVariant]
	Typed bites.Opt[typedVariant]
}

func (clashingFrame) Discriminator() string { return "type" }

type (
	strayServerOnlyFrame struct {
		Join bites.Opt[joinVariant]
		Ref  bites.Opt[typedRef]
	}
	allServerOnlyFrame struct {
		Join bites.Opt[joinVariant] `validate:"readonly"`
		Ref  bites.Opt[typedRef]    `validate:"readonly"`
	}
	ruledVariantFrame struct {
		Join bites.Opt[joinVariant]
		Ref  bites.Opt[typedRef] `example:"{}"`
	}
	typedRef struct{ ID string }
)

func (strayServerOnlyFrame) Discriminator() string { return "type" }
func (strayServerOnlyFrame) ServerOnly() []string  { return []string{"Rfe"} }

func (allServerOnlyFrame) Discriminator() string { return "type" }

func (ruledVariantFrame) Discriminator() string { return "type" }

// validatedMsg is a message type with a Validate method, which a message does not run.
type validatedMsg struct{ Text string }

func (m *validatedMsg) Validate() error { return nil }
