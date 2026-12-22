package httpclient

import (
	"fmt"
	"net/url"
	"strings"
)

// Reason says why a call was not tried again. It is on every Error, and in the log line of a
// response that was not retried.
type Reason string

const (
	// ReasonRetriesOff: Options.Retry.MaxAttempts is 0 or 1, so a call is one attempt. Turn retries
	// on there if a failed call should be tried again.
	ReasonRetriesOff Reason = "retries_off"
	// ReasonAttemptsSpent: every attempt Options.Retry.MaxAttempts allows was made.
	ReasonAttemptsSpent Reason = "attempts_spent"
	// ReasonSentNotIdempotent: the request was sent and is not idempotent, so the server may have
	// acted on it and repeating it may act twice. Send an Idempotency-Key header, or declare the
	// request with Idempotent(ctx, true) when repeating it is harmless.
	ReasonSentNotIdempotent Reason = "sent_not_idempotent"
	// ReasonBodyNotReplayable: the request has a body and no Request.GetBody, so a second attempt
	// has no body to send. Make the request with http.NewRequestWithContext and a *bytes.Reader,
	// *bytes.Buffer or *strings.Reader, which set GetBody, or set GetBody yourself.
	ReasonBodyNotReplayable Reason = "body_not_replayable"
	// ReasonPermanent: an error that repeating the request cannot change: a request this package
	// refused (a scheme that is not http or https, no host, a malformed method or header), a
	// certificate that does not verify, a host name that does not exist.
	ReasonPermanent Reason = "permanent"
	// ReasonContextDone: the request's context was cancelled or reached its deadline, or the wait
	// before the next attempt would have passed that deadline.
	ReasonContextDone Reason = "context_done"
	// ReasonRetryAfterTooLong: the server asked, with a Retry-After header, for a wait longer than
	// Options.Retry.MaxDelay. Only a response that was not retried carries it (in the log): the
	// caller has the response and its Retry-After.
	ReasonRetryAfterTooLong Reason = "retry_after_too_long"
)

// Error is what Client.Do returns when a call fails: a request that got no response, in any
// attempt. A call that got a response returns it with a nil error, whatever its status.
//
// Sent is the field to read. What to do with the error depends on it alone:
//
//   - Sent is false: nothing reached the server, since the failure came before the request's head
//     was written (the address did not resolve, the connection was refused, the TLS handshake
//     failed, the context ended while waiting for a connection). Repeating the request is safe,
//     for any method, and Client does it when retries are on.
//   - Sent is true: the request may have reached the server and been acted on, and the failure
//     came after (the connection was lost, the response did not come within Options.Timeout).
//     The outcome is unknown. Repeating a request that is not idempotent, a POST that creates or
//     charges, can do its work twice: ask the server what happened, or send an Idempotency-Key
//     header (ADR 0090 is how bites' own servers answer a repeat) so that repeating is safe.
//     Client repeats a sent request only when it is idempotent, which is why it did not here.
//
// Find it with errors.As; every error Do returns is one:
//
//	var e *httpclient.Error
//	if errors.As(err, &e) && !e.Sent {
//		// safe to repeat
//	}
//
// Error's text names the method, the URL (without its query or credentials), whether the request
// was sent, the underlying error, how many attempts were made, why there was no other and what to
// change.
type Error struct {
	// Method and URL are the request's. URL is the scheme, host and path only: the query and
	// the credentials of the URL are left out, since they are what an error logged by an
	// application must not carry.
	Method, URL string
	// Sent is true when any attempt may have reached the server: the request's head was handed
	// to the connection, whole or in part, in that attempt or in an earlier one. It is false when no
	// attempt got that far. When in doubt it is true: it says "may have", never "did not", when it
	// cannot tell.
	Sent bool
	// Attempts is the number of attempts made, 1 or more; 0 when the request was refused before
	// the first.
	Attempts int
	// Reason is why there was no further attempt. It is never empty.
	Reason Reason
	// Err is the error of the last attempt: the transport's, or one of the context package's
	// when the context ended; when the context ended while the call waited to retry, both are in
	// it, the attempt's error first, so errors.Is finds either. An attempt that ran out of Options.Timeout is an error for which
	// errors.Is(err, context.DeadlineExceeded) is true and whose Timeout method returns true.
	Err error

	max int // Options.Retry.MaxAttempts at the call, for the text
}

// Unwrap returns Err, so errors.Is and errors.As reach the transport's error and the context's.
func (e *Error) Unwrap() error { return e.Err }

// Error names the method and the URL, says whether the request was sent, the cause and the attempts.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("httpclient: ")
	b.WriteString(e.Method)
	b.WriteByte(' ')
	b.WriteString(e.URL)
	b.WriteString(": ")
	if e.Sent {
		b.WriteString("sent, outcome unknown (the server may have acted on it): ")
	} else {
		b.WriteString("not sent (nothing reached the server, so repeating it is safe): ")
	}
	if e.Err != nil {
		b.WriteString(e.Err.Error())
	}
	b.WriteString("; ")
	if e.Attempts > 0 {
		if e.max > 1 {
			fmt.Fprintf(&b, "attempt %d of %d", e.Attempts, e.max)
		} else {
			fmt.Fprintf(&b, "attempt %d", e.Attempts)
		}
		b.WriteString(", ")
	}
	b.WriteString(e.Reason.text(e.max))
	return b.String()
}

// text is the sentence of a reason, with what to change.
func (r Reason) text(max int) string {
	switch r {
	case ReasonRetriesOff:
		return "not retried: Options.Retry.MaxAttempts is 0, set it (2 to 10) to retry"
	case ReasonAttemptsSpent:
		return fmt.Sprintf("not retried: all %d attempts were used", max)
	case ReasonSentNotIdempotent:
		return "not retried: the request was sent and is not idempotent; send an Idempotency-Key header, or declare it with httpclient.Idempotent(ctx, true) if repeating it is harmless"
	case ReasonBodyNotReplayable:
		return "not retried: the request body cannot be replayed; make the request with http.NewRequestWithContext and a *bytes.Reader, *bytes.Buffer or *strings.Reader, or set Request.GetBody"
	case ReasonPermanent:
		return "not retried: repeating the request cannot change this error"
	case ReasonContextDone:
		return "not retried: the context ended"
	case ReasonRetryAfterTooLong:
		return "not retried: the server asked for a wait longer than Options.Retry.MaxDelay"
	}
	return "not retried"
}

// redactedURL is the URL as an error or a log line may carry it: scheme, host and path.
func redactedURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	if u.Opaque != "" {
		return u.Scheme + ":" + u.Opaque
	}
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme)
		b.WriteString("://")
	}
	b.WriteString(u.Host)
	b.WriteString(u.EscapedPath())
	return b.String()
}
