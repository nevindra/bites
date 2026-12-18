package xmlcodec

import (
	"encoding/xml"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"
	"uuid"

	"github.com/nevindra/bites/internal/jsoncodec"
	"github.com/nevindra/bites/internal/wire"
)

type line struct {
	SKU string `xml:"SKU" validate:"min=1"`
	Qty int    `xml:"Qty" validate:"min=1"`
}

type order struct {
	XMLName xml.Name            `xml:"urn:shop Order"`
	ID      string              `xml:"id,attr" validate:"min=1"`
	Qty     int                 `xml:"Qty" validate:"min=1"`
	Note    wire.Opt[string]    `xml:"Note"`
	Lines   []line              `xml:"Line" validate:"min=1"`
	Tags    []string            `xml:"Tags>Tag"`
	When    wire.Opt[time.Time] `xml:"When"`
}

func decode[T any](t *testing.T, o Options, body string) (T, []jsoncodec.FieldError, error) {
	t.Helper()
	d, err := CompileDecoder(reflect.TypeFor[T](), o)
	if err != nil {
		t.Fatal(err)
	}
	var v T
	var errs jsoncodec.Errors
	err = d.Decode([]byte(body), unsafe.Pointer(&v), wire.NewSlab(4096), &errs)
	return v, errs.List, err
}

func locs(errs []jsoncodec.FieldError) string {
	var b []string
	for _, e := range errs {
		b = append(b, e.Location+": "+e.Message)
	}
	return strings.Join(b, "; ")
}

const good = `<?xml version="1.0" encoding="UTF-8"?>
<Order xmlns="urn:shop" id="o-1"><Qty>2</Qty><Note>gift &amp; wrap</Note><Line><SKU>A-1</SKU><Qty>1</Qty></Line><Line><SKU>B-2</SKU><Qty> 3 </Qty></Line><Tags><Tag>x</Tag><Tag>y</Tag></Tags></Order>`

func TestAWellFormedOrderDecodesIntoItsStruct(t *testing.T) {
	o, errs, err := decode[order](t, Options{}, good)
	if err != nil || len(errs) > 0 {
		t.Fatalf("err %v, errs %s", err, locs(errs))
	}
	if o.ID != "o-1" || o.Qty != 2 || o.Note.Or("") != "gift & wrap" || len(o.Lines) != 2 || o.Lines[1].Qty != 3 || o.Lines[1].SKU != "B-2" {
		t.Fatalf("decoded %+v", o)
	}
	if strings.Join(o.Tags, ",") != "x,y" || o.When.IsSet() {
		t.Fatalf("tags %v, when %v", o.Tags, o.When)
	}
	if o.XMLName != (xml.Name{Space: "urn:shop", Local: "Order"}) {
		t.Fatalf("XMLName %v", o.XMLName)
	}
}

