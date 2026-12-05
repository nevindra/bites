package bites

import (
	"context"
	"encoding/xml"
	"strconv"
	"testing"
)

// The XML row of ADR 0003 (ADR 0120): the typed POST of budgetIn with its body and its answer in
// XML. encoding/xml's tokenizer allocates for its reader and for each token, so the row is a
// number of its own, measured here; the JSON row's 2 does not change, since the decoder is chosen
// per route at Registration.

type budgetXMLIn struct {
	ID     int64     `path:"id"`
	Expand Opt[bool] `query:"expand"`
	Page   int       `query:"page"`
	Body   budgetXMLUser
}

type budgetXMLUser struct {
	XMLName xml.Name `xml:"urn:users User"`
	Name    string   `xml:"Name"`
	Email   string   `xml:"Email"`
	Age     int      `xml:"Age"`
}

type budgetXMLOut struct {
	XMLName xml.Name `xml:"urn:users User"`
	ID      int64    `xml:"id,attr"`
	Name    string   `xml:"Name"`
	Email   string   `xml:"Email"`
	Age     int      `xml:"Age"`
	Page    int      `xml:"Page"`
}

func budgetXMLHandler(_ context.Context, in budgetXMLIn) (budgetXMLOut, error) {
	b := in.Body
	return budgetXMLOut{ID: in.ID, Name: b.Name, Email: b.Email, Age: b.Age, Page: in.Page}, nil
}

const typedXMLBody = `<User xmlns="urn:users"><Name>Ada Lovelace</Name><Email>ada@example.com</Email><Age>36</Age></User>`

// xmlBudgetAllocs is the number in the XML row of ADR 0003, measured by the test below on the
// request of the JSON row with its body and answer in XML.
const xmlBudgetAllocs = 31

func TestATypedXMLPOSTCostsTheNumberInItsRowOfADR0003(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	c := memRig(t, func(a *App) { a.Public().Post("/users/{id}", budgetXMLHandler) })
	req := []byte("POST /users/42?expand=true&page=3 HTTP/1.1\r\nHost: x\r\nContent-Type: application/xml\r\nContent-Length: " + strconv.Itoa(len(typedXMLBody)) + "\r\n\r\n" + typedXMLBody)
	got := keepAlive(t, c, req, "HTTP/1.1 200 OK")
	t.Logf("allocations per request, typed XML POST with an XML answer: %v", got)
	if got != xmlBudgetAllocs {
		t.Fatalf("allocs/request = %v, want exactly %d (ADR 0003, the XML row of ADR 0120)", got, xmlBudgetAllocs)
	}
}
