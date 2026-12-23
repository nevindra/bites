package bites_test

import (
	"context"
	"encoding/xml"
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/limit"
	"github.com/nevindra/bites/realtime"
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
	selfPointer      *selfPointer
	selfSlicePointer *[]selfSlicePointer
	SelfPointerOut   struct{ P selfPointer }
)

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
	runRefusals(t, "refusal_codec_test.go", []refusal{
		{"an output field that encodes itself and has no registered schema", func(a *bites.App) { here(); a.Public().Get("/x", out[StampOut]) },
			`GET /x: the output type cannot be written as JSON: StampOut.At: bites_test.stamp encodes itself through its own MarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"an output map of lists that encodes itself and has no registered schema", func(a *bites.App) { here(); a.Public().Get("/x", out[StampsOut]) },
			`GET /x: the output type cannot be written as JSON: StampsOut.By[key][]: bites_test.stamp encodes itself through its own MarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"an output that cannot be written as JSON", func(a *bites.App) { here(); a.Public().Get("/x", chanOut) },
			"GET /x: the output type cannot be written as JSON: chan int: a field of kind chan cannot be encoded", false},
		{"an output member of a pointer type that holds itself", func(a *bites.App) { here(); a.Public().Get("/x", out[SelfPointerOut]) },
			"GET /x: the API description cannot describe the response SelfPointerOut: selfPointer: bites_test.selfPointer is a pointer type that holds itself, so the document cannot describe it: use a struct, a slice or a map type", false},
		{"a pointer type that holds itself through a slice", func(a *bites.App) { here(); a.Public().Get("/x", out[[]selfSlicePointer]) },
			"GET /x: the API description cannot describe the response []bites_test.selfSlicePointer: selfSlicePointer: bites_test.selfSlicePointer is a pointer type that holds itself, so the document cannot describe it: use a struct, a slice or a map type", false},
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
		{"Summary on an Undocumented WebSocket route", func(a *bites.App) {
			here()
			a.Public().WebSocket("/ws", wsOK, bites.Summary("chat"), bites.Undocumented())
		},
			"WebSocket /ws: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"Description on an Undocumented WebSocket route", func(a *bites.App) {
			here()
			a.Public().WebSocket("/ws", wsOK, bites.Description("chat room"), bites.Undocumented())
		},
			"WebSocket /ws: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"OperationID on an Undocumented WebSocket route", func(a *bites.App) {
			here()
			a.Public().WebSocket("/ws", wsOK, bites.OperationID("chatWS"), bites.Undocumented())
		},
			"WebSocket /ws: Summary, Description and OperationID describe an operation of the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"ErrorStatuses on an Undocumented WebSocket route", func(a *bites.App) {
			here()
			a.Public().WebSocket("/ws", wsOK, bites.ErrorStatuses(404), bites.Undocumented())
		},
			"WebSocket /ws: ErrorStatuses states answers in the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"ErrorStatus on an Undocumented WebSocket route", func(a *bites.App) {
			here()
			a.Public().WebSocket("/ws", wsOK, bites.ErrorStatus[staleBlocks](409), bites.Undocumented())
		},
			"WebSocket /ws: ErrorStatus states answers in the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"ErrorStatuses on a Static route", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.ErrorStatuses(404))
		},
			"Static /s: ErrorStatuses states answers in the API document, which leaves static files out: give it to the typed routes instead", false},
		{"ErrorStatus given 401 or 429", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[staleBlocks](429)) },
			"GET /x: ErrorStatus[staleBlocks] is given 429, which the framework answers in a shape of its own (401 and 429 carry headers): use a status the handler decides, such as 400, 409 or 422", false},
		{"ErrorStatus given 401", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorStatus[staleBlocks](401)) },
			"GET /x: ErrorStatus[staleBlocks] is given 401, which the framework answers in a shape of its own (401 and 429 carry headers): use a status the handler decides, such as 400, 409 or 422", false},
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
		{"ErrorStatus(400) with a field written as errors", func(a *bites.App) {
			type clashingErrors struct{ Errors []string }
			here()
			a.Public().Get("/x", ok[Empty], bites.ErrorStatus[clashingErrors](400))
		},
			`GET /x: ErrorStatus[clashingErrors](400): a field of clashingErrors is written as "errors", a member the problem body already has (type, title, status, detail, instance, errors, truncated, request_id): give the field another wire name with a json tag`, false},
		{"ErrorStatus(400) with a field written as truncated", func(a *bites.App) {
			type clashingTruncated struct{ Truncated bool }
			here()
			a.Public().Get("/x", ok[Empty], bites.ErrorStatus[clashingTruncated](400))
		},
			`GET /x: ErrorStatus[clashingTruncated](400): a field of clashingTruncated is written as "truncated", a member the problem body already has (type, title, status, detail, instance, errors, truncated, request_id): give the field another wire name with a json tag`, false},
		{"ErrorStatus for a status the framework answers on the route", func(a *bites.App) {
			a.Public().Post(at("/x"), ok[struct{ Body struct{ N int } }], bites.ErrorStatus[staleBlocks](413))
		},
			"POST /x: ErrorStatus[staleBlocks](413): the framework already answers 413 on this route with a shape of its own, so the document cannot state members for it: use a status the handler decides, such as 409 or 422", false},
		{"ErrorStatus on an Undocumented route", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[Empty], bites.ErrorStatus[staleBlocks](409), bites.Undocumented())
		},
			"GET /x: ErrorStatus states answers in the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"ErrorBody given a status that is not an error", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[oauthBody](302)) },
			"GET /x: ErrorBody[oauthBody] is given 302, which is not an error status: give a status from 400 to 599 the handler answers with that body, as ErrorBody[oauthBody](400)", false},
		{"ErrorBody given one status twice", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[oauthBody](400), bites.ErrorBody[staleBlocks](400))
		}, "GET /x: ErrorBody is given 400 twice: a status has one stated body, so give one ErrorBody for it", false},
		{"ErrorBody given twice in one Defaults", func(a *bites.App) {
			here()
			a.Public().Defaults(bites.ErrorBody[oauthBody](400), bites.ErrorBody[oauthBody](400))
		}, "router (made at refusal_codec_test.go:248): ErrorBody is given 400 twice: a status has one stated body, so give one ErrorBody for it", false},
		{"ErrorBody given a type that cannot be written as JSON", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[chan int](400)) },
			"GET /x: ErrorBody[chan int](400): the type cannot be written as JSON: chan int: a field of kind chan cannot be encoded", false},
		{"ErrorBody given a type with a foreign tag", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[foreignBody](400))
		},
			"GET /x: ErrorBody[foreignBody](400): foreignBody.Error has a binding tag, which bites does not read: an answer's bounds are not checked, and the API document does not state them: drop the tag, or write it as a validate tag if the type is a Body too", false},
		{"ErrorBody given an XML type that cannot be written as XML", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[badXMLBody](400)) },
			`GET /x: ErrorBody[badXMLBody](400): the type cannot be written as XML: badXMLBody.Code has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"Code" (or xml:"code,attr" for an attribute)`, false},
		{"ErrorBody given the answer type", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[bites.Bytes](400))
		},
			"GET /x: ErrorBody[Bytes](400): T is the type the body is written from, and Bytes is the answer a handler returns: give the struct you marshal into the Bytes, as ErrorBody[OAuthError](400)", false},
		{"ErrorBody given a wrapper", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[bites.OK[oauthBody]](400))
		},
			"GET /x: ErrorBody[OK[github.com/nevindra/bites_test.oauthBody]](400): T is the type the body is written from, and OK[github.com/nevindra/bites_test.oauthBody] is the answer a handler returns: give the struct you marshal into the Bytes, as ErrorBody[OAuthError](400)", false},
		{"ErrorBody given an interface", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[any](400)) },
			"GET /x: ErrorBody[interface {}](400): interface {} is an interface, which states no shape: give the concrete type the body is written from", false},
		{"ErrorBody given a type that holds a OneOf", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[[]bites.OneOf2[bites.Text, bites.Bytes]](400))
		}, "GET /x: ErrorBody[[]bites.OneOf2[github.com/nevindra/bites.Text,github.com/nevindra/bites.Bytes]](400): T holds a OneOf2; a OneOf is a handler's return type, not a value written in a body", false},
		{"ErrorBody on a route that returns no Bytes or Stream", func(a *bites.App) { here(); a.Public().Get("/x", ok[Empty], bites.ErrorBody[oauthBody](400)) },
			"GET /x: ErrorBody[oauthBody](400): the handler returns struct {}, which cannot send that body, since only a Bytes or a Stream sets its own status: send it as a bites.Bytes (bites.OneOf2[User, bites.Bytes] keeps a typed success answer), or return an error and state its status with ErrorStatuses or ErrorStatus", false},
		{"ErrorBody on a File route", func(a *bites.App) { here(); a.Public().Get("/x", outOf[bites.File], bites.ErrorBody[oauthBody](400)) },
			"GET /x: ErrorBody[oauthBody](400): the handler returns File, which cannot send that body, since only a Bytes or a Stream sets its own status: send it as a bites.Bytes (bites.OneOf2[User, bites.Bytes] keeps a typed success answer), or return an error and state its status with ErrorStatuses or ErrorStatus", false},
		{"ErrorBody on a method the API document has no name for", func(a *bites.App) {
			here()
			a.Public().Handle("PURGE", "/x", outOf[bites.Bytes], bites.ErrorBody[oauthBody](400))
		}, "PURGE /x: ErrorBody states answers in the API document, which has no PURGE operation and leaves this route out. Drop ErrorBody, or use a method it has: GET, PUT, POST, DELETE, OPTIONS, HEAD, PATCH or TRACE", false},
		{"ErrorBody on a WebSocket route", func(a *bites.App) { here(); a.Public().WebSocket("/ws", wsOK, bites.ErrorBody[oauthBody](400)) },
			"WebSocket /ws: ErrorBody[oauthBody](400): a WebSocket route returns no Bytes or Stream, and refuses a handshake with problem+json: give the option to the route that sends that body", false},
		{"ErrorBody on an Undocumented route", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[bites.Bytes], bites.ErrorBody[oauthBody](400), bites.Undocumented())
		}, "GET /x: ErrorBody states answers in the API document, which Undocumented leaves this route out of: give one or the other", false},
		{"ErrorBody on a Static route", func(a *bites.App) {
			a.Public().Static("/s", at(bites.Static{FS: fstest.MapFS{}}), bites.ErrorBody[oauthBody](400))
		}, "Static /s: ErrorBody states answers in the API document, which leaves static files out: give it to the typed routes instead", false},
		{"ErrorBody on the route that serves the document", func(a *bites.App) {
			a.Public().OpenAPI(at("/openapi.json"), bites.Info{Title: "t", Version: "1"}, bites.ErrorBody[oauthBody](400))
		}, "OpenAPI /openapi.json: an option that states answers (ErrorBody) is not an option of a route the app registers for itself, which is not in the API document and has no Input: it takes Use and UseEach", false},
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

