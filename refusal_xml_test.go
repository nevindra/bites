package bites_test

import (
	"context"
	"encoding/xml"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for an XML Body and an XML answer (ADR 0120). The
// harness (here, at, the runner and the shared fixtures) is refusal_test.go.

type (
	xNoTag struct {
		XMLName xml.Name `xml:"R"`
		Qty     int
	}
	xOmit struct {
		XMLName xml.Name `xml:"R"`
		Qty     int      `xml:"Qty,omitempty"`
	}
	xInner struct {
		XMLName xml.Name `xml:"R"`
		Raw     string   `xml:",innerxml"`
	}
	xAny struct {
		XMLName xml.Name `xml:"R"`
		Raw     string   `xml:",any"`
	}
	xComment struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:",comment"`
	}
	xCDATA struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:",cdata"`
	}
	xOption struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"C,attrs"`
	}
	xAttrText struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"C,attr,chardata"`
	}
	xNSPath struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"urn:x A>C"`
	}
	xNamedText struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"C,chardata"`
	}
	xAttrPath struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"A>C,attr"`
	}
	xEmptyPath struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:"A>>C"`
	}
	xNoName struct {
		XMLName xml.Name `xml:"R"`
		C       string   `xml:",attr"`
	}
	xIface struct {
		XMLName xml.Name `xml:"R"`
		V       any      `xml:"V"`
	}
	xPtr struct {
		XMLName xml.Name `xml:"R"`
		V       *int     `xml:"V"`
	}
	xMap struct {
		XMLName xml.Name       `xml:"R"`
		M       map[string]int `xml:"M"`
	}
	xJSON struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V" json:"v"`
	}
	xJSONFree struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V"`
	}
	xQueryTag struct {
		XMLName xml.Name `xml:"R"`
		V       int      `query:"v"`
	}
	xEmbedNamedInner struct {
		XMLName xml.Name `xml:"Inner"`
		V       int      `xml:"V"`
	}
	xEmbedNamed struct {
		XMLName xml.Name `xml:"R"`
		xEmbedNamedInner
	}
	xNull struct {
		XMLName xml.Name        `xml:"R"`
		V       bites.Null[int] `xml:"V"`
	}
	xOptOpt struct {
		XMLName xml.Name                   `xml:"R"`
		V       bites.Opt[bites.Null[int]] `xml:"V"`
	}
	xOptList struct {
		XMLName xml.Name            `xml:"R"`
		L       bites.Opt[[]string] `xml:"L"`
	}
	xOptMap struct {
		XMLName xml.Name                  `xml:"R"`
		M       bites.Opt[map[string]int] `xml:"M"`
	}
	xListOpt struct {
		XMLName xml.Name            `xml:"R"`
		L       []bites.Opt[string] `xml:"L"`
	}
	xListMap struct {
		XMLName xml.Name         `xml:"R"`
		L       []map[string]int `xml:"L"`
	}
	xArray struct {
		XMLName xml.Name  `xml:"R"`
		L       [3]string `xml:"L"`
	}
	xAttrStruct struct {
		XMLName xml.Name `xml:"R"`
		A       struct {
			B int `xml:"B"`
		} `xml:"a,attr"`
	}
	xTextStruct struct {
		XMLName xml.Name `xml:"R"`
		A       struct {
			B int `xml:"B"`
		} `xml:",chardata"`
	}
	xFunc struct {
		XMLName xml.Name `xml:"R"`
		F       func()   `xml:"F"`
	}
	xUnexported struct {
		XMLName xml.Name `xml:"R"`
		v       int
	}
	xEmbedPtr struct {
		XMLName xml.Name `xml:"R"`
		*xmlLine
	}
	xNameNoTag struct {
		XMLName xml.Name
		V       int `xml:"V"`
	}
	xNameType struct {
		XMLName string `xml:"R"`
		V       int    `xml:"V"`
	}
	xNameOpts struct {
		XMLName xml.Name `xml:"R,attr"`
		V       int      `xml:"V"`
	}
	xTwice struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"urn:x V"`
	}
	xTwiceAttr struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"v,attr"`
		B       int      `xml:"urn:x v,attr"`
	}
	xAttrElem struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"V,attr"`
	}
	xElemAttr struct {
		XMLName xml.Name `xml:"R"`
		B       int      `xml:"V,attr"`
		A       int      `xml:"V"`
	}
	xTwoText struct {
		XMLName xml.Name `xml:"R"`
		A       string   `xml:",chardata"`
		B       string   `xml:",chardata"`
	}
	xGroupClash struct {
		XMLName xml.Name `xml:"R"`
		A       int      `xml:"V"`
		B       int      `xml:"V>W"`
	}
	xClashGroup struct {
		XMLName xml.Name `xml:"R"`
		B       int      `xml:"V>W"`
		A       int      `xml:"V"`
	}
	xPrefixed struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:"xml:lang,attr"`
	}
	xBadName struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:"a<b"`
	}
	xXmlnsAttr struct {
		XMLName xml.Name `xml:"R"`
		V       string   `xml:"xmlns,attr"`
	}
	xXmlnsSpace struct {
		XMLName xml.Name `xml:"http://www.w3.org/2000/xmlns/ R"`
		V       int      `xml:"V"`
	}
	xXmlSpaceElem struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"http://www.w3.org/XML/1998/namespace V"`
	}
	xAttrGroup struct {
		XMLName xml.Name `xml:"R"`
		A       string   `xml:"Items,attr"`
		B       []string `xml:"Items>Item"`
	}
	xDuration struct {
		XMLName xml.Name      `xml:"R"`
		V       time.Duration `xml:"V"`
	}
	xUintptr struct {
		XMLName xml.Name `xml:"R"`
		V       uintptr  `xml:"V"`
	}
	xRec struct {
		XMLName xml.Name `xml:"R"`
		Kids    []xRec   `xml:"R"`
	}
	xNestedName struct {
		XMLName xml.Name `xml:"R"`
		L       xmlEvent `xml:"Other"`
	}
	xDefaults struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V"`
	}
	xRule struct {
		XMLName xml.Name `xml:"R"`
		V       int      `xml:"V" validate:"min=a"`
	}
)

