package bites_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

func TestAStatusErrorWithAHeaderCarriesItOnItsProblemAnswer(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/slow", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, bites.TooManyRequests("slow down").WithHeader("Retry-After", "7").WithHeader("RateLimit", `"default";r=0;t=7`)
		})
	})
	r := srv.Do(req("GET", "/slow"))
	wantProblem(t, r, 429, `{"title":"Too Many Requests","status":429,"detail":"slow down"}`)
	if r.Get("retry-after") != "7" || r.Get("ratelimit") != `"default";r=0;t=7` {
		t.Fatalf("%v", r.Header)
	}
}

func TestWithHeaderLeavesTheOriginalErrorUnchanged(t *testing.T) {
	base := bites.Unauthorized("no")
	a := base.WithHeader("WWW-Authenticate", "Bearer")
	b := base.WithHeader("X-Other", "1")
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/base", func(context.Context, Empty) (struct{}, error) { return struct{}{}, base })
		app.Public().Get("/a", func(context.Context, Empty) (struct{}, error) { return struct{}{}, a })
		app.Public().Get("/b", func(context.Context, Empty) (struct{}, error) { return struct{}{}, b })
	})
	if r := srv.Do(req("GET", "/base")); r.Get("www-authenticate") != "" || r.Get("x-other") != "" {
		t.Fatalf("base: %v", r.Header)
	}
	if r := srv.Do(req("GET", "/a")); r.Get("www-authenticate") != "Bearer" || r.Get("x-other") != "" {
		t.Fatalf("a: %v", r.Header)
	}
	if r := srv.Do(req("GET", "/b")); r.Get("www-authenticate") != "" || r.Get("x-other") != "1" {
		t.Fatalf("b: %v", r.Header)
	}
}

func TestAStatusErrorHeaderTheEngineOwnsOrThatIsNotATokenIsLeftOutAndLogged(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, bites.Conflict("taken").WithHeader("Content-Type", "text/html").WithHeader("Bad Name", "v").WithHeader("X-Split", "a\r\nSet-Cookie: x=1")
		})
	})
	r := srv.Do(req("GET", "/x"))
	if r.Status != 409 || r.Get("content-type") != "application/problem+json" || r.Get("set-cookie") != "" || r.Get("x-split") != "a  Set-Cookie: x=1" {
		t.Fatalf("%d %v", r.Status, r.Header)
	}
	if !strings.Contains(lb.String(), "Content-Type") || !strings.Contains(lb.String(), `"Bad Name"`) {
		t.Fatalf("the refused headers were not logged:\n%s", lb.String())
	}
}

// missingError is an application's own error type, which says what it is on the wire (ADR 0049).
type missingError struct{ what string }

func (e *missingError) Error() string { return "repo: " + e.what + " not found in table t_" + e.what }
func (e *missingError) HTTPError() *bites.StatusError {
	return bites.NotFound("%s does not exist", e.what)
}

func TestAnErrorTypeThatSaysItsStatusIsAnsweredWithItAndNotWithItsOwnText(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/a", func(context.Context, Empty) (struct{}, error) { return struct{}{}, &missingError{"deal"} })
		app.Public().Get("/b", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, fmt.Errorf("load deal: %w", fmt.Errorf("again: %w", &missingError{"deal"}))
		})
		app.Public().Get("/c", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, errors.Join(errors.New("first"), fmt.Errorf("wrapped: %w", &missingError{"deal"}))
		})
	})
	for _, p := range []string{"/a", "/b", "/c"} {
		wantProblem(t, srv.Do(req("GET", p)), 404, `{"title":"Not Found","status":404,"detail":"deal does not exist"}`)
	}
}

func TestAnErrorChainWithNoStatusAtAllIsStillA500WithNoMessage(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, fmt.Errorf("load: %w", errors.New("connection refused"))
		})
	})
	wantProblem(t, srv.Do(req("GET", "/x")), 500, `{"title":"Internal Server Error","status":500}`)
}

func TestTheNearerOfAStatusErrorAndAnErrorTypeThatSaysItsStatusDecides(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		// The status error is outside the application's error: it was made on purpose, last.
		app.Public().Get("/outer", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, fmt.Errorf("%w (cause: %w)", bites.Conflict("someone else did"), &missingError{"deal"})
		})
		// The application's error wraps a status error: the outer error is nearer.
		app.Public().Get("/inner", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, &wrapsStatus{bites.Conflict("someone else did")}
		})
	})
	wantProblem(t, srv.Do(req("GET", "/outer")), 409, `{"title":"Conflict","status":409,"detail":"someone else did"}`)
	wantProblem(t, srv.Do(req("GET", "/inner")), 422, `{"title":"Unprocessable Content","status":422,"detail":"cannot be done"}`)
}