// The bodies of the ErrorBody rows: one that can be stated, and two that cannot.
type (
	oauthBody   struct{ Error string }
	foreignBody struct {
		Error string `binding:"required"`
	}
	badXMLBody struct {
		XMLName xml.Name `xml:"Error"`
		Code    chan int
	}
)

type closedObject struct{ raw []byte }

func (c closedObject) MarshalJSON() ([]byte, error) { return c.raw, nil }

func (closedObject) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "id", Schema: bites.JSONSchema{Type: "string"}}}}
}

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
	runRefusals(t, "refusal_codec_test.go", []refusal{
		{"a WebSocket route with a nil handler", func(a *bites.App) { here(); a.Public().WebSocket[Empty, wsOut, wsMsg]("/x", nil) },
			"WebSocket /x: the handler is nil", false},
		{"a WebSocket route with a path param and no Path section", func(a *bites.App) { here(); a.Public().WebSocket("/x/{id}", wsOK) },
			"WebSocket /x/{id}: the pattern has {id}, but Empty has no field tagged path:\"id\": add one, as ID string `path:\"id\"`", false},
		{"a union message whose field is not an Opt of a struct", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, wsOut, plainVariantFrame]) },
			"WebSocket /x: the Inbox's message type cannot be read from JSON: plainVariantFrame.Say: a field of the union plainVariantFrame is string, but each is an Opt of a struct, the variant whose tag is \"say\"", false},
		{"a union message whose variant has the discriminator as a member", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, clashingFrame, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: typedVariant.Type: the variant typedVariant has a member \"type\", which is the discriminator of clashingFrame: rename the member, or return another name from Discriminator", false},
		{"a union whose every variant is readonly", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, allServerOnlyFrame, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: allServerOnlyFrame: allServerOnlyFrame marks every variant readonly (Join, Ref), so no client could be sent or send any: leave at least one without it", false},
		{"a variant field with a tag other than readonly", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[Empty, ruledVariantFrame, wsMsg]) },
			"WebSocket /x: the Socket's message type cannot be written as JSON: ruledVariantFrame.Ref: a variant of a union takes only validate:\"readonly\": the rules and examples of its values are tags of the variant struct's own fields", false},
		{"a WebSocket route whose Input has a Body", func(a *bites.App) { here(); a.Public().WebSocket("/x", wsHandler[BodyOnGet, wsOut, wsMsg]) },
			"WebSocket /x: BodyOnGet.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:\"name\"); what a client sends after the handshake is a message of the Socket", false},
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
		{"a negative MaxRefusedDrain in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{MaxRefusedDrain: -1}}) },
			"Options.Limits: Limits.MaxRefusedDrain is -1, which is not a limit: a limit cannot be switched off, so give a positive number of bytes, or zero for the default of 256 KiB", false},
		{"a negative UploadRetryAfter in Options.Limits is refused naming the field", func(*bites.App) { here(); bites.New(bites.Options{Limits: bites.Limits{UploadRetryAfter: -1}}) },
			"Options.Limits: Limits.UploadRetryAfter is -1ns, which is not a limit: a limit cannot be switched off, so give a positive duration, or zero for the default of 5 s", false},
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
			`WebSocket /x: AllowOrigins("https://other.example") is not in the app's list (Options.Origins at refusal_codec_test.go:%[2]d): add it there, or give the app no list and list origins per route
	registered at refusal_codec_test.go:%[1]d`, true},
		{"Options.Origins with an origin that is not http or https", func(*bites.App) { here(); bites.New(bites.Options{Origins: []string{"ftp://files.example"}}) },
			`Options.Origins("ftp://files.example") is not a full origin: it must start with http:// or https://`, false},
		{"Options.Origins with an origin that has its scheme's default port", func(*bites.App) {
			here()
			bites.New(bites.Options{Origins: []string{"https://app.example.com:443"}})
		},
			`Options.Origins("https://app.example.com:443") is not a full origin: drop :443, which a browser leaves out of the Origin`, false},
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

