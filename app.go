package bites

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"uuid"

	"github.com/nevindra/bites/internal/clock"
	"github.com/nevindra/bites/internal/engine"
	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/idgen"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/openapi"
	"github.com/nevindra/bites/internal/reqctx"
	"github.com/nevindra/bites/internal/router"
	"github.com/nevindra/bites/internal/servehook"
	"github.com/nevindra/bites/internal/sys"
	"github.com/nevindra/bites/internal/testcodec"
	"github.com/nevindra/bites/internal/testlog"
	"github.com/nevindra/bites/internal/wire"
)

// Limits are the limits of ADR 0024 that the app has so far. A zero field takes the default in
// its comment. The per-route ones (MaxBody, BodyTimeout) are also options of a route.
// The WebSocket limits are the last group (ADR 0037, ADR 0039, ADR 0046).
type Limits struct {
	MaxHead      int           // request head, 8 KiB; over it is a 431
	MaxFields    int           // header or Form fields, or members of a Query map, 100; over it is a 431 (413 for a Form, 400 for a map)
	MaxBody      int64         // request body per route, 1 MiB; over it is a 413
	HeadTimeout  time.Duration // time to read a head, 10 s
	BodyTimeout  time.Duration // time to read a body per route, 30 s; over it is a 408
	IdleTimeout  time.Duration // idle keep-alive, 60 s
	WriteTimeout time.Duration // write, 30 s
	MaxConns     int           // connections, 90% of the file descriptor limit
	MaxDepth     int           // JSON nesting, 64; over it is a 400
	// MaxRefusedDrain is the most unread request body bytes the engine drains after an early
	// response or refusal before closing the socket, 256 KiB (matching Go's net/http), so browsers
	// and HTTP clients read a 413 or 401 problem+json answer without hitting a TCP RST. The drain
	// is also time-bounded so a slow client cannot pin a connection.
	MaxRefusedDrain int64

	// HandshakeTimeout is the time a TLS handshake may take, 10 s; over it the connection is
	// closed.
	HandshakeTimeout time.Duration

	// HandlerTimeout is how long a typed route's handler may run, 30 s, for every route that
	// states no Timeout of its own: the request's context is cancelled with
	// context.DeadlineExceeded at the deadline, and a handler that returns an error or nothing
	// after it is answered 503 (a success it returns is kept, as Timeout keeps it). A route that
	// needs longer gives Timeout(d); one with a Body of any kind gets HandlerTimeout plus its
	// BodyTimeout, because the body is read inside the deadline. A Stream or Events is
	// bounded only until it is returned. A WebSocket and the routes the app registers for
	// itself are not under it. The start-up log states it as handler_timeout. The deadline never
	// fires early and fires on time, so bitetest.Clock.Advance(d) reaches it; when several pass
	// close together, one fires at most an eighth of HandlerTimeout late (1 s at the default).
	HandlerTimeout time.Duration

	// MaxMessage is the most bytes of one WebSocket message, reassembled, 64 KiB; over it the
	// socket is closed with 1009. The MaxMessage option sets it for a route.
	MaxMessage int
	// MessageTimeout is the time a WebSocket message that did not arrive whole has to finish,
	// 30 s; over it the socket is closed with 1008.
	MessageTimeout time.Duration
	// ReassemblyBudget is the memory all WebSockets together may hold for messages being
	// assembled, 64 MiB; the socket that would pass it is closed with 1013.
	ReassemblyBudget int64
	// SendQueue is the bytes one WebSocket's send queue holds, 1 MiB; the socket whose queue would
	// pass it is closed with 1008. A single message over it that a Publish on a LocalBroker, or a
	// PublishLocal, would send is a *realtime.PayloadError instead: it reaches no socket or event
	// reader and closes none.
	SendQueue int64
	// SendBudget is the bytes queued to be sent on all WebSockets and event readers together,
	// 64 MiB; a frame that would pass it closes the socket holding the most with 1013,
	// or ends the reader holding it, and is tried again once, and the sender is closed only when
	// it holds the most itself.
	SendBudget int64
	// MaxSocketsPerAddr is the most WebSockets one client address may hold open at once, 64; the
	// upgrade that would pass it is answered 429 before it. The address is Request.ClientAddr (a
	// trusted proxy's forwarded address counts), and an IPv6 address counts as its /64. The count
	// is of this instance alone. To raise it, set a larger value; it cannot be switched off.
	MaxSocketsPerAddr int
	// HeartbeatInterval is how often the server pings a WebSocket, 30 s.
	HeartbeatInterval time.Duration
	// MissedPongs is how many pings in a row may go unanswered before the socket is closed, 2.
	MissedPongs int

	// MaxFieldBytes is the most bytes of one text field of a multipart Form, 64 KiB; over it is a
	// 413 located at the field (ADR 0044).
	MaxFieldBytes int
	// MaxFormBytes is the most bytes of all the text fields of one multipart Form together, 1 MiB;
	// over it is a 413 located at the field that passed it. A multipart Form route's derived MaxBody
	// counts it once for the text.
	MaxFormBytes int
	// UploadMemory is the bytes of multipart Form files all requests of the app keep in memory at once,
	// 32 MiB; a file that would pass it is written to a temporary file instead, with no answer to
	// the client. One request keeps at most 256 KiB of files in memory, fixed in code. Both figures
	// are judgements, not measurements of a workload (ADR 0044).
	UploadMemory int64
	// UploadDir is the directory a multipart Form file too large to keep in memory is written to, as an
	// unlinked temporary file. Empty is os.TempDir(). It must exist and be writable, which New
	// checks; one on tmpfs holds the file in memory, which the start-up log warns about.
	UploadDir string
	// UploadRetryAfter is the Retry-After duration sent on a 503 (code "upload_busy") when an
	// Upload, BodyReader or multipart Form route reaches MaxInFlight, 5 s (rounded up to whole
	// seconds, at least 1 s).
	UploadRetryAfter time.Duration
}

// check panics with a RegistrationError for a negative field (ADR 0024, ADR 0007): zero takes
// the default, and no value switches a limit off, so a -1 read from a config as "unlimited" is
// a mistake to stop at boot, not to replace silently.
func (l Limits) check(where string) {
	neg := func(name string, bad bool, value any, unit, def string) {
		if bad {
			panic(&RegistrationError{msg: fmt.Sprintf("Options.Limits: Limits.%s is %v, which is not a limit: a limit cannot be switched off, so give a positive %s, or zero for the default of %s\n\tregistered at %s", name, value, unit, def, where)})
		}
	}
	neg("MaxHead", l.MaxHead < 0, l.MaxHead, "number of bytes", "8 KiB")
	neg("MaxFields", l.MaxFields < 0, l.MaxFields, "number of fields", "100")
	neg("MaxBody", l.MaxBody < 0, l.MaxBody, "number of bytes", "1 MiB")
	neg("HeadTimeout", l.HeadTimeout < 0, l.HeadTimeout, "duration", "10 s")
	neg("BodyTimeout", l.BodyTimeout < 0, l.BodyTimeout, "duration", "30 s")
	neg("IdleTimeout", l.IdleTimeout < 0, l.IdleTimeout, "duration", "60 s")
	neg("WriteTimeout", l.WriteTimeout < 0, l.WriteTimeout, "duration", "30 s")
	neg("MaxConns", l.MaxConns < 0, l.MaxConns, "number of connections", "90% of the file descriptor limit")
	neg("MaxDepth", l.MaxDepth < 0, l.MaxDepth, "number of levels", "64")
	neg("MaxRefusedDrain", l.MaxRefusedDrain < 0, l.MaxRefusedDrain, "number of bytes", "256 KiB")
	neg("HandshakeTimeout", l.HandshakeTimeout < 0, l.HandshakeTimeout, "duration", "10 s")
	neg("HandlerTimeout", l.HandlerTimeout < 0, l.HandlerTimeout, "duration", "30 s")
	neg("MaxMessage", l.MaxMessage < 0, l.MaxMessage, "number of bytes", "64 KiB")
	neg("MessageTimeout", l.MessageTimeout < 0, l.MessageTimeout, "duration", "30 s")
	neg("ReassemblyBudget", l.ReassemblyBudget < 0, l.ReassemblyBudget, "number of bytes", "64 MiB")
	neg("SendQueue", l.SendQueue < 0, l.SendQueue, "number of bytes", "1 MiB")
	neg("SendBudget", l.SendBudget < 0, l.SendBudget, "number of bytes", "64 MiB")
	neg("MaxSocketsPerAddr", l.MaxSocketsPerAddr < 0, l.MaxSocketsPerAddr, "number of sockets", "64")
	neg("HeartbeatInterval", l.HeartbeatInterval < 0, l.HeartbeatInterval, "duration", "30 s")
	neg("MissedPongs", l.MissedPongs < 0, l.MissedPongs, "number of pongs", "2")
	neg("MaxFieldBytes", l.MaxFieldBytes < 0, l.MaxFieldBytes, "number of bytes", "64 KiB")
	neg("MaxFormBytes", l.MaxFormBytes < 0, l.MaxFormBytes, "number of bytes", "1 MiB")
	neg("UploadMemory", l.UploadMemory < 0, l.UploadMemory, "number of bytes", "32 MiB")
	neg("UploadRetryAfter", l.UploadRetryAfter < 0, l.UploadRetryAfter, "duration", "5 s")
	if l.UploadDir != "" {
		if err := checkUploadDir(l.UploadDir); err != nil {
			panic(&RegistrationError{msg: fmt.Sprintf("Options.Limits: Limits.UploadDir is %q, which cannot hold an upload: %v; it is where a file too large for memory waits while a handler runs, so give a directory that exists and the process can write, or leave it empty for os.TempDir()\n\tregistered at %s", l.UploadDir, err, where)})
		}
	}
}