func TestEveryMistakeInAValueIsLocatedByItsWireName(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"an unknown element", `<Order xmlns="urn:shop" id="1"><Qty>2</Qty><Qtty>3</Qtty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, "Qtty: unknown field"},
		{"an unknown attribute", `<Order xmlns="urn:shop" id="1" admin="true"><Qty>2</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, "@admin: unknown field"},
		{"a duplicate element", `<Order xmlns="urn:shop" id="1"><Qty>2</Qty><Qty>9</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, "Qty: sent more than once"},
		{"a missing element and attribute", `<Order xmlns="urn:shop"><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, "@id: required; Qty: required"},
		{"a value that is not a number", `<Order xmlns="urn:shop" id="1"><Qty>two</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, "Qty: expected an integer"},
		{"a rule in a list element", `<Order xmlns="urn:shop" id="1"><Qty>2</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line><Line><SKU></SKU><Qty>0</Qty></Line></Order>`, "Line[1].SKU: must be at least 1 character; Line[1].Qty: expected an integer of at least 1"},
		{"a list under its minimum", `<Order xmlns="urn:shop" id="1"><Qty>2</Qty></Order>`, "Line: must have at least 1 item"},
		{"an element inside a value", `<Order xmlns="urn:shop" id="1"><Qty><b>2</b></Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, "Qty: expected text, not an element"},
		{"text where elements are", `<Order xmlns="urn:shop" id="1">hello<Qty>2</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, ": expected elements, not text"},
		{"a missing member of an a>b group", `<Order xmlns="urn:shop" id="1"><Qty>2</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line><Tags><Tag>x</Tag><Tg/></Tags></Order>`, "Tags.Tg: unknown field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, errs, err := decode[order](t, Options{}, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if got := locs(errs); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestAnUnknownMemberIsAcceptedWhenTheRouteSaysSo(t *testing.T) {
	_, errs, err := decode[order](t, Options{AllowUnknown: true}, `<Order xmlns="urn:shop" id="1" extra="x"><Qty>2</Qty><New><Deep/></New><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`)
	if err != nil || len(errs) > 0 {
		t.Fatalf("err %v, errs %s", err, locs(errs))
	}
}

func TestAMistakeThatEndsTheBodyIsABodyErrorWithItsStatus(t *testing.T) {
	deep := `<Order xmlns="urn:shop" id="1"><X>` + strings.Repeat("<a>", 100) + strings.Repeat("</a>", 100) + `</X></Order>`
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"a DTD with an entity", `<!DOCTYPE Order [<!ENTITY e "boom">]><Order xmlns="urn:shop"/>`, 400, msgDTD},
		{"an external entity", `<!DOCTYPE Order [<!ENTITY e SYSTEM "file:///etc/passwd">]><Order xmlns="urn:shop"><Note>&e;</Note></Order>`, 400, msgDTD},
		{"an undefined entity", `<Order xmlns="urn:shop"><Note>&e;</Note></Order>`, 400, "invalid XML at byte"},
		{"elements nested past MaxDepth, though skipped", deep, 400, msgNested},
		{"a second root", `<Order xmlns="urn:shop" id="1"><Qty>1</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order><Order/>`, 400, msgTrailing},
		{"text after the root", `<Order xmlns="urn:shop" id="1"><Qty>1</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>junk`, 400, msgTrailing},
		{"a wrong root", `<Invoice xmlns="urn:shop"/>`, 400, "expected the element Order in the namespace urn:shop"},
		{"a wrong namespace", `<Order xmlns="urn:other"/>`, 400, "expected the element Order in the namespace urn:shop"},
		{"ISO-8859-1", `<?xml version="1.0" encoding="ISO-8859-1"?><Order xmlns="urn:shop"/>`, 415, `the body must be encoded as UTF-8, not "ISO-8859-1"`},
		{"a mismatched end tag", `<Order xmlns="urn:shop"><Qty>1</Note></Order>`, 400, "invalid XML at byte"},
		{"a truncated body", `<Order xmlns="urn:shop"><Qty>1</Qty>`, 400, "unexpected end of XML at byte"},
		{"no element at all", `<!-- nothing -->`, 400, msgNoRoot},
		{"an undeclared prefix", `<s:Order/>`, 400, "invalid XML at byte"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := decode[order](t, Options{MaxDepth: 32}, tc.body)
			be, ok := err.(*BodyError)
			if !ok {
				t.Fatalf("err = %v, want a BodyError", err)
			}
			if be.Status != tc.status || !strings.HasPrefix(be.Message, tc.want) {
				t.Errorf("got %d %q, want %d %q", be.Status, be.Message, tc.status, tc.want)
			}
		})
	}
}

func TestPrefixesAndAByteOrderMarkAreRead(t *testing.T) {
	o, errs, err := decode[order](t, Options{}, "\xef\xbb\xbf"+`<s:Order xmlns:s="urn:shop" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="urn:shop x.xsd" id="1"><s:Qty>2</s:Qty><s:Line><s:SKU><![CDATA[a<b]]></s:SKU><s:Qty>1</s:Qty></s:Line></s:Order>`)
	if err != nil || len(errs) > 0 {
		t.Fatalf("err %v, errs %s", err, locs(errs))
	}
	if o.Lines[0].SKU != "a<b" || o.Qty != 2 {
		t.Fatalf("decoded %+v", o)
	}
}

// envelope is a SOAP-like request: an envelope in one namespace whose body holds an element of
// another.
type envelope struct {
	XMLName xml.Name `xml:"http://schemas.xmlsoap.org/soap/envelope/ Envelope"`
	Body    struct {
		Ping ping `xml:"urn:svc Ping"`
	} `xml:"http://schemas.xmlsoap.org/soap/envelope/ Body"`
}

type ping struct {
	Seq  int    `xml:"Seq"`
	Text string `xml:",chardata"`
}

func TestANamespacedEnvelopeRoundTrips(t *testing.T) {
	body := `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><p:Ping xmlns:p="urn:svc">hi<p:Seq>7</p:Seq></p:Ping></soap:Body></soap:Envelope>`
	e, errs, err := decode[envelope](t, Options{}, body)
	if err != nil || len(errs) > 0 {
		t.Fatalf("err %v, errs %s", err, locs(errs))
	}
	if e.Body.Ping.Seq != 7 || e.Body.Ping.Text != "hi" {
		t.Fatalf("decoded %+v", e)
	}
	enc, err := CompileEncoder(reflect.TypeFor[envelope]())
	if err != nil {
		t.Fatal(err)
	}
	out, err := enc.Append(nil, unsafe.Pointer(&e))
	if err != nil {
		t.Fatal(err)
	}
	want := `<Envelope xmlns="http://schemas.xmlsoap.org/soap/envelope/"><Body><Ping xmlns="urn:svc">hi<Seq>7</Seq></Ping></Body></Envelope>`
	if string(out) != want {
		t.Fatalf("encoded\n %s\nwant\n %s", out, want)
	}
}

// The encoder's output reads back through encoding/xml as the same value, and what encoding/xml
// writes reads back through the decoder as the same value: the two agree on the documents both
// accept.
func TestTheCodecAgreesWithEncodingXML(t *testing.T) {
	type plain struct {
		XMLName xml.Name `xml:"urn:shop Order"`
		ID      string   `xml:"id,attr"`
		Qty     int      `xml:"Qty"`
		Price   float64  `xml:"Price"`
		Note    string   `xml:"Note"`
		Lines   []line   `xml:"Line"`
		Tags    []string `xml:"Tags>Tag"`
		Ok      bool     `xml:"Ok"`
	}
	v := plain{ID: `a"b'<&>`, Qty: -3, Price: 1.25, Note: "tab\tnl\ncr\r & <x> \x01", Lines: []line{{"A", 1}, {"B", 2}}, Tags: []string{"x", "y"}, Ok: true}
	enc, err := CompileEncoder(reflect.TypeFor[plain]())
	if err != nil {
		t.Fatal(err)
	}
	out, err := enc.Append(nil, unsafe.Pointer(&v))
	if err != nil {
		t.Fatal(err)
	}
	var back plain
	if err := xml.Unmarshal(out, &back); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := v
	want.Note = "tab\tnl\ncr\r & <x> �"
	want.XMLName = xml.Name{Space: "urn:shop", Local: "Order"}
	if !reflect.DeepEqual(back, want) {
		t.Fatalf("encoding/xml read\n %+v\nwant\n %+v\nfrom %s", back, want, out)
	}
	std, err := xml.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	mine, errs, err := decode[plain](t, Options{}, string(std))
	if err != nil || len(errs) > 0 {
		t.Fatalf("err %v, errs %s, from %s", err, locs(errs), std)
	}
	if !reflect.DeepEqual(mine, want) {
		t.Fatalf("the decoder read\n %+v\nwant\n %+v\nfrom %s", mine, want, std)
	}
	if std2 := string(std); !strings.Contains(string(out), "<Tags><Tag>x</Tag><Tag>y</Tag></Tags>") || !strings.Contains(std2, "<Tags><Tag>x</Tag>") {
		t.Fatalf("a>b differs: %s vs %s", out, std)
	}
}

