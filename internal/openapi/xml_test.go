package openapi

import (
	"bytes"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nevindra/bites/internal/wire"
)

type xmlLine struct {
	SKU string `xml:"SKU" validate:"min=1" example:"A-1"`
	Qty int    `xml:"Qty" validate:"min=1,max=99"`
}

type xmlPrice struct {
	Currency string  `xml:"currency,attr" validate:"len=3"`
	Amount   float64 `xml:",chardata"`
}

type xmlOrder struct {
	XMLName xml.Name            `xml:"urn:shop Order"`
	ID      string              `xml:"id,attr" validate:"min=1"`
	Qty     int                 `xml:"Qty" validate:"min=1"`
	Note    wire.Opt[string]    `xml:"Note"`
	Lines   []xmlLine           `xml:"Line" validate:"min=1"`
	Tags    []string            `xml:"Tags>Tag" validate:"max=5"`
	Total   xmlPrice            `xml:"Total"`
	At      wire.Opt[time.Time] `xml:"urn:audit At"`
	Ship    struct {
		City string `xml:"City"`
		Zip  string `xml:"Zip" pattern:"^[0-9]{5}$"`
	} `xml:"Ship"`
}

// The XML goldens are read by docs/research/openapi-valid, which checks them against the OAS 3.1
// schema and dialect, as it does the JSON ones.
func TestGoldenXMLDocumentsMatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode Mode
	}{
		{"xml_order_request", Request},
		{"xml_order_response", Response},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := New(Options{})
			s, err := r.XMLSchema(reflect.TypeFor[xmlOrder](), tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			got := render1(t, r, s)
			path := filepath.Join("testdata", tc.name+".json")
			if *update {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update to create it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s differs from its golden; run with -update if the change is intended\n got: %s\nwant: %s", path, got, want)
			}
		})
	}
}

type xmlBoth struct{ V string }

func (x *xmlBoth) UnmarshalText(b []byte) error { x.V = string(b); return nil }
func (x *xmlBoth) UnmarshalJSON([]byte) error   { return nil }
func (x xmlBoth) MarshalText() ([]byte, error)  { return []byte(x.V), nil }

type xmlStamp struct {
	A string `xml:"A"`
}

func (xmlStamp) MarshalText() ([]byte, error) { return []byte("x"), nil }

type xmlEmbed struct {
	Name string `xml:"Name"`
}

func (xmlEmbed) Descriptions() map[string]string { return map[string]string{"Name": "embedded"} }

type xmlSpec struct {
	XMLName xml.Name `xml:"urn:a Spec"`
	xmlEmbed
	Lang  string   `xml:"urn:a lang,attr"`
	Under []string `xml:"Tags>Tag"`
	ID    string   `xml:"ID" validate:"readonly"`
	Both  xmlBoth  `xml:"Both"`
	Codes []int    `xml:"Code" example:"1,2"`
}

func TestAnXMLMemberIsDescribedAndNamespacedAndRequiredAsTheCodecHasIt(t *testing.T) {
	r := New(Options{Descriptions: func(typ reflect.Type) map[string]string {
		if typ == reflect.TypeFor[xmlSpec]() {
			return map[string]string{"Under": "the tags", "xmlEmbed.Name": "embedded"}
		}
		return nil
	}})
	s, err := r.XMLSchema(reflect.TypeFor[xmlSpec](), Response)
	if err != nil {
		t.Fatal(err)
	}
	props := s["properties"].(Schema)
	if got := asJSON(props["lang"]); !strings.Contains(got, `"namespace":"urn:a"`) {
		t.Errorf("an attribute states its namespace even when it is the element's: %s", got)
	}
	if got := asJSON(props["Tags"]); !strings.Contains(got, `"description":"the tags"`) {
		t.Errorf("a wrapped list is described: %s", got)
	}
	if got := asJSON(props["Name"]); !strings.Contains(got, `"description":"embedded"`) {
		t.Errorf("an embedded field is described: %s", got)
	}
	if got := asJSON(props["Both"]); !strings.Contains(got, `"type":"string"`) {
		t.Errorf("a text type with JSON methods is text: %s", got)
	}
	if got := asJSON(s["required"]); !strings.Contains(got, `"ID"`) {
		t.Errorf("a response always holds its readonly member: %s", got)
	}
	if got := asJSON(props["Code"]); !strings.Contains(got, `"examples":[[1,2]]`) {
		t.Errorf("a list example: %s", got)
	}
}

func TestAnXMLDescriptionsKeyThatNamesNoMemberIsRefused(t *testing.T) {
	r := New(Options{DeprecatedFields: func(typ reflect.Type) []string {
		if typ == reflect.TypeFor[xmlSpec]() {
			return []string{"Nope"}
		}
		return nil
	}})
	_, err := r.XMLSchema(reflect.TypeFor[xmlSpec](), Request)
	var de *DescriptionError
	if !errors.As(err, &de) || de.Name != "Nope" {
		t.Fatalf("%v", err)
	}
}

func TestAnAnswerTypeThatOnlyWritesItselfIsTextWhateverItsFields(t *testing.T) {
	type answer struct {
		XMLName xml.Name `xml:"A"`
		At      xmlStamp `xml:"At"`
	}
	r := New(Options{})
	s, err := r.XMLSchema(reflect.TypeFor[answer](), Response)
	if err != nil {
		t.Fatal(err)
	}
	if got := asJSON(s["properties"].(Schema)["At"]); got != `{"type":"string"}` {
		t.Errorf("%s", got)
	}
}