// The rows of the refusal table of ADR 0007 for an XML Body and an XML answer (ADR 0120). The
// harness (here, at, the runner and the shared fixtures) is refusal_test.go.

type (
	xNoTag struct {
		XMLName xml.Name `xml:"R"`
		Qty     int
	}
	xOmit struct {
		XMLName xml.Name `xml:"R"`
		Qty     int      `xml:"Qty,omitempty"`
	}
	xInner struct {
		XMLName xml.Name `xml:"R"`
		Raw     string   `xml:",innerxml"`
	}
	xAny struct {
		XMLName xml.Name `xml:"R"`
		Raw     string   `xml:",any"`
	}
	xComment struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:",comment"`
	}
	xCDATA struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:",cdata"`
	}
	xOption struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"C,attrs"`
	}
	xAttrText struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"C,attr,chardata"`
	}
	xNSPath struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"urn:x A>C"`
	}
	xNamedText struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"C,chardata"`
	}
	xAttrPath struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"A>C,attr"`
	}
	xEmptyPath struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"A>>C"`
	}
	xNoName struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:",attr"`
	}
	xIface struct {
		XMLName xml.Name `xml:"R"`
		V       any      `xml:"V"`
	}
	xPtr struct {
		XMLName xml.Name `xml:"R"`
		V       *int     `xml:"V"`
	}
	xMap struct {
		XMLName xml.Name       `xml:"R"`
		M       map[string]int `xml:"M"`
	}
	xJSON struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V" json:"v"`
	}
	xJSONFree struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V"`
	}
	xQueryTag struct {
		XMLName xml.Name `xml:"R"`
		V       int      `query:"v"`
	}
	xEmbedNamedInner struct {
		XMLName xml.Name `xml:"Inner"`
		V       int      `xml:"V"`
	}
	xEmbedNamed struct {
		XMLName xml.Name `xml:"R"`
		xEmbedNamedInner
	}
	xNull struct {
		XMLName xml.Name        `xml:"R"`
		V       bites.Null[int] `xml:"V"`
	}
	xOptOpt struct {
		XMLName xml.Name                   `xml:"R"`
		V       bites.Opt[bites.Null[int]] `xml:"V"`
	}
	xOptList struct {
		XMLName xml.Name            `xml:"R"`
		L       bites.Opt[[]string] `xml:"L"`
	}
	xOptMap struct {
		XMLName xml.Name                  `xml:"R"`
		M       bites.Opt[map[string]int] `xml:"M"`
	}
	xListOpt struct {
		XMLName xml.Name            `xml:"R"`
		L       []bites.Opt[string] `xml:"L"`
	}
	xListMap struct {
		XMLName xml.Name         `xml:"R"`
		L       []map[string]int `xml:"L"`
	}
	xArray struct {
		XMLName xml.Name  `xml:"R"`
		L       [3]string `xml:"L"`
	}
	xAttrStruct struct {
		XMLName xml.Name `xml:"R"`
		A       struct {
			B int `xml:"B"`
		} `xml:"a,attr"`
	}
	xTextStruct struct {
		XMLName xml.Name `xml:"R"`
		A       struct {
			B int `xml:"B"`
		} `xml:",chardata"`
	}
	xFunc struct {
		XMLName xml.Name `xml:"R"`
		F       func()   `xml:"F"`
	}
	xUnexported struct {
		XMLName xml.Name `xml:"R"`
		v       int
	}
	xEmbedPtr struct {
		XMLName xml.Name `xml:"R"`
		*xmlLine
	}
	xNameNoTag struct {
		XMLName xml.Name
		V       int `xml:"V"`
	}
	xNameType struct {
		XMLName string `xml:"R"`
		V       int    `xml:"V"`
	}
	xNameOpts struct {
		XMLName xml.Name `xml:"R,attr"`
		V       int      `xml:"V"`
	}
	xTwice struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"urn:x V"`
	}
	xTwiceAttr struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"v,attr"`
		B       int      `xml:"urn:x v,attr"`
	}
	xAttrElem struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"V,attr"`
	}
	xElemAttr struct {
		XMLName xml.Name `xml:"R"`
		B       int      `xml:"V,attr"`
		A       int      `xml:"V"`
	}
	xTwoText struct {
		XMLName xml.Name `xml:"R"`
		A       string   `xml:",chardata"`
		B       string   `xml:",chardata"`
	}
	xGroupClash struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"V>W"`
	}
	xClashGroup struct {
		XMLName xml.Name `xml:"R"`
		B       int      `xml:"V>W"`
		A       int      `xml:"V"`
	}
	xPrefixed struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:"xml:lang,attr"`
	}
	xBadName struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:"a<b"`
	}
	xXmlnsAttr struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:"xmlns,attr"`
	}
	xXmlnsSpace struct {
		XMLName xml.Name `xml:"http://www.w3.org/2000/xmlns/ R"`
		V       int      `xml:"V"`
	}
	xXmlSpaceElem struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"http://www.w3.org/XML/1998/namespace V"`
	}
	xAttrGroup struct {
		XMLName xml.Name `xml:"R"`
		A       string   `xml:"Items,attr"`
		B       []string `xml:"Items>Item"`
	}
	xDuration struct {
		XMLName xml.Name      `xml:"R"`
		V       time.Duration `xml:"V"`
	}
	xUintptr struct {
		XMLName xml.Name `xml:"R"`
		V       uintptr  `xml:"V"`
	}
	xRec struct {
		XMLName xml.Name `xml:"R"`
		Kids    []xRec   `xml:"R"`
	}
	xNestedName struct {
		XMLName xml.Name `xml:"R"`
		L       xmlEvent `xml:"Other"`
	}
	xDefaults struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V"`
	}
	xRule struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V" validate:"min=a"`
	}
)

