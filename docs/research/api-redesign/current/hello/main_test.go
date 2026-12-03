package main

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/bitetest"
)

func TestHelloDefaultsToWorld(t *testing.T) {
	srv := bitetest.Start(t, newApp())
	resp := srv.Do(bitetest.Request{Method: "GET", Target: "/hello"})
	if resp.Status != 200 || resp.Text() != `{"message":"hello world"}` {
		t.Fatalf("%d %s", resp.Status, resp.Text())
	}
}

func TestHelloGreetsTheName(t *testing.T) {
	srv := bitetest.Start(t, newApp())
	resp := srv.Do(bitetest.Request{Method: "GET", Target: "/hello?name=x"})
	if got := bitetest.JSON[Greeting](t, resp); resp.Status != 200 || got.Message != "hello x" {
		t.Fatalf("%d %s", resp.Status, resp.Text())
	}
}

func TestAKnownUserIsAnswered(t *testing.T) {
	srv := bitetest.Start(t, newApp())
	resp := srv.Do(bitetest.Request{Method: "GET", Target: "/users/1"})
	if got := bitetest.JSON[User](t, resp); resp.Status != 200 || got.Name != "Ada" {
		t.Fatalf("%d %s", resp.Status, resp.Text())
	}
}

func TestAnUnknownUserIsA404Problem(t *testing.T) {
	srv := bitetest.Start(t, newApp())
	resp := srv.Do(bitetest.Request{Method: "GET", Target: "/users/99"})
	if resp.Status != 404 || resp.Get("Content-Type") != "application/problem+json" {
		t.Fatalf("%d %s", resp.Status, resp.Text())
	}
}

func TestANameOver64CharactersIsA400NamingQueryName(t *testing.T) {
	srv := bitetest.Start(t, newApp())
	resp := srv.Do(bitetest.Request{Method: "GET", Target: "/hello?name=" + strings.Repeat("a", 65)})
	problem := bitetest.JSON[struct {
		Errors []struct{ Location string }
	}](t, resp)
	if resp.Status != 400 || len(problem.Errors) != 1 || problem.Errors[0].Location != "query.name" {
		t.Fatalf("%d %s", resp.Status, resp.Text())
	}
}
