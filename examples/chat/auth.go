package main

import (
	"context"
	"strings"

	"github.com/nevindra/bites"
)

// User is the caller, built by the Provider that reads the Bearer token and asked for by an Input
// field of this type.
type User struct {
	Name string
}

// toyTokens is a TOY. A token is "toy-" and a name of 2 to 20 lower-case letters and digits, so
// "toy-ada" is ada. Anyone can make a token for any name: it proves nothing and exists so the
// example has a caller to show a Provider with. A real service verifies a signed token with the
// jwt module or looks a hash up with modules/auth (docs/guide/security.md); only this function
// would change. The framework reads the Bearer token and answers a request with none; a 401
// returned here for a token that is not good gets the challenge.
func toyTokens(ctx context.Context, token bites.BearerCredential) (User, error) {
	name, ok := strings.CutPrefix(string(token), "toy-")
	if !ok || len(name) < 2 || len(name) > 20 {
		return User{}, bites.Unauthorized("the token is not valid")
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return User{}, bites.Unauthorized("the token is not valid")
		}
	}
	return User{Name: name}, nil
}