type wrapsStatus struct{ err error }

func (e *wrapsStatus) Error() string { return "wraps: " + e.err.Error() }
func (e *wrapsStatus) Unwrap() error { return e.err }
func (e *wrapsStatus) HTTPError() *bites.StatusError {
	return bites.UnprocessableEntity("cannot be done")
}

type badStatus struct{}

func (badStatus) Error() string                 { return "bad" }
func (badStatus) HTTPError() *bites.StatusError { return bites.NewError(200, "fine") }

func TestAnErrorTypeWhoseStatusIsNotAnErrorStatusIsA500AndLogged(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (struct{}, error) { return struct{}{}, badStatus{} })
	})
	wantProblem(t, srv.Do(req("GET", "/x")), 500, `{"title":"Internal Server Error","status":500}`)
	if !strings.Contains(lb.String(), "not an error status") {
		t.Fatalf("not logged:\n%s", lb.String())
	}
}

// dbError stands in for a driver's error type (*pgconn.PgError): a type the application does not
// own, so it cannot give it an HTTPError method (ADR 0049).
type dbError struct{ Code string }

func (e *dbError) Error() string { return "db: SQLSTATE " + e.Code + " in table secret_orders" }

var errNoRows = errors.New("db: no rows in result set")

// dbMapper is the application's mapping of the stand-in driver's errors.
func dbMapper(err error) *bites.StatusError {
	var db *dbError
	switch {
	case errors.Is(err, errNoRows):
		return bites.NotFound("no such record")
	case errors.As(err, &db) && db.Code == "23505":
		return bites.Conflict("already exists").WithCode("duplicate")
	case errors.As(err, &db) && db.Code == "23503":
		return bites.BadRequest("refers to a record that does not exist")
	}
	return nil
}

// startMapped is start with options.
func startMapped(t *testing.T, register func(app *bites.App), opts ...func(*bites.Options)) *bitetest.Client {
	t.Helper()
	srv, _ := startLogged(t, register, opts...)
	return srv
}

func failWith(err error) func(context.Context, Empty) (struct{}, error) {
	return func(context.Context, Empty) (struct{}, error) { return struct{}{}, err }
}

func TestAForeignErrorWrappedWithPercentWIsAnsweredByTheErrorMapper(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/dup", failWith(fmt.Errorf("insert order: %w", &dbError{Code: "23505"})))
		app.Public().Get("/fk", failWith(fmt.Errorf("insert line: %w", fmt.Errorf("tx: %w", &dbError{Code: "23503"}))))
		app.Public().Get("/none", failWith(fmt.Errorf("load order: %w", errNoRows)))
		app.Public().Get("/joined", failWith(errors.Join(errors.New("closing rows"), fmt.Errorf("load: %w", errNoRows))))
		app.Public().Get("/other", failWith(fmt.Errorf("insert: %w", &dbError{Code: "XX000"})))
	}, func(o *bites.Options) { o.ErrorMapper = dbMapper })
	wantProblem(t, srv.Do(req("GET", "/dup")), 409, `{"title":"Conflict","status":409,"detail":"already exists","code":"duplicate"}`)
	wantProblem(t, srv.Do(req("GET", "/fk")), 400, `{"title":"Bad Request","status":400,"detail":"refers to a record that does not exist","errors":[]}`)
	wantProblem(t, srv.Do(req("GET", "/none")), 404, `{"title":"Not Found","status":404,"detail":"no such record"}`)
	wantProblem(t, srv.Do(req("GET", "/joined")), 404, `{"title":"Not Found","status":404,"detail":"no such record"}`)
	// An error the mapper does not know is the 500 it always was, and says nothing.
	wantProblem(t, srv.Do(req("GET", "/other")), 500, `{"title":"Internal Server Error","status":500}`)
	if log := lb.String(); strings.Contains(log, "SQLSTATE 23505") || strings.Contains(log, "SQLSTATE 23503") || strings.Contains(log, "no rows") {
		t.Fatalf("a mapped 4xx was logged as an error:\n%s", log)
	}
	if log := lb.String(); !strings.Contains(log, "SQLSTATE XX000") {
		t.Fatalf("the unmapped error was not logged:\n%s", log)
	}
}

