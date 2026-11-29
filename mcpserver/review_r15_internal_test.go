package mcpserver

import (
	"reflect"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

type r15In struct {
	Item  r5Item              `json:"item"`
	List  []r5Item            `json:"list"`
	Array [2]r5Item           `json:"array"`
	Table map[string]r5Item   `json:"table"`
	Deep  map[string][]r5Item `json:"deep"`
}

// r15Keywords has keywords outside the allow list. Each keyword can apply a
// schema to a key or an item, or it is not a known keyword.
var r15Keywords = map[string]func(*jsonschema.Schema){
	"patternProperties":     func(s *jsonschema.Schema) { s.PatternProperties = map[string]*jsonschema.Schema{".*": r14Ref()} },
	"unevaluatedProperties": func(s *jsonschema.Schema) { s.UnevaluatedProperties = r14Ref() },
	"dependentSchemas":      func(s *jsonschema.Schema) { s.DependentSchemas = map[string]*jsonschema.Schema{"a": r14Ref()} },
	"contains":              func(s *jsonschema.Schema) { s.Contains = r14Ref() },
	"unevaluatedItems":      func(s *jsonschema.Schema) { s.UnevaluatedItems = r14Ref() },
	"additionalItems":       func(s *jsonschema.Schema) { s.AdditionalItems = r14Ref() },
	"dependentRequired":     func(s *jsonschema.Schema) { s.DependentRequired = map[string][]string{"a": {"b"}} },
	"enum":                  func(s *jsonschema.Schema) { s.Enum = []any{1} },
	"const":                 func(s *jsonschema.Schema) { s.Const = jsonschema.Ptr[any](1) },
	"minContains":           func(s *jsonschema.Schema) { s.MinContains = jsonschema.Ptr(1) },
	"$id":                   func(s *jsonschema.Schema) { s.ID = "https://example.com/a" },
	"$anchor":               func(s *jsonschema.Schema) { s.Anchor = "a" },
	"contentSchema":         func(s *jsonschema.Schema) { s.ContentSchema = r14Ref() },
	"unknown keyword":       func(s *jsonschema.Schema) { s.Extra = map[string]any{"x-other": true} },
	"allOf":                 func(s *jsonschema.Schema) { s.AllOf = []*jsonschema.Schema{r14Ref()} },
	"not":                   func(s *jsonschema.Schema) { s.Not = r14Ref() },
}

func r15Valid() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Defs: r5Schema(nil).Defs, Properties: map[string]*jsonschema.Schema{
		"item":  {Type: "object", Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}}},
		"list":  {Type: "array", Items: r14Ref()},
		"array": {Type: "array", Items: r14Ref()},
		"table": {Type: "object", AdditionalProperties: r14Ref()},
		"deep":  {Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "array", Items: r14Ref()}},
	}}
}

// r15Nodes gives the schema node of each node kind in the valid schema.
var r15Nodes = map[string]func(*jsonschema.Schema) *jsonschema.Schema{
	"struct":         func(s *jsonschema.Schema) *jsonschema.Schema { return s.Properties["item"] },
	"slice":          func(s *jsonschema.Schema) *jsonschema.Schema { return s.Properties["list"] },
	"array":          func(s *jsonschema.Schema) *jsonschema.Schema { return s.Properties["array"] },
	"map":            func(s *jsonschema.Schema) *jsonschema.Schema { return s.Properties["table"] },
	"map of slices":  func(s *jsonschema.Schema) *jsonschema.Schema { return s.Properties["deep"] },
	"slice in a map": func(s *jsonschema.Schema) *jsonschema.Schema { return s.Properties["deep"].AdditionalProperties },
	"root":           func(s *jsonschema.Schema) *jsonschema.Schema { return s },
}

// R15: a keyword outside the allow list is refused at each node kind.
func TestR15KeywordOutsideAllowList(t *testing.T) {
	if err := checkSchemaFields(r15Valid(), reflect.TypeFor[r15In]()); err != nil {
		t.Fatalf("valid schema: %v", err)
	}
	for node, pick := range r15Nodes {
		for kw, mod := range r15Keywords {
			if node == "slice in a map" && kw == "not" {
				continue // A schema with only not is the false schema of a closed map.
			}
			s := r15Valid()
			mod(pick(s))
			if err := checkSchemaFields(s, reflect.TypeFor[r15In]()); err == nil {
				t.Errorf("%s with %s: no error", node, kw)
			}
		}
	}
}

// R15: the keywords that a map of structs can use to skip the key check.
func TestR15MapAndSliceBypass(t *testing.T) {
	for _, kw := range []string{"patternProperties", "unevaluatedProperties", "dependentSchemas"} {
		s := r15Valid()
		r15Keywords[kw](s.Properties["table"])
		if err := checkSchemaFields(s, reflect.TypeFor[r15In]()); err == nil {
			t.Errorf("map with %s: no error", kw)
		}
	}
	for _, kw := range []string{"contains", "unevaluatedItems"} {
		s := r15Valid()
		r15Keywords[kw](s.Properties["list"])
		if err := checkSchemaFields(s, reflect.TypeFor[r15In]()); err == nil {
			t.Errorf("slice with %s: no error", kw)
		}
	}
}

// R15: annotation and scalar constraint keywords stay allowed. A tuple schema
// needs an items schema for the other items.
func TestR15AllowedKeywords(t *testing.T) {
	s := r15Valid()
	for _, n := range []*jsonschema.Schema{s.Properties["list"], s.Properties["table"], s.Properties["item"]} {
		n.Title, n.Description, n.Deprecated, n.ReadOnly, n.WriteOnly = "t", "d", true, true, true
		n.Examples = []any{1}
		n.Default = []byte(`null`)
		n.Comment = "c"
	}
	s.Properties["list"].MinItems, s.Properties["list"].MaxItems = jsonschema.Ptr(1), jsonschema.Ptr(3)
	s.Properties["list"].UniqueItems = true
	s.Properties["table"].MinProperties, s.Properties["table"].MaxProperties = jsonschema.Ptr(1), jsonschema.Ptr(3)
	s.Properties["table"].PropertyNames = &jsonschema.Schema{Type: "string", MaxLength: jsonschema.Ptr(8)}
	s.Properties["item"].Types = []string{"object", "null"}
	s.Properties["item"].Type = ""
	s.Properties["item"].Required = []string{"name"}
	if err := checkSchemaFields(s, reflect.TypeFor[r15In]()); err != nil {
		t.Errorf("allowed keywords: %v", err)
	}
	tuple := r15Valid()
	tuple.Properties["list"].PrefixItems = []*jsonschema.Schema{r14Ref()}
	tuple.Properties["list"].Items = nil
	if err := checkSchemaFields(tuple, reflect.TypeFor[r15In]()); err == nil {
		t.Error("tuple without items: no error")
	}
	tuple.Properties["list"].Items = r14Ref()
	if err := checkSchemaFields(tuple, reflect.TypeFor[r15In]()); err != nil {
		t.Errorf("tuple with items: %v", err)
	}
}

type r15Generated struct {
	Name  string            `json:"name" jsonschema:"the name"`
	Tags  []string          `json:"tags,omitempty"`
	Items []r5Item          `json:"items"`
	Table map[string]r5Item `json:"table"`
	Ptr   *r5Item           `json:"ptr"`
}

// R15: the schema that jsonschema.For infers passes the allow list.
func TestR15GeneratedSchemaPasses(t *testing.T) {
	s, err := jsonschema.For[r15Generated](nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSchemaFields(s, reflect.TypeFor[r15Generated]()); err != nil {
		t.Errorf("generated schema: %v", err)
	}
}