func (l Limits) withDefaults() Limits {
	d := h1.DefaultLimits()
	if l.MaxHead <= 0 {
		l.MaxHead = d.MaxHead
	}
	if l.MaxFields <= 0 {
		l.MaxFields = d.MaxFields
	}
	if l.MaxBody <= 0 {
		l.MaxBody = engine.DefaultBodyLimit
	}
	if l.BodyTimeout <= 0 {
		l.BodyTimeout = engine.DefaultBodyTimeout
	}
	if l.HeadTimeout <= 0 {
		l.HeadTimeout = 10 * time.Second
	}
	if l.IdleTimeout <= 0 {
		l.IdleTimeout = 60 * time.Second
	}
	if l.WriteTimeout <= 0 {
		l.WriteTimeout = 30 * time.Second
	}
	if l.MaxConns <= 0 {
		l.MaxConns = sys.FileLimit() / 10 * 9
		if l.MaxConns <= 0 {
			l.MaxConns = 10000
		}
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = 64
	}
	if l.MaxRefusedDrain <= 0 {
		l.MaxRefusedDrain = engine.DefaultMaxRefusedDrain
	}
	if l.HandshakeTimeout <= 0 {
		l.HandshakeTimeout = 10 * time.Second
	}
	if l.HandlerTimeout <= 0 {
		l.HandlerTimeout = 30 * time.Second
	}
	if l.MaxFieldBytes <= 0 {
		l.MaxFieldBytes = 64 << 10
	}
	if l.MaxFormBytes <= 0 {
		l.MaxFormBytes = 1 << 20
	}
	if l.UploadMemory <= 0 {
		l.UploadMemory = 32 << 20
	}
	if l.UploadRetryAfter <= 0 {
		l.UploadRetryAfter = 5 * time.Second
	}
	if l.MaxMessage <= 0 {
		l.MaxMessage = 64 << 10
	}
	if l.MessageTimeout <= 0 {
		l.MessageTimeout = 30 * time.Second
	}
	if l.ReassemblyBudget <= 0 {
		l.ReassemblyBudget = 64 << 20
	}
	if l.SendQueue <= 0 {
		l.SendQueue = 1 << 20
	}
	if l.SendBudget <= 0 {
		l.SendBudget = 64 << 20
	}
	if l.MaxSocketsPerAddr <= 0 {
		l.MaxSocketsPerAddr = 64
	}
	if l.HeartbeatInterval <= 0 {
		l.HeartbeatInterval = 30 * time.Second
	}
	if l.MissedPongs <= 0 {
		l.MissedPongs = 2
	}
	return l
}

// Options are the settings of an App (ADR 0026), given to New: everything is set on the
// instance, nothing is global. A zero field is the safe default its comment names, and the
// start-up log states every setting in one "bites: settings" record, whose "custom" attribute
// lists the keys that were given. A value
// that cannot work panics in New with the line of the call.
type Options struct {
	// Logger is where the start-up settings, handler errors and recovered panics go. Nil is
	// slog.Default().
	Logger *slog.Logger

	// Clock is what the app measures its timeouts, its Tasks and bites.Now(ctx) on, so a test
	// moves time instead of waiting for it (ADR 0027). Nil is the real clock.
	Clock Clock

	// Limits are the limits of ADR 0024; a zero field is its default, and a negative one panics,
	// because no limit can be switched off.
	Limits Limits

	// TrustedProxies names the proxies in front of the app (ADR 0025). The zero value trusts no
	// proxy: Request.ClientAddr is the peer's address.
	TrustedProxies TrustedProxies

	// Hosts are the hosts the app serves (ADR 0119): a request whose Host is not one of them is
	// answered 421 Misdirected Request, before any middleware, so a page on another site whose
	// name was made to resolve to this server (DNS rebinding) or a Host chosen to poison the links
	// the app builds is refused. An entry is a name ("api.example.com"), a wildcard over the
	// labels in front of a name, never the name itself ("*.example.com"), an IPv4 address or an
	// IPv6 address in brackets, each with an optional :port that then must match, or an address
	// prefix ("10.0.0.0/8", any port) for callers that use the address, such as a metrics scraper
	// calling the pod's IP. The health paths answer whatever the host, and Observers see a 421.
	// Nil or empty serves every host, and Request.PublicHost then answers the Host the client
	// sent: start-up logs a warning, and a route behind SignedURL is refused at Check, since its
	// links are built from that host. An entry that could never match, or would match every host,
	// panics in New.
	Hosts []string

	// TrustProxyHost acknowledges that a reverse proxy in front of the app validates the Host
	// header before forwarding, so start-up logs hosts as "any (checked by reverse proxy)" at Info
	// instead of warning that Hosts is nil (ADR 0119). False, the default, logs a warning when
	// Hosts is empty. Refused beside a non-empty Hosts list; a route behind SignedURL still needs
	// Hosts so PublicURL cannot build links from an unchecked Host.
	TrustProxyHost bool

	// Health is the liveness and readiness paths (ADR 0052). The zero value serves "/livez" and
	// "/readyz"; Health{Off: true} serves neither.
	Health Health

	// Naming is the one naming policy of the app: the wire names of untagged Body and Form
	// members (ADR 0011). Nil is SnakeCase.
	Naming NamingPolicy

	// Compression turns response compression on with the encoders it lists (ADR 0031, ADR 0061).
	// Nil is off, because the reference workload usually sits behind a balancer that compresses;
	// &Compression{} is gzip for a body of 1 KiB or more.
	Compression *Compression

	// Decompression is the codings every route that reads a JSON, Raw or []byte Body or a
	// urlencoded Form decodes a request body from (Decompress for every route); a route's own
	// Decompress replaces it. Nil, or empty, decodes none: a coded body is a 415.
	Decompression []Decoder

	// Observers are called at the start and the end of every request, Start in the order given
	// and End in reverse (ADR 0051). A nil Observer panics.
	Observers []Observer

	// ErrorMapper turns an error of a type the application does not own, and so cannot give an
	// HTTPError method (pgx.ErrNoRows), into the answer it stands for (ADR 0049); it returns nil
	// for an error it does not know. It is asked only for an error whose chain has no *StatusError
	// and no HasStatus, for every error that is answered: a handler's, a Provider's, a
	// middleware's, a stream's and a WebSocket upgrade's. A mapped 4xx is not logged; a mapped 5xx
	// is, at Error with the original error. A status below 400 or above 599 is a logged 500, and a
	// panic in it is logged and answered as an unmapped error. Nil maps nothing.
	ErrorMapper func(error) *StatusError

	// TraceContext is how W3C trace context is read (ADR 0059). The zero value reads none.
	TraceContext TraceContext

	// Origins are the origins every WebSocket route accepts besides its own host
	// (ADR 0046); a route's AllowOrigins replaces them for it. AnyOrigin accepts every
	// origin, and is refused beside a list. Both zero accept the route's own host only.
	Origins   []string
	AnyOrigin bool

	// WebSocketCompression offers permessage-deflate to every client that asks for it (ADR 0040).
	// Nil is off.
	WebSocketCompression *WebSocketCompression

	// AcceptUnknownQueryKeys makes every route ignore a query key its Input does not name. False,
	// the default, answers a 400 located query.<key> for it (ADR 0042), because an ignored key means a
	// misspelled filter (?knid=government) returns every row and looks exactly like one that worked.
	// A route's RejectUnknownQueryKeys and AcceptUnknownQueryKeys decide for it. Set it for an API
	// whose clients send parameters it did not declare, such as tracking parameters.
	AcceptUnknownQueryKeys bool

	// Types says how a type of another package is read and described: TextFormat for a type with
	// a text form (another package's uuid), JSONSchemaOf for one that writes its own JSON (pgx's
	// pgtype.Timestamptz). A type given twice, or one the core already knows, panics.
	Types []TypeInfo

	// ShutdownGrace is how long the drain may take once the context given to ListenAndServe or
	// Serve is done, the ShutdownDelay and the Components' stops included (ADR 0029). Zero is 25
	// s, under the 30 s Kubernetes waits before it kills; it must be at least twice ShutdownDelay.
	ShutdownGrace time.Duration

	// ShutdownDelay is how long readiness fails and serving goes on, the listener open, before it
	// closes (ADR 0052): a balancer learns of a deploy late. Every answer during it carries
	// Connection: close, so pooled connections retire. Zero is no delay, and a rolling deploy then
	// drops requests; set it to about the balancer's lag behind one (5 s in a generated app).
	ShutdownDelay time.Duration

	// ComponentTimeout is the longest a Component's Migrate, Check or start may take, and a stop
	// called with a context already done (ADR 0079). Zero is 30 s. A Migrate or a Check is
	// waited for 1 s more, so that its own error is the one reported.
	ComponentTimeout time.Duration

	// AuthRealm is the realm of the WWW-Authenticate challenge a 401 carries for a BearerCredential,
	// a BasicCredential, an APIKeyCredential, APIKey or BearerToken. Empty is the title of the
	// app's API document (Router.OpenAPI or App.OpenAPIInfo), and "api" for an app with none. It is
	// a quoted string, so it may not hold a double quote, a backslash or a control character: New
	// panics when it does.
	AuthRealm string

	// WebSocketCloseSpread is the longest window over which the drain spreads the Close 1001 it sends
	// every open WebSocket, so the clients do not all reconnect in the same moment (ADR 0029). Zero
	// is 3 s.
	WebSocketCloseSpread time.Duration

	// NoParking keeps every idle connection on a goroutine of its own (ADR 0005). False, the
	// default, parks a connection idle for 100 ms on the engine's epoll, which takes about 2 KB
	// off every idle connection.
	NoParking bool
}

