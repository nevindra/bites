package jsoncodec

import (
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/nevindra/bites/internal/wire"
)

type wideItem struct {
	Name, A, B, C, D string
}

type boundsBody struct {
	Ints   []int                       `json:"ints,omitzero"`
	Items  []wideItem                  `json:"items,omitzero"`
	Rows   [][]wideItem                `json:"rows,omitzero"`
	Lists  []struct{ Wide []wideItem } `json:"lists,omitzero"`
	Named  map[string]wideItem         `json:"named,omitzero"`
	Counts map[string]int              `json:"counts,omitzero"`
	Unique []int                       `json:"unique,omitzero" validate:"unique"`
}

// allocated is the bytes a decode of body allocates: the least of a few runs, so that a pool
// filling again or another goroutine is not counted.
func allocated(t *testing.T, d *Decoder, body []byte) uint64 {
	t.Helper()
	best := uint64(math.MaxUint64)
	var before, after runtime.MemStats
	for range 5 {
		slab := wire.NewSlab(1 << 12)
		errs := new(Errors)
		var v boundsBody
		runtime.ReadMemStats(&before)
		err := d.Decode(body, unsafe.Pointer(&v), slab, errs)
		runtime.ReadMemStats(&after)
		if err != nil || len(errs.List) == 0 {
			t.Fatal("want a body that fails", err, errs.List)
		}
		best = min(best, after.TotalAlloc-before.TotalAlloc)
	}
	return best
}

func repeated(n int, item func(i int) string) string {
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(item(i))
	}
	return b.String()
}