func TestAnErrorWithAStatusInItsChainIsNeverAskedOfTheErrorMapper(t *testing.T) {
	asked := 0
	srv := startMapped(t, func(app *bites.App) {
		// The application's own answer wraps the foreign error, and the other way round.
		app.Public().Get("/a", failWith(bites.Forbidden("not yours").WithCode("own")))
		app.Public().Get("/b", failWith(fmt.Errorf("x: %w", bites.NotFound("no such order"))))
		app.Public().Get("/c", failWith(fmt.Errorf("x: %w", &missingError{"deal"})))
		app.Public().Get("/d", failWith(fmt.Errorf("%w: %w", &dbError{Code: "23505"}, bites.BadRequest("bad"))))
	}, func(o *bites.Options) {
		o.ErrorMapper = func(err error) *bites.StatusError {
			asked++
			return bites.Conflict("mapped")
		}
	})
	wantProblem(t, srv.Do(req("GET", "/a")), 403, `{"title":"Forbidden","status":403,"detail":"not yours","code":"own"}`)
	wantProblem(t, srv.Do(req("GET", "/b")), 404, `{"title":"Not Found","status":404,"detail":"no such order"}`)
	wantProblem(t, srv.Do(req("GET", "/c")), 404, `{"title":"Not Found","status":404,"detail":"deal does not exist"}`)
	wantProblem(t, srv.Do(req("GET", "/d")), 400, `{"title":"Bad Request","status":400,"detail":"bad","errors":[]}`)
	if asked != 0 {
		t.Fatalf("the mapper was asked %d times for errors that already said their status", asked)
	}
}

func TestGoneAnswers410WithTheMessageAsDetail(t *testing.T) {
	srv := startMapped(t, func(app *bites.App) {
		app.Public().Get("/invite", failWith(bites.Gone("this invitation was already used")))
		app.Public().Get("/wrapped", failWith(fmt.Errorf("load invite: %w", bites.Gone("this link expired"))))
	})
	wantProblem(t, srv.Do(req("GET", "/invite")), 410, `{"title":"Gone","status":410,"detail":"this invitation was already used"}`)
	wantProblem(t, srv.Do(req("GET", "/wrapped")), 410, `{"title":"Gone","status":410,"detail":"this link expired"}`)
}

func TestAProviderAndAMiddlewareErrorAreAnsweredByTheErrorMapper(t *testing.T) {
	srv := startMapped(t, func(app *bites.App) {
		app.Public().Get("/mw", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil },
			bites.Use(bites.MiddlewareFunc(func(context.Context, bites.Request, bites.Next) (bites.Response, error) {
				return bites.Response{}, fmt.Errorf("lookup: %w", errNoRows)
			})))
		prov := app.Public().Group("/prov")
		prov.Provide(func(context.Context, struct{}) (Session, error) {
			return Session{}, fmt.Errorf("session: %w", &dbError{Code: "23505"})
		})
		prov.Get("", func(context.Context, struct{ Who Session }) (struct{}, error) { return struct{}{}, nil })
	}, func(o *bites.Options) { o.ErrorMapper = dbMapper })
	wantProblem(t, srv.Do(req("GET", "/mw")), 404, `{"title":"Not Found","status":404,"detail":"no such record"}`)
	wantProblem(t, srv.Do(req("GET", "/prov")), 409, `{"title":"Conflict","status":409,"detail":"already exists","code":"duplicate"}`)
}

func TestAMappedFiveHundredSendsTheMappersMessageAndIsLoggedWithTheRealError(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", failWith(fmt.Errorf("pool: %w", &dbError{Code: "57P03"})))
		app.Public().Get("/bare", failWith(&dbError{Code: "57P03"}))
	}, func(o *bites.Options) {
		o.ErrorMapper = func(err error) *bites.StatusError {
			var db *dbError
			if errors.As(err, &db) && db.Code == "57P03" {
				if strings.Contains(err.Error(), "pool") {
					return bites.ServiceUnavailable("the database is starting, try again").WithHeader("Retry-After", "5")
				}
				return bites.NewError(503, "")
			}
			return nil
		}
	})
	r := srv.Do(req("GET", "/x"))
	wantProblem(t, r, 503, `{"title":"Service Unavailable","status":503,"detail":"the database is starting, try again"}`)
	if r.Get("retry-after") != "5" {
		t.Fatalf("%v", r.Header)
	}
	// An empty message is a title and a status only.
	wantProblem(t, srv.Do(req("GET", "/bare")), 503, `{"title":"Service Unavailable","status":503}`)
	if log := lb.String(); !strings.Contains(log, "SQLSTATE 57P03") || !strings.Contains(log, "status=503") || !strings.Contains(log, "level=ERROR") {
		t.Fatalf("a mapped 5xx was not logged with the original error:\n%s", log)
	}
}

func TestAnErrorMapperThatAnswersWithANonErrorStatusIsALoggedFiveHundred(t *testing.T) {
	for _, status := range []int{0, 200, 302, 399, 600} {
		srv, lb := startLogged(t, func(app *bites.App) { app.Public().Get("/x", failWith(errNoRows)) },
			func(o *bites.Options) {
				o.ErrorMapper = func(error) *bites.StatusError { return bites.NewError(status, "no") }
			})
		wantProblem(t, srv.Do(req("GET", "/x")), 500, `{"title":"Internal Server Error","status":500}`)
		if !strings.Contains(lb.String(), "not an error status") || !strings.Contains(lb.String(), "no rows") {
			t.Fatalf("status %d: not logged with the error:\n%s", status, lb.String())
		}
	}
}

