package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nevindra/bites"
)

// needsRuleTags skips a test whose Input reads a rule tag (validate, default) while bites still
// refuses every rule tag, as it does between the two halves of its readable-API wave; it probes
// through the exported API.
func needsRuleTags(t *testing.T) {
	t.Helper()
	msg := func() (m string) {
		defer func() {
			if r := recover(); r != nil {
				m = fmt.Sprint(r)
			}
		}()
		a := bites.New()

		a.Public().Get("/probe", func(context.Context, struct {
			N int `query:"n" validate:"min=1"`
		}) (string, error) {
			return "", nil
		})
		return ""
	}()
	if strings.Contains(msg, "not read yet") {
		t.Skip("needs bites to read rule tags: its parser of them is not in yet")
	}
}
