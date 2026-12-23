package bites_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
)

// The XML Body of ADR 0120: a struct with an XMLName field is read and written as XML, through
// the engine path (ADR 0027).

type xmlLine struct {
	SKU string `xml:"SKU" validate:"min=1"`
	Qty int    `xml:"Qty" validate:"min=1"`
}

type xmlOrder struct {
	XMLName xml.Name          `xml:"urn:shop Order"`
	ID      string            `xml:"id,attr" validate:"min=1"`
	Qty     int               `xml:"Qty" validate:"min=1"`
	Note    bites.Opt[string] `xml:"Note"`
	Lines   []xmlLine         `xml:"Line" validate:"min=1"`
}

type createXMLOrder struct{ Body xmlOrder }

func createXML(_ context.Context, in createXMLOrder) (bites.Created[xmlOrder], error) {
	return bites.Created[xmlOrder]{Location: "/orders/" + in.Body.ID, Body: in.Body}, nil
}

func xmlPost(c *bitetest.Client, target, ctype, body string) *bitetest.Response {
	return c.Do(bitetest.Request{Method: "POST", Target: target, Header: map[string][]string{"Content-Type": {ctype}}, Body: []byte(body)})
}

const xmlGood = `<?xml version="1.0" encoding="UTF-8"?><Order xmlns="urn:shop" id="o-1"><Qty>2</Qty><Note>gift &amp; wrap</Note><Line><SKU>A-1</SKU><Qty>1</Qty></Line></Order>`

func xmlApp(t *testing.T, opts ...bites.RouteOption) *bitetest.Client {
	app := bites.New(bites.Options{})
	app.Public().Post("/orders", createXML, opts...)
	return bitetest.New(t, app)
}

func TestAnXMLBodyIsReadIntoItsStructAndTheAnswerIsWrittenAsXML(t *testing.T) {
	c := xmlApp(t)
	r := xmlPost(c, "/orders", "application/xml", xmlGood).Expect(201).ExpectHeader("Content-Type", "application/xml; charset=utf-8")
	want := `<Order xmlns="urn:shop" id="o-1"><Qty>2</Qty><Note>gift &amp; wrap</Note><Line><SKU>A-1</SKU><Qty>1</Qty></Line></Order>`
	if r.Text() != want {
		t.Fatalf("answered\n %s\nwant\n %s", r.Text(), want)
	}
}

func TestAnXMLBodyIsAcceptedAsTextXMLAndAsAPlusXMLType(t *testing.T) {
	c := xmlApp(t)
	for _, ct := range []string{"text/xml", "application/soap+xml; charset=UTF-8", "Application/XML; charset=\"utf-8\""} {
		xmlPost(c, "/orders", ct, xmlGood).Expect(201)
	}
}

func TestAnXMLBodySentAsAnotherMediaTypeIsA415(t *testing.T) {
	c := xmlApp(t)
	r := xmlPost(c, "/orders", "application/json", xmlGood).Expect(415)
	if !strings.Contains(r.Text(), "the body must be sent as application/xml") {
		t.Fatalf("detail: %s", r.Text())
	}
}

func TestAnXMLBodyInISO88591IsA415NamingTheCharset(t *testing.T) {
	c := xmlApp(t)
	r := xmlPost(c, "/orders", "application/xml; charset=ISO-8859-1", xmlGood).Expect(415)
	if !strings.Contains(r.Text(), `the body must be encoded as UTF-8, not \"ISO-8859-1\"`) {
		t.Fatalf("detail: %s", r.Text())
	}
	r = xmlPost(c, "/orders", "application/xml", `<?xml version="1.0" encoding="ISO-8859-1"?><Order xmlns="urn:shop" id="1"/>`).Expect(415)
	if !strings.Contains(r.Text(), `not \"ISO-8859-1\"`) {
		t.Fatalf("detail: %s", r.Text())
	}
}