type money struct {
	Currency string           `xml:"urn:iso cur,attr"`
	Amount   wire.Opt[string] `xml:",chardata"`
}

type invoice struct {
	XMLName xml.Name        `xml:"Invoice"`
	Total   wire.Opt[money] `xml:"Total"`
	Server  string          `xml:"Server" validate:"readonly"`
	Box     wire.Opt[int]   `xml:"Ship>Box"`
}

func TestANamespacedAttributeAnOptStructAndOptTextRoundTrip(t *testing.T) {
	v, errs, err := decode[invoice](t, Options{}, `<Invoice><Total xmlns:i="urn:iso" i:cur="EUR"> 12.50 </Total></Invoice>`)
	if err != nil || len(errs) > 0 {
		t.Fatalf("err %v, errs %s", err, locs(errs))
	}
	m, ok := v.Total.Get()
	if !ok || m.Currency != "EUR" || m.Amount.Or("") != " 12.50 " || v.Box.IsSet() {
		t.Fatalf("decoded %+v", v)
	}
	v2, errs, _ := decode[invoice](t, Options{}, `<Invoice><Total xmlns:i="urn:iso" i:cur="EUR"/></Invoice>`)
	if len(errs) > 0 || v2.Total.Or(money{}).Amount.IsSet() {
		t.Fatalf("empty text of an Opt chardata: %+v, %s", v2, locs(errs))
	}
	enc, err := CompileEncoder(reflect.TypeFor[invoice]())
	if err != nil {
		t.Fatal(err)
	}
	out, err := enc.Append(nil, unsafe.Pointer(&v))
	if err != nil {
		t.Fatal(err)
	}
	// The empty a>b group (Ship) is left out, as is the absent Box inside it.
	if want := `<Invoice><Total xmlns:a0="urn:iso" a0:cur="EUR"> 12.50 </Total><Server></Server></Invoice>`; string(out) != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
	back, errs, err := decode[invoice](t, Options{}, strings.Replace(string(out), "<Server></Server>", "", 1))
	if err != nil || len(errs) > 0 || back.Total.Or(money{}).Currency != "EUR" {
		t.Fatalf("read back %+v, %v, %s", back, err, locs(errs))
	}
}

func TestAReadOnlyMemberSentIsA400AndAMissingOneIsNot(t *testing.T) {
	_, errs, err := decode[invoice](t, Options{}, `<Invoice><Server>x</Server><Ship><Box>2</Box></Ship></Invoice>`)
	if err != nil {
		t.Fatal(err)
	}
	if got := locs(errs); got != "Server: is set by the server: leave it out" {
		t.Fatalf("got %s", got)
	}
}

func TestAnAbsentOptIsLeftOutOfTheAnswer(t *testing.T) {
	enc, err := CompileEncoder(reflect.TypeFor[order]())
	if err != nil {
		t.Fatal(err)
	}
	v := order{ID: "1", Qty: 2, Lines: []line{{"A", 1}}}
	out, err := enc.Append(nil, unsafe.Pointer(&v))
	if err != nil {
		t.Fatal(err)
	}
	if want := `<Order xmlns="urn:shop" id="1"><Qty>2</Qty><Line><SKU>A</SKU><Qty>1</Qty></Line></Order>`; string(out) != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
}

