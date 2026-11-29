package mcpserver

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// checkSchemaFields checks each object schema that describes a struct of the
// input type. A property name must be the exact JSON name of a field. The
// schema must be closed. The schema must not have a keyword that can accept or
// move keys. With these rules and the key check of checkArguments, only exact
// field names get to json.Unmarshal, so the case folding of encoding/json
// cannot select a different field. A map type or the type any has no check.
//
// The error text starts with "at <location>:" and the caller adds the prefix.
func checkSchemaFields(root *jsonschema.Schema, t reflect.Type) error {
	return walkSchema(root, root, t, "#", map[schemaType]bool{}, 0)
}

type schemaType struct {
	s *jsonschema.Schema
	t reflect.Type
}

func walkSchema(root, s *jsonschema.Schema, t reflect.Type, loc string, seen map[schemaType]bool, depth int) error {
	s = deref(root, s)
	if s == nil || t == nil || depth > maxRefDepth {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	key := schemaType{s, t}
	if seen[key] {
		return nil
	}
	seen[key] = true

	switch t.Kind() {
	case reflect.Struct:
		if decodesItself(t) || (s.Type != "object" && len(s.Properties) == 0) {
			return nil
		}
		return walkStruct(root, s, t, loc, seen, depth)
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return nil // []byte is a string.
		}
		return walkSchema(root, s.Items, t.Elem(), loc+"/items", seen, depth+1)
	case reflect.Map:
		if s.AdditionalProperties != nil && s.AdditionalProperties.Not == nil {
			return walkSchema(root, s.AdditionalProperties, t.Elem(), loc+"/additionalProperties", seen, depth+1)
		}
	}
	return nil
}

func walkStruct(root, s *jsonschema.Schema, t reflect.Type, loc string, seen map[schemaType]bool, depth int) error {
	if s.AdditionalProperties != nil && s.AdditionalProperties.Not == nil {
		return fmt.Errorf("at %s: additionalProperties must be false or not set for the struct %s", loc, t)
	}
	if kw := openKeyword(s); kw != "" {
		return fmt.Errorf("at %s: the keyword %s is not allowed for the struct %s", loc, kw, t)
	}
	fields := map[string]reflect.Type{}
	collectFields(t, fields, map[reflect.Type]bool{})
	names := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ft, ok := fields[name]
		if !ok {
			return fmt.Errorf("at %s: property %q is not the JSON name of a field of the struct %s", loc, name, t)
		}
		if err := walkSchema(root, s.Properties[name], ft, loc+"/properties/"+escapePointer(name), seen, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// openKeyword returns the name of a keyword that can accept or move keys.
func openKeyword(s *jsonschema.Schema) string {
	switch {
	case len(s.PatternProperties) > 0:
		return "patternProperties"
	case len(s.AllOf) > 0:
		return "allOf"
	case len(s.AnyOf) > 0:
		return "anyOf"
	case len(s.OneOf) > 0:
		return "oneOf"
	case s.Not != nil:
		return "not"
	case s.If != nil:
		return "if"
	case s.Then != nil:
		return "then"
	case s.Else != nil:
		return "else"
	case len(s.DependentSchemas) > 0 || len(s.DependencySchemas) > 0:
		return "dependentSchemas"
	case len(s.DependentRequired) > 0 || len(s.DependencyStrings) > 0:
		return "dependentRequired"
	case s.PropertyNames != nil:
		return "propertyNames"
	case s.UnevaluatedProperties != nil:
		return "unevaluatedProperties"
	}
	return ""
}

var (
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// decodesItself reports whether the type has its own JSON decoding.
func decodesItself(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return p.Implements(jsonUnmarshalerType) || p.Implements(textUnmarshalerType)
}

// collectFields adds the JSON names of the fields of a struct, with the rules
// of encoding/json. The fields of an embedded struct without a tag name belong
// to the parent.
func collectFields(t reflect.Type, out map[string]reflect.Type, visiting map[reflect.Type]bool) {
	if visiting[t] {
		return
	}
	visiting[t] = true
	defer delete(visiting, t)
	for i := range t.NumField() {
		f := t.Field(i)
		tag, hasTag := f.Tag.Lookup("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			et := f.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				collectFields(et, out, visiting)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if !hasTag || name == "" {
			name = f.Name
		}
		if _, dup := out[name]; !dup {
			out[name] = f.Type
		}
	}
}