// TypeInfo is one entry of Options.Types: how a type of another package is read, written and
// described. Make one with TextFormat or JSONSchemaOf; the zero TypeInfo panics in New.
type TypeInfo struct {
	apply func(a *App)
	name  string // for the start-up log
}

// TextFormat registers T, a type from outside this module such as another uuid package's, as
// text with an OpenAPI format (ADR 0042). *T must have UnmarshalText and T or *T MarshalText. The
// type is then read from a path, query, header or cookie field and from a JSON body with its own
// UnmarshalText, written with its own MarshalText, described as `type: string` with the format,
// and a value that does not decode is told the format's sentence ("expected a UUID" for "uuid").
// A type the core already knows (time.Time, the standard library's uuid.UUID, Date, ULID) cannot
// be registered, and neither can a type twice with two formats; New panics, naming this call.
func TextFormat[T any](format string) TypeInfo {
	where := callerWhere()
	t := reflect.TypeFor[T]()
	return TypeInfo{name: "TextFormat[" + typeLabel(t) + "](" + format + ")", apply: func(a *App) {
		if _, ok := a.jsonSchemas[t]; ok {
			panic(&RegistrationError{msg: "TextFormat[" + typeLabel(t) + "]: it is already registered with JSONSchemaOf, and a type is described one way\n\tregistered at " + where})
		}
		if err := checkTextFormat(t, format, a.formats); err != nil {
			panic(&RegistrationError{msg: "TextFormat[" + typeLabel(t) + "]: " + err.Error() + "\n\tregistered at " + where})
		}
		if a.formats == nil {
			a.formats = wire.Formats{}
		}
		a.formats[t] = format
	}}
}

// JSONSchemaOf registers the schema of T, a type that encodes or decodes itself through its own
// JSON methods, such as pgx's pgtype.Timestamptz, which the codec delegates to and the API
// document cannot look inside (ADR 0076). T, or *T, must have MarshalJSON, UnmarshalJSON or the
// json/v2 equivalents; a type with text methods alone is TextFormat's. The schema is then stated
// wherever T appears. Without a registration such a field is refused at Check, because the
// document would say {}. json.RawMessage and jsontext.Value are free-form by name and need none.
// A type of the app's own states its schema by a method instead, func() JSONSchema named
// JSONSchema; a type with the method that is also registered here is refused. Anything wrong
// panics in New, naming this call.
func JSONSchemaOf[T any](s JSONSchema) TypeInfo {
	where := callerWhere()
	t := reflect.TypeFor[T]()
	return TypeInfo{name: "JSONSchemaOf[" + typeLabel(t) + "]", apply: func(a *App) {
		if err := checkJSONSchema(t, s, a); err != nil {
			panic(&RegistrationError{msg: "JSONSchemaOf[" + typeLabel(t) + "]: " + err.Error() + "\n\tregistered at " + where})
		}
		if a.jsonSchemas == nil {
			a.jsonSchemas = wire.JSONSchemas{}
		}
		a.jsonSchemas[t] = s.wire()
	}}
}

// option is one setting of Options applied to the app in New, with the checks it panics for.
type option func(*App)

var builtinJSON = []reflect.Type{reflect.TypeFor[json.RawMessage](), reflect.TypeFor[jsontext.Value]()}

func checkJSONSchema(t reflect.Type, s JSONSchema, a *App) error {
	switch {
	case t.Kind() == reflect.Interface || t.Kind() == reflect.Pointer:
		return errors.New("it is a " + t.Kind().String() + ", and the schema belongs to the type a value has: register the concrete, non-pointer type")
	case slices.Contains(builtinTexts, t):
		return errors.New("the core already reads and describes it with a format of its own")
	case isPresence(t):
		return errors.New("an Opt and a Null are described by the value they hold: register that type, or drop the registration")
	case slices.Contains(builtinJSON, t):
		return errors.New("the core already describes it as free-form JSON, which needs no registration")
	case !jsoncodec.OwnJSON(t):
		return errors.New(typeLabel(t) + " has no JSON method, so it is described by its fields and a registration would hide them: if it has a text form, use TextFormat")
	}
	if err := s.Check(); err != nil {
		return err
	}
	if _, has, err := wire.DeclaredOf(t); err != nil {
		return err
	} else if has {
		return errors.New("it states its schema through a JSONSchema method, and a type is described one way: drop the method, or this registration")
	}
	if _, ok := a.formats[t]; ok {
		return errors.New("it is already registered with TextFormat, and a type is described one way")
	}
	if prev, ok := a.jsonSchemas[t]; ok && !reflect.DeepEqual(prev, s.wire()) {
		return errors.New("it is already registered with a different schema")
	}
	return nil
}

func isPresence(t reflect.Type) bool {
	k, _, _, _ := wire.PresenceOf(t)
	return k != wire.None
}

var (
	textMarshalerType = reflect.TypeFor[interface{ MarshalText() ([]byte, error) }]()
	builtinTexts      = []reflect.Type{reflect.TypeFor[time.Time](), reflect.TypeFor[uuid.UUID](), reflect.TypeFor[Date](), reflect.TypeFor[ULID]()}
)

func checkTextFormat(t reflect.Type, format string, have wire.Formats) error {
	pt := reflect.PointerTo(t)
	switch {
	case format == "":
		return errors.New("the format is empty, which names no format: give the OpenAPI format, such as \"uuid\"")
	case t.Kind() == reflect.Interface || t.Kind() == reflect.Pointer:
		return errors.New("it is a " + t.Kind().String() + ", and the format belongs to the type a value has: register the concrete, non-pointer type")
	case t == reflect.TypeFor[ULID]():
		return errors.New("bites.ULID is read, written and described by the core as format \"ulid\" (ADR 0109): use it as it is, and register only a ULID type of another package")
	case slices.Contains(builtinTexts, t):
		return errors.New("the core already reads and describes it with a format of its own")
	case !pt.Implements(textUnmarshalerType):
		return errors.New("*" + typeLabel(t) + " has no UnmarshalText method, so a request could not be decoded into it")
	case !t.Implements(textMarshalerType) && !pt.Implements(textMarshalerType):
		return errors.New(typeLabel(t) + " has no MarshalText method, so a response would write it as the encoding of its fields and not as a string with this format")
	}
	if prev, ok := have[t]; ok && prev != format {
		return errors.New("it is already registered with the format " + strconv.Quote(prev))
	}
	return nil
}

