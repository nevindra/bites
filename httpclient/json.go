package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
)

// maxProblemBody is the most bytes of an error answer JSON reads: a problem+json is small, and a
// proxy's HTML page is not worth more.
const maxProblemBody = 64 << 10

// Doer is the one interface of the modules that make an HTTP request: what JSON calls, what
// jwt.JWKSOptions.Client fetches a key set with and what storage.S3Options.HTTPClient talks to the
// store with. It is the one method of *Client, and of *http.Client, so both fit, and so does a fake in a
// test (or httpclienttest.Fake's client). It is defined here, where *Client is, so that jwt and
// storage name no interface of their own. Its Do has the contract of Client.Do.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Problem is the problem+json body of an error answer ([RFC 9457]), as a bites service writes it
// (ADR 0012). A member the answer lacks is the zero value; Raw holds the whole body, for the
// members this type does not name (a code, or the fields of StatusError.WithMembers).
//
// [RFC 9457]: https://www.rfc-editor.org/rfc/rfc9457
type Problem struct {
	// Type is the problem's type URI, "about:blank" or empty when the server gave none.
	Type string `json:"type"`
	// Title is the short summary of the problem's type.
	Title string `json:"title"`
	// Status is the status the body repeats; StatusError.Status is the one the response had.
	Status int `json:"status"`
	// Detail says what went wrong in this answer.
	Detail string `json:"detail"`
	// Instance is the URI of this occurrence, when the server gave one.
	Instance string `json:"instance"`
	// RequestID is the server's request id (bites writes it as request_id): quote it to whoever
	// runs the service, it finds the log line.
	RequestID string `json:"request_id"`
	// Errors lists the fields of a 400 that bites wrote, each with its location in wire names.
	Errors []ProblemField `json:"errors"`
	// Raw is the body as it came, so a member this type does not name can be read with
	// json.Unmarshal. It is nil when the answer was not problem+json.
	Raw json.RawMessage `json:"-"`
}

// ProblemField is one entry of Problem.Errors: where the input was wrong and what was expected.
type ProblemField struct {
	// Location is a wire name path such as body.name or query.limit.
	Location string `json:"location"`
	// Message says what was expected there.
	Message string `json:"message"`
}

// StatusError is what JSON returns for a response whose status is not 2xx. Find it with errors.As:
//
//	var se *httpclient.StatusError
//	if errors.As(err, &se) && se.Status == http.StatusConflict {
//		// se.Problem.Detail says why
//	}
//
// A response that is not problem+json (a proxy's page, a plain text) leaves Problem zero and its
// Raw nil: the status is the answer. The same status in a Reason of Client.Do's *Error is never
// this: an *Error means no response came.
type StatusError struct {
	// Method and URL are the request's; URL is the scheme, host and path, with no query or
	// credentials, as in Error.
	Method, URL string
	// Status is the response's status code.
	Status int
	// Problem is the body of a problem+json answer, the zero value for any other.
	Problem Problem
	// Header is the response's header, for Retry-After and the like.
	Header http.Header
}

// Error names the method, the URL and the status, with the problem's detail or title and request_id.
func (e *StatusError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "httpclient: %s %s: %d %s", e.Method, e.URL, e.Status, http.StatusText(e.Status))
	switch {
	case e.Problem.Detail != "":
		b.WriteString(": ")
		b.WriteString(e.Problem.Detail)
	case e.Problem.Title != "":
		b.WriteString(": ")
		b.WriteString(e.Problem.Title)
	}
	if e.Problem.RequestID != "" {
		b.WriteString(" (request_id " + e.Problem.RequestID + ")")
	}
	return b.String()
}

// JSON makes the call with c and decodes the body of a 2xx response into Out, the typed call beside
// Client.Do (ADR 0097). It sets Accept: application/json when the request has no Accept, closes the
// response, and returns:
//
//   - a 2xx whose body is JSON: the decoded Out. A 204 or an empty body is the zero Out, so a call
//     that answers nothing is JSON[struct{}].
//   - any other status: a *StatusError with the status and, for a problem+json answer, the Problem.
//     A 3xx is one: a redirect is not followed.
//   - no response: the *Error of Do, with its Sent field, unchanged.
//   - a body that is not JSON of Out, or is larger than Options.MaxResponseBody
//     (errors.Is(err, ErrResponseTooLarge)): an error naming the call and Out.
//
// The request carries its own context, which bounds the whole call; there is no second one here.
// A body is built with NewJSONRequest. Declaring a request idempotent is still done on its context
// with Idempotent. A Doer that is nil panics.
func JSON[Out any](c Doer, req *http.Request) (Out, error) {
	var zero Out
	if c == nil {
		panic("httpclient.JSON: the Doer is nil; give the *Client made with httpclient.New")
	}
	if req != nil && req.Header.Get("Accept") == "" {
		req = req.Clone(req.Context())
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	method, url := req.Method, redactedURL(req.URL)
	if method == "" {
		method = http.MethodGet
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return zero, statusError(method, url, resp)
	}
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusResetContent {
		return zero, nil
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return zero, fmt.Errorf("httpclient: %s %s: reading the response: %w", method, url, err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return zero, nil
	}
	var out Out
	if err := json.Unmarshal(body, &out); err != nil {
		return zero, fmt.Errorf("httpclient: %s %s: the %d response is not JSON for %T (its Content-Type is %q): %w", method, url, resp.StatusCode, out, resp.Header.Get("Content-Type"), err)
	}
	return out, nil
}

func statusError(method, url string, resp *http.Response) *StatusError {
	e := &StatusError{Method: method, URL: url, Status: resp.StatusCode, Header: resp.Header.Clone()}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != "application/problem+json" {
		return e
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProblemBody))
	if err != nil {
		return e
	}
	var p Problem
	if json.Unmarshal(body, &p) != nil {
		return e
	}
	p.Raw = body
	e.Problem = p
	return e
}

// NewJSONRequest returns a request whose body is v as JSON, with Content-Type application/json and
// a GetBody, so the client can send it again after a failure that allows it. A nil v is no body.
// It is http.NewRequestWithContext plus the encoding, for the call that JSON makes.
//
// The encoding is encoding/json's, so an absent bites.Opt is written null, which a bites service
// answers with a 400: tag such a field `json:",omitzero"` to leave it out. An Opt[Null[T]] needs
// that tag to keep absent apart from null.
func NewJSONRequest(ctx context.Context, method, url string, v any) (*http.Request, error) {
	if v == nil {
		return http.NewRequestWithContext(ctx, method, url, nil)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("httpclient.NewJSONRequest: %T cannot be marshalled: %w; give a value encoding/json can marshal", v, err)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}