func TestEveryMisuseOfAnXMLTypeIsRefusedWithWhatToWrite(t *testing.T) {
	type noTag struct {
		XMLName xml.Name `xml:"R"`
		Qty     int
	}
	type omit struct {
		XMLName xml.Name `xml:"R"`
		Qty     int      `xml:"Qty,omitempty"`
	}
	type inner struct {
		XMLName xml.Name `xml:"R"`
		Raw     string   `xml:",innerxml"`
	}
	type anyEl struct {
		XMLName xml.Name `xml:"R"`
		Raw     string   `xml:",any"`
	}
	type comment struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:",comment"`
	}
	type iface struct {
		XMLName xml.Name `xml:"R"`
		V       any      `xml:"V"`
	}
	type ptr struct {
		XMLName xml.Name `xml:"R"`
		V       *int     `xml:"V"`
	}
	type jsonTag struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V" json:"v"`
	}
	type null struct {
		XMLName xml.Name       `xml:"R"`
		V       wire.Null[int] `xml:"V"`
	}
	type noName struct {
		XMLName xml.Name
		V       int `xml:"V"`
	}
	type twice struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"urn:x V"`
	}
	type grpClash struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"V>W"`
	}
	type rec struct {
		XMLName xml.Name `xml:"R"`
		Kids    []rec    `xml:"R"`
	}
	type mapT struct {
		XMLName xml.Name       `xml:"R"`
		M       map[string]int `xml:"M"`
	}
	type optList struct {
		XMLName xml.Name           `xml:"R"`
		L       wire.Opt[[]string] `xml:"L"`
	}
	for _, tc := range []struct {
		t    reflect.Type
		want string
	}{
		{reflect.TypeFor[noTag](), `noTag.Qty has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"Qty" (or xml:"qty,attr" for an attribute)`},
		{reflect.TypeFor[omit](), `omit.Qty is tagged ,omitempty, which bites does not read: a member that may be absent is an Opt[T], left out when it is unset, so drop ,omitempty and make the field Opt[int]`},
		{reflect.TypeFor[inner](), `inner.Raw is tagged ,innerxml, which bites does not read: the raw markup of an element is mixed content no type can check; type its children as members, or take the whole body as Raw[T] or []byte`},
		{reflect.TypeFor[anyEl](), `anyEl.Raw is tagged ,any, which bites does not read: a member that takes any element is one no type can check; name each element the integration sends with a member of its own`},
		{reflect.TypeFor[comment](), `comment.C is tagged ,comment, which bites does not read: a comment carries no data; drop the field`},
		{reflect.TypeFor[iface](), `iface.V is an interface, whose shape no type states: give it the type of the element the integration sends`},
		{reflect.TypeFor[ptr](), `ptr.V is a pointer, which cannot say whether nil meant absent: use Opt[int] for an element that may be absent`},
		{reflect.TypeFor[jsonTag](), `jsonTag.V has a json tag inside an XML struct, which reads xml tags only: drop the json tag, or give the JSON shape a type of its own`},
		{reflect.TypeFor[null](), `null.V is a Null, but xsi:nil is not read yet: use Opt[int] for an element that may be absent`},
		{reflect.TypeFor[noName](), `noName.XMLName has no xml tag; the root element is named by its integration, so write xml:"noName", or xml:"urn:example noName" with its namespace`},
		{reflect.TypeFor[twice](), `twice.B and twice.A are both the element "V"`},
		{reflect.TypeFor[grpClash](), `grpClash.B is tagged with a path through "V", but grpClash.A is the element "V" itself: an element is a value or a group of members, so move grpClash.B into the struct of grpClash.A`},
		{reflect.TypeFor[rec](), `rec.Kids[] holds rec again inside itself; a recursive XML type is not read: give the inner element a type of its own`},
		{reflect.TypeFor[mapT](), `mapT.M is a map, which XML has no form for: use a slice of a struct, with the key as an attribute`},
		{reflect.TypeFor[optList](), `optList.L is an Opt of a list; an XML list is its repeated elements and none is an empty list, so drop the Opt (and write validate:"min=1" when one is required)`},
	} {
		t.Run(tc.t.Name(), func(t *testing.T) {
			_, err := CompileDecoder(tc.t, Options{})
			if err == nil || err.Error() != tc.want {
				t.Errorf("got  %v\nwant %s", err, tc.want)
			}
		})
	}
}

func TestAValueWithAChildElementIsNotDecodedFromWhatTextIsLeft(t *testing.T) {
	type r struct {
		XMLName xml.Name         `xml:"R"`
		Qty     int              `xml:"Qty"`
		Name    string           `xml:"Name" validate:"min=1"`
		Note    wire.Opt[string] `xml:"Note"`
		Tags    []int            `xml:"Tag"`
	}
	v, errs, err := decode[r](t, Options{}, `<R><Qty>12<bad/>3</Qty><Name><bad/></Name><Note>a<b/>c</Note><Tag><x/></Tag><Tag>2</Tag></R>`)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Qty: expected text, not an element; Name: expected text, not an element; Note: expected text, not an element; Tag[0]: expected text, not an element"
	if got := locs(errs); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if v.Qty != 0 || v.Note.IsSet() || len(v.Tags) != 2 || v.Tags[1] != 2 {
		t.Errorf("decoded %+v, want nothing stored from the broken values", v)
	}
}

func TestAnAttributeWithAnUndeclaredPrefixEndsTheBody(t *testing.T) {
	for name, body := range map[string]string{
		"on the root":                       `<Order xmlns="urn:shop" bogus:id="1"/>`,
		"on a member":                       `<Order xmlns="urn:shop"><Qty bogus:n="1">1</Qty></Order>`,
		"on a skipped element":              `<Order xmlns="urn:shop"><New bogus:n="1"/></Order>`,
		"a prefix declared only on a child": `<Order xmlns="urn:shop" p:id="1"><Qty xmlns:p="urn:x">1</Qty></Order>`,
		"a prefix bound to nothing":         `<Order xmlns="urn:shop" xmlns:p="" p:id="1"/>`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := decode[order](t, Options{AllowUnknown: true}, body)
			be, ok := err.(*BodyError)
			if !ok || be.Status != 400 || !strings.HasPrefix(be.Message, "invalid XML at byte") {
				t.Errorf("err = %v, want a 400 invalid XML", err)
			}
		})
	}
	// The declaration may come after the attribute it covers, on the same element.
	_, _, err := decode[order](t, Options{AllowUnknown: true}, `<Order xmlns="urn:shop" p:x="1" xmlns:p="urn:x"/>`)
	if err != nil {
		t.Errorf("a prefix declared later on the element: %v", err)
	}
}