// App is a set of routes and the server that serves them. Routes are added to a Router from
// app.Public() or app.Require(policy), so a route that states no policy does not compile
// (ADR 0102). Check compiles them all and returns every mistake; ListenAndServe and Serve call it
// and serve until their context is done. The zero value is not usable; call New.
type App struct {
	log          *slog.Logger
	naming       wire.Policy
	formats      wire.Formats         // Options.Types, TextFormat (ADR 0042)
	jsonSchemas  wire.JSONSchemas     // Options.Types, JSONSchemaOf (ADR 0076)
	decoders     []Decoder            // Options.Decompression: the codings a request body may arrive in
	wsDeflate    engine.WSDeflate     // Options.WebSocketCompression: permessage-deflate, off when zero
	memberPlans  sync.Map             // reflect.Type -> *memberPlan: how the members of a status error are written (ADR 0088)
	statedErrors map[statedError]bool // the (status, type) pairs a route states with ErrorStatus[T]
	testPlans    sync.Map             // reflect.Type -> *jsoncodec.Decoder: the plans bitetest reads answers with, nil for a type with none

	acceptUnknownQuery bool // Options.AcceptUnknownQueryKeys
	limits             Limits
	uploads            []uploadRoute // the Upload and multipart Form routes, for the start-up log
	uploadMem          atomic.Int64  // file bytes every multipart Form request holds in memory now (Limits.UploadMemory)
	given              Limits        // what the user set, before the defaults, so the log can say which are theirs
	clk                clock.Clock
	info               reqctx.App // the logger and the clock, as a request's context holds them
	formatless         sync.Map   // reflect.Type -> the first field of it: a uuid type read with no format (noteFormatless)
	custom             map[string]bool
	typesKeyOnce       sync.Once
	typesKeyVal        string // cached canonical fingerprint of formats + jsonSchemas for plan caches
	formatsKeyVal      string // cached canonical fingerprint of formats for jsoncodec caches
	schemasKeyVal      string // cached canonical fingerprint of jsonSchemas for jsoncodec caches

	mu      sync.Mutex
	router  *router.Router[*route]
	methods map[string]bool
	allow   string // for OPTIONS *, built when serving starts
	srv     *engine.Server
	serving bool

	stopped  chan struct{} // closed when Shutdown or Close has returned, which Listen and Serve wait for (ADR 0029)
	stopOnce sync.Once

	api          *openapi.Registry           // the schema generator, made when the first route is described
	routes       []RouteInfo                 // one per route, appended under mu (ADR 0048)
	routeList    atomic.Pointer[[]RouteInfo] // routes as Routes reads it without mu, so a UseEach function may call it
	wires        []*wireRoute                // one record per typed route, for WriteWireTable (ADR 0011)
	sockets      []socketRules               // one record per WebSocket route, for checkSameRules (ADR 0123)
	docs         []*routeDoc                 // one record per typed route, kept at Registration (ADR 0020)
	docTemplates map[string]docShape         // an OpenAPI path shape -> template and where registered
	docRoutes    map[docRouteKey]string
	docAuth      []docScheme      // the security schemes the routes' Providers use, named in order (ADR 0069)
	docOps       map[string]docOp // the operationIds, by what a client generator keeps of them (ADR 0020)
	docInfo      *Info            // set by Router.OpenAPI or OpenAPIInfo
	docPath      string           // where the document is served; empty when OpenAPIInfo gave the Info
	docWhere     string
	docChecked   bool           // document-wide rules (naming, shedding) validated by Check or start
	docOnce      sync.Once      // guards lazy rendering of doc and docErr
	doc          []byte         // the document, rendered once on first request (OpenAPI, OpenAPIDocument, bitetest)
	docErr       error          // any error from rendering doc
	contractOnce sync.Once      // guards lazy building of contractRoot and contractErr for bitetest
	contractRoot map[string]any // in-memory {"components": ...} for per-route bitetest contract checks
	contractApp  []docAnswer    // declaredAnswers(a.mw), computed once for per-route bitetest contract checks
	contractErr  error          // any error from finalizing components for bitetest

	mw         []Middleware // App.Use, outermost first; read at request time (ADR 0048)
	hasRouteMW bool         // true if any route registered route-level middleware (Use)
	// The slab room of a request served through the chain (slabRoom): routeRoom is the largest of
	// any route's, room is the app middleware's plus routeRoom, set when the app starts serving.
	routeRoom, room int
	routeLayers     int       // the most middleware any route has of its own, app middleware not counted
	runs            sync.Pool // *chainRun, for the requests that have middleware or Providers

	provOpts  []RouteOption  // App.Provide and App.UseEach, in order: the enclosing scope of every route (ADR 0023)
	provDefs  []*providerDef // the Providers of App.Provide, for Check's log of a Router's replacement
	pending   []pendingRoute // the routes the Routers recorded, compiled by Check (guarded by mu)
	guards    []*guardDef    // App.Guard, compiled by Check (guarded by mu; ADR 0121)
	checked   atomic.Bool    // Check has begun: a route or a scope added now is refused
	inEach    atomic.Int32   // a UseEach function is running, inside Check: Routes lists what is compiled
	checkMu   sync.Mutex     // one Check at a time
	checkDone bool           // Check has returned (checkMu)
	checkErr  error          // what it returned (checkMu)

	compressBy string      // "Options.Compression" when it was given; "" for none
	compress   Compression // what it was given, its Encoders filled in (ADR 0031, ADR 0061)
	authRealm  string      // Options.AuthRealm; empty makes the realm the API document's title
	noPark     bool        // Options.NoParking

	statics        []*staticRoute // App.Static and Group.Static, prepared when serving starts (ADR 0065)
	proxies        *proxyPolicy   // Options.TrustedProxies (ADR 0025); nil when no proxy is trusted
	fwdWarned      atomic.Bool    // the Warn for a forwarding header from an untrusted peer has been logged
	hosts          *hostPolicy    // Options.Hosts (ADR 0119); nil serves every host
	trustProxyHost bool           // Options.TrustProxyHost: reverse proxy checks Host, so no startup WARN
	seq            atomic.Int64   // counts the Require and Router.Provide calls, so Check knows which came first (ADR 0102)

	origin      *originPolicy // Options.Origins and AnyOrigin: the Origins every WebSocket route allows besides its own host (ADR 0046)
	originWhere string        // where they were given, for the refusals that name the app's list (ADR 0057)
	wsRoutes    int           // the WebSocket routes, for the start-up log
	wsAddrs     wsAddrCount   // the open WebSockets of each client address (ADR 0037)

	obs []Observer // Options.Observers, in order (ADR 0051)

	starting   atomic.Bool          // the Components are starting: only the health paths are answered (ADR 0079); set by start, cleared by beginComponents
	health     health               // Options.Health and ShutdownDelay, and the Components' readiness (ADR 0052)
	drains     drainSet             // the concurrency limiters this app has served a request through, told of Shutdown (ADR 0091)
	limitNames map[string]limitSeen // the limiters given to the app, a group or a route, by kind and name (ADR 0055)

	life  lifecycle     // App.Manage and Options.ComponentTimeout (ADR 0079)
	grace time.Duration // Options.ShutdownGrace, its default filled in (ADR 0029)

	stopMu   sync.Mutex
	stopping bool  // the drain has begun, by a context that ended or a Component that failed
	stopErr  error // why the app stopped, when it was not a context: a Component's failure, or the drain's error

	webSocketCloseSpread time.Duration // Options.WebSocketCloseSpread (ADR 0029); 0 for the engine's default

	errMapper func(error) *StatusError // Options.ErrorMapper (ADR 0049)
	types     []string                 // Options.Types by name, for the start-up log

	traceOn    bool // Options.TraceContext (ADR 0059)
	traceBegin bool // TraceContext.Begin
}

// New returns an App with no routes, set by opts: zero or one Options, two panic. The app serves
// "/livez" and "/readyz" unless Options.Health says otherwise. A setting that cannot work panics,
// naming the line of the call (ADR 0007).
func New(opts ...Options) *App {
	where := callerWhere()
	if len(opts) > 1 {
		panic(&RegistrationError{msg: fmt.Sprintf("New: %d Options are given: give one bites.Options holding every setting\n\tregistered at %s", len(opts), where)})
	}
	var o Options
	if len(opts) == 1 {
		o = opts[0]
	}
	a := &App{
		naming:  wire.SnakeCase,
		custom:  map[string]bool{},
		router:  router.New[*route](),
		methods: map[string]bool{},
		stopped: make(chan struct{}),
	}
	o.apply(a, where)
	if a.log == nil {
		a.log = slog.Default()
	}
	if a.clk == nil {
		a.clk = clock.Real()
	}
	a.info = reqctx.App{Log: a.log, Clock: a.clk, IDs: new(idgen.Gen), Observed: len(a.obs) > 0, Owner: a}
	a.runs.New = newRun(a)
	a.limits.check(where)
	a.given = a.limits
	a.limits = a.limits.withDefaults()
	return a
}

