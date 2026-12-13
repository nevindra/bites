// Package jobhook is how App.Manage knows a job.Task without the root package importing
// bites/job (ADR 0124): a Task embeds Base, whose unexported method only this package declares,
// so no type outside the module is taken for one.
package jobhook

import "context"

// Spec is the Service a task is: its name and its two functions. The zero Spec is the zero Task.
type Spec struct {
	Name        string
	Start, Stop func(ctx context.Context) error
}

// Base is embedded by job.Task.
type Base struct{ spec Spec }

// New returns the Base of a task that is s.
func New(s Spec) Base { return Base{s} }

// SpecOf is the Spec of b.
func SpecOf(b Base) Spec { return b.spec }

func (b Base) carried() Spec { return b.spec }

type carrier interface{ carried() Spec }

// Of returns the Spec of a value that embeds Base.
func Of(v any) (Spec, bool) {
	c, ok := v.(carrier)
	if !ok {
		return Spec{}, false
	}
	return c.carried(), true
}
