package mcpserver

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

type strictIn struct {
	Title string `json:"title"`
}

func resolve(t *testing.T, s *jsonschema.Schema) *jsonschema.Resolved {
	t.Helper()
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func openTitleSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"title": {Type: "string", MaxLength: jsonschema.Ptr(10)},
	}}
}

func codes(fs []FieldError) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Field + "=" + f.Code
	}
	return out
}

// U3: unknown keys of an open hand-written schema, with a case difference.
func TestU3UnknownKeysOpenSchema(t *testing.T) {
	rs := resolve(t, openTitleSchema())
	_, fs := checkArguments(rs, json.RawMessage(`{"Title": "x"}`))
	if got := codes(fs); !reflect.DeepEqual(got, []string{"/Title=unknown_field"}) {
		t.Fatalf("got %v", got)
	}
	_, fs = checkArguments(rs, json.RawMessage(`{"title": "a", "TITLE": "b"}`))
	if got := codes(fs); !reflect.DeepEqual(got, []string{"/TITLE=unknown_field"}) {
		t.Fatalf("got %v", got)
	}
	if out, fs := checkArguments(rs, json.RawMessage(`{"title": "a"}`)); len(fs) != 0 || !strings.Contains(string(out), `"title"`) {
		t.Fatalf("valid call: %s %v", out, fs)
	}
}

// U4: a duplicate key.
func TestU4DuplicateKey(t *testing.T) {
	rs := resolve(t, openTitleSchema())
	_, fs := checkArguments(rs, json.RawMessage(`{"title": "a", "title": "b", "title": "c"}`))
	if got := codes(fs); !reflect.DeepEqual(got, []string{"/title=duplicate_field"}) {
		t.Fatalf("got %v", got)
	}
}

func nestedSchema() *jsonschema.Schema {
	item := func() *jsonschema.Schema {
		return &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"name": {Type: "string"}}}
	}
	return &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"filter": {Type: "object", Properties: map[string]*jsonschema.Schema{"status": {Type: "string"}}},
		"items":  {Type: "array", Items: item()},
		"ref":    {Ref: "#/$defs/item"},
	}, Defs: map[string]*jsonschema.Schema{"item": item()}}
}

// U5: nested objects, array items, and a $ref target.
func TestU5NestedKeys(t *testing.T) {
	rs := resolve(t, nestedSchema())
	_, fs := checkArguments(rs, json.RawMessage(`{"filter": {"Status": "a"}, "items": [{"name": "a"}, {"name": "b", "name": "c"}, {"x": 1}], "ref": {"y": 1}}`))
	want := []string{"/filter/Status=unknown_field", "/items/1/name=duplicate_field", "/items/2/x=unknown_field", "/ref/y=unknown_field"}
	if got := codes(fs); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

// U6: a map type keeps its keys. The value schema applies.
func TestU6MapType(t *testing.T) {
	rs := resolve(t, &jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "string"}})
	if _, fs := checkArguments(rs, json.RawMessage(`{"a": "x", "B": "y"}`)); len(fs) != 0 {
		t.Fatalf("got %v", codes(fs))
	}
	_, fs := checkArguments(rs, json.RawMessage(`{"a": 5}`))
	if len(fs) != 1 {
		t.Fatalf("got %v", codes(fs))
	}
}

// U7: the value of a refused key is not in the field error.
func TestU7NoValueInFieldError(t *testing.T) {
	rs := resolve(t, openTitleSchema())
	_, fs := checkArguments(rs, json.RawMessage(`{"Title": "secret-value", "title": "a", "title": "secret-two"}`))
	b, _ := json.Marshal(fs)
	if len(fs) != 2 || strings.Contains(string(b), "secret") {
		t.Fatalf("fields %s", b)
	}
}

// U18: a closed schema gives one unknown_field error for each key and no
// additional_property error.
func TestU18ClosedSchema(t *testing.T) {
	s := openTitleSchema()
	s.AdditionalProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}
	rs := resolve(t, s)
	_, fs := checkArguments(rs, json.RawMessage(`{"title": "a", "Title": "b", "extra": 1}`))
	if got := codes(fs); !reflect.DeepEqual(got, []string{"/Title=unknown_field", "/extra=unknown_field"}) {
		t.Fatalf("got %v", got)
	}
}

type nestedIn struct {
	Name string `json:"name"`
}

type embedded struct {
	Inner string `json:"inner"`
}

type deepIn struct {
	embedded
	Nested   nestedIn   `json:"nested"`
	Ptr      *nestedIn  `json:"ptr"`
	List     []nestedIn `json:"list"`
	Skipped  string     `json:"-"`
	NoTag    string
	AnyField any                 `json:"anyField"`
	Map      map[string]nestedIn `json:"map"`
}

func str() *jsonschema.Schema { return &jsonschema.Schema{Type: "string"} }

func obj(props map[string]*jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: props}
}

