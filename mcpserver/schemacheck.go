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
	if err := checkRefCycles(root); err != nil {
		return err
	}
	return walkSchema(root, root, t, "#", map[schemaType]bool{}, 0)
}

type schemaType struct {
	s *jsonschema.Schema
	t reflect.Type
}

func walkSchema(root, s *jsonschema.Schema, t reflect.Type, loc string, seen map[schemaType]bool, depth int) error {
	if s == nil || t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Slice, reflect.Array, reflect.Map:
	default:
		return nil
	}
	if depth > maxRefDepth {
		return fmt.Errorf("at %s: the schema is nested more than %d levels", loc, maxRefDepth)
	}
	s, err := derefStrict(root, s, loc)
	if err != nil {
		return err
	}
	key := schemaType{s, t}
	if seen[key] {
		return nil
	}
	seen[key] = true

	switch t.Kind() {
	case reflect.Struct:
		if decodesItself(t) {
			return nil
		}
		// Fail closed: the key check reads only a schema with the type object.
		// A schema with no type, or with another type, can still apply a
		// referenced object schema to the keys, so it is refused.
		if !isObjectSchema(s) {
			return fmt.Errorf("at %s: the schema for the struct %s must have the type object", loc, t)
		}
		if err := checkAllowList(s, t, loc); err != nil {
			return err
		}
		return walkStruct(root, s, t, loc, seen, depth)
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return nil // []byte is a string.
		}
		if _, ok := structBelow(t); ok {
			if err := checkAllowList(s, t, loc); err != nil {
				return err
			}
		}
		// Each schema that can describe an item of the array.
		items := []*jsonschema.Schema{s.Items, s.AdditionalItems, s.UnevaluatedItems, s.Contains}
		items = append(items, s.PrefixItems...)
		items = append(items, s.ItemsArray...)
		for i, it := range items {
			if err := walkSchema(root, it, t.Elem(), fmt.Sprintf("%s/items[%d]", loc, i), seen, depth+1); err != nil {
				return err
			}
		}
		// The key check reads no schema for an item after the tuple, if the
		// schema has no items schema.
		if _, ok := structBelow(t); ok && s.Items == nil && (len(s.PrefixItems) > 0 || len(s.ItemsArray) > 0) {
			return fmt.Errorf("at %s: a tuple schema for the type %s must have an items schema for the other items", loc, t)
		}
	case reflect.Map:
		if _, ok := structBelow(t); ok {
			if err := checkAllowList(s, t, loc); err != nil {
				return err
			}
		}
		if s.AdditionalProperties != nil && s.AdditionalProperties.Not == nil {
			return walkSchema(root, s.AdditionalProperties, t.Elem(), loc+"/additionalProperties", seen, depth+1)
		}
	}
	return nil
}

// derefStrict follows the $ref chain of a schema like deref. It returns an error
// if a $ref has no target that deref can find, for example a JSON pointer or an
// $anchor, if the chain has a cycle, or if a schema has keywords for objects or
// arrays next to its $ref. The key check cannot follow these forms, so the
// schema would skip the key check.
func derefStrict(root, s *jsonschema.Schema, loc string) (*jsonschema.Schema, error) {
	seen := map[*jsonschema.Schema]bool{}
	for s != nil && s.Ref != "" {
		if seen[s] {
			return nil, fmt.Errorf("at %s: the $ref %q is a cycle", loc, s.Ref)
		}
		seen[s] = true
		if kw := refSibling(s); kw != "" {
			return nil, fmt.Errorf("at %s: the keyword %s is not allowed next to $ref %q", loc, kw, s.Ref)
		}
		next := refTarget(root, s.Ref)
		if next == nil {
			return nil, fmt.Errorf("at %s: the $ref %q is not supported, use #, #/$defs/<name>, or #/definitions/<name>", loc, s.Ref)
		}
		s = next
	}
	return s, nil
}

// refSibling returns the name of a keyword next to $ref that describes the keys
// of an object or the items of an array.
func refSibling(s *jsonschema.Schema) string {
	switch {
	case len(s.Properties) > 0:
		return "properties"
	case s.AdditionalProperties != nil:
		return "additionalProperties"
	case s.Items != nil || len(s.ItemsArray) > 0:
		return "items"
	case len(s.PrefixItems) > 0:
		return "prefixItems"
	case s.AdditionalItems != nil:
		return "additionalItems"
	case s.UnevaluatedItems != nil:
		return "unevaluatedItems"
	case s.Contains != nil:
		return "contains"
	}
	return openKeyword(s)
}

