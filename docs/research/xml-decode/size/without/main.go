// Command without is the baseline of the binary-size probe: a program that reads its input with
// reflect and strconv, as a program built on bites already does, and does not import encoding/xml.
package main

import (
	"bytes"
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
	fmt.Println(o)
}