func TestANamespacedAttributeDoesNotFillAnAttributeWithNoNamespace(t *testing.T) {
	const body = `<Order xmlns="urn:shop" xmlns:foo="urn:other" foo:id="stolen"><Qty>1</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`
	v, errs, err := decode[order](t, Options{}, body)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := locs(errs), "@id: unknown field; @id: required"; got != want || v.ID != "" {
		t.Errorf("ID %q, errs %s; want %s", v.ID, got, want)
	}
	// The element's own namespace is no exception: a prefixed attribute is in a namespace.
	_, errs, _ = decode[order](t, Options{}, strings.Replace(body, "urn:other", "urn:shop", 1))
	if got, want := locs(errs), "@id: unknown field; @id: required"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	v, errs, _ = decode[order](t, Options{AllowUnknown: true}, strings.Replace(body, `foo:id="stolen"`, `foo:id="x" id="mine"`, 1))
	if len(errs) > 0 || v.ID != "mine" {
		t.Errorf("ID %q, errs %s; want mine", v.ID, locs(errs))
	}
}

func TestTheXMLNamespaceIsReadAndWrittenAsTheXMLPrefix(t *testing.T) {
	type r struct {
		XMLName xml.Name `xml:"R"`
		Lang    string   `xml:"http://www.w3.org/XML/1998/namespace lang,attr"`
	}
	v, errs, err := decode[r](t, Options{}, `<R xml:lang="en"/>`)
	if err != nil || len(errs) > 0 || v.Lang != "en" {
		t.Fatalf("decoded %+v, %v, %s", v, err, locs(errs))
	}
	if got := encodeString(t, &v); got != `<R xml:lang="en"></R>` {
		t.Errorf("encoded %s", got)
	}
}

func encodeString[T any](t *testing.T, v *T) string {
	t.Helper()
	enc, err := CompileEncoder(reflect.TypeFor[T]())
	if err != nil {
		t.Fatal(err)
	}
	out, err := enc.Append(nil, unsafe.Pointer(v))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// rootTagged is a struct whose XMLName has the xml tag v.
func rootTagged(v string) reflect.Type {
	return reflect.StructOf([]reflect.StructField{{Name: "XMLName", Type: reflect.TypeFor[xml.Name](), Tag: reflect.StructTag(`xml:"` + v + `"`)}})
}

func TestANameAnEncoderCannotWriteIsRefused(t *testing.T) {
	for _, tc := range []struct {
		t    reflect.Type
		want string
	}{
		// Built here: go vet refuses these tags in source, and an application's build does not.
		{rootTagged("urn:example "), `has the name "", which is not an XML name`},
		{rootTagged("urn:example a b"), `has the name "a b", which is not an XML name`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"s:R"`
		}](), `has the name "s:R": a tag takes no prefix, so give the namespace itself, as xml:"urn:example R"`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"xml:lang,attr"`
		}](), `as xml:"http://www.w3.org/XML/1998/namespace lang,attr"`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"a<b"`
		}](), `has the name "a<b", which is not an XML name`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"a\"b,attr"`
		}](), `which is not an XML name`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"1a"`
		}](), `has the name "1a", which is not an XML name`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"a/>b>c"`
		}](), `has the name "a/", which is not an XML name`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"xmlns,attr"`
		}](), `is the attribute xmlns, which declares a namespace`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"http://www.w3.org/2000/xmlns/ a,attr"`
		}](), `which is the one of namespace declarations`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"http://www.w3.org/2000/xmlns/ R"`
		}](), `which is the one of namespace declarations`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       string   `xml:"http://www.w3.org/XML/1998/namespace a"`
		}](), `which holds only the attributes`},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"http://www.w3.org/XML/1998/namespace R"`
		}](), `which holds only the attributes`},
	} {
		_, errD := CompileDecoder(tc.t, Options{})
		_, errE := CompileEncoder(tc.t)
		for dir, err := range map[string]error{"decoder": errD, "encoder": errE} {
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s of %s: got %v, want %q", dir, tc.t, err, tc.want)
			}
		}
	}
	type ok struct {
		XMLName xml.Name `xml:"Ünicode_name-1.0"`
		A       string   `xml:"_a,attr"`
	}
	if _, err := CompileEncoder(reflect.TypeFor[ok]()); err != nil {
		t.Errorf("a valid name: %v", err)
	}
}

// code writes itself and cannot read itself; csv reads itself and cannot write itself.
type code struct{ v string }

func (c code) MarshalText() ([]byte, error) { return []byte("c-" + c.v), nil }

type appendedCode struct{ v string }

func (c *appendedCode) AppendText(b []byte) ([]byte, error) { return append(b, c.v...), nil }

type blob []byte

func (b blob) MarshalText() ([]byte, error) { return []byte("blob"), nil }

