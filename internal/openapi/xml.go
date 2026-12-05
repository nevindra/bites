package openapi

import (
	"reflect"

	"github.com/nevindra/bites/internal/xmlcodec"
)

// MediaXML is the media type an XML body is described with (ADR 0120).
const MediaXML = "application/xml"

// XMLSchema describes t, a struct with an XMLName field, as the XML codec reads (m Request or
// RequestOpen) or writes it (m Response): an object whose properties carry the OpenAPI xml object
// (name, namespace, attribute, wrapped), from the codec's own plan, so the document cannot name an
// element the wire does not carry. The struct is written in place, not as a component: a component
// is a JSON shape, and the same Go type is never both. The text of an element (,chardata), which
// the xml object of OpenAPI 3.1 cannot state, is a property marked x-nodeType text, the name
// OpenAPI 3.2 gives it.
func (r *Registry) XMLSchema(t reflect.Type, m Mode) (Schema, error) {
	sh, err := xmlcodec.Describe(t, xmlcodec.Options{AllowUnknown: m == RequestOpen, Formats: r.opt.Formats})
	if err != nil {
		return nil, err
	}
	s, err := r.xmlObject(sh, m, "")
	if err != nil {
		return nil, err
	}
	x := Schema{"name": sh.Local}
	if sh.Space != "" {
		x["namespace"] = sh.Space
	}
	s["xml"] = x
	return s, nil
}

// xmlObject is the object schema of a struct or an a>b group; space is the namespace its element
// is in, which a member in the same one does not repeat.
func (r *Registry) xmlObject(sh *xmlcodec.Shape, m Mode, space string) (Schema, error) {
	if sh.Space != "" {
		space = sh.Space
	}
	s := Schema{"type": "object"}
	props := Schema{}
	var required []any
	var descs map[string]string
	if sh.Type != nil && r.opt.Descriptions != nil {
		descs = r.opt.Descriptions(sh.Type)
	}
	for _, mb := range sh.Members {
		ms, err := r.xmlMember(mb, m, space)
		if err != nil {
			return nil, err
		}
		if d, ok := descs[goName(mb.GoPath)]; ok {
			ms["description"] = d
		}
		key := mb.Local
		if mb.Text {
			key = "#text" // the text has no name of its own; x-nodeType says what it is
		}
		props[key] = ms
		if mb.Optional || (mb.ReadOnly && m != Response) {
			continue
		}
		required = append(required, key)
	}
	if len(props) > 0 {
		s["properties"] = props
	}
	if len(required) > 0 {
		s["required"] = required
	}
	if m == Request {
		s["additionalProperties"] = false
	}
	return s, nil
}

// xmlMember is the schema of one member, with its xml object.
func (r *Registry) xmlMember(mb xmlcodec.Member, m Mode, space string) (Schema, error) {
	x := Schema{}
	if mb.Space != "" && mb.Space != space {
		x["namespace"] = mb.Space
	}
	childSpace := space
	if mb.Space != "" {
		childSpace = mb.Space
	}
	var s Schema
	var err error
	switch {
	case mb.Group:
		s, err = r.xmlObject(mb.Struct, m, childSpace)
		if err != nil {
			return nil, err
		}
		if len(mb.Struct.Members) == 1 && mb.Struct.Members[0].List {
			// Items>Item: a list wrapped in an element of its own, which OpenAPI states as a wrapped array.
			inner := mb.Struct.Members[0]
			arr, err := r.xmlMember(inner, m, childSpace)
			if err != nil {
				return nil, err
			}
			ax, _ := arr["xml"].(Schema)
			if ax == nil {
				ax = Schema{}
			}
			ax["name"], ax["wrapped"] = mb.Local, true
			arr["xml"] = ax
			return arr, nil
		}
	case mb.List:
		var item Schema
		if mb.Struct != nil {
			item, err = r.xmlObject(mb.Struct, m, childSpace)
		} else {
			item, err = r.Schema(mb.Value, m)
		}
		if err != nil {
			return nil, err
		}
		ix := Schema{"name": mb.Local}
		if ns, ok := x["namespace"]; ok {
			ix["namespace"] = ns
		}
		item["xml"] = ix
		s = Schema{"type": "array", "items": item}
		if s, err = r.WithRules(s, mb.GoPath, mb.Field, &mb.Rules, m, true); err != nil {
			return nil, err
		}
		x["wrapped"] = false
		delete(x, "namespace")
	case mb.Struct != nil:
		s, err = r.xmlObject(mb.Struct, m, childSpace)
		if err != nil {
			return nil, err
		}
	default:
		s, err = r.Schema(mb.Value, m)
		if err != nil {
			return nil, err
		}
		if s, err = r.WithRules(s, mb.GoPath, mb.Field, &mb.Rules, m, true); err != nil {
			return nil, err
		}
	}
	switch {
	case mb.Attr:
		x["attribute"] = true
	case mb.Text:
		x = Schema{"x-nodeType": "text"}
	}
	if mb.ReadOnly {
		s["readOnly"] = true
	}
	if len(x) > 0 {
		s["xml"] = x
	}
	return s, nil
}