func TestAnErrorMapperThatPanicsIsRecoveredAndTheErrorIsAnsweredAsUnmapped(t *testing.T) {
	calls := 0
	srv, lb := startLogged(t, func(app *bites.App) { app.Public().Get("/x", failWith(errNoRows)) },
		func(o *bites.Options) {
			o.ErrorMapper = func(error) *bites.StatusError {
				calls++
				panic("mapper bug")
			}
		})
	for range 2 {
		wantProblem(t, srv.Do(req("GET", "/x")), 500, `{"title":"Internal Server Error","status":500}`)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2: the mapper is asked once a request", calls)
	}
	if log := lb.String(); !strings.Contains(log, "mapper bug") || !strings.Contains(log, "no rows") {
		t.Fatalf("the panic and the original error were not both logged:\n%s", log)
	}
}

func TestAnErrorMapperIsNeverAskedOnASuccess(t *testing.T) {
	// A mapper is asked only when there is an error to answer. The other case where it must not be
	// asked, a client that has left, is held by answerError's early return coming before mapError
	// (ADR 0049: nobody is waiting, so nothing is answered, mapped or not); no test reaches it.
	asked := 0
	srv := startMapped(t, func(app *bites.App) {
		app.Public().Get("/ok", func(context.Context, Empty) (struct{}, error) { return struct{}{}, nil })
	},
		func(o *bites.Options) { o.ErrorMapper = func(error) *bites.StatusError { asked++; return nil } })
	if r := srv.Do(req("GET", "/ok")); r.Status != 200 || asked != 0 {
		t.Fatalf("%d, asked %d times on a success", r.Status, asked)
	}
}

func TestPreconditionFailedIsA412ProblemWithItsMessageAsDetail(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Put("/rooms/{id}", func(context.Context, struct {
			ID int64 `path:"id"`
		}) (bites.NoContent, error) {
			return bites.NoContent{}, bites.PreconditionFailed("the room changed: read it again")
		})
	})
	wantProblem(t, srv.Do(req("PUT", "/rooms/7")), 412,
		`{"title":"Precondition Failed","status":412,"detail":"the room changed: read it again"}`)
}

func TestPreconditionRequiredIsA428AndAnyRegisteredStatusIsTitledByItsReasonPhrase(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Put("/a", func(context.Context, struct{}) (bites.NoContent, error) {
			return bites.NoContent{}, bites.PreconditionRequired("send If-Match")
		})
		app.Public().Put("/b", func(context.Context, struct{}) (bites.NoContent, error) {
			return bites.NoContent{}, bites.NewError(423, "locked by ada")
		})
		app.Public().Put("/c", func(context.Context, struct{}) (bites.NoContent, error) {
			return bites.NoContent{}, bites.NewError(499, "odd")
		})
	})
	wantProblem(t, srv.Do(req("PUT", "/a")), 428, `{"title":"Precondition Required","status":428,"detail":"send If-Match"}`)
	wantProblem(t, srv.Do(req("PUT", "/b")), 423, `{"title":"Locked","status":423,"detail":"locked by ada"}`)
	wantProblem(t, srv.Do(req("PUT", "/c")), 499, `{"title":"Status 499","status":499,"detail":"odd"}`)
}

type staleConflict struct {
	ID           string
	BlockVersion int
}

type staleBlocks struct {
	Conflicts []staleConflict
	Hint      bites.Opt[string]
}

func TestAnErrorWithMembersWritesThemWithTheResponseCodecAtTheProblemsTopLevel(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/ops", failWith(bites.Conflict("stale batch").WithMembers(staleBlocks{
			Conflicts: []staleConflict{{ID: "b1", BlockVersion: 3}},
		})), bites.ErrorStatus[staleBlocks](409))
	})
	wantProblem(t, srv.Do(req("POST", "/ops")), 409, `{"title":"Conflict","status":409,"detail":"stale batch","conflicts":[{"id":"b1","block_version":3}]}`)
}

func TestAnErrorWithMembersWritesAnOptThatIsSetAsItIsWrittenElsewhere(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/ops", failWith(bites.Conflict("stale").WithMembers(staleBlocks{Hint: bites.Some("reload")})), bites.ErrorStatus[staleBlocks](409))
	})
	wantProblem(t, srv.Do(req("POST", "/ops")), 409, `{"title":"Conflict","status":409,"detail":"stale","conflicts":[],"hint":"reload"}`)
}

