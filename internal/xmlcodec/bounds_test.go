package xmlcodec

import (
	"encoding/xml"
	"math"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
)

type wideItem struct {
	Name string `xml:"Name"`
	A    string `xml:"A,attr"`
	B    string `xml:"B,attr"`
	C    string `xml:"C,attr"`
	D    string `xml:"D,attr"`
}

type wideRow struct {
	Cell []wideItem `xml:"Cell"`
}

type boundsBody struct {
	XMLName xml.Name   `xml:"boundsBody"`
	Ints    []int      `xml:"Int"`
	Items   []wideItem `xml:"Item"`
	Rows    []wideRow  `xml:"Row"`
	Group   []wideItem `xml:"Group>Item"`
	Unique  []int      `xml:"Unique" validate:"unique"`
}

func compiled[T any](t *testing.T) *Decoder {
	t.Helper()
	d, err := CompileDecoder(reflect.TypeFor[T](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestABodyThatFailsIsNotStoredPastItsFirstMistake(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	d := compiled[boundsBody](t)
	// The least of a few runs, so that a pool filling again or another goroutine is not counted.
	allocated := func(body []byte) uint64 {
		best := uint64(math.MaxUint64)
		var before, after runtime.MemStats
		for range 5 {
			slab := wire.NewSlab(1 << 12)
			errs := new(jsoncodec.Errors)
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
	for _, tc := range []struct{ name, before, item string }{
		{"numbers", "<Int>x</Int>", "<Int>1</Int>"},
		{"empty numbers", "", "<Int/>"},
		{"objects that miss a member", "", "<Item/>"},
		{"a list after a mistake elsewhere", "<Int>x</Int>", "<Item><Name/></Item>"},
		{"a list in each element", "<Int>x</Int>", "<Row><Cell/></Row>"},
		{"a unique list with a bad item", "<Unique>x</Unique>", "<Unique>1</Unique>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const n = 1000
			body := func(n int) []byte {
				return []byte("<boundsBody>" + tc.before + strings.Repeat(tc.item, n) + "</boundsBody>")
			}
			small, large := allocated(body(n)), allocated(body(10*n))
			if large > small+9*n {
				t.Errorf("%d items allocate %d bytes and %d allocate %d", n, small, 10*n, large)
			}
		})
	}
}

func TestTheMistakesOfAnXMLBodyAreTheSameOnceNothingMoreOfItIsStored(t *testing.T) {
	const name = `<Name>a</Name>`
	v, errs, err := decode[boundsBody](t, Options{}, `<boundsBody><Int>1</Int><Int>x</Int><Int>2</Int><Int>y</Int>`+
		`<Item A="" B="" C="" D="">`+name+`</Item><Item A="" B="" C="">`+name+`</Item>`+
		`<Unique>1</Unique><Unique>2</Unique><Unique>1</Unique></boundsBody>`)
	if err != nil {
		t.Fatal(err)
	}
	want := "Int[1]: expected an integer; Int[3]: expected an integer; Item[1].@D: required; Unique[2]: " + wire.UniqueMessage
	if got := locs(errs); got != want {
		t.Errorf("errors\n got  %s\n want %s", got, want)
	}
	if len(v.Ints) != 2 { // the first, and the slot of the one that failed
		t.Errorf("ints stored past the first mistake: %v", v.Ints)
	}

	type counted struct {
		XMLName xml.Name `xml:"counted"`
		Ints    []int    `xml:"Int" validate:"min=2,max=3"`
	}
	for body, want := range map[string]string{
		`<counted><Int>x</Int><Int>1</Int></counted>`:                         "Int[0]: expected an integer",
		`<counted><Int>x</Int><Int>1</Int><Int>y</Int><Int>z</Int></counted>`: "Int[0]: expected an integer; Int[2]: expected an integer; Int: ",
		`<counted><Int>x</Int></counted>`:                                     "Int[0]: expected an integer; Int: ",
	} {
		_, errs, err := decode[counted](t, Options{}, body)
		if got := locs(errs); err != nil || !strings.HasPrefix(got, want) || strings.Count(got, ";") != strings.Count(want, ";") {
			t.Errorf("%s: %v %s", body, err, got)
		}
	}
}

func TestAMistakePastTheCapCostsNoAllocation(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not meaningful under the race detector")
	}
	type body struct {
		XMLName xml.Name   `xml:"body"`
		Ints    []int      `xml:"Int"`
		Lengths []string   `xml:"Length" validate:"dive,min=2"`
		Bounds  []float64  `xml:"Bound" validate:"dive,min=1"`
		Items   []wideItem `xml:"Item"`
	}
	d := compiled[body](t)
	long := strings.Repeat("u", 100)
	for name, item := range map[string]string{
		"not a number":                "<Int>x</Int>",
		"a length":                    "<Length/>",
		"a float bound":               "<Bound>0</Bound>",
		"missing members":             "<Item/>",
		"an unknown element":          "<" + long + "/>",
		"an unknown attribute":        `<Int ` + long + `="">1</Int>`,
		"an unknown attribute of one": `<Item ` + long + `=""/>`,
	} {
		t.Run(name, func(t *testing.T) {
			count := func(n int) float64 {
				b := []byte("<body>" + strings.Repeat("<Int>x</Int>", 30) + strings.Repeat(item, n) + "</body>")
				errs := new(jsoncodec.Errors)
				return testing.AllocsPerRun(20, func() {
					var v body
					errs.Reset()
					d.Decode(b, unsafe.Pointer(&v), wire.NewSlab(1<<20), errs)
				})
			}
			few, many := count(100), count(1100)
			if many > few+100 {
				t.Errorf("100 mistakes cost %v allocations and 1100 cost %v", few, many)
			}
		})
	}
}

// namespaces is a body of n namespace declarations on the root and n elements that look a prefix
// up.
func namespaces(n int) []byte {
	var b strings.Builder
	b.WriteString("<boundsBody")
	for i := range n {
		b.WriteString(" xmlns:p" + strconv.Itoa(i) + `="u"`)
	}
	b.WriteString(">")
	b.WriteString(strings.Repeat("<a/>", n))
	b.WriteString("</boundsBody>")
	return []byte(b.String())
}

func TestDecodingTakesTimeInProportionToTheNamespaceDeclarations(t *testing.T) {
	d := compiled[boundsBody](t)
	fastest := func(body []byte) time.Duration {
		best := time.Duration(math.MaxInt64)
		for range 5 {
			var v boundsBody
			start := time.Now()
			if err := d.Decode(body, unsafe.Pointer(&v), wire.NewSlab(1<<12), new(jsoncodec.Errors)); err != nil {
				t.Fatal(err)
			}
			best = min(best, time.Since(start))
		}
		return best
	}
	// Eighty times the body took 160 times the time with the index and 6,100 times without it. The
	// limit is far from both, since a slow or busy machine is up to three times worse on the large one.
	small, large := fastest(namespaces(500)), fastest(namespaces(40000))
	if large > 1500*small {
		t.Errorf("500 declarations take %v and 40000 take %v", small, large)
	}
}

func TestAPrefixMeansItsNearestDeclarationHoweverManyThereAre(t *testing.T) {
	type named struct {
		XMLName xml.Name `xml:"named"`
		V       int      `xml:"urn:a V"`
		W       int      `xml:"urn:b W"`
	}
	var many strings.Builder
	for i := range 40 {
		many.WriteString(" xmlns:n" + strconv.Itoa(i) + `="urn:x"`)
	}
	for _, body := range []string{
		// Declared before there are many, shadowed by a child among them, and back after it.
		`<named xmlns:p="urn:a" xmlns:q="urn:b"` + many.String() + `><other xmlns:p="urn:b"/><p:V>1</p:V><q:W>2</q:W></named>`,
		// The many come with a child, whose declarations end with it.
		`<named xmlns:p="urn:a" xmlns:q="urn:b"><other` + many.String() + ` xmlns:p="urn:b"/><p:V>1</p:V><q:W>2</q:W></named>`,
		`<named xmlns:p="urn:x"><other` + many.String() + `/><p:V xmlns:p="urn:a">1</p:V><q:W xmlns:q="urn:b">2</q:W></named>`,
	} {
		v, errs, err := decode[named](t, Options{AllowUnknown: true}, body)
		if err != nil || len(errs) != 0 || v.V != 1 || v.W != 2 {
			t.Errorf("%v %v %+v\n%s", err, errs, v, body)
		}
	}
	// A prefix declared by a child is not declared after it.
	_, _, err := decode[named](t, Options{AllowUnknown: true}, `<named><other`+many.String()+`/><n1:V/></named>`)
	if err == nil {
		t.Error("a prefix is still declared after its element ended")
	}
}
