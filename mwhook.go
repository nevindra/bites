package bites

import (
	"errors"
	"log/slog"

	"github.com/nevindra/bites/internal/h1"
	"github.com/nevindra/bites/internal/mwhook"
)

// The hooks of internal/mwhook: what a first-party middleware in a package of its own
// (bites/idempotency, ADR 0090) reads of a request and its answer, and how it refuses a
// configuration. They are set here, once, rather than exported, so the engine's buffers and the
// route's limits stay out of user code (ADR 0008, ADR 0022): only a package of this module can
// import internal/mwhook. Each takes the Request or the Response by value, typed, so nothing is
// boxed on the request path.
func init() {
	mwhook.Set(&mwhook.Hooks[Request, Response]{
		Route: func(req Request) (string, bool) {
			if !req.live() {
				return "", false
			}
			if req.run.rt == nil {
				return "", true
			}
			return req.run.rt.pattern, true
		},
		ReadBody: func(req Request) ([]byte, int, string) {
			run := req.run
			body, err := run.ex.ReadBody(run.rt.maxBody, run.rt.bodyTimeout)
			if err != nil {
				var he *h1.Error
				if errors.As(err, &he) {
					return nil, he.Status, he.Reason
				}
				return nil, 400, ""
			}
			return body, 0, ""
		},
		Answer: func(res Response) (mwhook.Kind, []byte, []byte, string) {
			switch res.kind {
			case kindInner:
				if run := res.live(); run != nil {
					p := run.ex.Pending()
					return mwhook.Pending, *p.Body(), p.HeaderBlock(), ""
				}
			case kindFresh:
				return mwhook.Fresh, nil, nil, res.text
			}
			return mwhook.Other, nil, nil, ""
		},
		Pair: func(res Response, i int) (string, string, bool) {
			ps := res.pairs()
			if i >= len(ps) {
				return "", "", false
			}
			return ps[i].name, ps[i].value, true
		},
		Logger: func(req Request) *slog.Logger { return req.run.a.log },
		Refuse: func(fn, message string) { refuseMiddleware(fn, "%s", message) },
	})
}
