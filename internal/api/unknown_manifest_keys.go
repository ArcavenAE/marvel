package api

import (
	"encoding/json"
	"errors"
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
	return json.Unmarshal(b, &back) == nil && slices.Equal(slices.Sorted(slices.Values(back.UnknownKeys)), slices.Sorted(slices.Values(keys)))
}

// unknownManifestKeys walks the team tables of a manifest decoded without a
// schema. tag is the format's struct tag, "toml" or "yaml". Entries are named
// from the typed decode of the same file, by position.
func unknownManifestKeys(doc map[string]any, tag string, teams []ManifestTeam) ([]string, error) {
	key := "team"
	if tag == "yaml" {
		key = "teams"
	}
	w := manifestWalk{tag: tag}
	for k, v := range doc {
		if !w.same(key, k) {
			continue
		}
		for i, team := range entries(v) {
			var typed ManifestTeam
			if i < len(teams) {
				typed = teams[i]
			}
			w.oneName(team)
			w.roles = typed.Roles
			w.walk(team, reflect.TypeFor[ManifestTeam](), typed.Name, "")
		}
	}
	slices.Sort(w.out)
	return w.out, w.err
}

// entries returns the list entries the typed decode keeps: it skips a null one.
func entries(v any) []any {
	return slices.DeleteFunc(elements(v), func(e any) bool { return e == nil })
}

// oneName refuses an entry with two name keys, which the decoder would read as
// either one.
func (w *manifestWalk) oneName(v any) {
	obj, _ := v.(map[string]any)
	n := 0
	for k := range obj {
		if w.same("name", k) {
			n++
		}
	}
	if n > 1 {
		w.err = errors.New("a team or role entry has more than one name key")
	}
}

type manifestWalk struct {
	tag   string
	out   []string
	roles []ManifestRole // the typed roles of the team being walked
	err   error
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
		// yaml.v3 decodes a mapping with a key that is not text into this.
		if other, mixed := v.(map[any]any); mixed {
			obj, ok = map[string]any{}, true
			for k, e := range other {
				if _, text := k.(string); text || t.Kind() == reflect.Map {
					obj[fmt.Sprint(k)] = e
				} else {
					w.out = append(w.out, where+": "+path+fmt.Sprint(k))
				}
			}
		}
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
				for i, role := range entries(obj[k]) {
					var name string
					if i < len(w.roles) {
						name = w.roles[i].Name
					}
					w.oneName(role)
					w.walk(role, ft.Elem(), where+"/"+name, "")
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
