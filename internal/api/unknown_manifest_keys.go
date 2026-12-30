package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// UnknownKeys names the team and role keys of the file that this release does
// not know, each as "team: key" or "team/role: key".
func (m *Manifest) UnknownKeys() []string { return m.unknown }

// RemovedKeys names the stored team keys that the last apply of this file
// replaced, each as "workspace/team: key".
func (m *Manifest) RemovedKeys() []string { return m.removed }

// KeptRoles names the held roles an apply kept as stored, so that the file's
// settings for them were not applied, each as "workspace/team/role".
func (m *Manifest) KeptRoles() []string { return m.kept }

// keepHolds returns the roles an apply stores over the live ones. A held role
// stays held, with its stored keys, while the file's entry for it still has an
// unknown key. An entry without one ends the hold, and the dropped keys are
// named in removed, as they are for a role the file no longer has.
func (m *Manifest) keepHolds(team *Team, live, applied []Role) []Role {
	out := slices.Clone(applied)
	for _, old := range live {
		if len(old.extra) == 0 {
			continue
		}
		i := slices.IndexFunc(out, func(r Role) bool { return r.Name == old.Name })
		prefix := team.Name + "/" + old.Name + ": "
		if i >= 0 && slices.ContainsFunc(m.unknown, func(k string) bool { return strings.HasPrefix(k, prefix) }) {
			out[i].extra, out[i].UnknownKeys, out[i].Held = old.extra, old.UnknownKeys, old.Held
			// An entry that leaves out a block holding a kept key would lose
			// it, and the hold with it, so the stored role stays whole.
			if !keepsKeys(out[i], old.UnknownKeys) {
				out[i] = old
				m.kept = append(m.kept, team.Key()+"/"+old.Name)
			}
			continue
		}
		for _, k := range old.UnknownKeys {
			m.removed = append(m.removed, team.Key()+"/"+old.Name+": "+k)
		}
	}
	return out
}

// keepsKeys says whether r still names every one of keys after a reload.
func keepsKeys(r Role, keys []string) bool {
	b, err := json.Marshal(r)
	if err != nil {
		return false
	}
	var back Role
	return json.Unmarshal(b, &back) == nil && slices.Equal(back.UnknownKeys, keys)
}

// unknownManifestKeys walks the team tables of a manifest decoded without a
// schema. tag is the format's struct tag, "toml" or "yaml".
func unknownManifestKeys(doc map[string]any, tag string) []string {
	key := "team"
	if tag == "yaml" {
		key = "teams"
	}
	w := manifestWalk{tag: tag}
	for k, teams := range doc {
		if !w.same(key, k) {
			continue
		}
		for _, team := range elements(teams) {
			w.walk(team, reflect.TypeFor[ManifestTeam](), nameOf(team), "")
		}
	}
	slices.Sort(w.out)
	return w.out
}

type manifestWalk struct {
	tag string
	out []string
}

// same matches a key as the format's decoder does: toml without regard to
// case, yaml exactly.
func (w *manifestWalk) same(field, key string) bool {
	if w.tag == "toml" {
		return strings.EqualFold(field, key)
	}
	return field == key
}

func (w *manifestWalk) field(t reflect.Type, key string) (reflect.Type, bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get(w.tag), ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		if w.same(name, key) {
			return f.Type, true
		}
	}
	return nil, false
}

func (w *manifestWalk) walk(v any, t reflect.Type, where, path string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	p := reflect.PointerTo(t)
	if p.Implements(reflect.TypeFor[yaml.Unmarshaler]()) || p.Implements(reflect.TypeFor[toml.Unmarshaler]()) {
		return
	}
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		obj, ok := v.(map[string]any)
		if !ok {
			return
		}
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			if t.Kind() == reflect.Map {
				w.walk(obj[k], t.Elem(), where, path+k+".")
				continue
			}
			ft, known := w.field(t, k)
			switch {
			case !known:
				w.out = append(w.out, where+": "+path+k)
			case ft == reflect.TypeFor[[]ManifestRole]():
				for _, role := range elements(obj[k]) {
					w.walk(role, ft.Elem(), where+"/"+nameOf(role), "")
				}
			default:
				w.walk(obj[k], ft, where, path+k+".")
			}
		}
	case reflect.Slice, reflect.Array:
		for _, e := range elements(v) {
			w.walk(e, t.Elem(), where, path)
		}
	}
}

// elements returns the entries of a decoded list. TOML decodes an array of
// tables into its own slice type, so the value is read by reflection.
func elements(v any) []any {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

func nameOf(v any) string {
	obj, _ := v.(map[string]any)
	// The decoder matches a key in any case and takes a bare number as a
	// name, so this does both.
	v, ok := obj["name"]
	for k := range obj {
		if !ok && strings.EqualFold(k, "name") {
			v, ok = obj[k], true
		}
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