func TestATypeThatOnlyWritesItselfIsTextToAnEncoder(t *testing.T) {
	type r struct {
		XMLName xml.Name       `xml:"R"`
		A       code           `xml:"a,attr"`
		E       appendedCode   `xml:"E"`
		O       wire.Opt[code] `xml:"O"`
		L       []code         `xml:"L"`
		B       wire.Opt[blob] `xml:"B"`
	}
	v := r{A: code{"1"}, E: appendedCode{"2"}, L: []code{{"3"}}}
	if got, want := encodeString(t, &v), `<R a="c-1"><E>2</E><L>c-3</L></R>`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if _, err := CompileDecoder(reflect.TypeFor[r](), Options{}); err == nil {
		t.Error("a decoder has no way to read the attribute")
	}
	sh, err := Describe(reflect.TypeFor[r](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range sh.Members {
		if m.Struct != nil {
			t.Errorf("%s is described as a struct", m.GoPath)
		}
	}
	type chardata struct {
		XMLName xml.Name `xml:"R"`
		V       code     `xml:",chardata"`
	}
	if got := encodeString(t, &chardata{V: code{"x"}}); got != `<R>c-x</R>` {
		t.Errorf("chardata: %s", got)
	}
}

// both has members of its own and writes itself as text: a decoder, and so Describe, reads it by
// its members.
type both struct {
	A int `xml:"A"`
}

func (both) MarshalText() ([]byte, error) { return []byte("t"), nil }

func TestADecoderReadsAStructThatOnlyWritesItselfByItsMembers(t *testing.T) {
	type r struct {
		XMLName xml.Name `xml:"R"`
		V       both     `xml:"V"`
	}
	v, errs, err := decode[r](t, Options{}, `<R><V><A>2</A></V></R>`)
	if err != nil || len(errs) > 0 || v.V.A != 2 {
		t.Fatalf("decoded %+v, %v, %s", v, err, locs(errs))
	}
	sh, err := Describe(reflect.TypeFor[r](), Options{})
	if err != nil || sh.Members[0].Struct == nil {
		t.Fatalf("shape %+v, %v", sh, err)
	}
}

type failing struct{}

func (failing) MarshalText() ([]byte, error) { return nil, errors.New("no text") }

func TestAnAnswerThatCannotBeWrittenLeavesNothingBehindAndNamesTheField(t *testing.T) {
	type in struct {
		F32 float32 `xml:"f,attr"`
		F64 float64 `xml:"F"`
	}
	type r struct {
		XMLName xml.Name          `xml:"R"`
		S       string            `xml:"S"`
		In      in                `xml:"In"`
		Bad     wire.Opt[failing] `xml:"Bad"`
	}
	enc, err := CompileEncoder(reflect.TypeFor[r]())
	if err != nil {
		t.Fatal(err)
	}
	set := wire.Some(failing{})
	for want, v := range map[string]r{
		"xmlcodec: r.In.F64 is NaN":   {In: in{F64: math.NaN()}},
		"xmlcodec: r.In.F64 is +Inf":  {In: in{F64: math.Inf(1)}},
		"xmlcodec: r.In.F32 is -Inf":  {In: in{F32: float32(math.Inf(-1))}},
		"xmlcodec: r.Bad (xmlcodec.f": {Bad: set},
	} {
		out, err := enc.Append([]byte("kept"), unsafe.Pointer(&v))
		if err == nil || !strings.HasPrefix(err.Error(), want) || string(out) != "kept" {
			t.Errorf("got %q, %v; want %q and the error %s", out, err, "kept", want)
		}
	}
}

type checked int

func (checked) Range() (int, int) { return 1, 2 }

type checkedStruct struct {
	A int `xml:"A"`
}

func (checkedStruct) Check() error { return nil }

func TestAnEncoderRefusesWhatADecoderAndJSONRefuse(t *testing.T) {
	for _, tc := range []struct {
		t    reflect.Type
		want string
	}{
		{reflect.TypeFor[struct {
			XMLName xml.Name      `xml:"R"`
			V       time.Duration `xml:"V"`
		}](), "time.Duration is read as an integer of nanoseconds"},
		{reflect.TypeFor[struct {
			XMLName xml.Name        `xml:"R"`
			V       []time.Duration `xml:"V"`
		}](), "time.Duration is read as an integer of nanoseconds"},
		{reflect.TypeFor[struct {
			XMLName xml.Name `xml:"R"`
			V       uintptr  `xml:"v,attr"`
		}](), "uintptr"},
	} {
		_, errD := CompileDecoder(tc.t, Options{})
		_, errE := CompileEncoder(tc.t)
		for dir, err := range map[string]error{"decoder": errD, "encoder": errE} {
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s of %s: got %v, want %q", dir, tc.t, err, tc.want)
			}
		}
	}
}

func TestAnAttributeAndAPathThroughItsNameAreRefusedInEitherOrder(t *testing.T) {
	type attrFirst struct {
		XMLName xml.Name `xml:"R"`
		A       string   `xml:"Items,attr"`
		B       []string `xml:"Items>Item"`
	}
	type groupFirst struct {
		XMLName xml.Name `xml:"R"`
		B       []string `xml:"Items>Item"`
		A       string   `xml:"Items,attr"`
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[attrFirst](), reflect.TypeFor[groupFirst]()} {
		if _, err := CompileDecoder(typ, Options{}); err == nil || !strings.Contains(err.Error(), `"Items"`) {
			t.Errorf("%s: got %v", typ, err)
		}
	}
}

func TestAShapeSaysWhatMayBeLeftOut(t *testing.T) {
	type text struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:",chardata" validate:"readonly"`
	}
	sh, err := Describe(reflect.TypeFor[text](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if m := sh.Members[0]; !m.Optional || !m.ReadOnly {
		t.Errorf("readonly chardata: %+v, want optional", m)
	}
	type groups struct {
		XMLName xml.Name `xml:"R"`
		Needed  []string `xml:"A>B" validate:"min=1"`
		Free    []string `xml:"C>D"`
		Deep    []string `xml:"E>F>G" validate:"min=2"`
	}
	sh, err = Describe(reflect.TypeFor[groups](), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range sh.Members {
		if want := m.Local == "C"; m.Optional != want {
			t.Errorf("group %s: Optional %v, want %v", m.Local, m.Optional, want)
		}
	}
	// What the shape says is what the decoder does.
	_, errs, _ := decode[groups](t, Options{}, `<R/>`)
	if got, want := locs(errs), "A.B: must have at least 1 item; E.F.G: must have at least 2 items"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestAPooledStateKeepsNoBufferABodyGrewLarge(t *testing.T) {
	s := &state{
		text:   make([]byte, 0, maxPooled+1),
		locBuf: make([]byte, 0, maxPooled+1),
		nsBuf:  make([]byte, 0, maxPooled+1),
		ns:     make([]binding, 0, maxPooledItems+1),
		open:   make([]rawName, 0, maxPooledItems+1),
		marks:  make([]int, 0, maxPooledItems+1),
		path:   make([]seg, 0, maxPooledItems+1),
	}
	s.tok.attrs = make([]rawAttr, 0, maxPooledItems+1)
	s.tok.attrBuf = make([]byte, 0, maxPooled+1)
	s.tok.charBuf = make([]byte, 0, maxPooled+1)
	s.reset()
	if cap(s.text) != 0 || cap(s.locBuf) != 0 || cap(s.nsBuf) != 0 || cap(s.ns) != 0 || cap(s.open) != 0 || cap(s.marks) != 0 || cap(s.path) != 0 ||
		cap(s.tok.attrs) != 0 || cap(s.tok.attrBuf) != 0 || cap(s.tok.charBuf) != 0 {
		t.Errorf("kept %d %d %d %d %d %d %d %d %d %d", cap(s.text), cap(s.locBuf), cap(s.nsBuf), cap(s.ns), cap(s.open), cap(s.marks), cap(s.path), cap(s.tok.attrs), cap(s.tok.attrBuf), cap(s.tok.charBuf))
	}
	small := &state{text: make([]byte, 3, 128), ns: []binding{{"p", "u"}}}
	popped := small.ns
	small.ns = small.ns[:0]
	small.reset()
	if cap(small.text) != 128 || len(small.text) != 0 || popped[0] != (binding{}) {
		t.Errorf("a small state: cap %d, len %d, popped %+v", cap(small.text), len(small.text), popped[0])
	}
}

func TestXMLReadOnlyChardataAndPostRootDeclAndReservedNSAndListUniqueAreHandled(t *testing.T) {
	type roText struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:",chardata" validate:"readonly"`
	}
	if _, errs, err := decode[roText](t, Options{}, `<R>hello</R>`); err != nil || len(errs) != 1 || errs[0].Rule != wire.RuleReadOnly {
		t.Fatalf("readonly chardata: err=%v errs=%+v", err, errs)
	}
	type plain struct {
		XMLName xml.Name `xml:"R"`
		A       string   `xml:"A"`
	}
	if _, _, err := decode[plain](t, Options{}, `<R><A>ok</A></R><?xml version="1.0"?>`); err == nil {
		t.Fatal("expected post-root <?xml?> declaration to be refused")
	}
	for _, body := range []string{
		`<R xmlns:xmlns="urn:x"><A>1</A></R>`,
		`<R xmlns:xml="urn:wrong"><A>1</A></R>`,
		`<R xmlns:p="http://www.w3.org/XML/1998/namespace"><A>1</A></R>`,
	} {
		if _, _, err := decode[plain](t, Options{}, body); err == nil {
			t.Errorf("expected reserved namespace %s to be refused", body)
		}
	}
	type uniqInts struct {
		XMLName xml.Name `xml:"R"`
		N       []int    `xml:"N" validate:"unique"`
	}
	_, errs, err := decode[uniqInts](t, Options{}, `<R><N>bad1</N><N>bad2</N></R>`)
	if err != nil || len(errs) != 2 {
		t.Fatalf("expected 2 type errors and no false unique error, got err=%v errs=%+v", err, errs)
	}
	for _, e := range errs {
		if e.Rule == wire.RuleUnique {
			t.Fatalf("unexpected false RuleUnique: %+v", errs)
		}
	}
}

