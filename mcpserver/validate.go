package mcpserver

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

// checkArguments validates the arguments against the resolved input schema. On
// success it returns the arguments with the schema defaults applied. On failure
// it returns one field error for each bad value.
//
// Before the schema check, it refuses each duplicate key (code
// "duplicate_field") and each key that the object schema does not name (code
// "unknown_field"). So only keys that the schema names get to json.Unmarshal,
// which matches the keys of a struct without case. The field errors never have
// the value of a refused key.
func checkArguments(rs *jsonschema.Resolved, args json.RawMessage) (json.RawMessage, []FieldError) {
	v := map[string]any{}
	if len(args) > 0 && string(args) != "null" {
		if err := json.Unmarshal(args, &v); err != nil {
			return nil, []FieldError{{Field: "", Code: "type", Message: "the arguments must be a JSON object"}}
		}
	}
	if fields := refusedKeys(rs.Schema(), args, v); len(fields) > 0 {
		return nil, fields
	}
	var inst any = v
	if err := rs.ApplyDefaults(&inst); err != nil {
		return nil, []FieldError{{Field: "", Code: "invalid", Message: "the arguments are not valid"}}
	}
	if err := rs.Validate(inst); err != nil {
		fields := fieldErrors(rs.Schema(), rs.Schema(), inst, "")
		if len(fields) == 0 {
			fields = []FieldError{{Field: "", Code: errorCode(err), Message: errorMessage(err)}}
		}
		return nil, fields
	}
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	out, err := mergeDefaults(args, inst)
	if err != nil {
		return nil, []FieldError{{Field: "", Code: "invalid", Message: "the arguments are not valid"}}
	}
	return out, nil
}

// mergeDefaults adds the values that the schema defaults set to the original
// arguments. It keeps the original bytes of each value that the caller sent, so
// that a number above 2^53 keeps its exact value.
func mergeDefaults(raw json.RawMessage, inst any) (json.RawMessage, error) {
	switch v := inst.(type) {
	case map[string]any:
		var orig map[string]json.RawMessage
		if json.Unmarshal(raw, &orig) != nil {
			return json.Marshal(inst)
		}
		for k, val := range v {
			if old, ok := orig[k]; ok {
				merged, err := mergeDefaults(old, val)
				if err != nil {
					return nil, err
				}
				orig[k] = merged
				continue
			}
			b, err := json.Marshal(val)
			if err != nil {
				return nil, err
			}
			orig[k] = b
		}
		return json.Marshal(orig)
	case []any:
		var orig []json.RawMessage
		if json.Unmarshal(raw, &orig) != nil || len(orig) != len(v) {
			return raw, nil
		}
		for i := range v {
			merged, err := mergeDefaults(orig[i], v[i])
			if err != nil {
				return nil, err
			}
			orig[i] = merged
		}
		return json.Marshal(orig)
	}
	return raw, nil
}

// fieldErrors finds the bad values one level at a time. For an object schema it
// reports each missing required property and each bad property value. It
// returns nothing for a value that it cannot split further.
func fieldErrors(root, s *jsonschema.Schema, v any, ptr string) []FieldError {
	obj, isObj := v.(map[string]any)
	if !isObj || s == nil || (len(s.Properties) == 0 && len(s.Required) == 0) {
		return nil
	}
	var out []FieldError
	for _, name := range s.Required {
		if _, ok := obj[name]; !ok {
			out = append(out, FieldError{Field: ptr + "/" + escapePointer(name), Code: "required", Message: "the property is required"})
		}
	}
	names := make([]string, 0, len(obj))
	for name := range obj {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		child := ptr + "/" + escapePointer(name)
		sub, known := s.Properties[name]
		if !known {
			if s.AdditionalProperties != nil && s.AdditionalProperties.Not != nil {
				out = append(out, FieldError{Field: child, Code: codeUnknownField, Message: messageUnknownField})
			}
			continue
		}
		// A schema with a $ref cannot resolve alone: a reference like "#" then
		// points to this schema and not to the root, and the check never ends.
		// The root check found the error, and the caller reports it at a higher
		// level.
		if containsRef(deref(root, sub)) {
			continue
		}
		rs, err := sub.Resolve(nil)
		if err != nil {
			continue
		}
		verr := rs.Validate(obj[name])
		if verr == nil {
			continue
		}
		if nested := fieldErrors(root, sub, obj[name], child); len(nested) > 0 {
			out = append(out, nested...)
			continue
		}
		out = append(out, FieldError{Field: child, Code: errorCode(verr), Message: errorMessage(verr)})
	}
	return out
}

// errorCode returns the keyword of a validation error, for example "type" or
// "enum".
func errorCode(err error) string {
	kw, _, _ := strings.Cut(err.Error(), ":")
	if kw == "" || strings.ContainsAny(kw, " \n\"") {
		return "invalid"
	}
	return kw
}

// errorMessage returns a message with no value of the arguments. A validation
// error can have the value, and the value can be personal data.
func errorMessage(err error) string {
	return "the value does not match the schema keyword " + errorCode(err)
}

func escapePointer(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}

const (
	codeUnknownField    = "unknown_field"
	codeDuplicateField  = "duplicate_field"
	codeTooDeep         = "too_deep"
	messageTooDeep      = "the value is nested too deep"
	messageUnknownField = "the schema does not name this key"
)