// xSub's field ends with the type's own name, which a refusal must not read as the type.
type xSub struct {
	XMLName xml.Name `xml:"R"`
	MyxSub  int
}

type xComplex struct {
	XMLName xml.Name   `xml:"R"`
	C       complex128 `xml:"C"`
}

// xmlTextOnly decodes itself from text and has no way to write itself.
type xmlTextOnly struct{ v string }

func (r *xmlTextOnly) UnmarshalText(b []byte) error { r.v = string(b); return nil }

type xNoMarshal struct {
	XMLName xml.Name    `xml:"R"`
	T       xmlTextOnly `xml:"T"`
}

type (
	XMLSubIn     struct{ Body xSub }
	XMLComplexIn struct{ Body xComplex }
)

func (xDefaults) Defaults() map[string]string { return map[string]string{"V": "1"} }

type (
	XMLNoTagIn     struct{ Body xNoTag }
	XMLOmitIn      struct{ Body xOmit }
	XMLInnerIn     struct{ Body xInner }
	XMLAnyIn       struct{ Body xAny }
	XMLCommentIn   struct{ Body xComment }
	XMLCDATAIn     struct{ Body xCDATA }
	XMLOptionIn    struct{ Body xOption }
	XMLAttrTextIn  struct{ Body xAttrText }
	XMLNSPathIn    struct{ Body xNSPath }
	XMLNamedTextIn struct{ Body xNamedText }
	XMLAttrPathIn  struct{ Body xAttrPath }
	XMLEmptyPathIn struct{ Body xEmptyPath }
	XMLNoNameIn    struct{ Body xNoName }
	XMLIfaceIn     struct{ Body xIface }
	XMLPtrIn       struct{ Body xPtr }
	XMLMapIn       struct{ Body xMap }
	XMLJSONIn      struct{ Body xJSON }
	XMLQueryTagIn  struct{ Body xQueryTag }
	XMLBodyRuleIn  struct {
		Body xJSONFree `validate:"min=1"`
	}
	XMLEmbedNamedIn struct{ Body xEmbedNamed }
	XMLNullIn       struct{ Body xNull }
	XMLOptOptIn     struct{ Body xOptOpt }
	XMLOptListIn    struct{ Body xOptList }
	XMLOptMapIn     struct{ Body xOptMap }
	XMLListOptIn    struct{ Body xListOpt }
	XMLListMapIn    struct{ Body xListMap }
	XMLArrayIn      struct{ Body xArray }
	XMLAttrStructIn struct{ Body xAttrStruct }
	XMLTextStructIn struct{ Body xTextStruct }
	XMLFuncIn       struct{ Body xFunc }
	XMLUnexportedIn struct{ Body xUnexported }
	XMLEmbedPtrIn   struct{ Body xEmbedPtr }
	XMLNameNoTagIn  struct{ Body xNameNoTag }
	XMLNameTypeIn   struct{ Body xNameType }
	XMLNameOptsIn   struct{ Body xNameOpts }
	XMLTwiceIn      struct{ Body xTwice }
	XMLTwiceAttrIn  struct{ Body xTwiceAttr }
	XMLAttrElemIn   struct{ Body xAttrElem }
	XMLElemAttrIn   struct{ Body xElemAttr }
	XMLTwoTextIn    struct{ Body xTwoText }
	XMLGroupClashIn struct{ Body xGroupClash }
	XMLClashGroupIn struct{ Body xClashGroup }
	XMLRecIn        struct{ Body xRec }
	XMLPrefixedIn   struct{ Body xPrefixed }
	XMLBadNameIn    struct{ Body xBadName }
	XMLNSAttrIn     struct{ Body xXmlnsAttr }
	XMLNSSpaceIn    struct{ Body xXmlnsSpace }
	XMLXMLSpaceIn   struct{ Body xXmlSpaceElem }
	XMLAttrGroupIn  struct{ Body xAttrGroup }
	XMLNestedNameIn struct{ Body xNestedName }
	XMLDefaultsIn   struct{ Body xDefaults }
	XMLRuleIn       struct{ Body xRule }
	XMLInJSONIn     struct{ Body struct{ E xmlEvent } }
	XMLListBodyIn   struct{ Body []xmlEvent }
)

