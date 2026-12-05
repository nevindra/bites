# xml-decode: what encoding/xml accepts, what RawToken surfaces, and what each costs

The probe behind [ADR 0120](../../adr/0120-a-struct-with-an-xmlname-is-an-xml-body-read-by-a-plan-of-our-own-over-rawtoken.md). Run on 2026-12-05, Go 1.27.4 linux/amd64, on the development VM (4 vCPU, Intel Xeon Cascadelake, 7.7 GB), at commit `f24b32e` with the XML change uncommitted beside it. Nothing was pinned: the machine was shared with other builds, so the times below are claims with a wide spread, and only the allocation counts (exact, `testing.AllocsPerRun`) are numbers.

Run it with `go run .` in this folder (`GOWORK=off`, since this is a module of its own). `size/` holds the two programs of the binary-size measure.

## What `xml.Unmarshal` accepts in silence

For `Order` (`XMLName` `urn:shop Order`, an `id` attribute, `Qty`, `Note`, a list `Line`):

| body | result |
|---|---|
| an unknown element `<Qtty>` | no error, ignored |
| an unknown attribute `admin="true"` | no error, ignored |
| `<Qty>2</Qty><Qty>9</Qty>` | no error, `Qty` is 9: the last wins |
| a second `<Order>` and `garbage` after the root | no error, both ignored |
| `<Order xmlns="urn:shop"></Order>` | no error, every field zero: nothing is required |
| `<Qty>two</Qty>` | `strconv.ParseInt: parsing "two": invalid syntax`: no field named, the client's text quoted |
| a wrong root or namespace | an error, `expected element type <Order> but have <Invoice>` |
| 20,000 nested unknown elements | no error: skipped with no bound |
| a DTD with an internal or an external entity used in the body | `invalid character entity &e;`: entities are never expanded |
| `encoding="ISO-8859-1"` | `encoding "ISO-8859-1" declared but Decoder.CharsetReader is nil` |

## What `RawToken` surfaces

| input | tokens, error |
|---|---|
| `<!DOCTYPE ...>` | a `Directive` token with the internal subset as text; nothing expanded |
| `<a><b></a></b>` | Start a, Start b, End a, End b, **no error**: RawToken does not match end tags |
| `<Order><Qty>2</Qty>` (truncated) | the tokens, then `io.EOF`, **no error**: it does not see the open element |
| an empty body | `io.EOF` at once |
| `<s:Order xmlns:s="urn:shop" s:id="1" id="2">` | `Name.Space` is the literal prefix `s`; the caller resolves namespaces |
| `encoding="ISO-8859-1"` | the charset error, before any token |
| `a<![CDATA[<b>]]><!-- c -->d` | three `CharData` tokens (`a`, `<b>`, `d`) and a `Comment`: text arrives in pieces |
| `&nope;` | `invalid character entity &nope;` |
| a UTF-8 byte order mark | a `CharData` of U+FEFF before the root |
| `<a/><b/>` | both roots, no error |
| 20,000 nested elements | no error, no bound |

What the bites decoder adds to RawToken follows from the second table: an end tag checked against its start, an error for a body that ends inside an element, its own namespace scopes, text joined across tokens and copied out of the tokenizer's buffer (valid only until the next call), a dropped BOM, a refused `Directive`, a depth bound that counts skipped elements, and a refused second root.

## Cost

A 198-byte order (an attribute, two scalars, two `Line` elements):

| | allocations | time per op (two runs, machine shared) |
|---|---|---|
| `xml.Unmarshal` | 105 | 20.3 µs, 33.5 µs |
| `RawToken` walk alone | 56 | 11.1 µs, 13.0 µs |
| `xml.Marshal` | 14 | |

The bites route cost is not this probe's: it is the budget test `TestATypedXMLPOSTCostsTheNumberInItsRowOfADR0003` in the root package, 31 allocations for the whole request (engine, decode, handler, XML answer) of ADR 0003's XML row.

## Binary size

`size/without` reads a value with `reflect` and `strconv`; `size/with` is the same plus `xml.NewDecoder`, `RawToken` and the token types. Built with `go build` in this folder:

| | default | `-ldflags=-s` |
|---|---|---|
| without | 2,501,160 B | 1,618,080 B |
| with | 2,628,455 B | 1,708,192 B |
| difference | 127,295 B (124 KiB) | 90,112 B (88 KiB) |

An indicative number for ADR 0003's binary-size axis, not a budget: a bites binary already links much of what `encoding/xml` uses (`reflect`, `strconv`, `bufio`), so the real cost in an application is at most this.