func TestACodeGivenWithWithCodeIsTheMemberAfterTheDetailAndTheLastCallWins(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x", failWith(bites.Conflict("order %d is already paid", 7).WithCode("order_paid")))
		app.Public().Get("/twice", failWith(bites.Conflict("c").WithCode("first").WithCode("second")))
		app.Public().Get("/empty", failWith(bites.Conflict("c").WithCode("kept").WithCode("")))
	})
	wantProblem(t, srv.Do(req("GET", "/x")), 409, `{"title":"Conflict","status":409,"detail":"order 7 is already paid","code":"order_paid"}`)
	wantProblem(t, srv.Do(req("GET", "/twice")), 409, `{"title":"Conflict","status":409,"detail":"c","code":"second"}`)
	wantProblem(t, srv.Do(req("GET", "/empty")), 409, `{"title":"Conflict","status":409,"detail":"c"}`)
}

func TestACodeIsWrittenAfterTheMembersOfAWithMembersType(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Post("/ops", failWith(bites.Conflict("stale").WithCode("stale_batch").WithMembers(staleBlocks{})), bites.ErrorStatus[staleBlocks](409))
	})
	wantProblem(t, srv.Do(req("POST", "/ops")), 409, `{"title":"Conflict","status":409,"detail":"stale","conflicts":[],"code":"stale_batch"}`)
}

func TestAMessageWithNoArgumentsIsSentAsWrittenAndOneWithArgumentsIsFormatted(t *testing.T) {
	var none []any // a message from data, with the arguments spread: go vet cannot tell it has none
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/plain", failWith(bites.BadRequest("100% of the rows, not 50%d", none...)))
		app.Public().Get("/args", failWith(bites.NotFound("no %s with id %d", "note", 7)))
		app.Public().Get("/new", failWith(bites.NewError(418, "the pot %q is a teapot", "p1")))
	})
	wantProblem(t, srv.Do(req("GET", "/plain")), 400, `{"title":"Bad Request","status":400,"detail":"100% of the rows, not 50%d","errors":[]}`)
	wantProblem(t, srv.Do(req("GET", "/args")), 404, `{"title":"Not Found","status":404,"detail":"no note with id 7"}`)
	wantProblem(t, srv.Do(req("GET", "/new")), 418, `{"title":"Status 418","status":418,"detail":"the pot \"p1\" is a teapot"}`)
}

func TestACodeIsLeftOutAndLoggedWhenTheMembersTypeHasAFieldWrittenAsCode(t *testing.T) {
	type withCode struct{ Code string }
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", failWith(bites.Conflict("c").WithCode("mine").WithMembers(withCode{Code: "typed"})), bites.ErrorStatus[withCode](409))
	})
	wantProblem(t, srv.Do(req("GET", "/x")), 409, `{"title":"Conflict","status":409,"detail":"c","code":"typed"}`)
	if !strings.Contains(lb.String(), "which the API document states") {
		t.Fatalf("the code left out was not logged:\n%s", lb.String())
	}
}

func TestMembersOfATypeNoRouteStatesAreSentAndLoggedAsOnesTheDocumentLacks(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Post("/ops", failWith(bites.Conflict("stale").WithMembers(staleBlocks{})), bites.ErrorStatuses(409))
	})
	wantProblem(t, srv.Do(req("POST", "/ops")), 409, `{"title":"Conflict","status":409,"detail":"stale","conflicts":[]}`)
	if log := lb.String(); !strings.Contains(log, "ErrorStatus[bites_test.staleBlocks](409)") || !strings.Contains(log, "level=WARN") {
		t.Fatalf("the unstated members were not logged with the option to give:\n%s", log)
	}
}

func TestMembersThatAreNotAStructAreLeftOutAndLoggedAsAnError(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", failWith(bites.Conflict("c").WithMembers(7)))
	})
	wantProblem(t, srv.Do(req("GET", "/x")), 409, `{"title":"Conflict","status":409,"detail":"c"}`)
	if !strings.Contains(lb.String(), "not a struct") {
		t.Fatalf("not logged:\n%s", lb.String())
	}
}

// busyError is an application's error that answers with a header and a member, which the old
// two-value method could not say (ADR 0049).
type busyError struct{ after string }

func (busyError) Error() string { return "pool: all workers busy" }
func (e busyError) HTTPError() *bites.StatusError {
	return bites.ServiceUnavailable("busy, try later").WithHeader("Retry-After", e.after).WithCode("busy")
}

// maybeError has an answer only when it says so: a nil HTTPError leaves the walk to what it wraps.
type maybeError struct{ err error }

func (e maybeError) Error() string               { return "maybe: " + e.err.Error() }
func (e maybeError) Unwrap() error               { return e.err }
func (maybeError) HTTPError() *bites.StatusError { return nil }