// xSub's field ends with the type's own name, which a refusal must not read as the type.
type xSub struct {
	XMLName xml.Name `xml:"R"`
	MyxSub  int
}

type xComplex struct {
	XMLName xml.Name   `xml:"R"`
	C       complex128 `xml:"C"`
}

// xmlTextOnly decodes itself from text and has no way to write itself.
type xmlTextOnly struct{ v string }

func (r *xmlTextOnly) UnmarshalText(b []byte) error { r.v = string(b); return nil }

type xNoMarshal struct {
	XMLName xml.Name    `xml:"R"`
	T       xmlTextOnly `xml:"T"`
}

type (
	XMLSubIn     struct{ Body xSub }
	XMLComplexIn struct{ Body xComplex }
)

func (xDefaults) Defaults() map[string]string { return map[string]string{"V": "1"} }

type (
	XMLNoTagIn     struct{ Body xNoTag }
	XMLOmitIn      struct{ Body xOmit }
	XMLInnerIn     struct{ Body xInner }
	XMLAnyIn       struct{ Body xAny }
	XMLCommentIn   struct{ Body xComment }
	XMLCDATAIn     struct{ Body xCDATA }
	XMLOptionIn    struct{ Body xOption }
	XMLAttrTextIn  struct{ Body xAttrText }
	XMLNSPathIn    struct{ Body xNSPath }
	XMLNamedTextIn struct{ Body xNamedText }
	XMLAttrPathIn  struct{ Body xAttrPath }
	XMLEmptyPathIn struct{ Body xEmptyPath }
	XMLNoNameIn    struct{ Body xNoName }
	XMLIfaceIn     struct{ Body xIface }
	XMLPtrIn       struct{ Body xPtr }
	XMLMapIn       struct{ Body xMap }
	XMLJSONIn      struct{ Body xJSON }
	XMLQueryTagIn  struct{ Body xQueryTag }
	XMLBodyRuleIn  struct {
		Body xJSONFree `validate:"min=1"`
	}
	XMLEmbedNamedIn struct{ Body xEmbedNamed }
	XMLNullIn       struct{ Body xNull }
	XMLOptOptIn     struct{ Body xOptOpt }
	XMLOptListIn    struct{ Body xOptList }
	XMLOptMapIn     struct{ Body xOptMap }
	XMLListOptIn    struct{ Body xListOpt }
	XMLListMapIn    struct{ Body xListMap }
	XMLArrayIn      struct{ Body xArray }
	XMLAttrStructIn struct{ Body xAttrStruct }
	XMLTextStructIn struct{ Body xTextStruct }
	XMLFuncIn       struct{ Body xFunc }
	XMLUnexportedIn struct{ Body xUnexported }
	XMLEmbedPtrIn   struct{ Body xEmbedPtr }
	XMLNameNoTagIn  struct{ Body xNameNoTag }
	XMLNameTypeIn   struct{ Body xNameType }
	XMLNameOptsIn   struct{ Body xNameOpts }
	XMLTwiceIn      struct{ Body xTwice }
	XMLTwiceAttrIn  struct{ Body xTwiceAttr }
	XMLAttrElemIn   struct{ Body xAttrElem }
	XMLElemAttrIn   struct{ Body xElemAttr }
	XMLTwoTextIn    struct{ Body xTwoText }
	XMLGroupClashIn struct{ Body xGroupClash }
	XMLClashGroupIn struct{ Body xClashGroup }
	XMLRecIn        struct{ Body xRec }
	XMLPrefixedIn   struct{ Body xPrefixed }
	XMLBadNameIn    struct{ Body xBadName }
	XMLNSAttrIn     struct{ Body xXmlnsAttr }
	XMLNSSpaceIn    struct{ Body xXmlnsSpace }
	XMLXMLSpaceIn   struct{ Body xXmlSpaceElem }
	XMLAttrGroupIn  struct{ Body xAttrGroup }
	XMLNestedNameIn struct{ Body xNestedName }
	XMLDefaultsIn   struct{ Body xDefaults }
	XMLRuleIn       struct{ Body xRule }
	XMLInJSONIn     struct{ Body struct{ E xmlEvent } }
	XMLListBodyIn   struct{ Body []xmlEvent }
)

