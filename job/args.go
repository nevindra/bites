package job

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"

	"github.com/nevindra/bites/internal/coreapi"
	"github.com/nevindra/bites/internal/roundtrip"
)

// CheckArgs reports why a job queue cannot keep arguments of type T as JSON, and nil when it can. It
// is for a module that stores jobs: pg/jobs and sqlite/jobs call it for each Kind, so an application
// does not. The error names the field and what to write instead, for a T that encoding/json/v2 cannot
// write and for one that does not read back what it writes, since the handler would then run with
// other arguments than the ones enqueued: an unexported field, an interface, a bites.Secret or
// bites.Key, a time.Duration, and omitempty on a pointer, an Opt or a Null, which leaves out a value
// that is "" or empty. A field tagged json:"-" is left out on purpose and is not looked at. It is
// the rule a session and a sealed value are held to.
func CheckArgs[T any]() error {
	t := reflect.TypeFor[T]()
	label := coreapi.TypeLabel(t)
	if m := roundtrip.Mistake(t, label); m != "" {
		return errors.New("the arguments type " + label + " does not read back what it writes: " + m)
	}
	var zero T
	if _, err := json.Marshal(zero); err != nil {
		return fmt.Errorf("the arguments type %s cannot be encoded as JSON: %w; give a type of JSON values, such as a struct of strings and numbers", label, err)
	}
	return nil
}