func xmlOut[T any](context.Context, Empty) (T, error) {
	var v T
	return v, nil
}

func TestEveryMistakeInAnXMLBodyIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_codec_test.go", []refusal{
		{"an XML member with no xml tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNoTagIn]) },
			`POST /x: XMLNoTagIn.Body.Qty has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"Qty" (or xml:"qty,attr" for an attribute)`, false},
		{"an XML member tagged omitempty", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOmitIn]) },
			`POST /x: XMLOmitIn.Body.Qty is tagged ,omitempty, which bites does not read: a member that may be absent is an Opt[T], left out when it is unset, so drop ,omitempty and make the field Opt[int]`, false},
		{"an XML member tagged innerxml", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLInnerIn]) },
			`POST /x: XMLInnerIn.Body.Raw is tagged ,innerxml, which bites does not read: the raw markup of an element is mixed content no type can check; type its children as members, or take the whole body as Raw[T] or []byte`, false},
		{"an XML member tagged any", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAnyIn]) },
			`POST /x: XMLAnyIn.Body.Raw is tagged ,any, which bites does not read: a member that takes any element is one no type can check; name each element the integration sends with a member of its own`, false},
		{"an XML member tagged comment", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLCommentIn]) },
			`POST /x: XMLCommentIn.Body.C is tagged ,comment, which bites does not read: a comment carries no data; drop the field`, false},
		{"an XML member tagged cdata", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLCDATAIn]) },
			`POST /x: XMLCDATAIn.Body.C is tagged ,cdata, which bites does not read: text in a CDATA section is read as any text is; tag it ,chardata`, false},
		{"an XML tag option bites does not know", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptionIn]) },
			`POST /x: XMLOptionIn.Body.C has the xml tag option "attrs", which bites does not read: a member is xml:"name", xml:"namespace name", xml:"name,attr", xml:",chardata" or xml:"a>b"`, false},
		{"an XML member that is an attribute and the text", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrTextIn]) },
			`POST /x: XMLAttrTextIn.Body.C is tagged both ,attr and ,chardata: a member is an attribute or the element's text, so keep one`, false},
		{"an XML a>b path with a namespace", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNSPathIn]) },
			`POST /x: XMLNSPathIn.Body.C has a namespace and an a>b path, which bites does not read together: give the namespace to a struct of its own for the outer element`, false},
		{"an XML text with a name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNamedTextIn]) },
			`POST /x: XMLNamedTextIn.Body.C is tagged ,chardata with the name "C": the text of an element has no name, so write xml:",chardata"`, false},
		{"an XML attribute with an a>b path", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrPathIn]) },
			`POST /x: XMLAttrPathIn.Body.C is an attribute with an a>b path: an attribute belongs to the element it is on, so give that element a struct of its own`, false},
		{"an XML a>b path with an empty name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLEmptyPathIn]) },
			`POST /x: XMLEmptyPathIn.Body.C has the path "A>>C" with an empty element name: write each name, as xml:"Items>Item"`, false},
		{"an XML tag with no name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNoNameIn]) },
			`POST /x: XMLNoNameIn.Body.C has an xml tag with no name; an XML element is named by its integration, so write xml:"C"`, false},
		{"an interface in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLIfaceIn]) },
			`POST /x: XMLIfaceIn.Body.V is an interface, whose shape no type states: give it the type of the element the integration sends`, false},
		{"a pointer in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLPtrIn]) },
			`POST /x: XMLPtrIn.Body.V is a pointer, which cannot say whether nil meant absent: use Opt[int] for an element that may be absent`, false},
		{"a map in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLMapIn]) },
			`POST /x: XMLMapIn.Body.M is a map, which XML has no form for: use a slice of a struct, with the key as an attribute`, false},
		{"a json tag in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLJSONIn]) },
			`POST /x: XMLJSONIn.Body.V has a json tag inside an XML struct, which reads xml tags only: drop the json tag, or give the JSON shape a type of its own`, false},
		{"a rule on the Body field of an XML struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLBodyRuleIn]) },
			`POST /x: XMLBodyRuleIn.Body: validate:"min=1": min does not fit bites_test.xJSONFree, a struct: min bounds a string's length, a number, or a list's or a map's count: drop it`, false},
		{"a query tag in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLQueryTagIn]) },
			`POST /x: XMLQueryTagIn.Body.V has a query tag, but a member of an XML struct takes its name from xml, not query: write xml:"V", or move the field out of the Body onto the Input`, false},
		{"an embedded struct with an XMLName in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLEmbedNamedIn]) },
			`POST /x: XMLEmbedNamedIn.Body.xEmbedNamedInner is an embedded struct with an XMLName, which would be ignored: the outer struct names the element, so drop XMLName from xEmbedNamedInner, or make it a named field tagged with its element`, false},
		{"a Null in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNullIn]) },
			`POST /x: XMLNullIn.Body.V is a Null, but xsi:nil is not read yet: use Opt[int] for an element that may be absent`, false},
		{"an Opt of a Null in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptOptIn]) },
			`POST /x: XMLOptOptIn.Body.V is an Opt of bites.Null[int]; an XML member is an Opt of a plain value`, false},
		{"an Opt of a list in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptListIn]) },
			`POST /x: XMLOptListIn.Body.L is an Opt of a list; an XML list is its repeated elements and none is an empty list, so drop the Opt (and write validate:"min=1" when one is required)`, false},
		{"an Opt of a map in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptMapIn]) },
			`POST /x: XMLOptMapIn.Body.M is an Opt of map[string]int, which XML has no form for`, false},
		{"a list of Opt in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLListOptIn]) },
			`POST /x: XMLListOptIn.Body.L is a list of bites.Opt[string]; an element that is absent is not sent, so make it a list of the value`, false},
		{"a list of maps in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLListMapIn]) },
			`POST /x: XMLListMapIn.Body.L is a list of map[string]int, which XML has no form for: a list is repeated elements of a scalar or a struct`, false},
		{"an array in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLArrayIn]) },
			`POST /x: XMLArrayIn.Body.L is an array; an XML list is repeated elements of any count, so make it a slice and bound it with validate:"len=3"`, false},
		{"an XML attribute that holds a struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrStructIn]) },
			"POST /x: XMLAttrStructIn.Body.A is struct { B int \"xml:\\\"B\\\"\" } and holds an attribute; an attribute holds one scalar value, so make it a string, a number or a type with UnmarshalText", false},
		{"an XML text that holds a struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTextStructIn]) },
			"POST /x: XMLTextStructIn.Body.A is struct { B int \"xml:\\\"B\\\"\" } and holds the text of an element; the text of an element holds one scalar value, so make it a string, a number or a type with UnmarshalText", false},
		{"a func in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLFuncIn]) },
			`POST /x: XMLFuncIn.Body.F is func(), which XML has no form for`, false},
		{"an unexported member of an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLUnexportedIn]) },
			`POST /x: XMLUnexportedIn.Body.v is unexported, so nothing can fill it: export it, or tag it xml:"-" to leave it off the wire`, false},
		{"an embedded pointer in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLEmbedPtrIn]) },
			`POST /x: XMLEmbedPtrIn.Body.xmlLine is an embedded pointer, which cannot be inlined; embed the struct by value`, false},
		{"an XMLName with no tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNameNoTagIn]) },
			`POST /x: XMLNameNoTagIn.Body.XMLName has no xml tag; the root element is named by its integration, so write xml:"xNameNoTag", or xml:"urn:example xNameNoTag" with its namespace`, false},
		{"an XMLName that is not an xml.Name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNameTypeIn]) },
			`POST /x: XMLNameTypeIn.Body.XMLName is string; XMLName names the element and is an xml.Name, as XMLName xml.Name ` + "`" + `xml:"xNameType"` + "`", false},
		{"an XMLName with options", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNameOptsIn]) },
			`POST /x: XMLNameOptsIn.Body.XMLName is tagged xml:"R,attr"; XMLName takes the element's name and its namespace only, as xml:"urn:example xNameOpts"`, false},
		{"two XML members for one element", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTwiceIn]) },
			`POST /x: XMLTwiceIn.Body.B and XMLTwiceIn.Body.A are both the element "V"`, false},
		{"two XML members for one attribute", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTwiceAttrIn]) },
			`POST /x: XMLTwiceAttrIn.Body.B and XMLTwiceAttrIn.Body.A are both the attribute "v"`, false},
		{"an XML attribute named as an element", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrElemIn]) },
			`POST /x: XMLAttrElemIn.Body.B is the attribute "V" and XMLAttrElemIn.Body.A the element "V"; the API document names a member once, so rename one of them`, false},
		{"an XML element named as an attribute", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLElemAttrIn]) },
			`POST /x: XMLElemAttrIn.Body.A is the element "V" and XMLElemAttrIn.Body.B the attribute "V"; the API document names a member once, so rename one of them`, false},
		{"two XML texts", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTwoTextIn]) },
			`POST /x: XMLTwoTextIn.Body.B and XMLTwoTextIn.Body.A are both tagged ,chardata; an element has one text`, false},
		{"an a>b path through an XML value", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLGroupClashIn]) },
			`POST /x: XMLGroupClashIn.Body.B is tagged with a path through "V", but XMLGroupClashIn.Body.A is the element "V" itself: an element is a value or a group of members, so move XMLGroupClashIn.Body.B into the struct of XMLGroupClashIn.Body.A`, false},
		{"an XML value named as an a>b group", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLClashGroupIn]) },
			`POST /x: XMLClashGroupIn.Body.A is the element "V", but XMLClashGroupIn.Body.B reads elements inside "V" with an a>b path: an element is a value or a group of members, so move them into a struct`, false},
		{"an XML tag with a prefix", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLPrefixedIn]) },
			`POST /x: XMLPrefixedIn.Body.V has the name "xml:lang": a tag takes no prefix, so give the namespace itself, as xml:"http://www.w3.org/XML/1998/namespace lang,attr"`, false},
		{"an XML tag that is not an XML name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLBadNameIn]) },
			`POST /x: XMLBadNameIn.Body.V has the name "a<b", which is not an XML name: it starts with a letter or _ and holds letters, digits, _, - and . only, so write the name the integration's schema gives`, false},
		{"an XML attribute named xmlns", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNSAttrIn]) },
			`POST /x: XMLNSAttrIn.Body.V is the attribute xmlns, which declares a namespace and carries no value: give the namespace in the tag of the XMLName or of the element, as xml:"urn:example Name"`, false},
		{"the namespace of namespace declarations", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNSSpaceIn]) },
			`POST /x: XMLNSSpaceIn.Body.XMLName has the namespace "http://www.w3.org/2000/xmlns/", which is the one of namespace declarations and names nothing a document holds: give the namespace the integration's schema declares, or none`, false},
		{"an XML element in the xml namespace", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLXMLSpaceIn]) },
			`POST /x: XMLXMLSpaceIn.Body.V has the namespace "http://www.w3.org/XML/1998/namespace", which holds only the attributes xml:lang, xml:space, xml:base and xml:id, never an element: tag an attribute with it, or give the element the namespace its schema declares`, false},
		{"an a>b path through an XML attribute", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrGroupIn]) },
			`POST /x: XMLAttrGroupIn.Body.B is tagged with a path through "Items", but XMLAttrGroupIn.Body.A is the attribute "Items"; the API document names a member once, so rename one of them`, false},
		{"a recursive XML type", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLRecIn]) },
			`POST /x: XMLRecIn.Body.Kids[] holds xRec again inside itself; a recursive XML type is not read: give the inner element a type of its own`, false},
		{"a nested XMLName that disagrees with its tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNestedNameIn]) },
			`POST /x: XMLNestedNameIn.Body.L is tagged xml:"Other", but its type xmlEvent names its element "Event" with XMLName: the field's tag names the element, so make the two agree or drop XMLName from xmlEvent`, false},
		{"a rule tag an XML member's type refuses", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLRuleIn]) },
			`POST /x: XMLRuleIn.Body.V: validate:"min=a": min=a is not an integer: write a whole number, as min=10`, false},
		{"an XML member whose name ends with its type's name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLSubIn]) },
			`POST /x: XMLSubIn.Body.MyxSub has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"MyxSub" (or xml:"myxsub,attr" for an attribute)`, false},
		{"an XML member of a kind text cannot hold", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLComplexIn]) },
			`POST /x: XMLComplexIn.Body.C: complex128 (kind complex128) cannot be decoded from text`, false},
		{"an XML struct inside a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLInJSONIn]) },
			`POST /x: XMLInJSONIn.Body.E: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
		{"a list of XML structs as a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLListBodyIn]) },
			`POST /x: XMLListBodyIn.Body[]: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
	})
}

func TestEveryMistakeInAnXMLAnswerIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_codec_test.go", []refusal{
		{"an XML answer member with no xml tag", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xNoTag]) },
			`GET /x: the output type cannot be written as XML: xNoTag.Qty has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"Qty" (or xml:"qty,attr" for an attribute)`, false},
		{"an XML answer member that has no text form", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[bites.OK[xFunc]]) },
			`GET /x: the output type cannot be written as XML: xFunc.F is func(), which XML has no form for`, false},
		{"an XML answer member that reads text but cannot write it", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xNoMarshal]) },
			`GET /x: the output type cannot be written as XML: xNoMarshal.T: bites_test.xmlTextOnly cannot be written as XML text: give it a MarshalText method`, false},
		{"a time.Duration in an XML answer", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xDuration]) },
			`GET /x: the output type cannot be written as XML: xDuration.V: time.Duration is read as an integer of nanoseconds from every source, so ?timeout=30 would be 30ns and 5s would be refused: take an int field named for its unit (TimeoutSeconds int) and convert it in the handler, or a type of your own with UnmarshalText`, false},
		{"a uintptr in an XML answer", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xUintptr]) },
			`GET /x: the output type cannot be written as XML: xUintptr.V: uintptr cannot be written as XML text: give it a MarshalText method`, false},
		{"an XML struct inside a JSON answer", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[[]xmlEvent]) },
			`GET /x: the output type cannot be written as JSON: []bites_test.xmlEvent[]: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
		{"an XML struct as an event", func(a *bites.App) { here(); a.Public().Get("/x", eventsOut[xmlEvent]) },
			`GET /x: the handler returns Events[xmlEvent], whose event type cannot be written as JSON: xmlEvent: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
	})
}

