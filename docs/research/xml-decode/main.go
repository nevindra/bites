// Command xml-decode is the probe behind ADR 0120: what encoding/xml's Unmarshal accepts in
// silence, what its RawToken surfaces, and what each costs in allocations for a small order.
// Run it with `go run .` in this folder; it prints one line a finding.
package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

type Line struct {
	SKU string `xml:"SKU"`
	Qty int    `xml:"Qty"`
}

type Order struct {
	XMLName xml.Name `xml:"urn:shop Order"`
	ID      string   `xml:"id,attr"`
	Qty     int      `xml:"Qty"`
	Note    string   `xml:"Note"`
	Lines   []Line   `xml:"Line"`
}

const small = `<?xml version="1.0" encoding="UTF-8"?>
<Order xmlns="urn:shop" id="o-1"><Qty>2</Qty><Note>gift &amp; wrap</Note><Line><SKU>A-1</SKU><Qty>1</Qty></Line><Line><SKU>B-2</SKU><Qty>1</Qty></Line></Order>`

func unmarshal(name, doc string) {
	var o Order
	err := xml.Unmarshal([]byte(doc), &o)
	fmt.Printf("Unmarshal, %s: err=%v value=%+v\n", name, err, o)
}

// walk reads every token with RawToken, as the bites decoder does, and reports the first error.
func walk(doc string) (n int, err error) {
	d := xml.NewDecoder(strings.NewReader(doc))
	for {
		_, err := d.RawToken()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		n++
	}
}

func raw(name, doc string) {
	d := xml.NewDecoder(strings.NewReader(doc))
	var toks []string
	var err error
	for {
		var t xml.Token
		t, err = d.RawToken()
		if err != nil {
			break
		}
		switch v := t.(type) {
		case xml.StartElement:
			s := "Start{" + v.Name.Space + ":" + v.Name.Local
			for _, a := range v.Attr {
				s += " " + a.Name.Space + ":" + a.Name.Local + "=" + a.Value
			}
			toks = append(toks, s+"}")
		case xml.EndElement:
			toks = append(toks, "End{"+v.Name.Space+":"+v.Name.Local+"}")
		case xml.CharData:
			toks = append(toks, fmt.Sprintf("CharData%q", string(v)))
		case xml.Comment:
			toks = append(toks, "Comment")
		case xml.ProcInst:
			toks = append(toks, "ProcInst{"+v.Target+" "+string(v.Inst)+"}")
		case xml.Directive:
			toks = append(toks, fmt.Sprintf("Directive%q", string(v)))
		}
	}
	if err == io.EOF {
		err = nil
	}
	fmt.Printf("RawToken, %s: %v err=%v\n", name, toks, err)
}

func main() {
	fmt.Println("== what Unmarshal accepts in silence")
	unmarshal("an unknown element", `<Order xmlns="urn:shop" id="o-1"><Qty>2</Qty><Qtty>3</Qtty></Order>`)
	unmarshal("an unknown attribute", `<Order xmlns="urn:shop" id="o-1" admin="true"><Qty>2</Qty></Order>`)
	unmarshal("a duplicate element", `<Order xmlns="urn:shop"><Qty>2</Qty><Qty>9</Qty></Order>`)
	unmarshal("trailing junk after the root", `<Order xmlns="urn:shop"><Qty>2</Qty></Order><Order><Qty>9</Qty></Order>garbage`)
	unmarshal("a missing required element", `<Order xmlns="urn:shop"></Order>`)
	unmarshal("a wrong number", `<Order xmlns="urn:shop"><Qty>two</Qty></Order>`)
	unmarshal("a wrong root", `<Invoice xmlns="urn:shop"><Qty>2</Qty></Invoice>`)
	unmarshal("a wrong namespace", `<Order xmlns="urn:other"><Qty>2</Qty></Order>`)
	deep := `<Order xmlns="urn:shop"><X>` + strings.Repeat("<a>", 20000) + strings.Repeat("</a>", 20000) + `</X><Qty>2</Qty></Order>`
	unmarshal("20,000 nested unknown elements", deep)
	unmarshal("an internal DTD entity", `<!DOCTYPE Order [<!ENTITY e "boom">]><Order xmlns="urn:shop"><Note>&e;</Note></Order>`)
	unmarshal("an external DTD entity", `<!DOCTYPE Order [<!ENTITY e SYSTEM "file:///etc/passwd">]><Order xmlns="urn:shop"><Note>&e;</Note></Order>`)
	unmarshal("ISO-8859-1 in the declaration", `<?xml version="1.0" encoding="ISO-8859-1"?><Order xmlns="urn:shop"><Qty>2</Qty></Order>`)

	fmt.Println("== what RawToken surfaces")
	raw("a DOCTYPE", `<!DOCTYPE Order [<!ENTITY e "boom">]><Order/>`)
	raw("a mismatched end tag", `<a><b></a></b>`)
	raw("a truncated document", `<Order><Qty>2</Qty>`)
	raw("no root at all", ``)
	raw("prefixes", `<s:Order xmlns:s="urn:shop" s:id="1" id="2"><s:Qty>2</s:Qty></s:Order>`)
	raw("ISO-8859-1 in the declaration", `<?xml version="1.0" encoding="ISO-8859-1"?><Order/>`)
	raw("CDATA and a comment inside text", `<N>a<![CDATA[<b>]]><!-- c -->d</N>`)
	raw("an undefined entity", `<N>&nope;</N>`)
	raw("a UTF-8 byte order mark", "\xef\xbb\xbf<Order/>")
	raw("a second root", `<a/><b/>`)
	_, werr := walk(deep)
	fmt.Printf("RawToken, 20,000 nested elements: err=%v\n", werr)

	fmt.Println("== cost of a small order (" + fmt.Sprint(len(small)) + " bytes)")
	body := []byte(small)
	ua := testing.AllocsPerRun(1000, func() {
		var o Order
		if err := xml.Unmarshal(body, &o); err != nil {
			panic(err)
		}
	})
	wa := testing.AllocsPerRun(1000, func() {
		d := xml.NewDecoder(bytes.NewReader(body))
		for {
			if _, err := d.RawToken(); err != nil {
				if !errors.Is(err, io.EOF) {
					panic(err)
				}
				return
			}
		}
	})
	ma := testing.AllocsPerRun(1000, func() {
		o := Order{ID: "o-1", Qty: 2, Note: "gift & wrap", Lines: []Line{{"A-1", 1}, {"B-2", 1}}}
		if _, err := xml.Marshal(o); err != nil {
			panic(err)
		}
	})
	ub := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			var o Order
			_ = xml.Unmarshal(body, &o)
		}
	})
	wb := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			d := xml.NewDecoder(bytes.NewReader(body))
			for {
				if _, err := d.RawToken(); err != nil {
					break
				}
			}
		}
	})
	fmt.Printf("Unmarshal: %v allocs, %v/op\n", ua, time.Duration(ub.NsPerOp()))
	fmt.Printf("RawToken walk: %v allocs, %v/op\n", wa, time.Duration(wb.NsPerOp()))
	fmt.Printf("Marshal: %v allocs\n", ma)
}