// apply validates and applies o's settings directly to a.
func (o Options) apply(a *App, where string) {
	fail := func(field, format string, args ...any) {
		panic(&RegistrationError{msg: "Options." + field + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where})
	}
	if o.Logger != nil {
		a.log = o.Logger
		a.custom["logger"] = true
	}
	if o.Naming != nil {
		a.naming = normalizeNaming(o.Naming)
		a.custom["naming"] = true
	}
	if o.Clock != nil {
		a.clk = o.Clock
		a.custom["clock"] = true
	}
	if o.Limits != (Limits{}) {
		a.limits = o.Limits
	}
	for i, t := range o.Types {
		if t.apply == nil {
			fail("Types", "Types[%d] is the zero TypeInfo: make each with bites.TextFormat or bites.JSONSchemaOf", i)
		}
		t.apply(a)
		a.types = append(a.types, t.name)
	}
	if o.AcceptUnknownQueryKeys {
		a.acceptUnknownQuery = true
	}
	if o.Compression != nil {
		withCompression(*o.Compression, where)(a)
	}
	if o.AuthRealm != "" {
		if msg := checkRealm(o.AuthRealm); msg != "" {
			fail("AuthRealm", "%s", msg)
		}
		a.authRealm = o.AuthRealm
	}
	if o.NoParking {
		a.noPark = true
	}
	if o.TrustedProxies.given() {
		withTrustedProxies(o.TrustedProxies, where)(a)
	}
	switch {
	case o.TrustProxyHost && len(o.Hosts) > 0:
		fail("TrustProxyHost", "it is true and Hosts lists hosts: TrustProxyHost means the reverse proxy validates Host instead of Options.Hosts; keep one")
	case o.TrustProxyHost:
		a.trustProxyHost = true
	case len(o.Hosts) > 0:
		withHosts(o.Hosts, where)(a)
	}
	withHealth(o.Health, where)(a)
	if o.ShutdownDelay != 0 {
		withShutdownDelay(o.ShutdownDelay, where)(a)
	}
	if len(o.Decompression) > 0 {
		withDecompression(o.Decompression, where)(a)
	}
	if o.WebSocketCompression != nil {
		withWebSocketCompression(*o.WebSocketCompression, where)(a)
	}
	if len(o.Observers) > 0 {
		withObserver(o.Observers, where)(a)
	}
	if o.ErrorMapper != nil {
		a.errMapper = o.ErrorMapper
	}
	if o.TraceContext.On || o.TraceContext.Begin {
		withTraceContext(o.TraceContext, where)(a)
	}
	switch {
	case o.AnyOrigin && len(o.Origins) > 0:
		fail("AnyOrigin", "it is true and Origins lists origins: AnyOrigin lets every site in, so the list would mean nothing; keep one")
	case o.AnyOrigin:
		withAllowAnyOrigin(where)(a)
	case o.Origins != nil:
		withAllowOrigins(o.Origins, where)(a)
	}
	if o.WebSocketCloseSpread != 0 {
		withWebSocketCloseSpread(o.WebSocketCloseSpread, where)(a)
	}
	if o.ComponentTimeout != 0 {
		withComponentTimeout(o.ComponentTimeout, where)(a)
	}
	switch g := o.ShutdownGrace; {
	case g < 0:
		fail("ShutdownGrace", "%v is not a time to shut down in: give a positive duration shorter than the orchestrator's kill timeout, such as 25*time.Second under Kubernetes' 30 s, or zero for that default", g)
	case g > 0 && o.ShutdownDelay > 0 && g/2 < o.ShutdownDelay: // halved, not doubled: twice a huge delay overflows
		fail("ShutdownGrace", "%v is less than twice ShutdownDelay (%v): the delay is bounded by half of the grace, so it would be cut short; give a grace of at least %v plus the time a request needs to finish", g, o.ShutdownDelay, twice(o.ShutdownDelay))
	case g == 0 && o.ShutdownDelay > defaultShutdownGrace/2:
		fail("ShutdownDelay", "%v is more than half of the default ShutdownGrace (%v): the delay is bounded by half of the grace, so it would be cut short; set ShutdownGrace to at least %v plus the time a request needs to finish", o.ShutdownDelay, defaultShutdownGrace, twice(o.ShutdownDelay))
	}
	a.grace = o.ShutdownGrace
	if a.grace == 0 {
		a.grace = defaultShutdownGrace
	} else {
		a.custom["shutdown grace"] = true
	}
}

// defaultShutdownGrace is the ShutdownGrace of an app that gives none.
const defaultShutdownGrace = 25 * time.Second

// twice is 2*d for a message, held at the largest duration.
func twice(d time.Duration) time.Duration { return d + min(d, math.MaxInt64-d) }

func init() {
	servehook.Start = func(app any, ln net.Listener) (func() error, error) {
		a := app.(*App)
		if err := a.Check(); err != nil {
			return nil, err
		}
		select {
		case <-a.stopped:
			ln.Close()
			return nil, ErrServerClosed
		default:
		}
		srv, err := a.bind(ln, false, false)
		if err != nil {
			return nil, err
		}
		return func() error { return a.serveOn(srv, ln, nil, nil) }, nil
	}
	servehook.Started = func(app any) bool {
		a := app.(*App)
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.srv != nil
	}
	servehook.Shutdown = func(app any, ctx context.Context) error { return app.(*App).shutdown(ctx) }
	servehook.Close = func(app any) error { return app.(*App).close() }
	servehook.Clock = func(app any) any { return app.(*App).clk }
	servehook.ByHand = func(app any) {
		a := app.(*App)
		a.mu.Lock()
		a.life.hand = true
		a.mu.Unlock()
	}
	servehook.NotReady = func(app any) []string { return app.(*App).notReady() }
	servehook.Document = func(app any) ([]byte, error) { return app.(*App).contractDocument() }
	servehook.Operation = func(app any, method, path string) (string, bool) { return app.(*App).operation(method, path) }
	servehook.ContractOp = func(app any, method, path string) (map[string]any, map[string]any, bool, error) {
		return app.(*App).contractOp(method, path)
	}
	servehook.DecodeContent = func(app any, coding string, body []byte) ([]byte, bool, error) {
		a := app.(*App)
		const maxTestDecode = 64 << 20
		for _, d := range a.decoders {
			if strings.EqualFold(d.Coding(), coding) {
				out, err := d.Decode(nil, body, maxTestDecode)
				return out, true, err
			}
		}
		for _, e := range a.compress.Encoders {
			if strings.EqualFold(e.Coding(), coding) {
				if d, ok := e.(interface {
					Decode(dst, src []byte, max int64) ([]byte, error)
				}); ok {
					out, err := d.Decode(nil, body, maxTestDecode)
					return out, true, err
				}
			}
		}
		return nil, false, nil
	}
	servehook.HeadLength = func(stream any, n int64) any {
		s := stream.(Stream)
		s.sized, s.length = true, n
		return s
	}
	servehook.NoDefaultTimeout = func() any {
		return RouteOption(func(c *routeConfig) { c.noDefaultTimeout = true })
	}
	testcodec.Encode = func(app any, v any) ([]byte, error) {
		a := app.(*App)
		rv := reflect.ValueOf(v)
		if !rv.IsValid() {
			return []byte("null"), nil
		}
		e, err := jsoncodec.CompileEncoder(rv.Type(), jsoncodec.Options{Names: a.naming, Formats: a.formats, JSONSchemas: a.jsonSchemas})
		if err != nil {
			return nil, err
		}
		p := reflect.New(rv.Type())
		p.Elem().Set(rv)
		return e.Append(nil, p.UnsafePointer())
	}
	testcodec.Decode = func(app any, b []byte, v any) (bool, error) {
		a := app.(*App)
		rv := reflect.ValueOf(v)
		if rv.Kind() != reflect.Pointer || rv.IsNil() {
			return false, nil
		}
		t := rv.Type().Elem()
		var dec *jsoncodec.Decoder
		if c, ok := a.testPlans.Load(t); ok {
			dec, _ = c.(*jsoncodec.Decoder)
		} else {
			// An answer is not a request: a member the type has no field for is skipped, and a
			// member the answer left out is the zero value, as a client's own types read it.
			dec, _ = jsoncodec.CompileDecoder(t, jsoncodec.Options{Names: a.naming, Formats: a.formats, JSONSchemas: a.jsonSchemas, AllowUnknown: true, Undescribed: true})
			a.testPlans.Store(t, dec) // a nil plan is kept too: the type has none
		}
		if dec == nil {
			return false, nil
		}
		return true, decodePayload(dec, bytes.Clone(b), rv.UnsafePointer())
	}
	testlog.Set = func(app any, l *slog.Logger) bool {
		a := app.(*App)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.custom["logger"] || a.srv != nil {
			return false
		}
		a.log = l
		a.info.Log = l
		return true
	}
}

// Now is the time on the clock of the app that ctx's request belongs to (the one Options.Clock gave,
// else the real one), so a Provider, a middleware or a handler that checks a time against the
// request (a session's absolute lifetime, a token's expiry) moves with the clock a test moves. It
// works on a context derived from the request's and on one kept after the request ended. On the
// context a Component's Run, Check or Migrate is given, it is the app's clock too. On any other
// context, or a nil one, it is time.Now().
func Now(ctx context.Context) time.Time {
	if clk := ctxClock(ctx); clk != nil {
		return clk.Now()
	}
	return time.Now()
}