func TestABodyThatFailsIsNotStoredPastItsFirstMistake(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	d, err := CompileDecoder(reflect.TypeFor[boundsBody](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	same := func(s string) func(int) string { return func(int) string { return s } }
	for _, tc := range []struct {
		name string
		body func(n int) string
		// perItem is the most bytes one more item may cost. An object's names are remembered by
		// the tokenizer to refuse a repeated one, about 150 bytes a member, so a map's member is not free.
		perItem uint64
	}{
		{"numbers after a bad one", func(n int) string { return `{"ints":["x",` + repeated(n, same("1")) + `]}` }, 1},
		{"objects that miss a member", func(n int) string { return `{"items":[` + repeated(n, same("{}")) + `]}` }, 1},
		{"a list after a mistake elsewhere", func(n int) string { return `{"ints":["x"],"items":[` + repeated(n, same("{}")) + `]}` }, 1},
		{"a list in each element", func(n int) string { return `{"rows":[` + repeated(n, same("[{}]")) + `]}` }, 1},
		{"a list in a struct in each element", func(n int) string { return `{"lists":[` + repeated(n, same(`{"wide":[{}]}`)) + `]}` }, 1},
		{"a unique list with a bad item", func(n int) string { return `{"unique":["x",` + repeated(n, strconv.Itoa) + `]}` }, 1},
		{"a map of objects", func(n int) string {
			return `{"named":{` + repeated(n, func(i int) string { return fmt.Sprintf(`"k%d":{}`, i) }) + `}}`
		}, 200},
		{"a map of numbers", func(n int) string {
			return `{"ints":["x"],"counts":{` + repeated(n, func(i int) string { return fmt.Sprintf(`"k%d":1`, i) }) + `}}`
		}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const n = 1000
			small, large := allocated(t, d, []byte(tc.body(n))), allocated(t, d, []byte(tc.body(10*n)))
			if large > small+9*n*tc.perItem {
				t.Errorf("%d items allocate %d bytes and %d allocate %d: want at most %d more an item",
					n, small, 10*n, large, tc.perItem)
			}
		})
	}
}

func TestTheMistakesOfABodyAreTheSameOnceNothingMoreOfItIsStored(t *testing.T) {
	body := `{"ints":[1,"x",2,"y"],"items":[{"name":"a","a":"","b":"","c":"","d":""},{"name":1,"a":"","b":"","c":"","d":""}],` +
		`"named":{"k":{"name":2,"a":"","b":"","c":"","d":""}},"unique":[1,2,1],"rows":[],"lists":[],"counts":{}}`
	v, errs, err := decodeInto[boundsBody](t, Options{}, body)
	if err != nil {
		t.Fatal(err)
	}
	wantErrors(t, errs,
		FieldError{Location: "ints[1]", Message: "expected an integer"},
		FieldError{Location: "ints[3]", Message: "expected an integer"},
		FieldError{Location: "items[1].name", Message: "expected a string"},
		FieldError{Location: "named.k.name", Message: "expected a string"},
		FieldError{Location: "unique[2]", Message: wire.UniqueMessage},
	)
	if len(v.Ints) != 2 { // the first, and the slot of the one that failed
		t.Errorf("ints stored past the first mistake: %v", v.Ints)
	}

	_, errs, err = decodeInto[boundsBody](t, Options{}, `{"ints":[`+repeated(30, func(int) string { return `"x"` })+`],"unique":[1,1]}`)
	if err != nil || len(errs.List) != 20 || !errs.Truncated || errs.List[19].Location != "ints[19]" {
		t.Errorf("past the cap: %v %d %v", err, len(errs.List), errs.Truncated)
	}
}

func TestALongMapKeyIsCutInAMistakesLocation(t *testing.T) {
	type body struct {
		M map[string]int `json:"m"`
	}
	for _, tc := range []struct{ name, key, want string }{
		{"ascii", strings.Repeat("a", 1<<20), strings.Repeat("a", 64)},
		{"between characters", "a" + strings.Repeat("é", 100), "a" + strings.Repeat("é", 31)},
		{"a short key", "k", "k"},
	} {
		_, errs, err := decodeInto[body](t, Options{}, `{"m":{"`+tc.key+`":"x"}}`)
		if err != nil || len(errs.List) != 1 || errs.List[0].Location != "m."+tc.want {
			t.Errorf("%s: %v %+v", tc.name, err, errs.List)
		}
	}
	v, errs, err := decodeInto[body](t, Options{}, `{"m":{"`+strings.Repeat("a", 100)+`":1}}`)
	if err != nil || len(errs.List) != 0 || v.M[strings.Repeat("a", 100)] != 1 {
		t.Errorf("a long key that is valid is kept whole: %v %v %v", err, errs.List, v.M)
	}
}

func TestAMistakePastTheCapCostsNoAllocation(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	type body struct {
		Lengths []string   `json:"lengths,omitzero" validate:"dive,min=2"`
		Formats []string   `json:"formats,omitzero" validate:"dive,email"`
		Bounds  []float64  `json:"bounds,omitzero" validate:"dive,min=1"`
		Steps   []float64  `json:"steps,omitzero" validate:"dive,multipleof=0.5"`
		Objects []struct{} `json:"objects,omitzero"`
	}
	d, err := CompileDecoder(reflect.TypeFor[body](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("u", 100)
	for name, list := range map[string]func(n int) string{
		"a length":         func(n int) string { return `{"lengths":[` + repeated(n, func(int) string { return `""` }) + `]}` },
		"a format":         func(n int) string { return `{"formats":[` + repeated(n, func(int) string { return `"x"` }) + `]}` },
		"a float bound":    func(n int) string { return `{"bounds":[` + repeated(n, func(int) string { return `0` }) + `]}` },
		"a float multiple": func(n int) string { return `{"steps":[` + repeated(n, func(int) string { return `0.1` }) + `]}` },
		"an unknown long name": func(n int) string {
			return `{"objects":[` + repeated(n, func(int) string { return `{"` + long + `":1}` }) + `]}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			count := func(n int) float64 {
				b := []byte(list(n))
				slab := wire.NewSlab(1 << 20)
				errs := new(Errors)
				return testing.AllocsPerRun(20, func() {
					var v body
					errs.Reset()
					slab = wire.NewSlab(1 << 20)
					d.DecodeTokens(b, unsafe.Pointer(&v), slab, errs)
				})
			}
			few, many := count(100), count(1100)
			if many > few+100 {
				t.Errorf("100 mistakes cost %v allocations and 1100 cost %v", few, many)
			}
		})
	}
}
