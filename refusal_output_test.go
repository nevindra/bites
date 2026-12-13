package bites_test

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
)

// The rows of the refusal table of ADR 0007 for what a handler returns: streams, Events, Files,
// Returns, OneOf, error statuses, media types and sent headers. The harness (here, at, the runner
// and the shared fixtures) is refusal_test.go.

func chanOut(context.Context, Empty) (chan int, error) { return nil, nil }

func streamPtrOut(context.Context, Empty) (*bites.Stream, error) { return nil, nil }
func okStreamOut(context.Context, Empty) (bites.OK[bites.Stream], error) {
	return bites.OK[bites.Stream]{}, nil
}

func eventsOut[T any](context.Context, Empty) (bites.Events[T], error) {
	return bites.Events[T]{}, nil
}
func eventsPtrOut(context.Context, Empty) (*bites.Events[User], error) { return nil, nil }
func okEventsOut(context.Context, Empty) (bites.OK[bites.Events[User]], error) {
	return bites.OK[bites.Events[User]]{}, nil
}

func fileOut(context.Context, Empty) (bites.File, error)     { return bites.File{}, nil }
func filePtrOut(context.Context, Empty) (*bites.File, error) { return nil, nil }

func okFileOut(context.Context, Empty) (bites.OK[bites.File], error) {
	return bites.OK[bites.File]{}, nil
}

// streamOK is a handler whose answer is a Stream, which the document describes as any type.
func streamOK(context.Context, struct{}) (bites.Stream, error) { return bites.Stream{}, nil }

type (
	StampOut  struct{ At stamp }
	StampsOut struct{ By map[string][]stamp }
)

// The types of the API document and Returns rows (ADR 0013, ADR 0020).
type namer interface{ Name() string }

func anyOut(context.Context, Empty) (any, error)     { return nil, nil }
func namerOut(context.Context, Empty) (namer, error) { return nil, nil }

type (
	OneOfBodyIn struct{ Body []bites.OneOf2[User, Empty] }
	nestedOneOf = bites.OneOf2[User, bites.OneOf2[Empty, bites.NoContent]]
)

func TestEveryMistakeInAnOutputIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_output_test.go", []refusal{
		{"an output field that encodes itself and has no registered schema", func(a *bites.App) { here(); a.Public().Get("/x", out[StampOut]) },
			`GET /x: the output type cannot be written as JSON: StampOut.At: bites_test.stamp encodes itself through its own MarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"an output map of lists that encodes itself and has no registered schema", func(a *bites.App) { here(); a.Public().Get("/x", out[StampsOut]) },
			`GET /x: the output type cannot be written as JSON: StampsOut.By[key][]: bites_test.stamp encodes itself through its own MarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"an output that cannot be written as JSON", func(a *bites.App) { here(); a.Public().Get("/x", chanOut) },
			"GET /x: the output type cannot be written as JSON: chan int: a field of kind chan cannot be encoded", false},
		{"a pointer to a Stream as the output", func(a *bites.App) { here(); a.Public().Get("/x", streamPtrOut) },
			"GET /x: the handler returns *Stream; a stream is returned by value, because its function and its writer live for one response", false},
		{"a stream as the Body of a status wrapper", func(a *bites.App) { here(); a.Public().Get("/x", okStreamOut) },
			"GET /x: Stream is the Body of OK; a stream is the whole return type, not the body of a wrapper (its status and headers are its own fields)", false},
		{"a HEAD route that returns a stream", func(a *bites.App) { here(); a.Public().Head("/x", streamOut) },
			"HEAD /x: a HEAD route cannot return a stream: its answer has no body to stream", false},
		{"a pointer to an Events as the output", func(a *bites.App) { here(); a.Public().Get("/x", eventsPtrOut) },
			"GET /x: the handler returns *Events[User]; a stream is returned by value, because its function and its writer live for one response", false},
		{"an Events as the Body of a status wrapper", func(a *bites.App) { here(); a.Public().Get("/x", okEventsOut) },
			"GET /x: Events[User] is the Body of OK; a stream is the whole return type, not the body of a wrapper (its status and headers are its own fields)", false},
		{"a HEAD route that returns an Events", func(a *bites.App) { here(); a.Public().Head("/x", eventsOut[User]) },
			"HEAD /x: a HEAD route cannot return a stream: its answer has no body to stream", false},
		{"an Events whose event type cannot be written as JSON", func(a *bites.App) { here(); a.Public().Get("/x", eventsOut[chan int]) },
			"GET /x: the handler returns Events[chan int], whose event type cannot be written as JSON: chan int: a field of kind chan cannot be encoded", false},
		{"an Events of []byte", func(a *bites.App) { here(); a.Public().Get("/x", eventsOut[[]byte]) },
			"GET /x: the handler returns Events[[]byte]; an event's data is text, and []byte would be sent as base64 JSON: send text as an Events[string], or a struct that holds it", false},
		{"an Events of one of the framework's response types", func(a *bites.App) { here(); a.Public().Get("/x", eventsOut[bites.Text]) },
			"GET /x: the handler returns Events[Text]; Text is one of the framework's response types, and an event's data is a plain value, written as JSON, with no status or headers", false},
		{"an Events of an Events", func(a *bites.App) { here(); a.Public().Get("/x", eventsOut[bites.Events[User]]) },
			"GET /x: the handler returns Events[Events[User]]; Events[User] is one of the framework's response types, and an event's data is a plain value, written as JSON, with no status or headers", false},
		{"a pointer to a File as the output", func(a *bites.App) { here(); a.Public().Get("/x", filePtrOut) },
			"GET /x: the handler returns *File; a File is returned by value, because the answer is built from its fields once", false},
		{"a File as the Body of a status wrapper", func(a *bites.App) { here(); a.Public().Get("/x", okFileOut) },
			"GET /x: File is the Body of OK; a File is the whole return type, not the body of a wrapper (its status and headers are its own fields)", false},
		{"an interface output with no Returns", func(a *bites.App) { here(); a.Public().Get("/x", anyOut) },
			"GET /x: the handler returns interface {}, an interface, and the route has no Returns: declare each type it may return with Returns[T](), so the API description has its statuses and a wrong type is refused now and not answered with a 500", false},
		{"a Returns of a type that does not implement the output", func(a *bites.App) { here(); a.Public().Get("/x", namerOut, bites.Returns[Empty]()) },
			"GET /x: Returns[bites_test.Empty]: bites_test.Empty does not implement bites_test.namer, the type the handler returns", false},
		{"a Returns given twice", func(a *bites.App) { here(); a.Public().Get("/x", anyOut, bites.Returns[User](), bites.Returns[User]()) },
			"GET /x: Returns[bites_test.User] is given twice", false},
		{"a Returns on a route whose output is not an interface", func(a *bites.App) { here(); a.Public().Get("/x/{id}", getUser, bites.Returns[User]()) },
			"GET /x/{id}: Returns[bites_test.User] is given, but the handler returns bites_test.User, which is not an interface: Returns declares what an interface return may hold", false},
		{"a Returns of a pointer type", func(a *bites.App) { here(); a.Public().Get("/x", anyOut, bites.Returns[*User]()) },
			"GET /x: Returns[*bites_test.User] names a pointer; declare bites_test.User, which the handler may return by value or by pointer", false},
		{"a Returns of an interface type", func(a *bites.App) { here(); a.Public().Get("/x", anyOut, bites.Returns[any]()) },
			"GET /x: Returns[interface {}] names an interface; declare the concrete types the handler returns", false},
		{"a Returns of a type that cannot be written as JSON", func(a *bites.App) { here(); a.Public().Get("/x", anyOut, bites.Returns[chan int]()) },
			"GET /x: Returns[chan int]: the output type cannot be written as JSON: chan int: a field of kind chan cannot be encoded", false},
		{"a Returns of a stream on a HEAD route", func(a *bites.App) { here(); a.Public().Head("/x", anyOut, bites.Returns[bites.Events[string]]()) },
			"HEAD /x: Returns[bites.Events[string]]: a HEAD route cannot return a stream: its answer has no body to stream", false},
		{"a Returns on a WebSocket route", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.Returns[User]()) },
			"WebSocket /x: Returns lists the answers of a handler that returns an interface, but a WebSocket handler returns an Inbox and answers 101: its messages are the Socket's and the Inbox's types", false},
		{"a OneOf variant that cannot be written as JSON", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.OneOf2[chan int, User]]) },
			"GET /x: variant A of the OneOf2, chan int: the output type cannot be written as JSON: chan int: a field of kind chan cannot be encoded", false},
		{"a OneOf that names one type twice", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.OneOf3[User, bites.NoContent, User]]) },
			"GET /x: variants A and C of the OneOf3 are both bites_test.User: each variant is a different answer, so name each type once", false},
		{"a OneOf nested in a OneOf", func(a *bites.App) { here(); a.Public().Get("/x", outOf[nestedOneOf]) },
			"GET /x: variant B of the OneOf2 is itself a OneOf2: list its types in the outer OneOf, which has room for up to four", false},
		{"a OneOf variant that is a pointer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.OneOf2[*User, bites.NoContent]]) },
			"GET /x: variant A of the OneOf2 is *bites_test.User, a pointer: name bites_test.User, which the OneOf holds by value", false},
		{"a OneOf variant that is an interface", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.OneOf2[User, any]]) },
			"GET /x: variant B of the OneOf2 is interface {}, an interface: a OneOf names the concrete types the handler returns", false},
		{"a OneOf variant that is a stream on a HEAD route", func(a *bites.App) {
			here()
			a.Public().Head("/x", outOf[bites.OneOf2[bites.NoContent, bites.Events[string]]])
		},
			"HEAD /x: variant B of the OneOf2, bites.Events[string]: a HEAD route cannot return a stream: its answer has no body to stream", false},
		{"a Returns on a route whose output is a OneOf", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.OneOf2[User, Empty]], bites.Returns[User]())
		},
			"GET /x: Returns[bites_test.User] is given, but the handler returns a OneOf2, whose type arguments already say what it may return: drop the Returns", false},
		{"a Returns of a OneOf", func(a *bites.App) { here(); a.Public().Get("/x", anyOut, bites.Returns[bites.OneOf2[User, Empty]]()) },
			"GET /x: Returns[bites.OneOf2[github.com/nevindra/bites_test.User,github.com/nevindra/bites_test.Empty]] names a OneOf; make the OneOf2 the handler's return type, which needs no Returns", false},
		{"a pointer to a OneOf as the output", func(a *bites.App) { here(); a.Public().Get("/x", outOf[*bites.OneOf2[User, Empty]]) },
			"GET /x: the handler returns a pointer to a OneOf2; a OneOf is returned by value, its variant chosen with the method of its letter", false},
		{"a OneOf as the Body of a wrapper", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.OK[bites.OneOf2[User, Empty]]]) },
			"GET /x: OneOf2 is the Body of OK; a OneOf is the whole return type, and each of its variants is a wrapper of its own", false},
		{"a OneOf inside a plain output", func(a *bites.App) { here(); a.Public().Get("/x", outOf[oneOfHolder]) },
			"GET /x: the output type oneOfHolder holds a OneOf2; a OneOf is the handler's whole return type, not a value written as JSON", false},
		{"a OneOf in a request body", func(a *bites.App) { here(); a.Public().Post("/x", ok[OneOfBodyIn]) },
			"POST /x: OneOfBodyIn.Body holds a OneOf2; a OneOf is a handler's return type, not a request body", false},
		{"ErrorStatuses with no status", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatuses()) },
			"GET /x: ErrorStatuses is given no status: name the error statuses the handler returns, as ErrorStatuses(404, 409)", false},
		{"ErrorStatuses given a status that is not an error", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatuses(404, 302)) },
			"GET /x: ErrorStatuses is given 302, which is not an error status: give the statuses from 400 to 599 the handler returns", false},
		{"ErrorStatuses given a status twice", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatuses(404, 409, 404)) },
			"GET /x: ErrorStatuses is given 404 twice", false},
		{"ErrorStatuses on an Undocumented route", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.ErrorStatuses(404), bites.Undocumented())
		},
			"GET /x: ErrorStatuses states answers in the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"ErrorStatuses on a Static route", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.ErrorStatuses(404))
		},
			"Static /s: ErrorStatuses states answers in the API document, which leaves static files out: give it to the typed routes instead", false},
		{"ErrorStatus given 400, 401 or 429", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[staleBlocks](429)) },
			"GET /x: ErrorStatus[staleBlocks] is given 429, which the framework answers in a shape of its own (400 lists the Input's mistakes, 401 and 429 carry headers): use a status the handler decides, such as 409 or 422", false},
		{"ErrorStatus given a status that is not an error", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[staleBlocks](302)) },
			"GET /x: ErrorStatus[staleBlocks] is given 302, which is not an error status: give a status from 400 to 599 the handler returns", false},
		{"ErrorStatus given a type that is not a struct", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[string](409)) },
			"GET /x: ErrorStatus[string](409): the members of an error are the fields of a struct, so T must be a struct type, as ErrorStatus[StaleBlocks](409)", false},
		{"ErrorStatus given a struct that is written as a string", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[time.Time](409)) },
			"GET /x: ErrorStatus[Time](409): Time is not written as an object with members of its own, so it cannot add members to a problem: give a struct of exported fields, as ErrorStatus[StaleBlocks]", false},
		{"ErrorStatus given a struct that states a closed object", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[closedObject](409)) },
			"GET /x: ErrorStatus[closedObject](409): the JSONSchema of closedObject states an object with no other members, which the problem's own would break: set Open, or give a struct of exported fields, as ErrorStatus[StaleBlocks]", false},
		{"ErrorStatus for the 503 a concurrency limit answers", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.ErrorStatus[staleBlocks](503), bites.Use(limit.NewConcurrency(limit.ConcurrencyOptions{Name: "x", Limit: 1})))
		},
			"GET /x: ErrorStatus[staleBlocks](503): a limit.Concurrency of the route answers 503 itself, so the document cannot state members for it: use a status the handler decides, such as 409 or 422", false},
		{"MediaType that another answer of the route already has", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.OneOf2[bites.Text, bites.Bytes]], bites.MediaType("text/plain"))
		},
			`GET /x: MediaType("text/plain") is given, but an answer of status 200 already has the media type "text/plain" with a schema of its own, which this would replace: give the Bytes, File or Stream answer another media type`, false},
		{"ErrorStatus given one status twice", func(a *bites.App) {
			a.Public().Group("/g").Get(at("/x"), ok[Empty], bites.ErrorStatus[staleBlocks](409), bites.ErrorStatus[staleBlocks](409))
		},
			"GET /g/x: ErrorStatus is given 409 twice: state the members of a status once, on the route", false},
		{"ErrorStatus with a field that is a member of the problem", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[clashingMembers](409)) },
			`GET /x: ErrorStatus[clashingMembers](409): a field of clashingMembers is written as "title", a member the problem body already has (type, title, status, detail, instance, errors, truncated, request_id): give the field another wire name with a json tag`, false},
		{"ErrorStatus for a status the framework answers on the route", func(a *bites.App) {
			a.Public().Post(at("/x"), ok[struct{ Body struct{ N int } }], bites.ErrorStatus[staleBlocks](413))
		},
			"POST /x: ErrorStatus[staleBlocks](413): the framework already answers 413 on this route with a shape of its own, so the document cannot state members for it: use a status the handler decides, such as 409 or 422", false},
		{"ErrorStatus on an Undocumented route", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.ErrorStatus[staleBlocks](409), bites.Undocumented())
		},
			"GET /x: ErrorStatus states answers in the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"MediaType that is not a media type", func(a *bites.App) { here(); a.Public().Get("/x", streamOK, bites.MediaType("ndjson")) },
			`GET /x: MediaType "ndjson" is not a media type: give type/subtype, with no wildcard, as "application/x-ndjson" or "text/csv; charset=utf-8"`, false},
		{"MediaType with a wildcard", func(a *bites.App) { here(); a.Public().Get("/x", streamOK, bites.MediaType("text/*")) },
			`GET /x: MediaType "text/*" is not a media type: give type/subtype, with no wildcard, as "application/x-ndjson" or "text/csv; charset=utf-8"`, false},
		{"MediaType on a JSON route", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.MediaType("text/csv")) },
			"GET /x: MediaType is given, but every answer of the handler has a media type the API document already states (JSON, text or an event stream): MediaType is for a Bytes, File or Stream answer", false},
		{"MediaType on an Undocumented route", func(a *bites.App) {
			here()
			a.Public().Get("/x", streamOK, bites.MediaType("text/csv"), bites.Undocumented())
		},
			"GET /x: MediaType states answers in the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"SendsHeader with a name that is not a header", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.SendsHeader[string]("E Tag", "d")) },
			`GET /x: SendsHeader is given "E Tag", which is not a header name`, false},
		{"SendsHeader with Content-Type", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.SendsHeader[string]("content-type", "d"))
		},
			"GET /x: SendsHeader is given Content-Type, which the media type of the answer states: use MediaType", false},
		{"SendsHeader with Location", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.SendsHeader[string]("Location", "d"))
		},
			"GET /x: SendsHeader is given Location, which the answer's type states: return a Created with Location: route.URL(in), an Accepted with its Location, or a redirect", false},
		{"SendsHeader with no description", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.SendsHeader[int]("X-Total-Count", " "))
		},
			`GET /x: SendsHeader X-Total-Count has no description: say what the header means to a client, as SendsHeader[int]("X-Total-Count", "...")`, false},
		{"SendsHeader with one header twice", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.SendsHeader[string]("ETag", "d"), bites.SendsHeader[string]("etag", "d"))
		},
			"GET /x: SendsHeader is given etag twice: state a header once, on the route", false},
		{"SendsHeader of a type that is not text", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.SendsHeader[[]string]("X-List", "d"))
		},
			"GET /x: SendsHeader[[]string] is given for X-List, but a header value is text and []string cannot be read as text ([]string is a slice; a slice is filled from repeated keys by the section, so its element type is what decodes from text): use a string, a number, a bool or a named type of one", false},
		{"SendsHeader on a WebSocket route", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsOK, bites.SendsHeader[string]("ETag", "d")) },
			"WebSocket /x: SendsHeader states what a handler's answer sends, but a WebSocket route answers 101 with no body, and its messages are the Socket's type", false},
	})
}

// clashingMembers has a field written as "title", which the problem body already has.
type clashingMembers struct{ Title string }

type closedObject struct{ raw []byte }

func (c closedObject) MarshalJSON() ([]byte, error) { return c.raw, nil }

func (closedObject) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "id", Schema: bites.JSONSchema{Type: "string"}}}}
}