func TestAnErrorTypeThatSaysItsStatusCanSendAHeaderAndAMemberWithIt(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, fmt.Errorf("work: %w", busyError{"9"})
		})
	})
	r := srv.Do(req("GET", "/x"))
	wantProblem(t, r, 503, `{"title":"Service Unavailable","status":503,"detail":"busy, try later","code":"busy"}`)
	if r.Get("retry-after") != "9" {
		t.Fatalf("%v", r.Header)
	}
}

func TestAnErrorTypeThatReturnsNilFromHTTPErrorLeavesTheWalkToTheErrorItWraps(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/x", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, maybeError{bites.NotFound("no such deal")}
		})
		app.Public().Get("/y", func(context.Context, Empty) (struct{}, error) {
			return struct{}{}, maybeError{errors.New("boom")}
		})
	})
	wantProblem(t, srv.Do(req("GET", "/x")), 404, `{"title":"Not Found","status":404,"detail":"no such deal"}`)
	wantProblem(t, srv.Do(req("GET", "/y")), 500, `{"title":"Internal Server Error","status":500}`)
}

func TestTheNamedConstructorsAnswerTheirOwnStatus(t *testing.T) {
	for status, e := range map[int]*bites.StatusError{
		405: bites.MethodNotAllowed("m"), 408: bites.RequestTimeout("m"), 413: bites.PayloadTooLarge("m"),
		415: bites.UnsupportedMediaType("m"), 500: bites.InternalServerError("m"), 501: bites.NotImplemented("m"),
		502: bites.BadGateway("m"), 504: bites.GatewayTimeout("m"),
	} {
		if e.Status != status || e.Message != "m" {
			t.Errorf("%d: got %d %q", status, e.Status, e.Message)
		}
	}
}

func TestInternalServerErrorSendsOnlyItsTitleAndLogsItsMessage(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", failWith(bites.InternalServerError("save failed: relation %q does not exist", "orders")))
	})
	r := srv.Do(req("GET", "/x"))
	wantProblem(t, r, 500, `{"title":"Internal Server Error","status":500}`)
	if log := lb.String(); !strings.Contains(log, `relation \"orders\" does not exist`) || !strings.Contains(log, "level=ERROR") || !strings.Contains(log, "status=500") {
		t.Fatalf("the message of a 500 was not logged:\n%s", log)
	}
}

func TestAFiveHundredFoundInTheChainIsLoggedWithTheWholeChain(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/x", failWith(fmt.Errorf("db: pool exhausted: %w", bites.ServiceUnavailable("busy, try later"))))
		app.Public().Get("/y", failWith(fmt.Errorf("load: %w", bites.NotFound("no such deal"))), bites.ErrorStatuses(404))
	})
	wantProblem(t, srv.Do(req("GET", "/x")), 503, `{"title":"Service Unavailable","status":503,"detail":"busy, try later"}`)
	if log := lb.String(); !strings.Contains(log, "db: pool exhausted: busy, try later") || !strings.Contains(log, "status=503") {
		t.Fatalf("a 5xx in the chain was not logged with the wrapping text:\n%s", log)
	}
	lb2 := lb.String()
	wantProblem(t, srv.Do(req("GET", "/y")), 404, `{"title":"Not Found","status":404,"detail":"no such deal"}`)
	if lb.String() != lb2 {
		t.Fatalf("a 4xx was logged:\n%s", lb.String())
	}
}

func TestAnErrorStatusTheDocumentDoesNotListIsWarnedOfOncePerRouteAndStatus(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/a", failWith(bites.NotFound("no such deal")))
		app.Public().Get("/b", failWith(bites.NotFound("no such deal")), bites.ErrorStatuses(404))
		app.Public().Get("/c", failWith(bites.NotFound("no such deal")), bites.Undocumented())
	})
	for range 3 {
		srv.Do(req("GET", "/a"))
		srv.Do(req("GET", "/b"))
		srv.Do(req("GET", "/c"))
	}
	log := lb.String()
	if n := strings.Count(log, "does not list"); n != 1 || !strings.Contains(log, "route=/a") || !strings.Contains(log, "status=404") {
		t.Fatalf("want one warning for /a, got %d:\n%s", n, log)
	}
}