// checkRefCycles returns an error if a $ref chain of any schema in the tree has
// a cycle, for example {"$ref":"#"} as a property schema.
func checkRefCycles(root *jsonschema.Schema) error {
	var err error
	walkTree(root, map[*jsonschema.Schema]bool{}, func(s *jsonschema.Schema) {
		if err != nil || s.Ref == "" {
			return
		}
		seen := map[*jsonschema.Schema]bool{}
		for c := s; c != nil && c.Ref != ""; c = refTarget(root, c.Ref) {
			if seen[c] {
				err = fmt.Errorf("the $ref %q is a cycle", s.Ref)
				return
			}
			seen[c] = true
		}
	})
	return err
}

// containsRef reports whether a schema or a subschema has a $ref.
func containsRef(s *jsonschema.Schema) bool {
	found := false
	walkTree(s, map[*jsonschema.Schema]bool{}, func(c *jsonschema.Schema) {
		if c.Ref != "" || c.DynamicRef != "" {
			found = true
		}
	})
	return found
}

// walkTree calls f for the schema and for each subschema. It does not follow a
// $ref.
func walkTree(s *jsonschema.Schema, seen map[*jsonschema.Schema]bool, f func(*jsonschema.Schema)) {
	if s == nil || seen[s] {
		return
	}
	seen[s] = true
	f(s)
	subs := []*jsonschema.Schema{s.Items, s.AdditionalItems, s.UnevaluatedItems, s.Contains, s.AdditionalProperties,
		s.PropertyNames, s.UnevaluatedProperties, s.Not, s.If, s.Then, s.Else, s.ContentSchema}
	subs = append(subs, s.PrefixItems...)
	subs = append(subs, s.ItemsArray...)
	subs = append(subs, s.AllOf...)
	subs = append(subs, s.AnyOf...)
	subs = append(subs, s.OneOf...)
	for _, m := range []map[string]*jsonschema.Schema{s.Defs, s.Definitions, s.Properties, s.PatternProperties, s.DependentSchemas, s.DependencySchemas} {
		for _, c := range m {
			subs = append(subs, c)
		}
	}
	for _, c := range subs {
		walkTree(c, seen, f)
	}
}

func walkStruct(root, s *jsonschema.Schema, t reflect.Type, loc string, seen map[schemaType]bool, depth int) error {
	if s.AdditionalProperties != nil && s.AdditionalProperties.Not == nil {
		return fmt.Errorf("at %s: additionalProperties must be false or not set for the struct %s", loc, t)
	}
	if kw := openKeyword(s); kw != "" {
		return fmt.Errorf("at %s: the keyword %s is not allowed for the struct %s", loc, kw, t)
	}
	fields := map[string]reflect.Type{}
	collectFields(t, fields)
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

// isObjectSchema reports whether the schema has the type object. The types
// object and null together are also allowed, for a pointer.
func isObjectSchema(s *jsonschema.Schema) bool {
	if s.Type != "" {
		return s.Type == "object"
	}
	object := false
	for _, ty := range s.Types {
		switch ty {
		case "object":
			object = true
		case "null":
		default:
			return false
		}
	}
	return object
}

// structBelow reports whether a type is a struct, or a slice, array, or map
// that has a struct at any depth, after pointers.
func structBelow(t reflect.Type) (reflect.Type, bool) {
	for range maxRefDepth {
		switch t.Kind() {
		case reflect.Pointer:
			t = t.Elem()
		case reflect.Slice, reflect.Array, reflect.Map:
			if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
				return nil, false
			}
			t = t.Elem()
		case reflect.Struct:
			return t, true
		default:
			return nil, false
		}
	}
	return nil, false
}

// composeKeyword returns the name of a keyword that applies another schema to
// the same value, for example allOf or $dynamicRef. The key check does not
// follow these keywords.
func composeKeyword(s *jsonschema.Schema) string {
	switch {
	case s.DynamicRef != "":
		return "$dynamicRef"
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
	}
	return ""
}