func TestEveryMistakeInAnXMLBodyIsA400LocatedByItsWireName(t *testing.T) {
	c := xmlApp(t)
	xmlPost(c, "/orders", "application/xml", `<Order xmlns="urn:shop" admin="1"><Qty>two</Qty><Qty>3</Qty><Qtty/><Line><SKU></SKU><Qty>1</Qty></Line></Order>`).
		ExpectInvalid("body.@id", "body.@admin", "body.Qty", "body.Qtty", "body.Line[0].SKU")
	xmlPost(c, "/orders", "application/xml", `<Order xmlns="urn:shop" id="1"><Qty>1</Qty></Order>`).ExpectInvalid("body.Line")
}

func TestAnUnknownXMLMemberIsAcceptedWhenTheRouteAcceptsUnknownMembers(t *testing.T) {
	c := xmlApp(t, bites.AcceptUnknownMembers())
	xmlPost(c, "/orders", "application/xml", `<Order xmlns="urn:shop" id="1" admin="1"><Qty>1</Qty><Extra><Deep/></Extra><Line><SKU>a</SKU><Qty>1</Qty></Line></Order>`).Expect(201)
}

func TestAnXMLBodyThatEndsDecodingIsA400AtBody(t *testing.T) {
	c := xmlApp(t)
	for _, tc := range []struct{ name, body, detail string }{
		{"an entity bomb in a DTD", `<!DOCTYPE Order [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;&a;&a;"><!ENTITY c "&b;&b;&b;&b;&b;&b;&b;&b;&b;&b;">]><Order xmlns="urn:shop" id="1"><Note>&c;</Note></Order>`, "a DTD is refused"},
		{"an external entity", `<!DOCTYPE Order [<!ENTITY x SYSTEM "file:///etc/passwd">]><Order xmlns="urn:shop" id="&x;"/>`, "a DTD is refused"},
		{"a depth bomb of unknown elements", `<Order xmlns="urn:shop" id="1"><X>` + strings.Repeat("<a>", 20000) + strings.Repeat("</a>", 20000) + `</X></Order>`, "nested too deeply"},
		{"a second document after the root", `<Order xmlns="urn:shop" id="1"><Qty>1</Qty><Line><SKU>a</SKU><Qty>1</Qty></Line></Order><Order/>`, "only comments and whitespace may follow the root element"},
		{"a wrong root", `<Invoice xmlns="urn:shop"/>`, "expected the element Order in the namespace urn:shop"},
		{"a truncated body", `<Order xmlns="urn:shop" id="1"><Qty>1</Qty>`, "unexpected end of XML at byte"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := xmlPost(c, "/orders", "application/xml", tc.body).ExpectInvalid("body")
			if !strings.Contains(r.Text(), tc.detail) {
				t.Fatalf("answered %s, want it to say %q", r.Text(), tc.detail)
			}
		})
	}
}

func TestAnEmptyXMLBodyIsRequiredUnlessItIsAnOpt(t *testing.T) {
	c := xmlApp(t)
	xmlPost(c, "/orders", "application/xml", "").ExpectInvalid("body")
	app := bites.New(bites.Options{})
	type in struct{ Body bites.Opt[xmlOrder] }
	app.Public().Post("/maybe", func(_ context.Context, in in) (bites.Text, error) {
		return bites.Text{Body: map[bool]string{true: "sent", false: "absent"}[in.Body.IsSet()]}, nil
	})
	c2 := bitetest.New(t, app)
	if got := xmlPost(c2, "/maybe", "application/xml", "").Expect(200).Text(); got != "absent" {
		t.Fatalf("got %q", got)
	}
	if got := xmlPost(c2, "/maybe", "application/xml", xmlGood).Expect(200).Text(); got != "sent" {
		t.Fatalf("got %q", got)
	}
}

