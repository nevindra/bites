package jsoncodec

import (
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nevindra/bites/internal/wire"
)

type cacheLeaf struct {
	UserName string
	Count    int
}

type cacheOuterA struct {
	Leaf cacheLeaf
	Note string
}

type cacheOuterB struct {
	Leaf cacheLeaf
	Flag bool
}

type cacheBadA struct {
	Bad chan int
}

type cacheBadB struct {
	Inner cacheBadA
}

func TestCompiledPlansAndDescriptionsAreReusedAcrossCallsAndApps(t *testing.T) {
	tA := reflect.TypeFor[cacheOuterA]()
	tB := reflect.TypeFor[cacheOuterB]()
	tLeaf := reflect.TypeFor[cacheLeaf]()

	e1, err := CompileEncoder(tA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	e2, err := CompileEncoder(tA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if e1.root != e2.root {
		t.Fatal("CompileEncoder did not reuse cached root enode")
	}
	eB, err := CompileEncoder(tB, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if e1.root.fields[0].node != eB.root.fields[0].node {
		t.Fatal("CompileEncoder did not reuse cached child enode across outer types")
	}

	// Distinct naming policy gets a distinct plan.
	eCamel, err := CompileEncoder(tA, Options{Names: wire.CamelCase})
	if err != nil {
		t.Fatal(err)
	}
	if eCamel.root == e1.root {
		t.Fatal("CamelCase shared SnakeCase enode")
	}
	if got := string(eCamel.root.fields[0].node.fields[0].name); got != `"userName":` {
		t.Fatalf("camel field name = %q, want %q", got, `"userName":`)
	}

	// Decoder plans reuse both root and shared child nodes.
	d1, err := CompileDecoder(tA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := CompileDecoder(tA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d1.root != d2.root || d1.fast != d2.fast {
		t.Fatal("CompileDecoder did not reuse cached root dnode")
	}
	dB, err := CompileDecoder(tB, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d1.root.fields[0].node != dB.root.fields[0].node {
		t.Fatal("CompileDecoder did not reuse cached child dnode across outer types")
	}

	// AllowUnknown is stored on Decoder.opt, so two decoders share the underlying dnode while
	// keeping distinct runtime AllowUnknown behavior.
	dOpen, err := CompileDecoder(tA, Options{AllowUnknown: true})
	if err != nil {
		t.Fatal(err)
	}
	if dOpen.root != d1.root || !dOpen.opt.AllowUnknown || d1.opt.AllowUnknown {
		t.Fatal("AllowUnknown decoder did not preserve its own opt while sharing dnode")
	}

	// Describe reuses cached Shape and respects direction and naming policy.
	s1, err := Describe(tLeaf, Options{}, Decoding)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := Describe(tLeaf, Options{}, Decoding)
	if err != nil {
		t.Fatal(err)
	}
	if len(s1.Fields) != len(s2.Fields) || &s1.Fields[0] != &s2.Fields[0] {
		t.Fatal("Describe did not reuse cached Shape")
	}
	sCamel, err := Describe(tLeaf, Options{Names: wire.CamelCase}, Decoding)
	if err != nil {
		t.Fatal(err)
	}
	if sCamel.Fields[0].Name != "userName" {
		t.Fatalf("camel Describe name = %q, want userName", sCamel.Fields[0].Name)
	}

	// Custom naming closures are never collapsed into built-in caches.
	prefix := "p1_"
	eCustom1, err := CompileEncoder(tLeaf, Options{Names: func(s string) string { return prefix + s }})
	if err != nil {
		t.Fatal(err)
	}
	prefix = "p2_"
	eCustom2, err := CompileEncoder(tLeaf, Options{Names: func(s string) string { return prefix + s }})
	if err != nil {
		t.Fatal(err)
	}
	if string(eCustom1.root.fields[0].name) != `"p1_UserName":` || string(eCustom2.root.fields[0].name) != `"p2_UserName":` {
		t.Fatalf("custom naming leaked cache: %q vs %q", eCustom1.root.fields[0].name, eCustom2.root.fields[0].name)
	}
}

func TestCompilationRefusalsKeepTheCallersGoFieldPath(t *testing.T) {
	_, errA := CompileEncoder(reflect.TypeFor[cacheBadA](), Options{})
	if errA == nil || !strings.Contains(errA.Error(), "cacheBadA.Bad") {
		t.Fatalf("errA = %v, want cacheBadA.Bad", errA)
	}
	_, errB := CompileEncoder(reflect.TypeFor[cacheBadB](), Options{})
	if errB == nil || !strings.Contains(errB.Error(), "cacheBadB.Inner.Bad") {
		t.Fatalf("errB = %v, want cacheBadB.Inner.Bad", errB)
	}
	_, errDB := CompileDecoder(reflect.TypeFor[cacheBadB](), Options{})
	if errDB == nil || !strings.Contains(errDB.Error(), "cacheBadB.Inner.Bad") {
		t.Fatalf("errDB = %v, want cacheBadB.Inner.Bad", errDB)
	}
}

func TestConcurrentCodecCompilationIsRaceFree(t *testing.T) {
	tA := reflect.TypeFor[cacheOuterA]()
	tB := reflect.TypeFor[cacheOuterB]()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				if _, err := CompileEncoder(tA, Options{}); err != nil {
					t.Error(err)
				}
				if _, err := CompileDecoder(tA, Options{}); err != nil {
					t.Error(err)
				}
				if _, err := CompileDecoder(tB, Options{AllowUnknown: true}); err != nil {
					t.Error(err)
				}
				if _, err := Describe(tA, Options{}, Encoding); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
}