// openKeyword returns the name of a keyword that can accept or move keys.
func openKeyword(s *jsonschema.Schema) string {
	if kw := composeKeyword(s); kw != "" {
		return kw
	}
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

// fieldCandidate is one field that has a JSON name.
type fieldCandidate struct {
	t      reflect.Type
	depth  int
	tagged bool
}

// collectFields adds the JSON names of the fields of a struct, with the field
// selection rules of encoding/json. The fields of an embedded struct without a
// tag name belong to the parent. For a name that more than one field has, the
// field with the least depth wins. At the same depth, the one tagged field
// wins. If this does not select one field, encoding/json ignores the name, and
// the name is not in the result.
func collectFields(t reflect.Type, out map[string]reflect.Type) {
	cands := map[string][]fieldCandidate{}
	gatherFields(t, 0, cands, map[reflect.Type]bool{})
	for name, cs := range cands {
		best := cs[0].depth
		for _, c := range cs {
			best = min(best, c.depth)
		}
		var top []fieldCandidate
		for _, c := range cs {
			if c.depth == best {
				top = append(top, c)
			}
		}
		if len(top) > 1 {
			var tagged []fieldCandidate
			for _, c := range top {
				if c.tagged {
					tagged = append(tagged, c)
				}
			}
			top = tagged
		}
		if len(top) == 1 {
			out[name] = top[0].t
		}
	}
}

func gatherFields(t reflect.Type, depth int, out map[string][]fieldCandidate, visiting map[reflect.Type]bool) {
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
				gatherFields(et, depth+1, out, visiting)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		tagged := hasTag && name != ""
		if !tagged {
			name = f.Name
		}
		out[name] = append(out[name], fieldCandidate{t: f.Type, depth: depth, tagged: tagged})
	}
}

// annotationFields are the fields of jsonschema.Schema that are always allowed
// on a schema node that describes a struct, or a slice, array, or map with a
// struct below it. They are annotations and scalar constraints that do not
// apply a schema to keys or items.
var annotationFields = map[string]bool{
	"Schema": true, "Ref": true, "Comment": true, "Defs": true, "Definitions": true,
	"Title": true, "Description": true, "Default": true, "Examples": true,
	"Deprecated": true, "ReadOnly": true, "WriteOnly": true,
	"Type": true, "Types": true, "PropertyOrder": true,
}

// structFields are the other fields that the schema of a struct can have.
var structFields = map[string]bool{
	"Properties": true, "Required": true, "AdditionalProperties": true,
	"MinProperties": true, "MaxProperties": true,
}

// listFields are the other fields that the schema of a slice or an array of
// structs can have.
var listFields = map[string]bool{
	"Items": true, "PrefixItems": true, "ItemsArray": true, "MinItems": true, "MaxItems": true, "UniqueItems": true,
}

// mapFields are the other fields that the schema of a map of structs can have.
var mapFields = map[string]bool{
	"AdditionalProperties": true, "MinProperties": true, "MaxProperties": true,
	"PropertyNames": true, "Required": true,
}

// checkAllowList is an allow list for a schema node on the path to a struct. It
// returns an error for the first keyword that is set and is not in the list for
// the kind of the node. The key check of unknownKeys reads only the allowed
// keywords, so a new or unknown keyword cannot apply a schema to keys or items
// and skip the check. A keyword that is not in the list is refused, also a
// keyword that the library does not know (it is in Extra).
func checkAllowList(s *jsonschema.Schema, t reflect.Type, loc string) error {
	var kind map[string]bool
	switch t.Kind() {
	case reflect.Struct:
		kind = structFields
	case reflect.Map:
		kind = mapFields
	default:
		kind = listFields
	}
	if len(s.Extra) > 0 {
		names := make([]string, 0, len(s.Extra))
		for k := range s.Extra {
			names = append(names, k)
		}
		sort.Strings(names)
		return fmt.Errorf("at %s: the keyword %s is not allowed for the type %s", loc, names[0], t)
	}
	v := reflect.ValueOf(s).Elem()
	vt := v.Type()
	for i := range vt.NumField() {
		f := vt.Field(i)
		if annotationFields[f.Name] || kind[f.Name] || v.Field(i).IsZero() {
			continue
		}
		return fmt.Errorf("at %s: the keyword %s is not allowed for the type %s", loc, keywordName(f), t)
	}
	return nil
}

// keywordName returns the JSON name of a field of jsonschema.Schema.
func keywordName(f reflect.StructField) string {
	switch f.Name {
	case "Items", "ItemsArray":
		return "items"
	case "DependencySchemas", "DependencyStrings":
		return "dependencies"
	}
	if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
		return name
	}
	return strings.ToLower(f.Name[:1]) + f.Name[1:]
}
