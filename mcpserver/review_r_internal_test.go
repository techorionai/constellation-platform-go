package mcpserver

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

type r5Item struct {
	Name string `json:"name"`
}

type r5In struct {
	Item r5Item `json:"item"`
}

func r5Schema(item *jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		Properties:           map[string]*jsonschema.Schema{"item": item},
		Defs: map[string]*jsonschema.Schema{"Item": {
			Type: "object", AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
			Properties: map[string]*jsonschema.Schema{"name": {Type: "string", MaxLength: jsonschema.Ptr(3)}},
		}},
	}
}

// R3: a value below the depth limit is refused. A key there cannot skip the
// key check.
func TestR3DeepValueRefused(t *testing.T) {
	s := &jsonschema.Schema{
		Type:                 "object",
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		Properties:           map[string]*jsonschema.Schema{"root": {Ref: "#/$defs/Node"}},
		Defs: map[string]*jsonschema.Schema{"Node": {Type: "object", Properties: map[string]*jsonschema.Schema{
			"name":  {Type: "string", MaxLength: jsonschema.Ptr(3)},
			"child": {Ref: "#/$defs/Node"},
		}}},
	}
	rs := resolve(t, s)
	deep := `{"Name":"` + strings.Repeat("x", 50) + `"}`
	for range 70 {
		deep = `{"child":` + deep + `}`
	}
	_, fs := checkArguments(rs, json.RawMessage(`{"root":`+deep+`}`))
	found := false
	for _, f := range fs {
		if f.Code == codeTooDeep {
			found = true
		}
		if strings.Contains(f.Message, "xxx") {
			t.Errorf("field error has the value: %+v", f)
		}
	}
	if !found {
		t.Fatalf("no too_deep error: %v", codes(fs))
	}
	// A shallow value still works.
	if _, fs := checkArguments(rs, json.RawMessage(`{"root":{"child":{"name":"ab"}}}`)); len(fs) != 0 {
		t.Errorf("shallow: %v", codes(fs))
	}
}

// R4: a property schema {"$ref":"#"} does not stop the process.
func TestR4SelfReferenceProperty(t *testing.T) {
	s := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"name":  {Type: "string"},
		"child": {Ref: "#"},
	}}
	rs := resolve(t, s)
	_, fs := checkArguments(rs, json.RawMessage(`{"child":{"name":5}}`))
	if len(fs) == 0 {
		t.Fatal("no field error")
	}
	// A cycle of $ref with no schema is refused by AddTool.
	cyc := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"a": {Ref: "#/$defs/A"}},
		Defs: map[string]*jsonschema.Schema{"A": {Ref: "#/$defs/A"}}}
	if err := checkSchemaFields(cyc, reflect.TypeFor[strictIn]()); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("cycle: %v", err)
	}
}

// R5: a $ref form that the key check cannot follow is refused.
func TestR5UnsupportedRefForms(t *testing.T) {
	bad := map[string]*jsonschema.Schema{
		"json pointer": {Ref: "#/properties/a"},
		"anchor":       {Ref: "#inner"},
		"sibling":      {Ref: "#/$defs/Item", Properties: map[string]*jsonschema.Schema{"name": {MaxLength: jsonschema.Ptr(3)}}},
		"unknown def":  {Ref: "#/$defs/Missing"},
	}
	for name, item := range bad {
		if err := checkSchemaFields(r5Schema(item), reflect.TypeFor[r5In]()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if err := checkSchemaFields(r5Schema(&jsonschema.Schema{Ref: "#/$defs/Item"}), reflect.TypeFor[r5In]()); err != nil {
		t.Errorf("supported form: %v", err)
	}
}

// R6: prefixItems and the array form of items are walked.
func TestR6PrefixItems(t *testing.T) {
	open := func() *jsonschema.Schema {
		return &jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{},
			Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}}}
	}
	for name, mod := range map[string]func(*jsonschema.Schema){
		"prefixItems": func(s *jsonschema.Schema) { s.PrefixItems = []*jsonschema.Schema{open()} },
		"itemsArray":  func(s *jsonschema.Schema) { s.ItemsArray = []*jsonschema.Schema{open()} },
		"items":       func(s *jsonschema.Schema) { s.Items = open() },
	} {
		s := &jsonschema.Schema{Type: "array"}
		mod(s)
		err := checkSchemaFields(s, reflect.TypeFor[[]r5Item]())
		if err == nil || !strings.Contains(err.Error(), "additionalProperties") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type r7Embedded struct {
	X map[string]any `json:"x"`
	Y string
}

type r7Other struct {
	Y string
}

type r7Nested struct {
	Status string
}

type r7In struct {
	r7Embedded
	X r7Nested `json:"x"`
}

type r7Conflict struct {
	r7Embedded
	r7Other
}

// R7: the shallowest field wins, like encoding/json. A name that no field wins
// is not a field.
func TestR7FieldSelection(t *testing.T) {
	fields := map[string]reflect.Type{}
	collectFields(reflect.TypeFor[r7In](), fields)
	if fields["x"] != reflect.TypeFor[r7Nested]() {
		t.Errorf("x has type %v", fields["x"])
	}
	// The schema of x is open. For the struct type this is an error. For the
	// map type it was no error.
	s := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"x": {Type: "object", AdditionalProperties: &jsonschema.Schema{}, Properties: map[string]*jsonschema.Schema{"Status": {Type: "string"}}},
	}}
	if err := checkSchemaFields(s, reflect.TypeFor[r7In]()); err == nil {
		t.Error("open schema for the shallow struct field: no error")
	}
	fields = map[string]reflect.Type{}
	collectFields(reflect.TypeFor[r7Conflict](), fields)
	if _, ok := fields["Y"]; ok {
		t.Errorf("Y is in conflict, but it is a field: %v", fields["Y"])
	}
	if _, ok := fields["x"]; !ok {
		t.Error("x is missing")
	}
}

// R11: the pattern cache gives the same result as a compile for each call.
func TestR11PatternCache(t *testing.T) {
	s := &jsonschema.Schema{PatternProperties: map[string]*jsonschema.Schema{"^x-": {}, "(": {}}}
	for i := range 3 {
		if !matchesPattern(s, "x-a") || matchesPattern(s, "y") {
			t.Fatalf("call %d: wrong match", i)
		}
	}
}
