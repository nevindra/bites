package jwt

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Scopes is the list of scopes a token grants, read from either form identity providers write
// it in: a space-separated string (the "scope" claim of RFC 8693 and RFC 9068, and Azure's "scp")
// or an array of strings (Okta's "scp"). Use it as the type of the claim in the claims type
// given to New, so a Policy asks the question in one line and no provider's spelling is the
// application's concern:
//
//	type Claims struct {
//		Subject string     `json:"sub"`
//		Scope   jwt.Scopes `json:"scope"`
//	}
//
//	func canWrite(c Claims) bool { return c.Scope.Has("orders:write") }
//
// The claim is absent or null: no scopes. A member that is neither a string nor an array of
// strings makes Verify fail with ErrMalformed. A provider that keeps roles in a nested object
// (Keycloak's realm_access.roles) is read by a field of the application's own type: Scopes does
// not look inside objects.
type Scopes []string

// UnmarshalJSON reads a space-separated string or an array of strings. It is what makes Scopes
// accept both forms.
func (s *Scopes) UnmarshalJSON(b []byte) error {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	switch v := raw.(type) {
	case nil:
		*s = nil
	case string:
		*s = strings.Fields(v)
	case []any:
		out := make(Scopes, 0, len(v))
		for _, e := range v {
			str, ok := e.(string)
			if !ok {
				return fmt.Errorf("jwt: a scope claim holds %T, not a string: give a space-separated string or an array of strings", e)
			}
			out = append(out, str)
		}
		*s = out
	default:
		return fmt.Errorf("jwt: a scope claim is %T: give a space-separated string or an array of strings", raw)
	}
	return nil
}

// Has reports whether the token grants scope, compared exactly (scopes are case-sensitive).
func (s Scopes) Has(scope string) bool { return slices.Contains(s, scope) }

// HasAll reports whether the token grants every one of the scopes. With none it is true.
func (s Scopes) HasAll(scopes ...string) bool {
	for _, w := range scopes {
		if !s.Has(w) {
			return false
		}
	}
	return true
}
