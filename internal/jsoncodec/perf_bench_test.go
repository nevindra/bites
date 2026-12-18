package jsoncodec

import (
	"reflect"
	"testing"
	"time"
	"unsafe"
	"uuid"

	"github.com/nevindra/bites/internal/wire"
)

func BenchmarkAppendMapStringString10(b *testing.B) {
	type doc struct {
		Meta map[string]string
	}
	e, err := CompileEncoder(reflect.TypeFor[doc](), Options{})
	if err != nil {
		b.Fatal(err)
	}
	v := doc{Meta: map[string]string{
		"env": "prod", "region": "ap-southeast-1", "service": "orders", "version": "1.2.3",
		"owner": "payments", "tier": "critical", "host": "node-01", "az": "az-a",
		"trace": "abc123", "cluster": "main",
	}}
	buf := make([]byte, 0, 512)
	b.ReportAllocs()
	for b.Loop() {
		buf, err = e.Append(buf[:0], unsafe.Pointer(&v))
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodeOmitZero(b *testing.B) {
	type doc struct {
		Name   string    `json:",omitzero"`
		Count  int       `json:",omitzero"`
		Active bool      `json:",omitzero"`
		Score  float64   `json:",omitzero"`
		Tags   []string  `json:",omitzero"`
		When   time.Time `json:",omitzero"`
		Day    wire.Date `json:",omitzero"`
		ID     uuid.UUID `json:",omitzero"`
	}
	e, err := CompileEncoder(reflect.TypeFor[doc](), Options{})
	if err != nil {
		b.Fatal(err)
	}
	v := doc{Name: "ada", Count: 3}
	buf := make([]byte, 0, 256)
	b.ReportAllocs()
	for b.Loop() {
		buf, err = e.Append(buf[:0], unsafe.Pointer(&v))
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeFastNonASCIIEscapeNull(b *testing.B) {
	type item struct {
		ID   int64
		Name string
		Note wire.Null[string]
		Bio  string
	}
	d, err := CompileDecoder(reflect.TypeFor[[]item](), Options{})
	if err != nil {
		b.Fatal(err)
	}
	body := []byte(`[{"id":1,"name":"Renée 東京","note":null,"bio":"line1\nline2 \"quoted\""},{"id":2,"name":"José Café","note":"hello\tworld","bio":"plain ascii text"}]`)
	buf := make([]byte, 4096)
	var slab wire.Slab
	var errs Errors
	var dst []item
	b.ReportAllocs()
	for b.Loop() {
		slab.Adopt(buf, 0)
		errs.Reset()
		dst = dst[:0]
		if err := d.Decode(body, unsafe.Pointer(&dst), &slab, &errs); err != nil || len(errs.List) > 0 {
			b.Fatalf("err=%v errs=%v", err, errs.List)
		}
	}
}

func BenchmarkDecodeUnionFirstTag(b *testing.B) {
	d, err := CompileDecoder(reflect.TypeFor[clientFrame](), Options{})
	if err != nil {
		b.Fatal(err)
	}
	body := []byte(`{"type":"say","text":"hello everyone in the room"}`)
	buf := make([]byte, 1024)
	var slab wire.Slab
	var errs Errors
	b.ReportAllocs()
	for b.Loop() {
		var v clientFrame
		slab.Adopt(buf, 0)
		errs.Reset()
		if err := d.Decode(body, unsafe.Pointer(&v), &slab, &errs); err != nil || len(errs.List) > 0 {
			b.Fatalf("err=%v errs=%v", err, errs.List)
		}
	}
}