// soapEnvelope is a SOAP 1.1 request as an integration sends it: an envelope in the SOAP
// namespace, prefixes, xsi attributes, and a payload in a namespace of its own.
type soapEnvelope struct {
	XMLName xml.Name `xml:"http://schemas.xmlsoap.org/soap/envelope/ Envelope"`
	Body    soapBody `xml:"http://schemas.xmlsoap.org/soap/envelope/ Body"`
}

type soapBody struct {
	Quote getQuote `xml:"urn:quotes GetQuote"`
}

type getQuote struct {
	Symbol string            `xml:"Symbol" validate:"min=1,max=8"`
	Market bites.Opt[string] `xml:"market,attr"`
}

func TestANamespacedSOAPLikeEnvelopeIsReadAndAnswered(t *testing.T) {
	app := bites.New(bites.Options{})
	type in struct{ Body soapEnvelope }
	app.Public().Post("/quotes", func(_ context.Context, in in) (bites.OK[soapEnvelope], error) {
		return bites.OK[soapEnvelope]{Body: in.Body}, nil
	})
	c := bitetest.New(t, app)
	body := `<?xml version="1.0"?>
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <soap:Body>
    <q:GetQuote xmlns:q="urn:quotes" market="XNAS" xsi:type="q:GetQuote"><q:Symbol>ACME</q:Symbol></q:GetQuote>
  </soap:Body>
</soap:Envelope>`
	r := xmlPost(c, "/quotes", "text/xml; charset=utf-8", body).Expect(200)
	want := `<Envelope xmlns="http://schemas.xmlsoap.org/soap/envelope/"><Body><GetQuote xmlns="urn:quotes" market="XNAS"><Symbol>ACME</Symbol></GetQuote></Body></Envelope>`
	if r.Text() != want {
		t.Fatalf("answered\n %s\nwant\n %s", r.Text(), want)
	}
	xmlPost(c, "/quotes", "text/xml", `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><q:GetQuote xmlns:q="urn:quotes"><q:Symbol>TOOLONGSYMBOL</q:Symbol></q:GetQuote></soap:Body></soap:Envelope>`).
		ExpectInvalid("body.Body.GetQuote.Symbol")
}

type xmlEvent struct {
	XMLName xml.Name `xml:"Event"`
	Kind    string   `xml:"kind,attr"`
	Amount  int64    `xml:"Amount"`
}

type xmlWebhook struct {
	Signature string `header:"X-Signature"`
	Body      bites.Raw[xmlEvent]
}

func TestASignedXMLWebhookKeepsTheBytesItWasSignedOver(t *testing.T) {
	secret := []byte("s3cret")
	app := bites.New(bites.Options{})
	app.Public().Post("/hooks", func(_ context.Context, in xmlWebhook) (bites.Text, error) {
		mac := hmac.New(sha256.New, secret)
		mac.Write(in.Body.Bytes())
		if !hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(in.Signature)) {
			return bites.Text{}, bites.Unauthorized("bad signature")
		}
		return bites.Text{Body: in.Body.Value.Kind}, nil
	})
	c := bitetest.New(t, app)
	// Whitespace and attribute quoting a re-encoding would not reproduce.
	body := "<Event  kind='paid'>\n  <Amount>1200</Amount>\n</Event>\n"
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	sig := hex.EncodeToString(mac.Sum(nil))
	r := c.Do(bitetest.Request{Method: "POST", Target: "/hooks", Header: map[string][]string{"Content-Type": {"application/xml"}, "X-Signature": {sig}}, Body: []byte(body)}).Expect(200)
	if r.Text() != "paid" {
		t.Fatalf("got %q", r.Text())
	}
}

type checkedXMLOrder struct{ Body xmlOrder }

func (in *checkedXMLOrder) Validate() error {
	var errs []error
	if in.Body.Qty > 10 {
		errs = append(errs, bites.Invalid(&in.Body.Qty, "must be at most 10 for one order"))
	}
	if in.Body.ID == "forbidden" {
		errs = append(errs, bites.Invalid(&in.Body.ID, "is taken"))
	}
	if len(in.Body.Lines) > 0 && in.Body.Lines[len(in.Body.Lines)-1].SKU == "X" {
		errs = append(errs, bites.Invalid(&in.Body.Lines[len(in.Body.Lines)-1].SKU, "is retired"))
	}
	return errors.Join(errs...)
}

