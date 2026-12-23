package realtime

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/place"
	"github.com/nevindra/bites/internal/realtimehook"
	"github.com/nevindra/bites/internal/roundtrip"
	"github.com/nevindra/bites/internal/wire"
)

const defaultMaxPayload = 1 << 20

// payloadCodec is the plans a message is written to and read from a Broker with, compiled once
// per Out type and shared by every Topics of it.
type payloadCodec struct {
	enc *jsoncodec.Encoder
	dec *jsoncodec.Decoder
}

var payloadCodecs sync.Map // reflect.Type -> *payloadCodec

// payloadCodecOf compiles the plans of t. The payload is written and read by the framework's
// codec with options of its own, the same on every instance whatever each app's naming, so an
// Opt, a Null and every type a Socket can send cross the broker as they reach a socket. Unknown
// members are read past, so an instance of the next release that added a field does not make this
// one drop its messages.
func payloadCodecOf(t reflect.Type) (*payloadCodec, error) {
	if pc, ok := payloadCodecs.Load(t); ok {
		return pc.(*payloadCodec), nil
	}
	copts := jsoncodec.Options{AllowUnknown: true, Undescribed: true, ServerVariants: true}
	enc, err := jsoncodec.CompileEncoder(t, copts)
	if err != nil {
		return nil, fmt.Errorf("the message type %s cannot be sent through a broker: %v: use a type a Socket can send, without channel or function fields", typeLabel(t), err)
	}
	dec, err := jsoncodec.CompileDecoder(t, copts)
	if err != nil {
		return nil, fmt.Errorf("the message type %s cannot be read back from a broker: %v", typeLabel(t), err)
	}
	if lost := roundtrip.Omitted(t, typeLabel(t)); len(lost) > 0 {
		return nil, fmt.Errorf("the message type %s does not read back from a broker what it writes: %s", typeLabel(t), strings.Join(lost, "; "))
	}
	pc, _ := payloadCodecs.LoadOrStore(t, &payloadCodec{enc: enc, dec: dec})
	return pc.(*payloadCodec), nil
}

func typeLabel(t reflect.Type) string {
	if n := t.Name(); n != "" {
		return n
	}
	return t.String()
}

// decodePayload decodes a broker's payload into dst. The strings of the value point into the
// payload, which the Broker gives each delivery to keep (its contract), so nothing is copied. Its
// capacity is not the delivery's: it is cut at its length, so no unescaped string is written past it.
func decodePayload(dec *jsoncodec.Decoder, payload []byte, dst unsafe.Pointer) error {
	payload = payload[:len(payload):len(payload)]
	var slab wire.Slab
	slab.Adopt(payload, len(payload))
	var errs jsoncodec.Errors
	if err := dec.Decode(payload, dst, &slab, &errs); err != nil {
		return err
	}
	if len(errs.List) > 0 {
		e := errs.List[0]
		return fmt.Errorf("%s: %s", e.Location, e.Message)
	}
	return nil
}

// publishThrough encodes the value at v with enc and hands it to broker under name, refusing one
// over max bytes.
func publishThrough(broker Broker, name string, max int, enc *jsoncodec.Encoder, v unsafe.Pointer) error {
	b, err := enc.Append(nil, v)
	if err != nil {
		return fmt.Errorf("realtime: %q: the message does not encode: %w", name, err)
	}
	if len(b) > max {
		return &PayloadError{Name: name, Size: len(b), Limit: max}
	}
	if err := broker.Publish(context.Background(), name, b); err != nil {
		var pe *PayloadError
		if errors.As(err, &pe) {
			return pe // the broker's own limit, said as it is, with nothing around it to read past
		}
		return fmt.Errorf("realtime: %q: publish through the broker: %w", name, downIfNotLive(broker, err))
	}
	return nil
}

// downIfNotLive is a Publish's error, wrapping ErrBrokerDown when the broker is not delivering and
// did not say so itself: it is found down by the capability it has.
func downIfNotLive(broker Broker, err error) error {
	if errors.Is(err, ErrBrokerDown) || errors.Is(err, ErrBrokerClosed) || brokerLive(broker) {
		return err
	}
	return fmt.Errorf("%w: the broker is not listening: %w", ErrBrokerDown, err)
}

// brokerLive reports whether broker can deliver now: its Listening, or its Ready when it has no
// Listening, and true for a Broker that has neither, which has no connection to lose.
func brokerLive(broker Broker) bool {
	switch b := broker.(type) {
	case BrokerReadiness:
		return b.Listening()
	case bites.Readier:
		return b.Ready()
	}
	return true
}

// refuse panics with the *bites.RegistrationError of a constructor of this package: label, the
// reason, and the line of the call.
func refuse(label, format string, args ...any) {
	panic(realtimehook.Refusal(label + ": " + fmt.Sprintf(format, args...) + "\n\tregistered at " + callerWhere()))
}

var pkgDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}()

// callerWhere is dir/file:line of the first caller outside this package's own code.
func callerWhere() string {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.File != "" && !(filepath.Dir(f.File) == pkgDir && !strings.HasSuffix(f.File, "_test.go")) {
			return place.Of(f.File, f.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// noescapeP hides p from escape analysis, so a value whose address is handed to an encoder stays
// on the stack: the encoder does not keep it. Never inlined, so the compiler cannot see through it.
//
//go:noinline
func noescapeP(p unsafe.Pointer) unsafe.Pointer {
	x := uintptr(p)
	return *(*unsafe.Pointer)(unsafe.Pointer(&x))
}