// ctxClock is the clock of ctx's app, or nil when ctx is not a request's.
func ctxClock(ctx context.Context) Clock {
	if ctx == nil {
		return nil
	}
	if c := reqctx.Of(ctx); c != nil {
		return c.Clock()
	}
	if a := serviceApp(ctx); a != nil {
		return a.Clock
	}
	return nil
}

// route is one entry of the route table: the closure the generic registration made, which
// already holds the compiled plans of its Input and Output (ADR 0007).
type route struct {
	serve   func(a *App, ex *engine.Exchange, ps *router.Params, ctx context.Context, req *Request)
	mw      []Middleware                    // the groups' then the route's own, outermost first
	chain   bool                            // it has middleware or Providers, so it is served through the chain
	room    int                             // the slab room its middleware write into (slabRoom), when no app middleware runs
	pattern string                          // the path pattern with its group's prefix, for Outcome.Route (ADR 0051)
	origins *[len(stdMethods)]reqctx.Origin // the pattern with each standard method, what a request's Ctx points at (newRoute)

	maxBody     int64         // the body limit and the time to read it, which bites/idempotency reads the body with (ADR 0090)
	bodyTimeout time.Duration //

	// due is the default handler deadline in milliseconds (Limits.HandlerTimeout,
	// timeout.go), 0 for a route that states its own Timeout or has none; dueD is it as a duration.
	due  uint32
	dueD time.Duration
	doc  *routeDoc // the route's OpenAPI record for per-route bitetest contract checks; nil if undocumented

	// steps are the Providers and policies of serve, nil for none, which a probe of the route runs
	// without the rest of serve (probeRoute).
	steps []provStep
}

// newRoute returns a route of pattern with its origins made.
func newRoute(pattern string) *route {
	rt := &route{pattern: pattern, origins: new([len(stdMethods)]reqctx.Origin)}
	for i, m := range stdMethods {
		rt.origins[i] = reqctx.Origin{Method: m, Route: pattern}
	}
	return rt
}

// stdMethods are the methods internMethod answers with a constant, in the order of the origins
// tables.
var stdMethods = [...]string{"GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH"}

// unrouted is the Origin of a request not matched to a route yet, by standard method.
var unrouted = func() (o [len(stdMethods)]reqctx.Origin) {
	for i, m := range stdMethods {
		o[i].Method = m
	}
	return o
}()

// methodIndexOf is methodIndex of a method as the parser holds it, with no string made. Keep the
// two switches the same.
func methodIndexOf(m []byte) int {
	switch string(m) {
	case "GET":
		return 0
	case "HEAD":
		return 1
	case "POST":
		return 2
	case "PUT":
		return 3
	case "DELETE":
		return 4
	case "CONNECT":
		return 5
	case "OPTIONS":
		return 6
	case "TRACE":
		return 7
	case "PATCH":
		return 8
	}
	return -1
}

func methodIndex(m string) int {
	switch m {
	case "GET":
		return 0
	case "HEAD":
		return 1
	case "POST":
		return 2
	case "PUT":
		return 3
	case "DELETE":
		return 4
	case "CONNECT":
		return 5
	case "OPTIONS":
		return 6
	case "TRACE":
		return 7
	case "PATCH":
		return 8
	}
	return -1
}

// originFor is the Origin of a request with method matched to rt, or to no route when rt is nil.
// A method outside stdMethods (an extension method, rare) gets one of its own.
func (rt *route) originFor(method string) *reqctx.Origin {
	i := methodIndex(method)
	switch {
	case rt == nil && i >= 0:
		return &unrouted[i]
	case rt == nil:
		return &reqctx.Origin{Method: method}
	case i >= 0:
		return &rt.origins[i]
	}
	return &reqctx.Origin{Method: method, Route: rt.pattern}
}

// originOf is originFor of a method as the parser holds it: one switch on the bytes, and a string
// made only for an extension method.
func (rt *route) originOf(method []byte) *reqctx.Origin {
	i := methodIndexOf(method)
	switch {
	case rt == nil && i >= 0:
		return &unrouted[i]
	case rt == nil:
		return &reqctx.Origin{Method: string(method)}
	case i >= 0:
		return &rt.origins[i]
	}
	return &reqctx.Origin{Method: string(method), Route: rt.pattern}
}

// handler adapts the App to the engine without putting an internal type on App's method set.
type handler struct{ a *App }

// Serve is the engine's entry for every request, in the order of ADR 0048: the app's middleware,
// the match (404, 405 and 400 for a bad path are answered here), the group and route middleware,
// then the route's closure decodes the Input and calls the handler. A request with no middleware
// at all takes the first branch of each choice and allocates nothing for it.
func (h handler) Serve(ex *engine.Exchange) {
	a := h.a
	head := ex.Head()
	if a.starting.Load() { // one atomic load while the Components start, and a false one after (ADR 0079)
		a.answerStarting(ex, head.Method, head.Path)
		return
	}
	if a.health.on && a.answerHealth(ex, head.Method, head.Path) {
		return
	}
	if a.hosts != nil {
		if detail, refused := a.hosts.misdirected(head); refused {
			if len(a.obs) > 0 {
				a.serveChain(ex, nil, nil, detail)
			} else {
				problem(ex, 421, detail)
			}
			return
		}
	}
	if head.Asterisk {
		r := ex.Respond(204)
		r.Header("Allow", a.allow)
		return
	}
	if len(a.mw) > 0 || len(a.obs) > 0 {
		a.serveChain(ex, nil, nil, "")
		return
	}
	var ps router.Params
	rt, res, allow := a.router.Lookup(head.Method, head.Path, &ps)
	if res != router.Found {
		a.unmatched(ex, res, allow)
		return
	}
	if !rt.chain {
		if a.traceOn {
			a.beginTrace(ex)
		}
		rc := ex.Context()
		rc.SetRequest(&a.info, rt.originOf(head.Method))
		if rt.due == 0 {
			rt.serve(a, ex, noescape(&ps), rc, nil)
			return
		}
		ex.SetDue(rt.due)
		rt.serve(a, ex, noescape(&ps), rc, nil)
		a.endDueDirect(ex, rt)
		return
	}
	a.serveChain(ex, rt, &ps, "")
}

// unmatched answers a request the router did not find a route for.
func (a *App) unmatched(ex *engine.Exchange, res router.Result, allow string) {
	switch res {
	case router.MethodNotAllowed:
		problem(ex, 405, "").Header("Allow", allow)
	case router.BadPath:
		problem(ex, 400, "the path is not normalised")
	default:
		problem(ex, 404, "")
	}
}

