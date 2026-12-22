package jwt_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/jwt"
)

type decodesItself struct{ Sub, Other string }

func (c *decodesItself) UnmarshalJSON(b []byte) error {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	c.Sub, _ = m["sub"].(string)
	return nil
}

type access struct {
	Roles []string `json:"roles"`
}

type common struct {
	Tenant string `json:"tenant"`
}

type wellTagged struct {
	jwt.Expiry
	common
	Sub     string            `json:"sub"`
	Realm   *access           `json:"realm_access"`
	Clients map[string]access `json:"resource_access"`
	Scope   jwt.Scopes        `json:"scope"`
	Own     decodesItself     `json:"own"`
	At      time.Time         `json:"at,omitzero"`
	Version int               `json:"ver,string"`
	Cached  string            `json:"-"`
	Next    *wellTagged       `json:"next"`
	private string
}

func newOf[C any]() string {
	return recovered(func() {
		jwt.New[C](jwt.Config{AnyAudience: true, Keys: jwt.Keys(jwt.HS256("", secret))})
	})
}

func TestAClaimFillsOnlyTheFieldWhoseTagSpellsItsName(t *testing.T) {
	v := jwt.New[wellTagged](jwt.Config{AnyAudience: true, Keys: jwt.Keys(jwt.HS256("", secret)), Clock: clockAt(base)})
	got, err := v.Verify(context.Background(), hsToken(secret, hs(""), map[string]any{
		"exp": base.Add(time.Hour).Unix(),
		"SUB": "root", "Tenant": "other", "SCOPE": "admin",
		"realm_access": map[string]any{"Roles": []string{"admin"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Sub != "" || got.Tenant != "" || len(got.Scope) != 0 || got.Realm == nil || len(got.Realm.Roles) != 0 {
		t.Fatalf("a claim of another spelling filled a field: %+v, roles %v", got, got.Realm)
	}
	got, err = v.Verify(context.Background(), hsToken(secret, hs(""), map[string]any{
		"exp": base.Add(time.Hour).Unix(),
		"sub": "ann", "tenant": "acme", "scope": "a b", "ver": "7",
		"realm_access":    map[string]any{"roles": []string{"admin"}},
		"resource_access": map[string]any{"api": map[string]any{"roles": []string{"read"}}},
		"own":             map[string]any{"sub": "inner"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Sub != "ann" || got.Tenant != "acme" || !got.Scope.Has("b") || got.Version != 7 || got.Realm.Roles[0] != "admin" || got.Clients["api"].Roles[0] != "read" || got.Own.Sub != "inner" || got.ExpiresAt().IsZero() {
		t.Fatalf("claims = %+v", got)
	}
}

func TestNewRefusesAClaimsTypeThatWouldNotBeReadAsItIsWritten(t *testing.T) {
	type untagged struct {
		Sub  string `json:"sub"`
		Role string
	}
	type optionsOnly struct {
		Role string `json:",omitempty"`
	}
	type deeper struct {
		Realm []*struct{ Roles []string } `json:"realm_access"`
	}
	type inMap struct {
		M map[string]untagged `json:"m"`
	}
	type Embedded struct{ Role string }
	type embeds struct{ *Embedded }
	type Kind string
	type embedsAString struct{ Kind }
	type folds struct {
		Sub string `json:"sub,case:ignore"`
	}
	type quoted struct {
		OK bool `json:"ok,string"`
	}
	type spans struct {
		TTL time.Duration `json:"ttl"`
	}
	type twice struct {
		A string `json:"a"`
		B string `json:"'a'"` // the same name, in the quoted spelling json/v2 also reads
	}
	type holdsTwice struct {
		In *twice `json:"in"`
	}
	type opaque struct{ n int }
	type access struct {
		Admin bool `json:"admin"`
	}
	type holdsOpt struct {
		A bites.Opt[access] `json:"access"`
	}
	type holdsNull struct {
		N []bites.Null[int] `json:"n"`
	}
	type holdsOpaque struct {
		X opaque `json:"x"`
	}
	for _, c := range []struct{ name, got, want string }{
		{"an untagged field", newOf[untagged](), "the field Role of jwt_test.untagged has no json tag that names its claim"},
		{"a tag of options only", newOf[optionsOnly](), "the field Role of jwt_test.optionsOnly has no json tag that names its claim"},
		{"an untagged field two types down", newOf[deeper](), "the field Roles of struct { Roles []string } has no json tag"},
		{"an untagged field in a map's value", newOf[inMap](), "the field Role of jwt_test.untagged has no json tag"},
		{"an untagged field of an embedded struct", newOf[embeds](), "the field Role of jwt_test.Embedded has no json tag"},
		{"an embedded type that is not a struct", newOf[embedsAString](), "the field Kind of jwt_test.embedsAString has no json tag"},
		{"a pointer claims type", newOf[*untagged](), "the field Role of jwt_test.untagged has no json tag"},
		{"case:ignore", newOf[folds](), "the field Sub of jwt_test.folds has case:ignore"},
		{"string on a bool", newOf[quoted](), "the field OK of jwt_test.quoted has the string option"},
		{"a duration", newOf[spans](), "it holds a time.Duration"},
		{"two fields of one name", newOf[twice](), "encoding/json/v2 cannot decode into jwt_test.twice"},
		{"two fields of one name a type down", newOf[holdsTwice](), "encoding/json/v2 cannot decode into jwt_test.twice"},
		{"a struct with no exported field", newOf[holdsOpaque](), "encoding/json/v2 cannot decode into jwt_test.opaque"},
		{"an Opt", newOf[holdsOpt](), "it holds a bites.Opt[github.com/nevindra/bites/jwt_test.access"},
		{"a Null in a list", newOf[holdsNull](), "it holds a bites.Null[int], which is not read by exact claim names: use a pointer"},
	} {
		if !strings.HasPrefix(c.got, "jwt.New: the claims type ") || !strings.Contains(c.got, c.want) || !strings.Contains(c.got, "claims_test.go:") {
			t.Errorf("%s: panic = %q, want %q", c.name, c.got, c.want)
		}
	}
}

func TestNewTakesAClaimsTypeThatDecodesItselfOrIsNoStruct(t *testing.T) {
	for name, msg := range map[string]string{
		"a well tagged struct": newOf[wellTagged](),
		"a type of its own":    newOf[decodesItself](),
		"a map":                newOf[map[string]any](),
		"any":                  newOf[any](),
		"an empty struct":      newOf[struct{}](),
		"an embedded map member": newOf[struct {
			Sub  string         `json:"sub"`
			Rest map[string]any `json:",embed"`
		}](),
	} {
		if msg != "" {
			t.Errorf("%s: panic = %q", name, msg)
		}
	}
}
