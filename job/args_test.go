package job_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/job"
)

type (
	argsKept struct {
		UserID int64             `json:"user_id"`
		Note   *string           `json:"note,omitzero"`
		Tags   []string          `json:"tags,omitempty"`
		Size   bites.Opt[string] `json:"size"`
		At     time.Time         `json:"at"`
		cache  string            `json:"-"`
	}
	argsNested  struct{ Lines []argsOmitted }
	argsOmitted struct {
		Note *string `json:"note,omitempty"`
	}
	argsOpt struct {
		Size bites.Opt[string] `json:"size,omitempty"`
	}
	argsHidden   struct{ id int }
	argsSecret   struct{ Token bites.Secret }
	argsAny      struct{ Payload map[string]any }
	argsDuration struct{ Wait time.Duration }
)

func TestArgumentsThatReadBackWhatTheyWriteAreKept(t *testing.T) {
	_ = argsKept{cache: ""}
	for name, err := range map[string]error{
		"a struct": job.CheckArgs[argsKept](), "no field": job.CheckArgs[struct{}](), "a string": job.CheckArgs[string](),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestArgumentsThatWouldReachTheHandlerChangedAreRefusedSayingWhatToWrite(t *testing.T) {
	_ = argsHidden{id: 0}
	for _, c := range []struct {
		name string
		err  error
		want []string
	}{
		{"omitempty on a pointer, in a list", job.CheckArgs[argsNested](), []string{"the arguments type argsNested does not read back what it writes: ", ".Lines[].Note is tagged ,omitempty on a *string", `write json:"note,omitzero"`}},
		{"omitempty on an Opt", job.CheckArgs[argsOpt](), []string{"reads back unset", `write json:"size,omitzero"`}},
		{"an unexported field", job.CheckArgs[argsHidden](), []string{"argsHidden.id is unexported", "export it"}},
		{"a Secret", job.CheckArgs[argsSecret](), []string{"argsSecret.Token is a bites.Secret", "the value is lost"}},
		{"an interface", job.CheckArgs[argsAny](), []string{"argsAny.Payload[] is an interface", "json.RawMessage"}},
		{"a Duration", job.CheckArgs[argsDuration](), []string{"argsDuration.Wait is a time.Duration", "int64 of seconds"}},
		{"a channel", job.CheckArgs[chan int](), []string{"chan int", "has no JSON form"}},
	} {
		if c.err == nil {
			t.Errorf("%s is taken", c.name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(c.err.Error(), w) {
				t.Errorf("%s: %q does not say %q", c.name, c.err, w)
			}
		}
	}
}
