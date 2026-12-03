//go:build ignore

package main

import (
	"strings"
	"testing"

	"bites.dev/bites/bitetest"
)

func TestHello(t *testing.T) {
	c := bitetest.New(t, newApp())

	t.Run("a name is greeted", func(t *testing.T) {
		var g Greeting
		c.Get("/hello?name=ada").Expect(t, 200).JSON(t, &g)
		if g.Message != "hello, ada" {
			t.Errorf("message is %q, want %q", g.Message, "hello, ada")
		}
	})

	t.Run("no name greets the world", func(t *testing.T) {
		var g Greeting
		c.Get("/hello").Expect(t, 200).JSON(t, &g)
		if g.Message != "hello, world" {
			t.Errorf("message is %q, want %q", g.Message, "hello, world")
		}
	})

	t.Run("a name over 64 characters is a 400 naming query.name", func(t *testing.T) {
		p := c.Get("/hello?name="+strings.Repeat("a", 65)).Expect(t, 400).Problem(t)
		p.WantField(t, "query.name")
	})
}

func TestUsers(t *testing.T) {
	c := bitetest.New(t, newApp())

	t.Run("a known user is found", func(t *testing.T) {
		var u User
		c.Get("/users/1").Expect(t, 200).JSON(t, &u)
		if u != (User{ID: 1, Name: "ada"}) {
			t.Errorf("user is %+v", u)
		}
	})

	t.Run("an unknown user is a 404", func(t *testing.T) {
		c.Get("/users/99").Expect(t, 404)
	})

	t.Run("an id that is not a number is a 400 naming path.id", func(t *testing.T) {
		c.Get("/users/ada").Expect(t, 400).Problem(t).WantField(t, "path.id")
	})
}