func TestInvalidPointsIntoAnXMLBodyByItsWireLocation(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Post("/orders", func(_ context.Context, in checkedXMLOrder) (bites.NoContent, error) { return bites.NoContent{}, nil })
	c := bitetest.New(t, app)
	xmlPost(c, "/orders", "application/xml", `<Order xmlns="urn:shop" id="forbidden"><Qty>11</Qty><Line><SKU>A</SKU><Qty>1</Qty></Line><Line><SKU>X</SKU><Qty>1</Qty></Line></Order>`).
		ExpectInvalid("body.Qty", "body.@id", "body.Line[1].SKU")
}

func TestTheAPIDocumentDescribesAnXMLBodyWithTheXMLObject(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Post("/orders", createXML)
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	checked(app)
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Paths map[string]map[string]struct {
			RequestBody struct {
				Content map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
			Responses map[string]struct {
				Content map[string]json.RawMessage `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	op := d.Paths["/orders"]["post"]
	s, ok := op.RequestBody.Content["application/xml"]
	if !ok {
		t.Fatalf("no application/xml request body in %s", doc)
	}
	got, _ := json.Marshal(s.Schema)
	for _, want := range []string{
		`"xml":{"name":"Order","namespace":"urn:shop"}`,
		`"id":{"minLength":1,"type":"string","xml":{"attribute":true}}`,
		`"Line":{"items":`,
		`"xml":{"wrapped":false}`,
		`"required":["id","Qty","Line"]`,
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("the request schema lacks %s:\n%s", want, got)
		}
	}
	if _, ok := op.Responses["201"].Content["application/xml"]; !ok {
		t.Errorf("the 201 is not application/xml: %s", doc)
	}
}

func TestAnXMLStructInsideAJSONBodyIsRefused(t *testing.T) {
	app := bites.New(bites.Options{})
	type in struct{ Body struct{ Order xmlOrder } }
	msg := recoverMessage(func() {
		app.Public().Post("/x", func(context.Context, in) (bites.NoContent, error) { return bites.NoContent{}, nil })
		checked(app)
	})
	if !strings.Contains(msg, "xmlOrder is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON") {
		t.Fatalf("got %q", msg)
	}
}

func TestAnXMLAnswerWithAnETagIsTaggedAndAnsweredNotModified(t *testing.T) {
	app := bites.New(bites.Options{})
	ev := xmlEvent{Kind: "paid", Amount: 7}
	app.Public().Get("/v", func(context.Context, struct{}) (bites.OK[xmlEvent], error) {
		return bites.OK[xmlEvent]{Body: ev, ETag: bites.ETagOf("3")}, nil
	})
	app.Public().Get("/b", func(context.Context, struct{}) (bites.OK[xmlEvent], error) {
		return bites.OK[xmlEvent]{Body: ev, ETag: bites.ETagOfBody()}, nil
	})
	c := bitetest.New(t, app)
	for _, path := range []string{"/v", "/b"} {
		r := c.Get(path).Expect(200).ExpectHeader("Content-Type", "application/xml; charset=utf-8")
		if want := `<Event kind="paid"><Amount>7</Amount></Event>`; r.Text() != want {
			t.Fatalf("%s answered %s, want %s", path, r.Text(), want)
		}
		tag := r.Get("ETag")
		if tag == "" {
			t.Fatalf("%s has no ETag", path)
		}
		c.Do(bitetest.Request{Method: "GET", Target: path, Header: map[string][]string{"If-None-Match": {tag}}}).Expect(304)
	}
}

func TestAOneOfWithAnXMLVariantAnswersItAsXMLAndDocumentsIt(t *testing.T) {
	type answer = bites.OneOf2[bites.Created[xmlEvent], bites.NoContent]
	type in struct{ Body xmlEvent }
	app := bites.New(bites.Options{})
	app.Public().Post("/e", func(_ context.Context, in in) (answer, error) {
		if in.Body.Amount == 0 {
			return answer{}.B(bites.NoContent{}), nil
		}
		return answer{}.A(bites.Created[xmlEvent]{Location: "/e/1", Body: in.Body}), nil
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	c := bitetest.New(t, app)
	r := xmlPost(c, "/e", "application/xml", `<Event kind="x"><Amount>2</Amount></Event>`).Expect(201).ExpectHeader("Content-Type", "application/xml; charset=utf-8")
	if want := `<Event kind="x"><Amount>2</Amount></Event>`; r.Text() != want {
		t.Fatalf("answered %s", r.Text())
	}
	xmlPost(c, "/e", "application/xml", `<Event kind="x"><Amount>0</Amount></Event>`).Expect(204)
	var d struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]json.RawMessage `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(c.Get("/openapi.json").Expect(200).Body, &d); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Paths["/e"]["post"].Responses["201"].Content["application/xml"]; !ok {
		t.Fatalf("the document does not state the 201 as application/xml: %+v", d.Paths["/e"]["post"].Responses)
	}
}

func TestTheWireTableListsAnXMLBodyByItsXMLLocations(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Post("/orders", createXML)
	checked(app)
	var b strings.Builder
	if err := app.WriteWireTable(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"(XML, the element urn:shop Order)", "@id", "Line[].SKU", "Note"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the table lacks %q:\n%s", want, b.String())
		}
	}
}

// xmlMoney only writes itself: an answer holds it as text.
type xmlMoney struct{ cents int }

func (m xmlMoney) MarshalText() ([]byte, error) { return []byte(strconv.Itoa(m.cents)), nil }

type xmlReceipt struct {
	XMLName xml.Name `xml:"Receipt"`
	Total   xmlMoney `xml:"total,attr"`
	Tax     xmlMoney `xml:"Tax"`
	Rate    float64  `xml:"Rate"`
}

func TestAnXMLAnswerWithATypeThatOnlyWritesItselfIsTextInTheAnswerAndTheDocument(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Get("/r", func(context.Context, Empty) (xmlReceipt, error) {
		return xmlReceipt{Total: xmlMoney{120}, Tax: xmlMoney{20}, Rate: 0.5}, nil
	})
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "t", Version: "1"})
	c := bitetest.New(t, app)
	if got, want := c.Get("/r").Expect(200).Text(), `<Receipt total="120"><Tax>20</Tax><Rate>0.5</Rate></Receipt>`; got != want {
		t.Fatalf("answered %s, want %s", got, want)
	}
	doc, err := app.OpenAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), `"Tax"`) || strings.Contains(string(doc), `"cents"`) {
		t.Fatalf("document: %s", doc)
	}
}