func xmlOut[T any](context.Context, Empty) (T, error) {
	var v T
	return v, nil
}

func TestEveryMistakeInAnXMLBodyIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_xml_test.go", []refusal{
		{"an XML member with no xml tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNoTagIn]) },
			`POST /x: XMLNoTagIn.Body.Qty has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"Qty" (or xml:"qty,attr" for an attribute)`, false},
		{"an XML member tagged omitempty", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOmitIn]) },
			`POST /x: XMLOmitIn.Body.Qty is tagged ,omitempty, which bites does not read: a member that may be absent is an Opt[T], left out when it is unset, so drop ,omitempty and make the field Opt[int]`, false},
		{"an XML member tagged innerxml", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLInnerIn]) },
			`POST /x: XMLInnerIn.Body.Raw is tagged ,innerxml, which bites does not read: the raw markup of an element is mixed content no type can check; type its children as members, or take the whole body as Raw[T] or []byte`, false},
		{"an XML member tagged any", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAnyIn]) },
			`POST /x: XMLAnyIn.Body.Raw is tagged ,any, which bites does not read: a member that takes any element is one no type can check; name each element the integration sends with a member of its own`, false},
		{"an XML member tagged comment", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLCommentIn]) },
			`POST /x: XMLCommentIn.Body.C is tagged ,comment, which bites does not read: a comment carries no data; drop the field`, false},
		{"an XML member tagged cdata", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLCDATAIn]) },
			`POST /x: XMLCDATAIn.Body.C is tagged ,cdata, which bites does not read: text in a CDATA section is read as any text is; tag it ,chardata`, false},
		{"an XML tag option bites does not know", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptionIn]) },
			`POST /x: XMLOptionIn.Body.C has the xml tag option "attrs", which bites does not read: a member is xml:"name", xml:"namespace name", xml:"name,attr", xml:",chardata" or xml:"a>b"`, false},
		{"an XML member that is an attribute and the text", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrTextIn]) },
			`POST /x: XMLAttrTextIn.Body.C is tagged both ,attr and ,chardata: a member is an attribute or the element's text, so keep one`, false},
		{"an XML a>b path with a namespace", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNSPathIn]) },
			`POST /x: XMLNSPathIn.Body.C has a namespace and an a>b path, which bites does not read together: give the namespace to a struct of its own for the outer element`, false},
		{"an XML text with a name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNamedTextIn]) },
			`POST /x: XMLNamedTextIn.Body.C is tagged ,chardata with the name "C": the text of an element has no name, so write xml:",chardata"`, false},
		{"an XML attribute with an a>b path", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrPathIn]) },
			`POST /x: XMLAttrPathIn.Body.C is an attribute with an a>b path: an attribute belongs to the element it is on, so give that element a struct of its own`, false},
		{"an XML a>b path with an empty name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLEmptyPathIn]) },
			`POST /x: XMLEmptyPathIn.Body.C has the path "A>>C" with an empty element name: write each name, as xml:"Items>Item"`, false},
		{"an XML tag with no name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNoNameIn]) },
			`POST /x: XMLNoNameIn.Body.C has an xml tag with no name; an XML element is named by its integration, so write xml:"C"`, false},
		{"an interface in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLIfaceIn]) },
			`POST /x: XMLIfaceIn.Body.V is an interface, whose shape no type states: give it the type of the element the integration sends`, false},
		{"a pointer in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLPtrIn]) },
			`POST /x: XMLPtrIn.Body.V is a pointer, which cannot say whether nil meant absent: use Opt[int] for an element that may be absent`, false},
		{"a map in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLMapIn]) },
			`POST /x: XMLMapIn.Body.M is a map, which XML has no form for: use a slice of a struct, with the key as an attribute`, false},
		{"a json tag in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLJSONIn]) },
			`POST /x: XMLJSONIn.Body.V has a json tag inside an XML struct, which reads xml tags only: drop the json tag, or give the JSON shape a type of its own`, false},
		{"a rule on the Body field of an XML struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLBodyRuleIn]) },
			`POST /x: XMLBodyRuleIn.Body: validate:"min=1": min does not fit bites_test.xJSONFree, a struct: min bounds a string's length, a number, or a list's or a map's count: drop it`, false},
		{"a query tag in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLQueryTagIn]) },
			`POST /x: XMLQueryTagIn.Body.V has a query tag, but a member of an XML struct takes its name from xml, not query: write xml:"V", or move the field out of the Body onto the Input`, false},
		{"an embedded struct with an XMLName in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLEmbedNamedIn]) },
			`POST /x: XMLEmbedNamedIn.Body.xEmbedNamedInner is an embedded struct with an XMLName, which would be ignored: the outer struct names the element, so drop XMLName from xEmbedNamedInner, or make it a named field tagged with its element`, false},
		{"a Null in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNullIn]) },
			`POST /x: XMLNullIn.Body.V is a Null, but xsi:nil is not read yet: use Opt[int] for an element that may be absent`, false},
		{"an Opt of a Null in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptOptIn]) },
			`POST /x: XMLOptOptIn.Body.V is an Opt of bites.Null[int]; an XML member is an Opt of a plain value`, false},
		{"an Opt of a list in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptListIn]) },
			`POST /x: XMLOptListIn.Body.L is an Opt of a list; an XML list is its repeated elements and none is an empty list, so drop the Opt (and write validate:"min=1" when one is required)`, false},
		{"an Opt of a map in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLOptMapIn]) },
			`POST /x: XMLOptMapIn.Body.M is an Opt of map[string]int, which XML has no form for`, false},
		{"a list of Opt in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLListOptIn]) },
			`POST /x: XMLListOptIn.Body.L is a list of bites.Opt[string]; an element that is absent is not sent, so make it a list of the value`, false},
		{"a list of maps in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLListMapIn]) },
			`POST /x: XMLListMapIn.Body.L is a list of map[string]int, which XML has no form for: a list is repeated elements of a scalar or a struct`, false},
		{"an array in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLArrayIn]) },
			`POST /x: XMLArrayIn.Body.L is an array; an XML list is repeated elements of any count, so make it a slice and bound it with validate:"len=3"`, false},
		{"an XML attribute that holds a struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrStructIn]) },
			"POST /x: XMLAttrStructIn.Body.A is struct { B int \"xml:\\\"B\\\"\" } and holds an attribute; an attribute holds one scalar value, so make it a string, a number or a type with UnmarshalText", false},
		{"an XML text that holds a struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTextStructIn]) },
			"POST /x: XMLTextStructIn.Body.A is struct { B int \"xml:\\\"B\\\"\" } and holds the text of an element; the text of an element holds one scalar value, so make it a string, a number or a type with UnmarshalText", false},
		{"a func in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLFuncIn]) },
			`POST /x: XMLFuncIn.Body.F is func(), which XML has no form for`, false},
		{"an unexported member of an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLUnexportedIn]) },
			`POST /x: XMLUnexportedIn.Body.v is unexported, so nothing can fill it: export it, or tag it xml:"-" to leave it off the wire`, false},
		{"an embedded pointer in an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLEmbedPtrIn]) },
			`POST /x: XMLEmbedPtrIn.Body.xmlLine is an embedded pointer, which cannot be inlined; embed the struct by value`, false},
		{"an XMLName with no tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNameNoTagIn]) },
			`POST /x: XMLNameNoTagIn.Body.XMLName has no xml tag; the root element is named by its integration, so write xml:"xNameNoTag", or xml:"urn:example xNameNoTag" with its namespace`, false},
		{"an XMLName that is not an xml.Name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNameTypeIn]) },
			`POST /x: XMLNameTypeIn.Body.XMLName is string; XMLName names the element and is an xml.Name, as XMLName xml.Name ` + "`" + `xml:"xNameType"` + "`", false},
		{"an XMLName with options", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNameOptsIn]) },
			`POST /x: XMLNameOptsIn.Body.XMLName is tagged xml:"R,attr"; XMLName takes the element's name and its namespace only, as xml:"urn:example xNameOpts"`, false},
		{"two XML members for one element", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTwiceIn]) },
			`POST /x: XMLTwiceIn.Body.B and XMLTwiceIn.Body.A are both the element "V"`, false},
		{"two XML members for one attribute", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTwiceAttrIn]) },
			`POST /x: XMLTwiceAttrIn.Body.B and XMLTwiceAttrIn.Body.A are both the attribute "v"`, false},
		{"an XML attribute named as an element", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrElemIn]) },
			`POST /x: XMLAttrElemIn.Body.B is the attribute "V" and XMLAttrElemIn.Body.A the element "V"; the API document names a member once, so rename one of them`, false},
		{"an XML element named as an attribute", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLElemAttrIn]) },
			`POST /x: XMLElemAttrIn.Body.A is the element "V" and XMLElemAttrIn.Body.B the attribute "V"; the API document names a member once, so rename one of them`, false},
		{"two XML texts", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLTwoTextIn]) },
			`POST /x: XMLTwoTextIn.Body.B and XMLTwoTextIn.Body.A are both tagged ,chardata; an element has one text`, false},
		{"an a>b path through an XML value", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLGroupClashIn]) },
			`POST /x: XMLGroupClashIn.Body.B is tagged with a path through "V", but XMLGroupClashIn.Body.A is the element "V" itself: an element is a value or a group of members, so move XMLGroupClashIn.Body.B into the struct of XMLGroupClashIn.Body.A`, false},
		{"an XML value named as an a>b group", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLClashGroupIn]) },
			`POST /x: XMLClashGroupIn.Body.A is the element "V", but XMLClashGroupIn.Body.B reads elements inside "V" with an a>b path: an element is a value or a group of members, so move them into a struct`, false},
		{"an XML tag with a prefix", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLPrefixedIn]) },
			`POST /x: XMLPrefixedIn.Body.V has the name "xml:lang": a tag takes no prefix, so give the namespace itself, as xml:"http://www.w3.org/XML/1998/namespace lang,attr"`, false},
		{"an XML tag that is not an XML name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLBadNameIn]) },
			`POST /x: XMLBadNameIn.Body.V has the name "a<b", which is not an XML name: it starts with a letter or _ and holds letters, digits, _, - and . only, so write the name the integration's schema gives`, false},
		{"an XML attribute named xmlns", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNSAttrIn]) },
			`POST /x: XMLNSAttrIn.Body.V is the attribute xmlns, which declares a namespace and carries no value: give the namespace in the tag of the XMLName or of the element, as xml:"urn:example Name"`, false},
		{"the namespace of namespace declarations", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNSSpaceIn]) },
			`POST /x: XMLNSSpaceIn.Body.XMLName has the namespace "http://www.w3.org/2000/xmlns/", which is the one of namespace declarations and names nothing a document holds: give the namespace the integration's schema declares, or none`, false},
		{"an XML element in the xml namespace", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLXMLSpaceIn]) },
			`POST /x: XMLXMLSpaceIn.Body.V has the namespace "http://www.w3.org/XML/1998/namespace", which holds only the attributes xml:lang, xml:space, xml:base and xml:id, never an element: tag an attribute with it, or give the element the namespace its schema declares`, false},
		{"an a>b path through an XML attribute", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLAttrGroupIn]) },
			`POST /x: XMLAttrGroupIn.Body.B is tagged with a path through "Items", but XMLAttrGroupIn.Body.A is the attribute "Items"; the API document names a member once, so rename one of them`, false},
		{"a recursive XML type", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLRecIn]) },
			`POST /x: XMLRecIn.Body.Kids[] holds xRec again inside itself; a recursive XML type is not read: give the inner element a type of its own`, false},
		{"a nested XMLName that disagrees with its tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLNestedNameIn]) },
			`POST /x: XMLNestedNameIn.Body.L is tagged xml:"Other", but its type xmlEvent names its element "Event" with XMLName: the field's tag names the element, so make the two agree or drop XMLName from xmlEvent`, false},
		{"a Defaults method on an XML Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLDefaultsIn]) },
			`POST /x: XMLDefaultsIn.Body: xDefaults has a Defaults method, but an XML Body does not read it: use Opt[T] and Or in the handler, or a Form section, whose fields are read like a Query`, false},
		{"a rule tag an XML member's type refuses", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLRuleIn]) },
			`POST /x: XMLRuleIn.Body.V: validate:"min=a": min=a is not an integer: write a whole number, as min=10`, false},
		{"an XML member whose name ends with its type's name", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLSubIn]) },
			`POST /x: XMLSubIn.Body.MyxSub has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"MyxSub" (or xml:"myxsub,attr" for an attribute)`, false},
		{"an XML member of a kind text cannot hold", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLComplexIn]) },
			`POST /x: XMLComplexIn.Body.C: complex128 (kind complex128) cannot be decoded from text`, false},
		{"an XML struct inside a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLInJSONIn]) },
			`POST /x: XMLInJSONIn.Body.E: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
		{"a list of XML structs as a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[XMLListBodyIn]) },
			`POST /x: XMLListBodyIn.Body[]: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
	})
}

func TestEveryMistakeInAnXMLAnswerIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_xml_test.go", []refusal{
		{"an XML answer member with no xml tag", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xNoTag]) },
			`GET /x: the output type cannot be written as XML: xNoTag.Qty has no xml tag; an XML element is named by its integration, not by a naming policy, so write xml:"Qty" (or xml:"qty,attr" for an attribute)`, false},
		{"an XML answer member that has no text form", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[bites.OK[xFunc]]) },
			`GET /x: the output type cannot be written as XML: xFunc.F is func(), which XML has no form for`, false},
		{"an XML answer member that reads text but cannot write it", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xNoMarshal]) },
			`GET /x: the output type cannot be written as XML: xNoMarshal.T: bites_test.xmlTextOnly cannot be written as XML text: give it a MarshalText method`, false},
		{"a time.Duration in an XML answer", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xDuration]) },
			`GET /x: the output type cannot be written as XML: xDuration.V: time.Duration is read as an integer of nanoseconds from every source, so ?timeout=30 would be 30ns and 5s would be refused: take an int field named for its unit (TimeoutSeconds int) and convert it in the handler, or a type of your own with UnmarshalText`, false},
		{"a uintptr in an XML answer", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[xUintptr]) },
			`GET /x: the output type cannot be written as XML: xUintptr.V: uintptr cannot be written as XML text: give it a MarshalText method`, false},
		{"an XML struct inside a JSON answer", func(a *bites.App) { here(); a.Public().Get("/x", xmlOut[[]xmlEvent]) },
			`GET /x: the output type cannot be written as JSON: []bites_test.xmlEvent[]: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
		{"an XML struct as an event", func(a *bites.App) { here(); a.Public().Get("/x", eventsOut[xmlEvent]) },
			`GET /x: the handler returns Events[xmlEvent], whose event type cannot be written as JSON: xmlEvent: xmlEvent is an XML struct (it has XMLName), which is read and written as XML only as a whole Body or the Body of an answer, never inside JSON: make it the Body itself, or give the JSON shape a type of its own without XMLName`, false},
	})
}
