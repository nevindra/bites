package xmlcodec

import (
	"reflect"

	"github.com/nevindra/bites/internal/wire"
)

// Shape is what a plan reads and writes, for the API document and for the locations Invalid
// points to: an element and its members, from the same plan the codec runs.
type Shape struct {
	// Type is the struct, nil for the group of an a>b path.
	Type reflect.Type
	// GoPath is what the GoPath of each member of the struct, and of its groups, starts with.
	GoPath string
	// Space and Local are the element's name from its XMLName; empty for a group and for a
	// struct with no XMLName, which the member that holds it names.
	Space, Local string
	// Members are the attributes, the text and the child elements, in field order.
	Members []Member
}

// Member is one attribute, the text, or one child element of a Shape.
type Member struct {
	// GoPath is the field's Go path (Order.Lines), for messages.
	GoPath string
	// Space is the namespace the tag gives, "" when it gives none. Local is the name.
	Space, Local string
	// Loc is the member's location from its struct, as the 400 names it: Qty, or @id.
	Loc string
	// Offset is where the field sits in its struct; a group's members count from the struct
	// that holds the group.
	Offset uintptr
	// Attr is an attribute; Text is the element's text (,chardata); Group is the a of a>b, whose
	// members are in Struct; List is repeated elements.
	Attr, Text, Group, List bool
	// Optional is an Opt or a readonly member, which may be absent; a list may be empty, so it is
	// Optional too. A group is Optional when nothing in it must be sent.
	Optional bool
	// ReadOnly is a member only the server sends (validate:"readonly").
	ReadOnly bool
	// Field is the field's Go type as declared; Value is a leaf's type without its Opt, a list's
	// element type, or a struct's type.
	Field, Value reflect.Type
	// Rules are the field's rule tags.
	Rules wire.FieldRules
	// Struct is the shape of a struct member, a list of structs, or a group; nil for a leaf.
	Struct *Shape
}

// Describe returns the shape of t, an XML struct, as a decoder for it is compiled, except that a
// type which only writes itself as text is the scalar an encoder writes: the error is the
// decoder's refusal.
func Describe(t reflect.Type, o Options) (*Shape, error) {
	return describe(t, &compiler{o: o.withDefaults(), building: map[reflect.Type]bool{}, describing: true})
}

// DescribeAnswer is Describe for a value that is only written: the shape is the encoder's, so a
// member whose type writes itself as text is that text, whatever fields it also has.
func DescribeAnswer(t reflect.Type, o Options) (*Shape, error) {
	// The names and refusals are Describe's, so a type Check refuses is refused here the same way.
	if _, err := Describe(t, o); err != nil {
		return nil, err
	}
	return describe(t, &compiler{o: o.withDefaults(), building: map[reflect.Type]bool{}, encoding: true})
}

func describe(t reflect.Type, c *compiler) (*Shape, error) {
	d, err := compileDecoder(t, c)
	if err != nil {
		return nil, err
	}
	return shapeOf(d.root), nil
}

func shapeOf(n *node) *Shape {
	sh := &Shape{Type: n.typ, GoPath: n.goPath, Space: n.space, Local: n.local}
	for _, m := range n.all {
		mb := Member{
			GoPath: m.goPath, Space: m.space, Local: m.local, Loc: m.loc, Offset: m.off,
			Attr: m.attr, Text: m.text, Group: m.kind == mGroup, List: m.kind == mList || m.kind == mStructList,
			Optional: !m.required || m.kind == mList || m.kind == mStructList, ReadOnly: m.readOnly,
			Field: m.ft, Value: m.vt, Rules: m.rules,
		}
		if m.sub != nil {
			mb.Struct = shapeOf(m.sub)
		}
		if mb.Group {
			mb.Optional = !groupRequired(m.sub)
		}
		sh.Members = append(sh.Members, mb)
	}
	return sh
}

// groupRequired reports whether a group holds a member that must be sent, a list with a minimum
// count among them: finish refuses the group's absence for any of them.
func groupRequired(n *node) bool {
	for _, m := range n.all {
		if m.required || (m.items != nil && m.items.Min > 0 && !m.readOnly) || (m.kind == mGroup && groupRequired(m.sub)) {
			return true
		}
	}
	return false
}
