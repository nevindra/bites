package auth_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/auth"
)

type emailBody struct {
	Body struct{ Email auth.Email }
}

type coreBody struct {
	Body struct {
		Email string `validate:"email"`
	}
}

func emailApp(t *testing.T) *bitetest.Client {
	t.Helper()
	app := bites.New(bites.Options{})
	app.Public().Post("/mine", func(_ context.Context, in emailBody) (string, error) { return string(in.Body.Email), nil })
	app.Public().Post("/core", func(_ context.Context, in coreBody) (string, error) { return in.Body.Email, nil })
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "email", Version: "0.1.0"})
	return bitetest.New(t, app)
}

func TestAnEmailIsTrimmedAndLowerCasedAsItIsDecoded(t *testing.T) {
	c := emailApp(t)
	r := c.Post("/mine", map[string]string{"email": "  Ada.Lovelace@Example.COM\t"}).Expect(200)
	if got := bitetest.JSON[string](r); got != "ada.lovelace@example.com" {
		t.Errorf("decoded %q; want ada.lovelace@example.com", got)
	}
}

func TestAnEmailThatIsNotAnAddressIsA400NamingTheField(t *testing.T) {
	c := emailApp(t)
	for _, v := range []any{"not an email", "", "   ", "a@b", nil, 7, []string{"a@b.co"}} {
		c.Post("/mine", map[string]any{"email": v}).ExpectInvalid("body.email")
	}
	r := c.Post("/mine", map[string]string{"email": "nope@secret-value"})
	r.ExpectInvalid("body.email")
	if strings.Contains(string(r.Body), "secret-value") {
		t.Errorf("the 400 quotes the client's value: %s", r.Body)
	}
}

func TestAnEmailAcceptsTheAddressesTheCoresEmailRuleAcceptsAndRefusesTheSame(t *testing.T) {
	c := emailApp(t)
	for _, v := range []string{
		"a@b.co", "first.last@example.com", "a+tag@x.io", "o'brien@example.ie", "a@b-c.example", "1@2.3",
		"a", "a@b", "@b.co", "a@@b.co", "a@b@c.co", ".a@b.co", "a.@b.co", "a..b@b.co", "a b@b.co", "a@-b.co", "a@b-.co",
		"a@b..co", "a@b.co.", "a@b c.co", "ä@b.co", "a@ü.co", "\u00a0a@b.co", "\u212a@b.co", "\u0130@b.co", "a@\u212a.co", "a@b.c\u0130", "<a@b.co>", "a@b.co,c@d.co", `"a b"@b.co`,
		strings.Repeat("a", 64) + "@b.co", strings.Repeat("a", 65) + "@b.co",
		"a@" + strings.Repeat("b", 63) + ".co", "a@" + strings.Repeat("b", 64) + ".co",
		strings.Repeat("a", 64) + "@" + strings.Repeat(strings.Repeat("b", 60)+".", 3) + "co",  // 254 bytes
		strings.Repeat("a", 64) + "@" + strings.Repeat(strings.Repeat("b", 60)+".", 3) + "com", // 255 bytes
	} {
		mine := c.Post("/mine", map[string]string{"email": v}).Status
		core := c.Post("/core", map[string]string{"email": v}).Status
		if mine != core {
			t.Errorf("%q: auth.Email answered %d and validate:\"email\" answered %d: they are one definition of an address", v, mine, core)
		}
	}
}

func TestTheDocumentDescribesAnEmailAsAStringOfFormatEmail(t *testing.T) {
	c := emailApp(t)
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(c.Get("/openapi.json").Expect(200).Body, &doc); err != nil {
		t.Fatal(err)
	}
	got := doc.Components.Schemas["emailBodyBody"].Properties["email"]
	if got["type"] != "string" || got["format"] != "email" {
		t.Errorf("the schema of an Email field = %v; want type string, format email (schemas: %v)", got, doc.Components.Schemas)
	}
}

func TestAnEmailIsWrittenAsItsAddress(t *testing.T) {
	type out struct{ Email auth.Email }
	b, err := json.Marshal(out{Email: "ada@example.com"})
	if err != nil || string(b) != `{"Email":"ada@example.com"}` {
		t.Errorf("Marshal = %s, %v", b, err)
	}
	var back out
	if err := json.Unmarshal([]byte(` {"Email":" ADA@Example.com "} `), &back); err != nil || back.Email != "ada@example.com" {
		t.Errorf("Unmarshal = %+v, %v", back, err)
	}
	if err := json.Unmarshal([]byte(`{"Email":"nope"}`), &back); err == nil {
		t.Error("a value that is not an address decoded")
	}
	if back.Email != "ada@example.com" {
		t.Errorf("a failed decode changed the value to %q", back.Email)
	}
}

func TestAnEmailInAQueryParameterIsDecodedAndDocumentedLikeOneInABody(t *testing.T) {
	type in struct {
		Email auth.Email `query:"email"`
	}
	app := bites.New(bites.Options{})
	app.Public().Get("/q", func(_ context.Context, in in) (string, error) { return string(in.Email), nil })
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "email", Version: "0.1.0"})
	c := bitetest.New(t, app)
	if got := bitetest.JSON[string](c.Get("/q?email=%20Ada@Example.COM").Expect(200)); got != "ada@example.com" {
		t.Errorf("decoded %q; want ada@example.com", got)
	}
	c.Get("/q?email=nope").ExpectInvalid("query.email")
	if doc := c.Get("/openapi.json").Expect(200).Text(); !strings.Contains(doc, `"schema":{"format":"email","type":"string"}`) {
		t.Errorf("the query parameter is not described as format email: %s", doc)
	}
}

func TestOnlyTheLettersAToZAreFoldedSoNoAddressTheCoreRefusesIsAccepted(t *testing.T) {
	var e auth.Email
	for _, s := range []string{"\u212a@b.co", "\u0130@b.co", "a@\u212a.co"} {
		if err := e.UnmarshalText([]byte(s)); err == nil {
			t.Errorf("%q decoded as %q", s, e)
		}
	}
	if err := e.UnmarshalText([]byte("\t K@B.CO\r\n")); err != nil || e != "k@b.co" {
		t.Errorf("a plain address with ASCII white space around it = %q, %v", e, err)
	}
}
