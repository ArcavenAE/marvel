package daemon

import (
	"reflect"
	"strings"
	"testing"
)

// The TOML library matches a key to a struct field without regard to case and
// counts the key as decoded, so a policy that spells a key another way would be
// read as if it were exact, and two spellings of one key land on one field in
// map order. The decode refuses every key that is not an exact toml name, at
// every depth of the policy (A1).

const cpKeysBase = `enabled = true

[workspaces.ws]
jail = "/srv/jail"
directions = ["put", "get"]
refuse_roots = ["/srv/other"]
daily_bytes = 5

[[workspaces.ws.callers]]
id = "SHA256:a"
directions = ["put"]
put_prefixes = ["in"]
get_prefixes = ["out"]
`

// cpExactKeys are every key of the schema, with the variant that spells it in
// another case. A line "key = " becomes "variant = ", and the table headers
// are changed the same way.
var cpExactKeys = []struct{ exact, variant string }{
	{"enabled = ", "ENABLED = "},
	{"enabled = ", "Enabled = "},
	{"[workspaces.ws]", "[Workspaces.ws]"},
	{"[workspaces.ws]", "[WORKSPACES.ws]"},
	{"jail = ", "Jail = "},
	{"jail = ", "JAIL = "},
	{"directions = [\"put\", \"get\"]", "DIRECTIONS = [\"put\", \"get\"]"},
	{"refuse_roots = ", "Refuse_Roots = "},
	{"refuse_roots = ", "REFUSE_ROOTS = "},
	{"daily_bytes = ", "Daily_Bytes = "},
	{"daily_bytes = ", "DAILY_BYTES = "},
	{"[[workspaces.ws.callers]]", "[[workspaces.ws.Callers]]"},
	{"[[workspaces.ws.callers]]", "[[workspaces.ws.CALLERS]]"},
	{"id = ", "ID = "},
	{"id = ", "Id = "},
	{"directions = [\"put\"]", "Directions = [\"put\"]"},
	{"put_prefixes = ", "PUT_PREFIXES = "},
	{"put_prefixes = ", "Put_Prefixes = "},
	{"get_prefixes = ", "GET_PREFIXES = "},
	{"get_prefixes = ", "Get_Prefixes = "},
}

func TestCPPolicyKeysBaseDecodes(t *testing.T) {
	p, err := decodeCPPolicy([]byte(cpKeysBase))
	if err != nil || !p.Enabled {
		t.Fatalf("the base policy decoded to %+v, %v", p, err)
	}
	w := p.Workspaces["ws"]
	if w.Jail != "/srv/jail" || w.DailyBytes != 5 || len(w.Callers) != 1 || w.Callers[0].ID != "SHA256:a" ||
		len(w.Callers[0].PutPrefixes) != 1 || len(w.Callers[0].GetPrefixes) != 1 || len(w.RefuseRoots) != 1 {
		t.Errorf("the base policy lost a field: %+v", w)
	}
}

func TestCPPolicyKeyInAnotherCaseIsUnknown(t *testing.T) {
	for _, tc := range cpExactKeys {
		t.Run(tc.variant, func(t *testing.T) {
			if strings.Count(cpKeysBase, tc.exact) < 1 {
				t.Fatalf("the base has no %q to change", tc.exact)
			}
			doc := strings.Replace(cpKeysBase, tc.exact, tc.variant, 1)
			// A map-order walk in the library can pick either spelling, so run
			// the decode enough times for a wrong pick to show.
			for i := 0; i < 30; i++ {
				p, err := decodeCPPolicy([]byte(doc))
				if err == nil {
					t.Fatalf("decoded to %+v, want an unknown-key refusal", p)
				}
				name := strings.Trim(strings.TrimSpace(strings.SplitN(tc.variant, "=", 2)[0]), "[]")
				name = name[strings.LastIndex(name, ".")+1:]
				if !strings.Contains(err.Error(), "unknown key") || !strings.Contains(err.Error(), name) {
					t.Fatalf("error %q does not name the unknown key %q", err, name)
				}
				if p.Enabled || len(p.Workspaces) != 0 {
					t.Fatalf("a refused policy came back with content: %+v", p)
				}
			}
		})
	}
}

// Two spellings of one key: the exact one is fine, the other is unknown, so the
// policy is refused whichever the library would have kept.
func TestCPPolicyTwoSpellingsOfOneKeyAreRefused(t *testing.T) {
	for _, tc := range []struct{ after, extra, key string }{
		{"jail = \"/srv/jail\"\n", "JAIL = \"/elsewhere\"\n", "JAIL"},
		{"daily_bytes = 5\n", "Daily_Bytes = 9\n", "Daily_Bytes"},
		{"directions = [\"put\", \"get\"]\n", "Directions = []\n", "Directions"},
		{"id = \"SHA256:a\"\n", "ID = \"SHA256:b\"\n", "ID"},
		{"put_prefixes = [\"in\"]\n", "PUT_PREFIXES = [\"x\"]\n", "PUT_PREFIXES"},
	} {
		doc := strings.Replace(cpKeysBase, tc.after, tc.after+tc.extra, 1)
		for i := 0; i < 30; i++ {
			p, err := decodeCPPolicy([]byte(doc))
			if err == nil {
				t.Fatalf("%q decoded to %+v", tc.extra, p)
			}
			if !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("error %q does not name %q", err, tc.key)
			}
		}
	}
}

