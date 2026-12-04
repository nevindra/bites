package described_test

import (
	"encoding/json/v2"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/examples/described"
)

func TestTheGeneratedDescriptionsReachTheAPIDocumentThroughTheRegistrationCheck(t *testing.T) {
	app := bites.New()

	app.Public().Get("/users/{user_id}/posts", described.ListPosts)
	app.Public().Get("/users/{id}", described.GetUser)
	app.Public().OpenAPI("/openapi.json", bites.Info{Title: "Described", Version: "1"})
	r := bitetest.New(t, app).Do(bitetest.Request{Method: "GET", Target: "/openapi.json"})
	var doc map[string]any
	if err := json.Unmarshal(r.Body, &doc); err != nil {
		t.Fatal(err)
	}
	params := doc["paths"].(map[string]any)["/users/{user_id}/posts"].(map[string]any)["get"].(map[string]any)["parameters"].([]any)
	got := map[string]string{}
	for _, p := range params {
		m := p.(map[string]any)
		d, _ := m["description"].(string)
		got[m["name"].(string)] = d
	}
	want := map[string]string{
		"user_id": "UserID is the id of the account whose posts are listed.",
		"page":    "Page counts from 1.",
		"tag":     "Tag keeps the posts that have it.",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("parameter %s: %q, want %q", k, got[k], v)
		}
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	props := schemas["User"].(map[string]any)["properties"].(map[string]any)
	if d := props["name"].(map[string]any)["description"]; d != "Name is how the person is shown to others. It is not unique." {
		t.Errorf("User.name: %v", d)
	}
	if d := props["created_by"].(map[string]any)["description"]; d != "CreatedBy is the id of the account that created the record." {
		t.Errorf("an embedded field: %v", d)
	}
	if d := props["nick"].(map[string]any); d["deprecated"] != true || d["description"] != "Nick is the name the person had before Name.\n\nDeprecated: use Name." {
		t.Errorf("a field whose comment has a Deprecated: paragraph is deprecated, and says why in its description: %v", d)
	}
	if d := props["name"].(map[string]any)["deprecated"]; d != nil {
		t.Errorf("a field with no such paragraph is deprecated: %v", d)
	}
	if _, ok := props["password"]; ok {
		t.Error("a field left off the wire is in the document")
	}
}