func TestAStatusTheErrorMapperGivesThatTheDocumentDoesNotListIsWarnedOfAndTheMapperRunsOncePerRequest(t *testing.T) {
	errNoDeal, errOdd, errBroken, errPlain := errors.New("no such deal"), errors.New("odd"), errors.New("broken"), errors.New("plain")
	var calls atomic.Int32
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/mapped", failWith(fmt.Errorf("load: %w", errNoDeal)))
		app.Public().Get("/listed", failWith(errNoDeal), bites.ErrorStatuses(404))
		app.Public().Get("/hidden", failWith(errNoDeal), bites.Undocumented())
		app.Public().Get("/odd", failWith(errOdd))
		app.Public().Get("/broken", failWith(errBroken))
		app.Public().Get("/plain", failWith(errPlain))
	}, func(o *bites.Options) {
		o.ErrorMapper = func(err error) *bites.StatusError {
			calls.Add(1)
			switch {
			case errors.Is(err, errNoDeal):
				return bites.NotFound("no such deal")
			case errors.Is(err, errOdd):
				return bites.NewError(200, "not an error status")
			case errors.Is(err, errBroken):
				return bites.InternalServerError("broken")
			}
			return nil
		}
	})
	paths := []string{"/mapped", "/listed", "/hidden", "/odd", "/broken", "/plain"}
	for range 3 {
		for _, p := range paths {
			srv.Do(req("GET", p))
		}
	}
	if n := calls.Load(); n != int32(3*len(paths)) {
		t.Errorf("the mapper ran %d times for %d failed requests", n, 3*len(paths))
	}
	log := lb.String()
	if n := strings.Count(log, "does not list"); n != 1 || !strings.Contains(log, "status=404 method=GET route=/mapped") {
		t.Fatalf("want one warning, for /mapped, got %d:\n%s", n, log)
	}
}

type countedStatus struct{ calls *atomic.Int32 }

func (countedStatus) Error() string { return "counted" }

func (c countedStatus) HTTPError() *bites.StatusError {
	c.calls.Add(1)
	return bites.NotFound("no such deal")
}

func TestHTTPErrorIsCalledOncePerAnswerOnADocumentedRoute(t *testing.T) {
	var calls atomic.Int32
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/a", failWith(countedStatus{&calls}))
	})
	srv.Do(req("GET", "/a"))
	if n := calls.Load(); n != 1 {
		t.Errorf("HTTPError ran %d times for one answer", n)
	}
	if !strings.Contains(lb.String(), "status=404 method=GET route=/a") {
		t.Errorf("no warning:\n%s", lb.String())
	}
}

func TestAnAnswerThatListsLocatedErrorsIsNotWarnedOfAsAnotherErrorInTheChain(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Get("/a", func(context.Context, struct {
			Q string `query:"q"`
		}) (struct{}, error) {
			return struct{}{}, errors.Join(bites.InvalidAt("query.q", "names no thing"), bites.NotFound("no such deal"))
		})
	})
	if r := srv.Do(req("GET", "/a?q=x")); r.Status != 400 {
		t.Fatalf("%d %s", r.Status, r.Text())
	}
	if strings.Contains(lb.String(), "does not list") {
		t.Fatalf("warned of a status that was not answered:\n%s", lb.String())
	}
}

func TestAnErrorReturnedToAClientThatLeftIsNotWarnedOf(t *testing.T) {
	started, done := make(chan struct{}), make(chan struct{})
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Use(bites.MiddlewareFunc(func(ctx context.Context, _ bites.Request, next bites.Next) (bites.Response, error) {
			defer close(done)
			return next.Call(ctx), nil
		}))
		app.Public().Get("/a", func(ctx context.Context, _ Empty) (Empty, error) {
			close(started)
			<-ctx.Done()
			return Empty{}, bites.NotFound("no such deal")
		})
	})
	conn := srv.Conn("203.0.113.9:1")
	fmt.Fprint(conn, "GET /a HTTP/1.1\r\nHost: x\r\n\r\n")
	<-started
	conn.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the request did not end")
	}
	if strings.Contains(lb.String(), "does not list") {
		t.Fatalf("warned of an answer nobody was sent:\n%s", lb.String())
	}
}

func TestStatusErrorMemberReadsBackAMemberWithMembersSetByItsWireNameAndNothingElse(t *testing.T) {
	type details struct {
		Conflicts []string
		BlockID   int
		Tagged    string `json:"renamed"`
		hidden    int
	}
	e := bites.Conflict("stale").WithMembers(details{Conflicts: []string{"b1"}, BlockID: 3, Tagged: "x"})
	if v, ok := e.Member("block_id"); !ok || v != 3 {
		t.Fatalf("block_id: %v %v", v, ok)
	}
	if v, ok := e.Member("conflicts"); !ok || len(v.([]string)) != 1 {
		t.Fatalf("conflicts: %v %v", v, ok)
	}
	if v, ok := e.Member("renamed"); !ok || v != "x" {
		t.Fatalf("renamed: %v %v", v, ok)
	}
	for _, name := range []string{"tagged", "hidden", "detail", ""} {
		if v, ok := e.Member(name); ok || v != nil {
			t.Errorf("%q: %v %v", name, v, ok)
		}
	}
	if v, ok := bites.Conflict("plain").Member("block_id"); ok || v != nil {
		t.Fatalf("an error with no members: %v %v", v, ok)
	}
}