func TestPullTokenizerHandlesEntitiesNormalizationCDATAAndRejectsMalformedXML(t *testing.T) {
	type doc struct {
		XMLName xml.Name `xml:"urn:a&b Doc"`
		A       string   `xml:"a,attr"`
		B       string   `xml:"b,attr"`
		Text    string   `xml:"T"`
	}
	// Entities in xmlns, single-quoted and double-quoted attrs, attr whitespace normalization vs
	// numeric char refs, CRLF normalization in chardata and CDATA, and comments splitting chardata.
	body := "<?xml version='1.0' encoding='utf-8'?><!-- lead -->\r\n" +
		`<Doc xmlns="urn:a&amp;b" a='x&lt;y&#x20;&#65;' b="p` + "\r\n\tq&#x9;r" + `">` +
		`<T>one` + "\r\n" + `<!-- mid -->two&#xD;<![CDATA[three` + "\r\n" + `four]]></T></Doc><!-- tail -->`
	v, errs, err := decode[doc](t, Options{}, body)
	if err != nil || len(errs) > 0 {
		t.Fatalf("err=%v errs=%s", err, locs(errs))
	}
	if v.A != "x<y A" {
		t.Errorf("A = %q, want %q", v.A, "x<y A")
	}
	if v.B != "p  q\tr" {
		t.Errorf("B = %q, want %q", v.B, "p  q\tr")
	}
	if v.Text != "one\ntwo\rthree\nfour" {
		t.Errorf("Text = %q, want %q", v.Text, "one\ntwo\rthree\nfour")
	}

	// Malformed XML cases that must fail with a 400 BodyError.
	for name, bad := range map[string]string{
		"double dash in comment":  `<Doc xmlns="urn:a&amp;b"><!-- a--b --></Doc>`,
		"cdata close in chardata": `<Doc xmlns="urn:a&amp;b"><T>a]]>b</T></Doc>`,
		"lt in attribute":         `<Doc xmlns="urn:a&amp;b" a="x<y"/>`,
		"null char ref":           `<Doc xmlns="urn:a&amp;b"><T>&#0;</T></Doc>`,
		"surrogate char ref":      `<Doc xmlns="urn:a&amp;b"><T>&#xD800;</T></Doc>`,
		"control char in text":    "<Doc xmlns=\"urn:a&amp;b\"><T>\x01</T></Doc>",
		"invalid utf8 in text":    "<Doc xmlns=\"urn:a&amp;b\"><T>\xff</T></Doc>",
		"invalid utf8 in attr":    "<Doc xmlns=\"urn:a&amp;b\" a=\"\xff\"/>",
		"double colon qname":      `<a:b:c/>`,
		"missing attr whitespace": `<Doc xmlns="urn:a&amp;b"a="1"/>`,
		"unterminated comment":    `<Doc xmlns="urn:a&amp;b"><!-- oops`,
		"unterminated cdata":      `<Doc xmlns="urn:a&amp;b"><T><![CDATA[oops`,
		"unterminated entity":     `<Doc xmlns="urn:a&amp;b"><T>&amp</T></Doc>`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := decode[doc](t, Options{}, bad)
			be, ok := err.(*BodyError)
			if !ok || be.Status != 400 {
				t.Errorf("%s: got %v, want 400 BodyError", name, err)
			}
		})
	}
}