// A workspace name is a table key the owner chooses: it takes any spelling,
// and two names that differ only in case are two workspaces.
func TestCPPolicyWorkspaceNamesAreFree(t *testing.T) {
	doc := cpKeysBase + "\n[workspaces.WS]\njail = \"/srv/two\"\ndirections = [\"get\"]\n"
	p, err := decodeCPPolicy([]byte(doc))
	if err != nil {
		t.Fatalf("two workspaces that differ in case: %v", err)
	}
	if p.Workspaces["ws"].Jail != "/srv/jail" || p.Workspaces["WS"].Jail != "/srv/two" {
		t.Errorf("workspaces %+v", p.Workspaces)
	}
}

// A key under a leaf is unknown: a string field has no children.
func TestCPPolicyKeyBelowALeafIsUnknown(t *testing.T) {
	for _, doc := range []string{
		"enabled = true\n[enabled]\nx = 1\n",
		strings.Replace(cpKeysBase, "jail = \"/srv/jail\"\n", "[workspaces.ws.jail]\nx = 1\n", 1),
	} {
		if p, err := decodeCPPolicy([]byte(doc)); err == nil {
			t.Errorf("%q decoded to %+v", doc, p)
		}
	}
}

// The walk itself, on paths the decoder cannot produce: a key below a leaf is
// not a key, whatever the library did with it.
func TestCPKnownKeyPathWalksTheSchema(t *testing.T) {
	for _, tc := range []struct {
		path []string
		want bool
	}{
		{[]string{"enabled"}, true},
		{[]string{"enabled", "x"}, false},
		{[]string{"Enabled"}, false},
		{[]string{"workspaces"}, true},
		{[]string{"workspaces", "any name"}, true},
		{[]string{"workspaces", "any name", "jail"}, true},
		{[]string{"workspaces", "any name", "jail", "x"}, false},
		{[]string{"workspaces", "n", "Jail"}, false},
		{[]string{"workspaces", "n", "directions", "x"}, false},
		{[]string{"workspaces", "n", "callers"}, true},
		{[]string{"workspaces", "n", "callers", "id"}, true},
		{[]string{"workspaces", "n", "callers", "ID"}, false},
		{[]string{"workspaces", "n", "callers", "id", "x"}, false},
		{[]string{"workspaces", "n", "callers", "k1"}, false},
		{[]string{"k1"}, false},
		{nil, true},
	} {
		if got := cpKnownKeyPath(cpPolicyKeys, tc.path); got != tc.want {
			t.Errorf("cpKnownKeyPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// The guard refuses a policy with a key in another case, and the refusal names
// the key to the caller but not in the daemon log or an event.
func TestCPGuardRefusesAKeyInAnotherCase(t *testing.T) {
	f := newCPFixture(t)
	f.writePolicy(strings.Replace(f.policyDoc(), "jail = ", "Jail = ", 1))
	_, err := f.guard.Admit(f.call("file.put", "a.txt"))
	r := wantCPRefusal(t, err, "A1")
	if !strings.Contains(r.Detail, "Jail") {
		t.Errorf("detail %q does not name the key", r.Detail)
	}
	for _, l := range f.logLines() {
		noPathText(t, "log line", l, "Jail")
	}
}

// The key schema is written out because the daemon package may not use
// reflection. This test is the tie: the paths the table allows are exactly the
// toml names the structs declare, so a field added to a struct and not to the
// table (or the reverse) fails here.
func TestCPKeySchemaMatchesTheStructTags(t *testing.T) {
	fromStructs := map[string]bool{}
	var walk func(typ reflect.Type, prefix string)
	walk = func(typ reflect.Type, prefix string) {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
			if name == "" {
				t.Fatalf("field %s has no toml tag", f.Name)
			}
			path := prefix + name
			fromStructs[path] = true
			ft := f.Type
			switch ft.Kind() {
			case reflect.Map:
				walk(ft.Elem(), path+".*.")
			case reflect.Slice:
				if ft.Elem().Kind() == reflect.Struct {
					walk(ft.Elem(), path+".")
				}
			}
		}
	}
	walk(reflect.TypeOf(cpPolicy{}), "")
	fromTable := map[string]bool{}
	var tree func(n *cpKeyNode, prefix string)
	tree = func(n *cpKeyNode, prefix string) {
		for name, c := range n.fields {
			fromTable[prefix+name] = true
			tree(c, prefix+name+".")
		}
		if n.named != nil {
			tree(n.named, prefix+"*.")
		}
	}
	tree(cpPolicyKeys, "")
	// The map level names its table: "workspaces.*" is a path in the table that
	// the struct walk reaches as the map's elements.
	for p := range fromStructs {
		if !fromTable[p] {
			t.Errorf("the struct declares %q and the key table does not", p)
		}
	}
	for p := range fromTable {
		if !fromStructs[p] {
			t.Errorf("the key table allows %q and no struct declares it", p)
		}
	}
}
