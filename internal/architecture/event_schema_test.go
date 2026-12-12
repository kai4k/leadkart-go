// event_schema_test.go — the wire shape of an integration event, read by reflection, and the diff
// of that shape against the golden file (design §4.7, I6, ADR 0082).

package architecture_test

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// schemaRoot is the field name of a topic's own line: it keeps an event with no fields pinned.
const schemaRoot = "$"

// schemaField is one pinned field of one topic.
type schemaField struct {
	typ      string // JSON type: string, integer, number, boolean, object, array, map, any; "?" suffix = nullable
	optional bool
}

// eventSchema maps field path to field, for one topic. A path is the JSON name; "[]" marks an
// array element and "{}" a map value, so `items[].supplier_id` is the supplier_id of each item.
type eventSchema map[string]schemaField

var (
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
)

// schemaOf reads the wire shape of an event value as encoding/json would write it.
func schemaOf(event any) eventSchema {
	out := eventSchema{}
	t := reflect.TypeOf(event)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	addSchema(out, schemaRoot, t, false, map[reflect.Type]bool{})
	return out
}

// addSchema records the field at path and recurses into what it holds.
func addSchema(out eventSchema, path string, t reflect.Type, optional bool, inProgress map[reflect.Type]bool) {
	nullable := false
	for t.Kind() == reflect.Pointer {
		nullable = true
		t = t.Elem()
	}
	typ, elem := jsonKind(t)
	if nullable {
		typ += "?"
	}
	out[path] = schemaField{typ: typ, optional: optional}
	if inProgress[t] {
		return
	}
	switch strings.TrimSuffix(typ, "?") {
	case "object":
		inProgress[t] = true
		defer delete(inProgress, t)
		addStructFields(out, path, t, inProgress)
	case "array":
		addSchema(out, path+"[]", elem, false, inProgress)
	case "map":
		addSchema(out, path+"{}", elem, false, inProgress)
	}
}

// addStructFields records every exported field of a struct the way encoding/json names it.
func addStructFields(out eventSchema, path string, t reflect.Type, inProgress map[reflect.Type]bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				if _, marshaled := jsonMarshaled(ft); !marshaled {
					addStructFields(out, path, ft, inProgress)
					continue
				}
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		child := name
		if path != schemaRoot {
			child = path + "." + name
		}
		addSchema(out, child, f.Type, hasOption(opts, "omitzero") || (hasOption(opts, "omitempty") && omitemptyHonoured(f.Type)), inProgress)
	}
}

// omitemptyHonoured reports whether encoding/json leaves a field of this type out under omitempty:
// it does for bool, numbers, string, slice, map, pointer and interface, and never for an array or
// a struct (a uuid.UUID or a time.Time with omitempty is always written).
func omitemptyHonoured(t reflect.Type) bool {
	switch t.Kind() { //nolint:exhaustive // the kinds that cannot be empty are the default
	case reflect.Array, reflect.Struct:
		return false
	}
	return true
}

func hasOption(opts, want string) bool {
	for o := range strings.SplitSeq(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}

// jsonMarshaled reports whether t writes itself as one JSON scalar through a marshaler.
func jsonMarshaled(t reflect.Type) (jsonType string, ok bool) {
	pt := reflect.PointerTo(t)
	switch {
	case t.Implements(textMarshalerType) || pt.Implements(textMarshalerType):
		return "string", true
	case t.Implements(jsonMarshalerType) || pt.Implements(jsonMarshalerType):
		return "any", true
	}
	return "", false
}

// jsonKind maps a Go type to its JSON type; elem is the element type of an array or map, else
// nil.
func jsonKind(t reflect.Type) (typ string, elem reflect.Type) {
	if jt, ok := jsonMarshaled(t); ok {
		return jt, nil
	}
	switch t.Kind() { //nolint:exhaustive // the remaining kinds cannot reach the wire
	case reflect.Bool:
		return "boolean", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer", nil
	case reflect.Float32, reflect.Float64:
		return "number", nil
	case reflect.String:
		return "string", nil
	case reflect.Struct:
		return "object", nil
	case reflect.Map:
		return "map", t.Elem()
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 { // []byte is base64 text
			return "string", nil
		}
		return "array", t.Elem()
	}
	return "any", nil
}

// schemaLines renders topics' schemas as sorted golden lines: `topic field type required|optional`.
func schemaLines(schemas map[string]eventSchema) []string {
	var out []string
	for topic, s := range schemas {
		for path, f := range s {
			req := "required"
			if f.optional {
				req = "optional"
			}
			out = append(out, fmt.Sprintf("%s %s %s %s", topic, path, f.typ, req))
		}
	}
	slices.Sort(out)
	return out
}

// parseSchemaLines reads golden lines back; # lines and blanks are skipped.
func parseSchemaLines(lines []string) (map[string]eventSchema, error) {
	out := map[string]eventSchema{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.Fields(line)
		if len(p) != 4 || (p[3] != "required" && p[3] != "optional") {
			return nil, fmt.Errorf("bad golden line %q: want `topic field type required|optional`", line)
		}
		if out[p[0]] == nil {
			out[p[0]] = eventSchema{}
		}
		out[p[0]][p[1]] = schemaField{typ: p[2], optional: p[3] == "optional"}
	}
	return out, nil
}

// schemaDiff compares the pinned schemas with the code's. breaking lists what needs a new topic
// version; additions lists new topics and new optional fields, which record mode appends.
func schemaDiff(pinned, current map[string]eventSchema) (breaking, additions []string) {
	for topic, was := range pinned {
		now, ok := current[topic]
		if !ok {
			breaking = append(breaking, topic+": topic removed")
			continue
		}
		for path, wf := range was {
			nf, ok := now[path]
			switch {
			case !ok:
				breaking = append(breaking, fmt.Sprintf("%s: field %s removed or renamed", topic, path))
			case nf.typ != wf.typ:
				breaking = append(breaking, fmt.Sprintf("%s: field %s changed type %s -> %s", topic, path, wf.typ, nf.typ))
			case nf.optional != wf.optional:
				breaking = append(breaking, fmt.Sprintf("%s: field %s changed %s -> %s", topic, path, reqWord(wf.optional), reqWord(nf.optional)))
			}
		}
		for path, nf := range now {
			if _, ok := was[path]; ok {
				continue
			}
			_, parentPinned := was[parentPath(path)]
			switch {
			case nf.optional:
				additions = append(additions, fmt.Sprintf("%s: new optional field %s", topic, path))
			case !parentPinned:
				// a required member of a subtree that is itself new belongs to that optional field
				additions = append(additions, fmt.Sprintf("%s: new member %s of a new optional field", topic, path))
			default:
				breaking = append(breaking, fmt.Sprintf("%s: new required field %s", topic, path))
			}
		}
	}
	for topic := range current {
		if _, ok := pinned[topic]; !ok {
			additions = append(additions, topic+": new topic")
		}
	}
	slices.Sort(breaking)
	slices.Sort(additions)
	return breaking, additions
}

// parentPath is the path a field hangs under: $ for a top-level field.
func parentPath(path string) string {
	if p, ok := strings.CutSuffix(path, "[]"); ok {
		return p
	}
	if p, ok := strings.CutSuffix(path, "{}"); ok {
		return p
	}
	if i := strings.LastIndex(path, "."); i >= 0 {
		return path[:i]
	}
	return schemaRoot
}

func reqWord(optional bool) string {
	if optional {
		return "optional"
	}
	return "required"
}