func TestStatusErrorCodeReadsBackWhatWithCodeSetAndIsEmptyWithoutOne(t *testing.T) {
	e := bites.Conflict("taken")
	if e.Code() != "" {
		t.Fatalf("code %q before WithCode", e.Code())
	}
	if c := e.WithCode("order_paid"); c.Code() != "order_paid" || e.Code() != "" {
		t.Fatalf("code %q, original %q", c.Code(), e.Code())
	}
}

func TestStatedErrorMembersAreTrackedPerRouteAndWarnWithMethodAndRoute(t *testing.T) {
	srv, lb := startLogged(t, func(app *bites.App) {
		app.Public().Post("/declared", failWith(bites.Conflict("stale").WithMembers(staleBlocks{})), bites.ErrorStatus[staleBlocks](409))
		app.Public().Post("/undeclared", failWith(bites.Conflict("stale").WithMembers(staleBlocks{})), bites.ErrorStatuses(409))
	})
	before := lb.String()
	wantProblem(t, srv.Do(req("POST", "/declared")), 409, `{"title":"Conflict","status":409,"detail":"stale","conflicts":[]}`)
	if lb.String() != before {
		t.Fatalf("declared route warned:\n%s", lb.String()[len(before):])
	}
	wantProblem(t, srv.Do(req("POST", "/undeclared")), 409, `{"title":"Conflict","status":409,"detail":"stale","conflicts":[]}`)
	log := lb.String()
	if !strings.Contains(log, "method=POST") || !strings.Contains(log, "route=/undeclared") || !strings.Contains(log, "ErrorStatus[bites_test.staleBlocks](409)") {
		t.Fatalf("undeclared route did not warn with method and route:\n%s", log)
	}
}

func TestStatusErrorMemberMatchesGoNameAndPromotedEmbeddedFields(t *testing.T) {
	type base struct {
		RetryAfter int
		Shadowed   string
	}
	type details struct {
		base
		BlockID  int
		Shadowed string
	}
	e := bites.Conflict("stale").WithMembers(details{
		base:     base{RetryAfter: 30, Shadowed: "inner"},
		BlockID:  7,
		Shadowed: "outer",
	})
	if v, ok := e.Member("BlockID"); !ok || v != 7 {
		t.Fatalf("BlockID by Go name: %v %v", v, ok)
	}
	if v, ok := e.Member("retry_after"); !ok || v != 30 {
		t.Fatalf("embedded retry_after: %v %v", v, ok)
	}
	if v, ok := e.Member("RetryAfter"); !ok || v != 30 {
		t.Fatalf("embedded RetryAfter: %v %v", v, ok)
	}
	if v, ok := e.Member("shadowed"); !ok || v != "outer" {
		t.Fatalf("outer field must shadow embedded: %v %v", v, ok)
	}
}

func TestStatusErrorHeaderReadsBackWithHeaderCaseInsensitivelyAndHandlesNilAndAbsent(t *testing.T) {
	var nilErr *bites.StatusError
	if v, ok := nilErr.Header("Retry-After"); ok || v != "" {
		t.Fatalf("nil receiver: %q %v", v, ok)
	}

	plain := bites.TooManyRequests("slow down")
	if v, ok := plain.Header("Retry-After"); ok || v != "" {
		t.Fatalf("no headers: %q %v", v, ok)
	}

	e := plain.WithHeader("Retry-After", "30").WithHeader("X-Custom", "first").WithHeader("x-custom", "second")
	if v, ok := e.Header("Retry-After"); !ok || v != "30" {
		t.Fatalf("Retry-After: %q %v", v, ok)
	}
	if v, ok := e.Header("retry-after"); !ok || v != "30" {
		t.Fatalf("retry-after: %q %v", v, ok)
	}
	if v, ok := e.Header("RETRY-AFTER"); !ok || v != "30" {
		t.Fatalf("RETRY-AFTER: %q %v", v, ok)
	}
	if v, ok := e.Header("X-Custom"); !ok || v != "first" {
		t.Fatalf("duplicate header should return first: %q %v", v, ok)
	}
	if v, ok := e.Header("X-Missing"); ok || v != "" {
		t.Fatalf("missing header: %q %v", v, ok)
	}
	if v, ok := e.Header(""); ok || v != "" {
		t.Fatalf("empty name: %q %v", v, ok)
	}
	if v, ok := plain.Header("Retry-After"); ok || v != "" {
		t.Fatalf("original error must stay unchanged: %q %v", v, ok)
	}
}
