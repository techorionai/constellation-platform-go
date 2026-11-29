package mcpserver

import (
	"reflect"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

type r14In struct {
	List  []r5Item          `json:"list"`
	Table map[string]r5Item `json:"table"`
}

func r14Ref() *jsonschema.Schema { return &jsonschema.Schema{Ref: "#/$defs/Item"} }

// r14Compose has each keyword that applies another schema to the same value.
var r14Compose = map[string]func(*jsonschema.Schema){
	"allOf":      func(s *jsonschema.Schema) { s.AllOf = []*jsonschema.Schema{r14Ref()} },
	"anyOf":      func(s *jsonschema.Schema) { s.AnyOf = []*jsonschema.Schema{r14Ref()} },
	"oneOf":      func(s *jsonschema.Schema) { s.OneOf = []*jsonschema.Schema{r14Ref()} },
	"not":        func(s *jsonschema.Schema) { s.Not = r14Ref() },
	"if":         func(s *jsonschema.Schema) { s.If = r14Ref() },
	"then":       func(s *jsonschema.Schema) { s.Then = r14Ref() },
	"else":       func(s *jsonschema.Schema) { s.Else = r14Ref() },
	"dynamicRef": func(s *jsonschema.Schema) { s.DynamicRef = "#/$defs/Item" },
}

// R14: a struct field schema that the key check cannot fully read is refused.
func TestR14UnreadableStructSchema(t *testing.T) {
	bad := map[string]*jsonschema.Schema{
		"missing type":            {},
		"properties without type": {Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}}},
		"other type":              {Type: "string"},
		"type list":               {Types: []string{"object", "string"}},
	}
	for name, mod := range r14Compose {
		// With no type, and with the type object.
		bad[name] = &jsonschema.Schema{}
		mod(bad[name])
		bad[name+" with type"] = &jsonschema.Schema{Type: "object"}
		mod(bad[name+" with type"])
	}
	for name, item := range bad {
		if err := checkSchemaFields(r5Schema(item), reflect.TypeFor[r5In]()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	for name, item := range map[string]*jsonschema.Schema{
		"ref":          r14Ref(),
		"object":       {Type: "object", AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}, Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}}},
		"object, null": {Types: []string{"null", "object"}, Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}}},
	} {
		if err := checkSchemaFields(r5Schema(item), reflect.TypeFor[r5In]()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// R14: a keyword that applies another schema is refused on the schema of a
// slice or a map of structs.
func TestR14ContainerOfStructs(t *testing.T) {
	for name, mod := range r14Compose {
		for _, field := range []string{"list", "table"} {
			s := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
				"list":  {Type: "array", Items: r14Ref()},
				"table": {Type: "object", AdditionalProperties: r14Ref()},
			}, Defs: r5Schema(nil).Defs}
			mod(s.Properties[field])
			if err := checkSchemaFields(s, reflect.TypeFor[r14In]()); err == nil {
				t.Errorf("%s on %s: no error", name, field)
			}
		}
	}
	ok := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"list":  {Type: "array", Items: r14Ref()},
		"table": {Type: "object", AdditionalProperties: r14Ref()},
	}, Defs: r5Schema(nil).Defs}
	if err := checkSchemaFields(ok, reflect.TypeFor[r14In]()); err != nil {
		t.Errorf("plain containers: %v", err)
	}
}