func TestAnXMLAnswerThatCannotBeWrittenIsA500NotHalfADocument(t *testing.T) {
	app := bites.New(bites.Options{})
	app.Public().Get("/r", func(context.Context, Empty) (xmlReceipt, error) {
		return xmlReceipt{Rate: math.NaN()}, nil
	})
	r := bitetest.New(t, app).Get("/r").Expect(500).ExpectHeader("Content-Type", "application/problem+json")
	if strings.Contains(r.Text(), "<Receipt") {
		t.Fatalf("answered %s", r.Text())
	}
}

type longNames struct {
	Long string `header:"X-Very-Long-Company-Specific-Correlation-Identifier-For-The-Whole-Request-Chain"`
	One  string `header:"X-One"`
}

const longHeader = "x-very-long-company-specific-correlation-identifier-for-the-whole-request-chain"

func TestAHeaderWithANameLongerThan64BytesIsRead(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Get("/h", echo[longNames]) })
	r := srv.Do(bitetest.Request{Method: "GET", Target: "/h", Header: map[string][]string{longHeader: {"abc"}, "x-one": {"1"}, strings.Repeat("y", 100): {"no"}}})
	if r.Status != 200 || !strings.Contains(string(r.Body), "abc") {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
}

type charsetNamed struct {
	Body struct{ Name string }
}