// U8: the property names must be the exact JSON names of the fields.
func TestU8SchemaFieldNames(t *testing.T) {
	type topIn struct {
		Title string `json:"Title"`
	}
	one := func(name string, s *jsonschema.Schema) *jsonschema.Schema {
		return obj(map[string]*jsonschema.Schema{name: s})
	}
	cases := map[string]struct {
		t       reflect.Type
		s       *jsonschema.Schema
		wantErr string
	}{
		"top level case":  {reflect.TypeFor[topIn](), one("title", str()), `"title"`},
		"top level exact": {reflect.TypeFor[topIn](), one("Title", str()), ""},
		"nested":          {reflect.TypeFor[deepIn](), one("nested", one("Name", str())), `"Name"`},
		"embedded":        {reflect.TypeFor[deepIn](), one("Inner", str()), `"Inner"`},
		"embedded exact":  {reflect.TypeFor[deepIn](), one("inner", str()), ""},
		"pointer":         {reflect.TypeFor[deepIn](), one("ptr", one("NAME", str())), `"NAME"`},
		"slice":           {reflect.TypeFor[deepIn](), one("list", &jsonschema.Schema{Type: "array", Items: one("nAme", str())}), `"nAme"`},
		"map value":       {reflect.TypeFor[deepIn](), one("map", &jsonschema.Schema{Type: "object", AdditionalProperties: one("nAme", str())}), `"nAme"`},
		"dash":            {reflect.TypeFor[deepIn](), one("Skipped", str()), `"Skipped"`},
		"dash name":       {reflect.TypeFor[deepIn](), one("-", str()), `"-"`},
		"no tag lower":    {reflect.TypeFor[deepIn](), one("notag", str()), `"notag"`},
		"no tag exact":    {reflect.TypeFor[deepIn](), one("NoTag", str()), ""},
		"any field":       {reflect.TypeFor[deepIn](), one("anyField", &jsonschema.Schema{}), ""},
		"ref": {reflect.TypeFor[deepIn](), &jsonschema.Schema{
			Type: "object", Properties: map[string]*jsonschema.Schema{"nested": {Ref: "#/$defs/n"}},
			Defs: map[string]*jsonschema.Schema{"n": one("x", str())},
		}, `"x"`},
	}
	for name, c := range cases {
		err := checkSchemaFields(c.s, c.t)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: unexpected error %v", name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: error %v, want %s", name, err, c.wantErr)
		}
	}
}

// U9: an inferred schema has no error.
func TestU9InferredSchemas(t *testing.T) {
	s, err := jsonschema.For[deepIn](nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSchemaFields(s, reflect.TypeFor[deepIn]()); err != nil {
		t.Errorf("struct: %v", err)
	}
	m, err := jsonschema.For[map[string]string](nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSchemaFields(m, reflect.TypeFor[map[string]string]()); err != nil {
		t.Errorf("map: %v", err)
	}
}

// U19: an open additionalProperties is an error for a struct. A map type can
// have it.
func TestU19OpenAdditionalProperties(t *testing.T) {
	for name, ap := range map[string]*jsonschema.Schema{
		"true": {}, "string schema": {Type: "string"},
	} {
		s := openTitleSchema()
		s.AdditionalProperties = ap
		err := checkSchemaFields(s, reflect.TypeFor[strictIn]())
		if err == nil || !strings.Contains(err.Error(), "additionalProperties") {
			t.Errorf("%s: error %v", name, err)
		}
	}
	m := &jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "string"}}
	if err := checkSchemaFields(m, reflect.TypeFor[map[string]string]()); err != nil {
		t.Errorf("map type: %v", err)
	}
	closed := openTitleSchema()
	closed.AdditionalProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}
	if err := checkSchemaFields(closed, reflect.TypeFor[strictIn]()); err != nil {
		t.Errorf("closed: %v", err)
	}
}

// U20: each keyword of rule (c) is an error for a struct schema.
func TestU20ForbiddenKeywords(t *testing.T) {
	sub := &jsonschema.Schema{Type: "object"}
	mods := map[string]func(*jsonschema.Schema){
		"patternProperties":     func(s *jsonschema.Schema) { s.PatternProperties = map[string]*jsonschema.Schema{"^x": sub} },
		"allOf":                 func(s *jsonschema.Schema) { s.AllOf = []*jsonschema.Schema{sub} },
		"anyOf":                 func(s *jsonschema.Schema) { s.AnyOf = []*jsonschema.Schema{sub} },
		"oneOf":                 func(s *jsonschema.Schema) { s.OneOf = []*jsonschema.Schema{sub} },
		"not":                   func(s *jsonschema.Schema) { s.Not = sub },
		"if":                    func(s *jsonschema.Schema) { s.If = sub },
		"then":                  func(s *jsonschema.Schema) { s.Then = sub },
		"else":                  func(s *jsonschema.Schema) { s.Else = sub },
		"dependentSchemas":      func(s *jsonschema.Schema) { s.DependentSchemas = map[string]*jsonschema.Schema{"title": sub} },
		"dependentRequired":     func(s *jsonschema.Schema) { s.DependentRequired = map[string][]string{"title": {"title"}} },
		"propertyNames":         func(s *jsonschema.Schema) { s.PropertyNames = sub },
		"unevaluatedProperties": func(s *jsonschema.Schema) { s.UnevaluatedProperties = sub },
	}
	for kw, mod := range mods {
		s := openTitleSchema()
		mod(s)
		err := checkSchemaFields(s, reflect.TypeFor[strictIn]())
		if err == nil || !strings.Contains(err.Error(), kw) {
			t.Errorf("%s: error %v", kw, err)
		}
	}
}