// The omitempty rows (ADR 0041): on a type that says by itself that a value is absent.
type (
	omitPointer struct {
		Note *string `json:",omitempty"`
	}
	omitNamedTime struct {
		At *time.Time `json:"createdAt,omitempty"`
	}
	omitInterface struct {
		Meta any `json:",omitempty"`
	}
	omitOpt struct {
		Nick bites.Opt[string] `json:",omitempty"`
	}
	omitNull struct {
		Due bites.Null[string] `json:"due,omitempty"`
	}
	omitNested struct {
		Items []struct {
			N *int `json:"n,omitempty"`
		}
	}
)

func TestEveryOmitEmptyThatWouldDropAValueIsRefusedWhereItIsWritten(t *testing.T) {
	const what = `is tagged ,omitempty on a *string, so a value written as "", [], {} or null is left out, not only a nil: write json:",omitzero", which leaves out only a nil`
	runRefusals(t, "refusal_codec_test.go", []refusal{
		{"omitempty on a pointer of an answer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[omitPointer]) },
			"GET /x: omitPointer.Note " + what, false},
		{"omitempty on a pointer to a type with IsZero", func(a *bites.App) { here(); a.Public().Get("/x", outOf[omitNamedTime]) },
			`GET /x: omitNamedTime.At is tagged ,omitempty on a *time.Time, so a value written as "", [], {} or null is left out, not only a nil: write json:"createdAt,omitzero", which leaves out a nil and, since *time.Time has an IsZero method, a value that method calls zero`, false},
		{"omitempty on an interface", func(a *bites.App) { here(); a.Public().Get("/x", outOf[omitInterface]) },
			`GET /x: omitInterface.Meta is tagged ,omitempty on an interface, so a value written as "", [], {} or null is left out, not only a nil: write json:",omitzero", which leaves out only a nil`, false},
		{"omitempty on an Opt", func(a *bites.App) { here(); a.Public().Get("/x", outOf[omitOpt]) },
			`GET /x: omitOpt.Nick is tagged ,omitempty on a bites.Opt[string], so one set to a value written as "", [], {} or null is left out like an unset one: drop ,omitempty, since an unset Opt is left out without it`, false},
		{"omitempty on a Null", func(a *bites.App) { here(); a.Public().Get("/x", outOf[omitNull]) },
			`GET /x: omitNull.Due is tagged ,omitempty on a bites.Null[string], so a null is left out, and so is a value written as "", [], {} or null: drop ,omitempty to write the null, or write json:"due,omitzero" to leave out only the null`, false},
		{"omitempty deep inside an answer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[omitNested]) },
			`GET /x: omitNested.Items.N is tagged ,omitempty on a *int, so a value written as "", [], {} or null is left out, not only a nil: write json:"n,omitzero", which leaves out only a nil`, false},
		{"omitempty on a pointer of an event", func(a *bites.App) { here(); a.Public().Get("/x", eventsOut[omitPointer]) },
			"GET /x: omitPointer.Note " + what, false},
		{"omitempty on a pointer of a Socket's message", func(a *bites.App) {
			here()
			a.Public().WebSocket("/x", wsHandler[Empty, omitPointer, wsMsg])
		}, "WebSocket /x: omitPointer.Note " + what, false},
		{"omitempty on a pointer of an ErrorStatus's members", func(a *bites.App) {
			here()
			a.Public().Get("/x", outOf[User], bites.ErrorStatus[omitPointer](409))
		}, "GET /x: ErrorStatus[omitPointer](409): omitPointer.Note " + what, false},
		{"omitempty on a pointer of the message of a Topics", func(*bites.App) {
			here()
			realtime.NewTopics[omitPointer]("room.", refusalBroker{}, realtime.TopicsOptions[omitPointer]{})
		}, `realtime.NewTopics "room.": the message type omitPointer does not read back from a broker what it writes: omitPointer.Note is tagged ,omitempty on a *string, so a value written as "", [], {} or null is not written and reads back as nil: write json:",omitzero", which leaves out only a nil`, false},
	})
}