// refusedKeys returns the field errors for the duplicate keys and for the keys
// that the schema does not name. It returns nil when there is none.
func refusedKeys(root *jsonschema.Schema, raw json.RawMessage, v map[string]any) []FieldError {
	var out []FieldError
	if len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		out = duplicateKeys(dec, "", out)
	}
	out = unknownKeys(root, root, v, "", out, 0)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}

// duplicateKeys reads one JSON value from the decoder. It adds one field error
// for each key that an object has more than one time. The input is valid JSON,
// because the caller decoded it before.
func duplicateKeys(dec *json.Decoder, ptr string, out []FieldError) []FieldError {
	tok, err := dec.Token()
	if err != nil {
		return out
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return out
	}
	switch d {
	case '{':
		seen := map[string]bool{}
		reported := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return out
			}
			key, _ := kt.(string)
			if seen[key] && !reported[key] {
				reported[key] = true
				out = append(out, FieldError{Field: ptr + "/" + escapePointer(key), Code: codeDuplicateField, Message: "the key is more than once in the object"})
			}
			seen[key] = true
			out = duplicateKeys(dec, ptr+"/"+escapePointer(key), out)
		}
	case '[':
		for i := 0; dec.More(); i++ {
			out = duplicateKeys(dec, ptr+"/"+strconv.Itoa(i), out)
		}
	}
	_, _ = dec.Token() // The closing delimiter.
	return out
}

// maxRefDepth limits the $ref chain and the depth of the schema walk.
const maxRefDepth = 64

// deref follows the local $ref of a schema. It returns the schema itself when
// it cannot resolve the reference.
func deref(root, s *jsonschema.Schema) *jsonschema.Schema {
	for range maxRefDepth {
		if s == nil || s.Ref == "" {
			return s
		}
		next := refTarget(root, s.Ref)
		if next == nil {
			return s
		}
		s = next
	}
	return s
}

// refTarget returns the schema that a local $ref names. It returns nil for each
// other form.
func refTarget(root *jsonschema.Schema, ref string) *jsonschema.Schema {
	switch {
	case ref == "#":
		return root
	case strings.HasPrefix(ref, "#/$defs/"):
		return root.Defs[unescapePointer(strings.TrimPrefix(ref, "#/$defs/"))]
	case strings.HasPrefix(ref, "#/definitions/"):
		return root.Definitions[unescapePointer(strings.TrimPrefix(ref, "#/definitions/"))]
	}
	return nil
}

func unescapePointer(s string) string {
	s = strings.ReplaceAll(s, "~1", "/")
	return strings.ReplaceAll(s, "~0", "~")
}

// unknownKeys adds one field error for each key of an object that the object
// schema does not name. It checks each level that the schema describes.
func unknownKeys(root, s *jsonschema.Schema, v any, ptr string, out []FieldError, depth int) []FieldError {
	if depth > maxRefDepth {
		// A value this deep is not checked. The call is refused, so a deep key
		// cannot skip the check.
		switch v.(type) {
		case map[string]any, []any:
			return append(out, FieldError{Field: ptr, Code: codeTooDeep, Message: messageTooDeep})
		}
		return out
	}
	s = deref(root, s)
	if s == nil {
		return out
	}
	switch val := v.(type) {
	case map[string]any:
		closed := s.AdditionalProperties != nil && s.AdditionalProperties.Not != nil
		open := s.AdditionalProperties != nil && !closed
		check := !open && (closed || len(s.Properties) > 0)
		names := make([]string, 0, len(val))
		for name := range val {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			child := ptr + "/" + escapePointer(name)
			if sub, known := s.Properties[name]; known {
				out = unknownKeys(root, sub, val[name], child, out, depth+1)
				continue
			}
			if matchesPattern(s, name) {
				continue
			}
			if open {
				out = unknownKeys(root, s.AdditionalProperties, val[name], child, out, depth+1)
				continue
			}
			if check {
				out = append(out, FieldError{Field: child, Code: codeUnknownField, Message: messageUnknownField})
			}
		}
	case []any:
		for i, item := range val {
			sub := s.Items
			if i < len(s.PrefixItems) {
				sub = s.PrefixItems[i]
			} else if i < len(s.ItemsArray) {
				sub = s.ItemsArray[i]
			}
			if sub != nil {
				out = unknownKeys(root, sub, item, ptr+"/"+strconv.Itoa(i), out, depth+1)
			}
		}
	}
	return out
}

// patternCache holds the compiled patternProperties patterns. The patterns come
// from the tool schemas, so the number is small. A nil value is a pattern that
// does not compile.
var patternCache sync.Map // string -> *regexp.Regexp

// matchesPattern reports whether a key matches a patternProperties pattern of
// the schema. A pattern that does not compile does not match.
func matchesPattern(s *jsonschema.Schema, key string) bool {
	for pat := range s.PatternProperties {
		var re *regexp.Regexp
		if c, ok := patternCache.Load(pat); ok {
			re, _ = c.(*regexp.Regexp)
		} else {
			re, _ = regexp.Compile(pat)
			patternCache.Store(pat, re)
		}
		if re != nil && re.MatchString(key) {
			return true
		}
	}
	return false
}
