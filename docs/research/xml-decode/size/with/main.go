// Command with is the baseline of the binary-size probe plus what the bites XML codec calls in
// encoding/xml: NewDecoder, RawToken and the token types. The difference of the two binaries is
// what an app pays for the codec being in the core, since the type is only known at Registration
// and the linker cannot drop it.
package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"reflect"
	"strconv"
)

type order struct {
	ID  string
	Qty int
}

func main() {
	b, _ := os.ReadFile(os.Args[0])
	var o order
	v := reflect.ValueOf(&o).Elem()
	v.Field(0).SetString(string(bytes.TrimSpace(b[:4])))
	n, _ := strconv.Atoi("3")
	v.Field(1).SetInt(int64(n))
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		tok, err := d.RawToken()
		if err != nil {
			break
		}
		if s, ok := tok.(xml.StartElement); ok {
			o.ID = s.Name.Local
		}
	}
	fmt.Println(o)
}