func TestALongVendorMediaTypeIsJSONAndACharsetOtherThanUTF8IsA415(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/n", echo[charsetNamed]) })
	send := func(ct string) *bitetest.Response {
		return srv.Do(bitetest.Request{Method: "POST", Target: "/n", Header: map[string][]string{"content-type": {ct}}, Body: []byte(`{"name":"a"}`)})
	}
	long := "application/vnd." + strings.Repeat("company.", 12) + "resource.v1+json"
	for _, ct := range []string{long, strings.ToUpper(long), "application/json; charset=UTF-8", `application/json;charset="utf-8"; x=1`} {
		if r := send(ct); r.Status != 200 {
			t.Errorf("%s: %d %s", ct, r.Status, r.Body)
		}
	}
	for _, ct := range []string{"application/json; charset=utf-16", "application/json; x=1; Charset=iso-8859-1", long + "; charset=utf-16"} {
		wantProblemContains(t, send(ct), 415, "the body must be encoded as UTF-8, not ")
	}
	wantProblemContains(t, send("text/"+strings.Repeat("a", 100)), 415, "the body must be sent as application/json")
}

func wantProblemContains(t *testing.T, r *bitetest.Response, status int, want string) {
	t.Helper()
	if r.Status != status || !strings.Contains(string(r.Body), want) {
		t.Errorf("%d %s, want %d with %q", r.Status, r.Body, status, want)
	}
}

type unsignedInput struct {
	Port uint16   `query:"port" validate:"min=1,max=1000"`
	Pick []uint16 `query:"pick" validate:"dive,oneof=1 2"`
	Big  uint64   `query:"big" validate:"min=2" default:"5"`
	Step uint     `query:"step" validate:"multipleof=4"`
}

func unsigned(_ context.Context, in unsignedInput) (string, error) { return "ok", nil }

func TestAnUnsignedQueryValueIsHeldToItsRulesAndTheDocumentStatesThem(t *testing.T) {
	srv := start(t, func(app *bites.App) {
		app.Public().Get("/u", unsigned)
		app.Public().OpenAPI("/openapi.json", bites.Info{Title: "u", Version: "1"})
	})
	if r := srv.Do(bitetest.Request{Method: "GET", Target: "/u?port=8&pick=1&step=8&big=18446744073709551615"}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	wantProblem(t, srv.Do(bitetest.Request{Method: "GET", Target: "/u?port=1001&pick=3&big=1&step=6"}), 400,
		`{"title":"Bad Request","status":400,"detail":"query.port: expected an integer between 1 and 1000 (and 3 more)","errors":[`+
			`{"location":"query.port","message":"expected an integer between 1 and 1000","rule":"range","min":1,"max":1000},`+
			`{"location":"query.pick[0]","message":"expected one of: 1, 2","rule":"values"},`+
			`{"location":"query.big","message":"expected an integer of at least 2","rule":"range","min":2},`+
			`{"location":"query.step","message":"expected a multiple of 4","rule":"multiple","multiple":4}]}`)
	doc := string(srv.Do(bitetest.Request{Method: "GET", Target: "/openapi.json"}).Body)
	for _, want := range []string{`"maximum":1000`, `"minimum":1`, `"multipleOf":4`, `"minimum":2`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %s: %s", want, doc)
		}
	}
}

type schemaField struct{ S bites.JSONSchema }

func TestAStructHoldingAJSONSchemaValueIsNotTakenForARuleMethod(t *testing.T) {
	start(t, func(app *bites.App) { app.Public().Get("/s", out[schemaField]) })
}
