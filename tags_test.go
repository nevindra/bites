package bites_test

import (
	"testing"

	"github.com/nevindra/bites"
)

// The tags bites lets through (ADR 0021); the ones it refuses are rows of the refusal table.

type tagWithRules struct {
	Body struct {
		Name string `json:"name" validate:"min=3"`
	}
}

func TestAValidateTagIsReadByBitesAndItsRuleIsA400NamingTheField(t *testing.T) {
	srv := start(t, func(app *bites.App) { app.Public().Post("/u", echo[tagWithRules]) })
	wantProblem(t, srv.Do(jsonReq("POST", "/u", `{"name":"ab"}`)), 400,
		`{"title":"Bad Request","status":400,"errors":[{"location":"body.name","message":"must be at least 3 characters","rule":"length","min":3}]}`)
	if r := srv.Do(jsonReq("POST", "/u", `{"name":"abc"}`)); r.Status != 200 {
		t.Fatalf("status %d, want 200: %s", r.Status, r.Body)
	}
}

type tagOtherReaders struct {
	Body struct {
		Name  string `json:"name" db:"name" gorm:"column:name" doc:"the name" example:"Ada"`
		Owner tagSelfDecoding
	}
}

// tagSelfDecoding decodes itself, so its fields and their tags are its own.
type tagSelfDecoding struct {
	ID string `validate:"uuid"`
}

func (s *tagSelfDecoding) UnmarshalJSON(b []byte) error { s.ID = string(b); return nil }

func TestTagsAnotherReaderUsesAndTheFieldsOfATypeThatDecodesItselfAreLetThroughOnAJSONBody(t *testing.T) {
	schema := func(o *bites.Options) {
		o.Types = []bites.TypeInfo{bites.JSONSchemaOf[tagSelfDecoding](bites.JSONSchema{Type: "string"})}
	}
	srv := startWith(t, func(app *bites.App) { app.Public().Post("/o", echo[tagOtherReaders]) }, schema)
	if r := srv.WithoutContractCheck().Do(jsonReq("POST", "/o", `{"name":"Ada","owner":"x"}`)); r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
}
