package openapi

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"reflect"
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
