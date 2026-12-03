package bites

import (
	"net"
	"testing"
)

// BudgetRoute serves the typed POST /users/{id} of the budget behind mw (none when nil) on an app
// served in memory, and returns the client's connection, so a budget test of a first-party
// middleware in a package of its own (bites/idempotency) measures the route the budget of ADR
// 0003 measures.
func BudgetRoute(t *testing.T, mw Middleware) net.Conn {
	return memRigWith(t, nil, func(a *App) {
		if mw == nil {
			a.Public().Post("/users/{id}", budgetHandler)
			return
		}
		a.Public().Post("/users/{id}", budgetHandler, Use(mw))
	})
}

// KeepAlive is keepAlive: the mallocs per request of one request driven again and again on c.
func KeepAlive(t *testing.T, c net.Conn, request []byte, wantStatus string) float64 {
	return keepAlive(t, c, request, wantStatus)
}

// PostWith is postWith, and TypedBody the body of the budget's typed POST.
var PostWith = postWith

const TypedBody = typedBody