func BenchmarkDecodeUser(b *testing.B) {
	type user struct {
		XMLName xml.Name `xml:"urn:users User"`
		Name    string   `xml:"Name"`
		Email   string   `xml:"Email"`
		Age     int      `xml:"Age"`
	}
	d, err := CompileDecoder(reflect.TypeFor[user](), Options{})
	if err != nil {
		b.Fatal(err)
	}
	body := []byte(`<User xmlns="urn:users"><Name>Ada Lovelace</Name><Email>ada@example.com</Email><Age>36</Age></User>`)
	buf := make([]byte, 4096)
	var slab wire.Slab
	var errs jsoncodec.Errors
	var dst user
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		slab.Adopt(buf, 0)
		errs.List = errs.List[:0]
		errs.Truncated = false
		dst = user{}
		if err := d.Decode(body, unsafe.Pointer(&dst), &slab, &errs); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeOrder(b *testing.B) {
	d, err := CompileDecoder(reflect.TypeFor[order](), Options{})
	if err != nil {
		b.Fatal(err)
	}
	body := []byte(good)
	buf := make([]byte, 4096)
	var slab wire.Slab
	var errs jsoncodec.Errors
	var dst order
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		slab.Adopt(buf, 0)
		errs.List = errs.List[:0]
		errs.Truncated = false
		dst.Lines = dst.Lines[:0]
		dst.Tags = dst.Tags[:0]
		if err := d.Decode(body, unsafe.Pointer(&dst), &slab, &errs); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodeOrderAndUUIDDate(b *testing.B) {
	type doc struct {
		XMLName xml.Name  `xml:"Doc"`
		ID      uuid.UUID `xml:"ID"`
		Date    wire.Date `xml:"Date"`
		Title   string    `xml:"Title"`
		Body    string    `xml:"Body"`
	}
	e, err := CompileEncoder(reflect.TypeFor[doc]())
	if err != nil {
		b.Fatal(err)
	}
	id, _ := uuid.Parse("123e4567-e89b-12d3-a456-426614174000")
	dt, _ := wire.NewDate(2026, 12, 18)
	v := doc{
		ID:    id,
		Date:  dt,
		Title: "Quarterly Report 2026",
		Body:  strings.Repeat("The quick brown fox jumps over the lazy dog. ", 8),
	}
	buf := make([]byte, 0, 1024)
	b.ReportAllocs()
	for b.Loop() {
		var err error
		buf, err = e.Append(buf[:0], unsafe.Pointer(&v))
		if err != nil {
			b.Fatal(err)
		}
	}
}
