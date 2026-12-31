package api

import (
	"bytes"
	"encoding"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// The safe floor for going back to an earlier release: a stored team record
// may hold keys that a newer release wrote. This release keeps them on every
// rewrite, names them, and starts no session of a role that carries one,
// since a key it does not know may change whether or how the role starts.
//
// A team key alone holds nothing. So a later team key that changes whether or
// how a role starts must also write a key on each affected role.

// retiredTeamKeys were once fields of a stored team. They are not a newer
// release's keys, so they are dropped as before.
var retiredTeamKeys = []string{"Replicas", "Role", "Runtime"}

// describeBlocks are added beside a team by `describe team`, so they are not
// a newer release's keys.
var describeBlocks = []string{"Schedules", "Conditions", "PendingShiftRequests", "StandingReplacements", "PendingHibernateRequests"}

// extraKey is one stored key this release does not know: where it sits (a
// string for an object member, an int for an array element) and its bytes.
type extraKey struct {
	path []any
	raw  json.RawMessage
}

// name is the key's path as it is shown, such as "Runtime.Launch".
func (k extraKey) name() string {
	parts := make([]string, len(k.path))
	for i, p := range k.path {
		switch v := p.(type) {
		case string:
			parts[i] = v
		case int:
			parts[i] = strconv.Itoa(v)
		}
	}
	return strings.Join(parts, ".")
}

func extraNames(extras []extraKey) []string {
	var out []string
	for _, k := range extras {
		out = append(out, k.name())
	}
	return out
}

// redactExtras keeps each unknown key's path and replaces its value.
func redactExtras(extras []extraKey) []extraKey {
	out := slices.Clone(extras)
	for i := range out {
		out[i].raw = json.RawMessage(`"` + Redacted + `"`)
	}
	return out
}

// UnmarshalJSON reads a stored role and holds it when it carries a key this
// release does not know.
func (r *Role) UnmarshalJSON(b []byte) error {
	type plain Role
	if err := json.Unmarshal(b, (*plain)(r)); err != nil {
		return err
	}
	r.extra, r.raw, r.UnknownKeys = nil, nil, nil
	unknownJSON(b, reflect.TypeFor[Role](), nil, &r.extra)
	if len(r.extra) == 0 {
		return nil
	}
	r.raw = bytes.Clone(b)
	r.UnknownKeys = extraNames(r.extra)
	r.Held = "stored with keys this release does not know (" + strings.Join(r.UnknownKeys, ", ") +
		"); it does not start until an entry with no unknown key is applied"
	return nil
}

// MarshalJSON writes a role that nothing has changed exactly as it was read.
// A changed one is encoded anew with its unknown keys put back.
func (r Role) MarshalJSON() ([]byte, error) {
	type plain Role
	b, err := json.Marshal(plain(r))
	if err != nil || len(r.extra) == 0 {
		return b, err
	}
	var was plain
	if json.Unmarshal(r.raw, &was) == nil {
		if old, err := json.Marshal(was); err == nil && bytes.Equal(old, b) {
			return r.raw, nil
		}
	}
	return injectJSON(b, r.extra)
}

// UnmarshalJSON reads a stored team and remembers the team keys this release
// does not know. Role keys are each role's own to remember.
func (t *Team) UnmarshalJSON(b []byte) error {
	type plain Team
	if err := json.Unmarshal(b, (*plain)(t)); err != nil {
		return err
	}
	var all []extraKey
	unknownJSON(b, reflect.TypeFor[Team](), nil, &all)
	t.extra = slices.DeleteFunc(all, func(k extraKey) bool {
		return len(k.path) == 1 && slices.ContainsFunc(slices.Concat(retiredTeamKeys, describeBlocks), func(r string) bool {
			return strings.EqualFold(r, k.name())
		})
	})
	t.UnknownKeys = extraNames(t.extra)
	return nil
}

// MarshalJSON writes the team with its unknown keys put back.
func (t Team) MarshalJSON() ([]byte, error) {
	type plain Team
	b, err := json.Marshal(plain(t))
	if err != nil || len(t.extra) == 0 {
		return b, err
	}
	return injectJSON(b, t.extra)
}

// dropUnknown forgets the stored team keys this release does not know and
// returns their names. An apply declares the whole team, so it replaces them.
func (t *Team) dropUnknown() []string {
	names := t.UnknownKeys
	t.extra, t.UnknownKeys = nil, nil
	return names
}

type jsonField struct {
	name string
	typ  reflect.Type
}

func jsonFields(t reflect.Type) []jsonField {
	var out []jsonField
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		// A derived field is never stored. A row that holds its name anyway is
		// ignored, as the decode ignores it.
		if tag == "-" {
			out = append(out, jsonField{name: f.Name})
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, jsonField{name, f.Type})
	}
	return out
}

// decodesItself reports a type whose keys are its own business.
func decodesItself(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	p := reflect.PointerTo(t)
	return p.Implements(reflect.TypeFor[json.Unmarshaler]()) || p.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

// unknownJSON collects the keys of raw that a decode into t would drop. Keys
// match as encoding/json matches them, without regard to case.
func unknownJSON(raw json.RawMessage, t reflect.Type, path []any, out *[]extraKey) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	at := func(p any) []any { return append(slices.Clone(path), p) }
	child := func(v json.RawMessage, ct reflect.Type, p any) {
		if !decodesItself(ct) {
			unknownJSON(v, ct, at(p), out)
		}
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return
		}
		var fields []jsonField
		if t.Kind() == reflect.Struct {
			fields = jsonFields(t)
		}
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			if t.Kind() == reflect.Map {
				child(obj[k], t.Elem(), k)
				continue
			}
			i := slices.IndexFunc(fields, func(f jsonField) bool { return strings.EqualFold(f.name, k) })
			if i < 0 {
				*out = append(*out, extraKey{path: at(k), raw: bytes.Clone(obj[k])})
				continue
			}
			if fields[i].typ != nil {
				child(obj[k], fields[i].typ, fields[i].name)
			}
		}
	case reflect.Slice, reflect.Array:
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) != nil {
			return
		}
		for i, v := range arr {
			child(v, t.Elem(), i)
		}
	}
}

// injectJSON puts each extra key back at its path. A key whose parent is no
// longer there goes with it.
func injectJSON(doc json.RawMessage, extras []extraKey) ([]byte, error) {
	for _, k := range extras {
		next, err := setAt(doc, k.path, k.raw)
		if err != nil {
			return nil, err
		}
		doc = next
	}
	return doc, nil
}

func setAt(doc json.RawMessage, path []any, val json.RawMessage) (json.RawMessage, error) {
	if i, ok := path[0].(int); ok {
		var arr []json.RawMessage
		if json.Unmarshal(doc, &arr) != nil || i >= len(arr) || len(path) == 1 {
			return doc, nil
		}
		v, err := setAt(arr[i], path[1:], val)
		if err != nil {
			return nil, err
		}
		arr[i] = v
		return json.Marshal(arr)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(doc, &obj) != nil || obj == nil {
		return doc, nil
	}
	k, _ := path[0].(string)
	if len(path) == 1 {
		obj[k] = val
	} else {
		sub, ok := obj[k]
		if !ok {
			return doc, nil
		}
		v, err := setAt(sub, path[1:], val)
		if err != nil {
			return nil, err
		}
		obj[k] = v
	}
	return json.Marshal(obj)
}