// Use adds app middleware (ADR 0048): it runs before the route is matched, so it sees every
// request including a 404, a 405 and a CORS preflight, but not a health path or the 421 of a host
// Options.Hosts does not list (ADR 0119). Calls add to the end of the chain, so the
// first one given is outermost, wherever the call sits among the routes: it is read when a
// request arrives, so a late call cannot skip a route. A nil middleware panics, and so do one
// whose MiddlewareInfo says NotOnApp (bites/idempotency), one whose MiddlewareInfo cannot be kept,
// and a call after Check.
func (a *App) Use(mw ...Middleware) {
	where := callerWhere()
	a.mustBeMade("Use", where)
	for i, m := range mw {
		d, err := checkMiddleware(m, i+1)
		if err != nil {
			panic(&RegistrationError{msg: "app: Use: " + err.Error() + "\n\tregistered at " + where})
		}
		if why := d.misplaced(true); why != "" {
			panic(&RegistrationError{msg: "app: Use: middleware " + strconv.Itoa(i+1) + " is " + why + "\n\tregistered at " + where})
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: "app: Use is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	if err := a.bindMiddleware(mw, where); err != nil {
		panic(&RegistrationError{msg: "app: Use: " + err.Error() + "\n\tregistered at " + where})
	}
	a.mw = append(a.mw, mw...)
}

// counted wraps a UseEach function so that Routes, called from it, knows Check is running on its
// goroutine and lists the routes compiled so far instead of waiting for Check to end.
func (a *App) counted(build func(RouteInfo) (Middleware, error)) func(RouteInfo) (Middleware, error) {
	if build == nil {
		return nil
	}
	return func(ri RouteInfo) (Middleware, error) {
		return a.runUseEach(build, ri)
	}
}

// runUseEach is a non-inlined frame so Routes can distinguish a re-entrant call from inside a
// UseEach callback on the same goroutine from a concurrent call on another goroutine.
//
//go:noinline
func (a *App) runUseEach(build func(RouteInfo) (Middleware, error), ri RouteInfo) (Middleware, error) {
	a.inEach.Add(1)
	defer a.inEach.Add(-1)
	return build(ri)
}

// calledFromUseEach reports whether the current goroutine is executing inside (*App).runUseEach.
func calledFromUseEach() bool {
	var pcs [64]uintptr
	for skip := 2; ; {
		n := runtime.Callers(skip, pcs[:])
		if n == 0 {
			return false
		}
		frames := runtime.CallersFrames(pcs[:n])
		for {
			f, more := frames.Next()
			if strings.HasSuffix(f.Function, ".(*App).runUseEach") {
				return true
			}
			if !more {
				break
			}
		}
		if n < len(pcs) {
			return false
		}
		skip += n
	}
}

// UseEach adds a function that builds a middleware from each route's RouteInfo, for every route of
// the app (ADR 0048): build is called once for each, when Check compiles the route, whether the
// route was added before or after this call. The Middleware it returns runs inside every Use
// middleware of the route, next to the handler; a nil Middleware means none for this route; an
// error refuses the route, which Check returns. A nil function panics. build runs with the
// Registration lock held, so it must not register anything.
func (a *App) UseEach(build func(r RouteInfo) (Middleware, error)) {
	where := callerWhere()
	a.mustBeMade("UseEach", where)
	opt := useEachOption(a.counted(build), where)
	var scratch routeConfig
	if err := applyOptions(&scratch, []RouteOption{opt}); err != nil {
		panic(registrationFailure("app", err, where))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.checked.Load() {
		panic(&RegistrationError{msg: "app: UseEach is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New\n\tregistered at " + where})
	}
	a.provOpts = append(a.provOpts[:len(a.provOpts):len(a.provOpts)], opt)
}

// start freezes the route table and builds the server, once. After it, adding a route panics
// (ADR 0048).
func (a *App) start() *engine.Server {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.srv != nil {
		return a.srv
	}
	a.router.Freeze()
	a.serving = true
	a.starting.Store(len(a.life.services) > 0)
	a.room = slabRoom(a.mw) + a.routeRoom
	for _, st := range a.statics {
		st.prepare(a)
	}
	a.buildDocument()
	ms := make([]string, 0, len(a.methods)+2)
	for m := range a.methods {
		ms = append(ms, m)
	}
	if a.methods["GET"] && !a.methods["HEAD"] {
		ms = append(ms, "HEAD")
	}
	if !a.methods["OPTIONS"] {
		ms = append(ms, "OPTIONS")
	}
	slices.Sort(ms)
	a.allow = strings.Join(ms, ", ")
	a.srv = engine.New(handler{a}, engine.Options{
		Limits:           h1.Limits{MaxHead: a.limits.MaxHead, MaxFields: a.limits.MaxFields},
		HeadTimeout:      a.limits.HeadTimeout,
		IdleTimeout:      a.limits.IdleTimeout,
		WriteTimeout:     a.limits.WriteTimeout,
		HandshakeTimeout: a.limits.HandshakeTimeout,
		MaxRefusedDrain:  a.limits.MaxRefusedDrain,
		MaxConns:         a.limits.MaxConns,
		Clock:            a.clk,
		Logger:           a.log,
		Compress:         a.compressConfig(),
		NoPark:           a.noPark,
		DueTick:          a.dueTick(),
		WS: engine.WSConfig{
			MessageTimeout:    a.limits.MessageTimeout,
			HeartbeatInterval: a.limits.HeartbeatInterval,
			MissedPongs:       a.limits.MissedPongs,
			GoAwaySpread:      a.webSocketCloseSpread,
			ReassemblyBudget:  a.limits.ReassemblyBudget,
			SendQueue:         a.limits.SendQueue,
			SendBudget:        a.limits.SendBudget,
			Deflate:           a.wsDeflate,
		},
	})
	a.info.Epoch = a.srv.Epoch()
	a.logSettings()
	return a.srv
}

// logSettings writes the settings in force as one record, "bites: settings", with an attribute for
// each and "custom" listing the keys the application set (ADR 0026). Every limit of ADR 0024 that
// the app has is in it, each judged on its own: a limit is custom when the user gave it a value,
// even if another limit was left at its default. An application that builds an App in each test
// reads its own failure under one such record, not one for every setting.
func (a *App) logSettings() {
	l, g := a.limits, a.given
	attrs := make([]slog.Attr, 0, 48)
	custom := []string{} // not nil, so a JSON log says [] and not null
	log := func(key string, value any, isCustom bool) {
		attrs = append(attrs, slog.Any(key, value))
		if isCustom {
			custom = append(custom, key)
		}
	}
	naming := "snake_case"
	if a.custom["naming"] {
		naming = "given"
	}
	log("naming", naming, a.custom["naming"])
	log("max_head_bytes", l.MaxHead, g.MaxHead > 0)
	log("max_header_fields", l.MaxFields, g.MaxFields > 0)
	log("max_body_bytes", l.MaxBody, g.MaxBody > 0)
	log("head_timeout", l.HeadTimeout, g.HeadTimeout > 0)
	log("body_timeout", l.BodyTimeout, g.BodyTimeout > 0)
	log("idle_timeout", l.IdleTimeout, g.IdleTimeout > 0)
	log("write_timeout", l.WriteTimeout, g.WriteTimeout > 0)
	log("tls_handshake_timeout", l.HandshakeTimeout, g.HandshakeTimeout > 0)
	log("handler_timeout", l.HandlerTimeout, g.HandlerTimeout > 0)
	log("max_connections", l.MaxConns, g.MaxConns > 0)
	log("json_depth", l.MaxDepth, g.MaxDepth > 0)
	log("max_refused_drain_bytes", l.MaxRefusedDrain, g.MaxRefusedDrain > 0)
	log("errors_listed_in_a_400", maxErrors, false)
	a.formatless.Range(func(k, v any) bool {
		t := k.(reflect.Type)
		if t.Name() == "ULID" {
			a.log.Info("bites: a ULID type of another package is read as text with no format: a value that does not decode is told \"expected a valid value\" and the API document says type string; use bites.ULID, which is read, written and described by the core (ADR 0109), or give the app Options{Types: []bites.TypeInfo{bites.TextFormat["+t.String()+"](\"ulid\")}} to keep this type", "type", t.PkgPath()+"."+t.Name(), "first", v.(string))
			return true
		}
		a.log.Info("bites: a uuid type is read as text with no format: a value that does not decode is told \"expected a valid value\" and the API document says type string; give the app bites.Options{Types: []bites.TypeInfo{bites.TextFormat["+t.String()+"](\"uuid\")}} for \"expected a UUID\" and format: uuid", "type", t.PkgPath()+"."+t.Name(), "first", v.(string))
		return true
	})
	if len(a.life.services) > 0 {
		names := make([]string, len(a.life.services))
		for i, e := range a.life.services {
			names[i] = e.Name
		}
		log("components", strings.Join(names, ", "), true)
		log("component_timeout", a.life.wait(), a.custom["component timeout"])
	}
	log("shutdown_grace", a.grace, a.custom["shutdown grace"])
	if h := &a.health; h.on {
		log("health_paths", h.live+", "+h.ready+" (public)", a.custom["health"])
	} else {
		log("health_paths", "off", true)
	}
	if a.hosts != nil {
		log("hosts", a.hosts.list+" (any other is a 421)", true)
	} else if a.trustProxyHost {
		log("hosts", "any (checked by reverse proxy)", true)
	} else {
		log("hosts", "any", false)
		a.log.Warn("bites: Options.Hosts is nil, so any Host is served and Request.PublicHost answers the Host the client sent: a link built from it (a password-reset mail, a Location) can name a host the client chose; set Options.Hosts to the hosts this app answers on, and do so behind a proxy that checks Host too, since the app is then still the last place a wrong Host can be refused; or, behind a proxy that validates Host, set Options.TrustProxyHost")
	}
	a.logGiven(log)
	parking := "on"
	if a.noPark {
		parking = "off"
	}
	log("idle_connections_park", parking, a.noPark)
	unknownQuery := "rejected"
	if a.acceptUnknownQuery {
		unknownQuery = "ignored"
	}
	log("unknown_query_keys", unknownQuery, a.acceptUnknownQuery)
	if p := a.proxies; p != nil {
		log("trusted_proxies", fmt.Sprintf("%v, unix sockets %v, header %s, forwarded host %v, forwarded prefix %v", p.prefixes, p.unix, p.header, p.host, p.prefix), true)
	} else {
		log("trusted_proxies", "none", false)
	}
	if a.compressBy != "" {
		log("compression", a.codings(), true)
		log("compression_min_size_bytes", max(a.compress.MinSize, engine.CompressDefaultMinSize), a.compress.MinSize > 0)
	}
	if a.wsRoutes > 0 {
		log("websocket_max_message_bytes", l.MaxMessage, g.MaxMessage > 0)
		log("websocket_message_timeout", l.MessageTimeout, g.MessageTimeout > 0)
		log("websocket_reassembly_budget_bytes", l.ReassemblyBudget, g.ReassemblyBudget > 0)
		log("websocket_send_queue_bytes", l.SendQueue, g.SendQueue > 0)
		log("websocket_send_budget_bytes", l.SendBudget, g.SendBudget > 0)
		log("websocket_sockets_per_client_address", l.MaxSocketsPerAddr, g.MaxSocketsPerAddr > 0)
		log("websocket_heartbeat_interval", l.HeartbeatInterval, g.HeartbeatInterval > 0)
		log("websocket_missed_pongs_before_close", l.MissedPongs, g.MissedPongs > 0)
		spread := 3 * time.Second
		if a.webSocketCloseSpread > 0 {
			spread = a.webSocketCloseSpread
		}
		log("websocket_shutdown_close_spread_at_most", spread, a.webSocketCloseSpread > 0)
	}
	hasInFlight := g.UploadRetryAfter > 0
	var tmpfs bool
	var uploadDir string
	var routes []slog.Attr
	for _, u := range a.uploads {
		var route []slog.Attr
		set := func(key string, value any, isCustom bool) {
			route = append(route, slog.Any(key, value))
			if isCustom {
				custom = append(custom, "routes."+u.label+"."+key)
			}
		}
		if u.plain {
			set("max_body_bytes", u.maxBody, true)
			set("body_timeout", u.timeout, false)
			set("body_timeout_derived_from", "max_body_bytes", false)
		} else {
			set("max_body_bytes", u.maxBody, !u.derived)
			if u.derived {
				set("max_body_bytes_derived_from", "the Form's MaxSize, MaxFormBytes and MaxParts", false)
			}
			set("body_timeout", u.timeout, u.timeoutExplicit)
			if u.maxInFlight > 0 {
				hasInFlight = true
				set("in_flight", u.maxInFlight, true)
			} else {
				set("in_flight", "unlimited", false)
			}
			if u.multipart {
				worst := fmt.Sprintf("%d bytes of disk and %d bytes of memory for each request in flight", u.maxBody, uploadRequestMemory)
				if u.maxInFlight > 0 {
					worst = fmt.Sprintf("%s of disk and %s of memory (%d in flight)", bytesInFlight(u.maxBody, u.maxInFlight), bytesInFlight(uploadRequestMemory, u.maxInFlight), u.maxInFlight)
				} else if _, mem := a.uploadDirIsMemory(); mem {
					worst = "unbounded: the upload directory is on tmpfs, so a file written to it is memory, and the route has no MaxInFlight"
				}
				set("worst_case", worst, false)
			}
		}
		routes = append(routes, slog.Attr{Key: u.label, Value: slog.GroupValue(route...)})
	}
	if len(routes) > 0 {
		attrs = append(attrs, slog.Attr{Key: "routes", Value: slog.GroupValue(routes...)})
	}
	if hasInFlight {
		log("upload_retry_after", l.UploadRetryAfter, g.UploadRetryAfter > 0)
	}
	if a.multiparts() {
		log("upload_files_in_memory_bytes", l.UploadMemory, g.UploadMemory > 0)
		log("upload_field_bytes", l.MaxFieldBytes, g.MaxFieldBytes > 0)
		log("upload_text_bytes", l.MaxFormBytes, g.MaxFormBytes > 0)
		dir, mem := a.uploadDirIsMemory()
		log("upload_directory", dir, g.UploadDir != "")
		tmpfs, uploadDir = mem, dir
	}
	a.log.LogAttrs(context.Background(), slog.LevelInfo, "bites: settings", append(attrs, slog.Any("custom", custom))...)
	if tmpfs {
		a.log.Warn("bites: the upload directory is on tmpfs, so a file written there is held in memory and the limit on memory does not bound it; set Limits.UploadDir to a directory on disk", "dir", uploadDir)
	}
}

// bytesInFlight is each bytes for each of n requests, n above zero: their product, or the two
// numbers when an int64 does not hold it, as with a MaxBody of math.MaxInt64.
func bytesInFlight(each int64, n int) string {
	if each > math.MaxInt64/int64(n) {
		return fmt.Sprintf("%d x %d bytes", n, each)
	}
	return fmt.Sprintf("%d bytes", each*int64(n))
}

// logGiven states the settings that have a value only when Options gave one (ADR 0026), so what
// changes how the app answers, AnyOrigin above all, is in the log of the process that runs it.
func (a *App) logGiven(log func(key string, value any, isCustom bool)) {
	if a.health.delay > 0 {
		log("shutdown_delay", a.health.delay, true)
	}
	if p := a.origin; p != nil {
		if p.any {
			log("origins", "any", true)
		} else {
			log("origins", strings.Join(p.list, ", "), true)
		}
	}
	if len(a.decoders) > 0 {
		codings := make([]string, len(a.decoders))
		for i, d := range a.decoders {
			codings[i] = d.Coding()
		}
		log("decompression", strings.Join(codings, ", "), true)
	}
	if a.wsDeflate.On {
		log("websocket_compression_min_size_bytes", a.wsDeflate.MinSize, true)
	}
	if a.traceOn {
		value := "on"
		if a.traceBegin {
			value = "on, and begins a trace for a request with none"
		}
		log("trace_context", value, true)
	}
	if len(a.obs) > 0 {
		names := make([]string, len(a.obs))
		for i, o := range a.obs {
			names[i] = fmt.Sprintf("%T", o)
		}
		log("observers", strings.Join(names, ", "), true)
	}
	if a.errMapper != nil {
		log("error_mapper", "given", true)
	}
	if a.authRealm != "" {
		log("auth_realm", a.authRealm, true)
	}
	if a.custom["clock"] {
		log("clock", fmt.Sprintf("%T", a.clk), true)
	}
	if len(a.types) > 0 {
		log("types", strings.Join(a.types, ", "), true)
	}
}

// removeStaleSocket removes a socket file at path that no process answers on, as a server killed
// without closing its listener leaves behind. Nothing else is removed.
func removeStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode().Type() != fs.ModeSocket {
		return nil // nothing there, or not a socket: net.Listen reports it
	}
	c, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		c.Close()
		return fmt.Errorf("bites: ListenUnix: another process is listening on %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return nil
	}
	return os.Remove(path)
}

// logListener is the start-up line of one listener: the network, the address, whether it is
// TLS and whether it reads the PROXY protocol, so an app on several listeners says what each one
// is (ADR 0068, ADR 0058).
func (a *App) logListener(ln net.Listener, tls, proxy bool) {
	addr := ln.Addr()
	a.log.Info("bites: listening", "network", addr.Network(), "addr", addr.String(), "tls", tls, "proxy_protocol", proxy)
}

// checkTLS panics with a RegistrationError for a TLS setup that cannot work (ADR 0007): these are
// programming mistakes found before the first connection, not I/O.
func checkTLS(fn string, cfg *tls.Config, where string) {
	fail := func(format string, args ...any) {
		panic(&RegistrationError{msg: fn + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + where})
	}
	if cfg == nil {
		fail("the TLS config is nil; give a *tls.Config with a certificate")
	}
	if len(cfg.Certificates) == 0 && cfg.GetCertificate == nil && cfg.GetConfigForClient == nil {
		fail("the TLS config has no certificate: set Certificates, GetCertificate or GetConfigForClient")
	}
	acme := false
	for _, p := range cfg.NextProtos {
		switch p {
		case "http/1.1":
		case acmeALPN:
			acme = true
		case "h2":
			fail(`the TLS config offers "h2" in NextProtos, but bites speaks HTTP/1.1 only until its HTTP/2 engine exists (ADR 0017); a client that negotiated h2 would be sent HTTP/1.1 it cannot read. Remove "h2", or leave NextProtos empty`)
		default:
			fail(`the TLS config offers %q in NextProtos, but bites negotiates only "http/1.1", and "acme-tls/1" for a certificate challenge (ADR 0017); remove it, or leave NextProtos empty`, p)
		}
	}
	if acme && cfg.GetCertificate == nil && cfg.GetConfigForClient == nil {
		fail(`the TLS config offers "acme-tls/1" in NextProtos but has only static Certificates, which cannot answer a tls-alpn-01 challenge: set GetCertificate to the ACME client's (autocert's Manager.GetCertificate), or remove "acme-tls/1" (ADR 0017)`)
	}
	if cfg.ClientAuth >= tls.VerifyClientCertIfGiven && cfg.ClientCAs == nil && cfg.GetConfigForClient == nil {
		fail("the TLS config verifies client certificates (ClientAuth %v) but has no ClientCAs, so crypto/tls would accept any certificate the system's roots trust, which is any public CA's: set ClientCAs to the CAs that issue your clients' certificates (ADR 0066)", cfg.ClientAuth)
	}
}

// acmeALPN is the protocol a CA's tls-alpn-01 validation offers (RFC 8737).
const acmeALPN = "acme-tls/1"

// joinErrors is errors.Join, except that a single error is returned as it is, so a Shutdown whose
// only failure is the engine's returns ctx.Err() itself.
func joinErrors(errs ...error) error {
	var one error
	n := 0
	for _, e := range errs {
		if e != nil {
			one = e
			n++
		}
	}
	if n <= 1 {
		return one
	}
	return errors.Join(errs...)
}
