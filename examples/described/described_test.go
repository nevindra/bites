package described_test

import (
	"os/exec"
	"testing"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/examples/described"
)

// document is the part of the API document these tests read.
type document struct {
	Paths map[string]map[string]struct {
		Parameters []struct {
			Name        string
			Description string
		}
	}
	Components struct {
		Schemas map[string]struct {
			Properties map[string]struct {
				Description string
				Deprecated  bool
			}
		}
	}
}

func TestTheGeneratedDescriptionsReachTheAPIDocumentThroughTheRegistrationCheck(t *testing.T) {
	app := bites.New()
	public := app.Public()
	public.Get("/users/{user_id}/posts", described.ListPosts)
	public.Get("/users/{id}", described.GetUser)
	public.OpenAPI("/openapi.json", bites.Info{Title: "Described", Version: "1"})
	doc := bitetest.JSON[document](bitetest.New(t, app).Get("/openapi.json").Expect(200))

	got := map[string]string{}
	for _, p := range doc.Paths["/users/{user_id}/posts"]["get"].Parameters {
		got[p.Name] = p.Description
	}
	want := map[string]string{
		"user_id": "UserID is the id of the account whose posts are listed.",
		"page":    "Page counts from 1.",
		"tag":     "Tag keeps the posts that have it.",
	}
	for name, desc := range want {
		if got[name] != desc {
			t.Errorf("parameter %s: %q, want %q", name, got[name], desc)
		}
	}
	for _, p := range doc.Paths["/users/{id}"]["get"].Parameters {
		if p.Name == "id" && p.Description != "ID is the id of the account." {
			t.Errorf("a path parameter of a named Input: %q", p.Description)
		}
	}

	props := doc.Components.Schemas["User"].Properties
	if d := props["name"].Description; d != "Name is how the person is shown to others. It is not unique." {
		t.Errorf("User.name: %q", d)
	}
	if d := props["created_by"].Description; d != "CreatedBy is the id of the account that created the record." {
		t.Errorf("a field of an embedded struct: %q", d)
	}
	if d := props["nick"]; !d.Deprecated || d.Description != "Nick is the name the person had before Name.\n\nDeprecated: use Name." {
		t.Errorf("a field whose comment has a Deprecated: paragraph is deprecated, and says why in its description: %+v", d)
	}
	if props["name"].Deprecated {
		t.Error("a field with no Deprecated: paragraph is deprecated")
	}
	if _, ok := props["password"]; ok {
		t.Error("a field left off the wire is in the document")
	}
}

// A comment edited, or a field renamed, without `go generate` leaves the document with the old
// text, so a stale file is a red test (doc-comments.md).
func TestTheGeneratedDescriptionsAreUpToDate(t *testing.T) {
	if out, err := exec.Command("go", "run", "github.com/nevindra/bites/cmd/bites-doc", "-check").CombinedOutput(); err != nil {
		t.Fatalf("%s\n%v", out, err)
	}
}
