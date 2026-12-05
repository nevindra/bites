package xmlcodec

import (
	"encoding/xml"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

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
		{"a rule in a list element", `<Order xmlns="urn:shop" id="1"><Qty>2</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line><Line><SKU></SKU><Qty>0</Qty></Line></Order>`, "Line[1].SKU: must be at least 1 characters; Line[1].Qty: expected an integer of at least 1"},
		{"a list under its minimum", `<Order xmlns="urn:shop" id="1"><Qty>2</Qty></Order>`, "Line: must have at least 1 items"},
		{"an element inside a value", `<Order xmlns="urn:shop" id="1"><Qty><b>2</b></Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`, "Qty: expected text, not an element; Qty: expected an integer"},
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
