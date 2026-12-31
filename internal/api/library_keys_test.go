package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const libraryKeysTOML = `
[workspace]
name = "acme"

[[team]]
name = "squad"
company = "acme-roles"
recipes = "acme-recipes@2026-11-01-b41d0e2"

  [[team.role]]
  name = "builder"
  replicas = 1
  definition = "role/builder"
  recipe = "bus-seat"
  params = { scope = "general", cue = true }
  allow_proposal = true
`

const libraryKeysYAML = `
workspace:
  name: acme
teams:
  - name: squad
    company: acme-roles
    recipes: acme-recipes@2026-11-01-b41d0e2
    roles:
      - name: builder
        replicas: 1
        definition: role/builder
        recipe: bus-seat
        params: {scope: general, cue: true}
        allow_proposal: true
`

func checkLibraryKeys(t *testing.T, s *Store) {
	t.Helper()
	team, err := s.GetTeam("acme/squad")
	if err != nil {
		t.Fatal(err)
	}
	if team.Company != "acme-roles" || team.Recipes != "acme-recipes@2026-11-01-b41d0e2" {
		t.Fatalf("team library keys not stored: company %q recipes %q", team.Company, team.Recipes)
	}
	r := team.Roles[0]
	want := map[string]any{"scope": "general", "cue": true}
	if r.Definition != "role/builder" || r.Recipe != "bus-seat" || !r.AllowProposal || !reflect.DeepEqual(r.Params, want) {
		t.Fatalf("role library keys not stored: definition %q recipe %q allow_proposal %v params %v", r.Definition, r.Recipe, r.AllowProposal, r.Params)
	}
}

// The four role keys and two team keys are known to the unknown-key check and
// reach the store, from both formats. A role with a definition needs no runtime.
func TestLibraryKeysAreKnownAndStored(t *testing.T) {
	for name, doc := range map[string]string{"toml": libraryKeysTOML, "yaml": libraryKeysYAML} {
		t.Run(name, func(t *testing.T) {
			parse := ParseManifestBytes
			m, err := parse([]byte(doc))
			if err != nil {
				t.Fatalf("a role with a definition and no runtime is refused: %v", err)
			}
			if got := m.UnknownKeys(); len(got) != 0 {
				t.Fatalf("library keys read as unknown: %v", got)
			}
			s := NewStore()
			if err := m.Apply(s); err != nil {
				t.Fatal(err)
			}
			checkLibraryKeys(t, s)
		})
	}
}

func TestLibraryKeysSurviveRestart(t *testing.T) {
	m, err := ParseManifestBytes([]byte(libraryKeysTOML + "\n    [team.role.runtime]\n    image = \"sleep\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	s1 := NewStore()
	if err := s1.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(s1); err != nil {
		t.Fatal(err)
	}
	if err := s1.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	s2 := NewStore()
	if err := s2.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.CloseBolt() })
	checkLibraryKeys(t, s2)
}

// params takes strings and booleans; anything else is refused, naming the key
// and never echoing the value.
func TestRoleParamsRefuseOtherTypes(t *testing.T) {
	doc := strings.Replace(libraryKeysTOML, `scope = "general"`, `scope = 918273`, 1) + "\n    [team.role.runtime]\n    image = \"sleep\"\n"
	_, err := ParseManifestBytes([]byte(doc))
	if err == nil {
		t.Fatal("a number in params was accepted")
	}
	if !strings.Contains(err.Error(), "params.scope") || strings.Contains(err.Error(), "918273") {
		t.Fatalf("refusal must name params.scope and not echo the value: %v", err)
	}
}

// recipe, params and allow_proposal do nothing without a definition, so a role
// that sets one without it is refused and told why, not silently started.
func TestLibraryRoleKeysNeedADefinition(t *testing.T) {
	const doc = `
[workspace]
name = "acme"

[[team]]
name = "squad"

  [[team.role]]
  name = "builder"
  replicas = 1
  KEY
    [team.role.runtime]
    image = "sleep"
`
	for key, line := range map[string]string{
		"recipe":         `recipe = "bus-seat"`,
		"params":         `params = { scope = "general" }`,
		"allow_proposal": `allow_proposal = true`,
	} {
		t.Run(key, func(t *testing.T) {
			_, err := ParseManifestBytes([]byte(strings.Replace(doc, "KEY", line, 1)))
			if err == nil {
				t.Fatalf("%s without a definition was accepted", key)
			}
			if !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "needs a definition") {
				t.Fatalf("refusal must name %s and say it needs a definition: %v", key, err)
			}
		})
	}
}

// An older marvel holds a stored role that carries a key it does not know, so a
// plain role must not gain the library keys by being written.
func TestAPlainRoleIsStoredWithoutTheLibraryKeys(t *testing.T) {
	plain, err := json.Marshal(Team{Name: "crew", Roles: []Role{{Name: "plain"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"Company", "Recipes", "Definition", "Recipe", "Params", "AllowProposal"} {
		if bytes.Contains(plain, []byte(`"`+key+`":`)) {
			t.Errorf("a plain role and team are stored with %s: %s", key, plain)
		}
	}
	full, err := json.Marshal(Team{Name: "crew", Company: "c", Recipes: "r", Roles: []Role{{
		Name: "builder", Definition: "role/builder", Recipe: "x", Params: map[string]any{"a": true}, AllowProposal: true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"Company", "Recipes", "Definition", "Recipe", "Params", "AllowProposal"} {
		if !bytes.Contains(full, []byte(`"`+key+`":`)) {
			t.Errorf("a key that is set is not stored: %s", key)
		}
	}
}
