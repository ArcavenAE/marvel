package company

import (
	"reflect"
	"strings"
	"testing"
)

type renderEnv struct{}

func (renderEnv) Roots() ([]string, error) { return nil, nil }
func (renderEnv) Tool(name string) (string, bool) {
	v, ok := map[string]string{"seat-start": "/opt/seat-start", "bus-shim": "/opt/bus-shim"}[name]
	return v, ok
}

func (renderEnv) Var(name string) (string, bool) {
	v, ok := map[string]string{"bus.domain": "hub-{role}"}[name]
	return v, ok
}
func (renderEnv) MarvelVersion() string { return "dev" }

const roleText = "You are a builder.\nWrite {session} and {nonsense} as they stand.\n"

func renderInput() RenderInput {
	return RenderInput{
		Workspace: "acme", Team: "squad", Role: "builder", Session: "squad-builder-g1-0",
		Company:    Ident{Name: "acme-roles", Version: "2026-11-01-ecc28ac"},
		Entry:      Definition{ID: "role/builder"},
		Definition: []byte(roleText),
		Env:        renderEnv{},
	}
}

func withRecipe(r Recipe) RenderInput {
	in := renderInput()
	in.RecipeName, in.Recipe = "bus-seat", &r
	return in
}

func TestRenderWithNoRecipeStartsWithTheDefinitionAlone(t *testing.T) {
	got, err := Render(renderInput())
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Prompt) != roleText || got.Command != "" || len(got.Args)+len(got.Env)+len(got.MCP) != 0 {
		t.Errorf("launch = %+v, want the definition byte for byte and nothing else", got)
	}
}

func TestRenderOrdersThePromptAndExpandsOnlyTemplates(t *testing.T) {
	in := withRecipe(Recipe{Adapter: "claude", Prompt: []string{"template:cast", "definition"}})
	in.Templates = map[string][]byte{"cast": []byte("Cast of {team}/{role} in {workspace}, seat {session}, hub {var:bus.domain}.\n")}
	got, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	// The var's own braces are not expanded again.
	want := "Cast of squad/builder in acme, seat squad-builder-g1-0, hub hub-{role}.\n\n" + roleText
	if string(got.Prompt) != want {
		t.Errorf("prompt = %q, want %q", got.Prompt, want)
	}
}

func TestRenderAppliesEnvArgsBlocksAndServers(t *testing.T) {
	in := withRecipe(Recipe{
		Adapter: "claude", Command: "tool:seat-start", Args: []string{"--name", "{session}"},
		Env:    map[string]string{"BUS_ROLE": "{role}", "SCOPE": "{param:scope}"},
		Params: map[string]Param{"cue": {Type: "bool"}, "quiet": {Type: "bool"}, "scope": {Type: "string"}},
		When: map[string]When{
			"cue":   {Env: map[string]string{"BUS_CUE": "1"}, Args: []string{"--load-channel", "server:bus"}},
			"quiet": {Env: map[string]string{"QUIET": "1"}},
		},
		Holder:    &When{Env: map[string]string{"BUS_GLOBAL_DOMAIN": "{var:bus.domain}"}},
		NonHolder: &When{Unset: []string{"BUS_GLOBAL_DOMAIN"}},
		MCP:       map[string]MCPServer{"bus": {Command: "tool:bus-shim", Args: []string{"--as", "{role}"}, Strict: true}},
	})
	in.Params = map[string]string{"cue": "true", "quiet": "false", "scope": "general"}
	got, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	want := &Launch{
		Prompt:    []byte(roleText),
		Command:   "/opt/seat-start",
		Args:      []string{"--name", "squad-builder-g1-0", "--load-channel", "server:bus"},
		Env:       map[string]string{"BUS_ROLE": "builder", "SCOPE": "general", "BUS_CUE": "1"},
		Unset:     []string{"BUS_GLOBAL_DOMAIN"},
		MCP:       []NamedMCPServer{{Name: "bus", Command: "/opt/bus-shim", Args: []string{"--as", "builder"}}},
		StrictMCP: true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("launch = %+v\nwant %+v", got, want)
	}
}

// Nothing a recipe asks for is left out: each of these is refused, and no
// refusal repeats a parameter or host value.
func TestRenderRefusesWhatItCannotApply(t *testing.T) {
	const secret = "hunter2-value"
	def := []string{"definition"}
	for _, tc := range []struct {
		name  string
		in    RenderInput
		parts []string
	}{
		{"notes", withRecipe(Recipe{Adapter: "claude", Prompt: []string{"definition", "notes"}}), []string{"notes", "does not apply"}},
		{"a prompt without definition", withRecipe(Recipe{Adapter: "claude", Prompt: []string{"template:cast"}}), []string{"does not list definition"}},
		{"identity with none", withRecipe(Recipe{Adapter: "claude", Prompt: []string{"definition", "identity"}}), []string{"carries no identity"}},
		{"preflight with no command", withRecipe(Recipe{Adapter: "claude", Prompt: def, Preflight: &Preflight{}}), []string{"preflight.command", "non-empty list"}},
		{"another adapter", withRecipe(Recipe{Adapter: "codex", Prompt: def}), []string{"codex", "claude"}},
		{"a parameter nobody declares", withRecipe(Recipe{Adapter: "claude"}), []string{"scope", "not declared"}},
		{"a bool that is neither", withRecipe(Recipe{Adapter: "claude", Params: map[string]Param{"scope": {Type: "bool"}}}), []string{"scope", "true or false"}},
		{"an unset parameter in a value", withRecipe(Recipe{Adapter: "claude", Env: map[string]string{"X": "{param:other}"}, Params: map[string]Param{"scope": {Type: "string"}, "other": {Type: "string"}}}), []string{"other", "not set"}},
		{"parameters with no recipe", renderInput(), []string{"no recipe"}},
	} {
		// Each recipe declares the parameter the role sets, except in the case
		// about one that nobody declares.
		if r := tc.in.Recipe; r != nil && r.Params == nil && tc.name != "a parameter nobody declares" {
			r.Params = map[string]Param{"scope": {Type: "string"}}
		}
		tc.in.Params = map[string]string{"scope": secret}
		got, err := Render(tc.in)
		if err == nil {
			t.Errorf("%s: rendered %+v, want a refusal", tc.name, got)
			continue
		}
		for _, p := range tc.parts {
			if !strings.Contains(err.Error(), p) {
				t.Errorf("%s: refusal %q lacks %q", tc.name, err, p)
			}
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: refusal repeats a parameter value: %q", tc.name, err)
		}
	}
}

func TestRenderRefusesABadPlaceholderInATemplate(t *testing.T) {
	for text, part := range map[string]string{
		"{host}":          "unknown placeholder",
		"{param:nothing}": "not declared",
		"{var:nothing}":   "is not set",
	} {
		in := withRecipe(Recipe{Adapter: "claude", Prompt: []string{"template:cast", "definition"}})
		in.Templates = map[string][]byte{"cast": []byte(text)}
		_, err := Render(in)
		if err == nil || !strings.Contains(err.Error(), part) || !strings.Contains(err.Error(), "template:cast") {
			t.Errorf("%s: err = %v, want %q naming template:cast", text, err, part)
		}
	}
}

// The holder's block applies to a holder, and blocks apply in name order.
func TestRenderAppliesTheHolderBlockInNameOrder(t *testing.T) {
	in := withRecipe(Recipe{
		Adapter: "claude", Args: []string{"--base"},
		Params: map[string]Param{"cue": {Type: "bool"}, "aux": {Type: "bool"}},
		When: map[string]When{
			"cue": {Args: []string{"--cue"}},
			"aux": {Args: []string{"--aux"}},
		},
		Holder:    &When{Env: map[string]string{"HUB": "{var:bus.domain}"}, Args: []string{"--holder"}},
		NonHolder: &When{Unset: []string{"HUB"}},
	})
	in.Params = map[string]string{"cue": "true", "aux": "true"}
	in.GlobalHolder = true
	got, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"--base", "--aux", "--cue", "--holder"}; !reflect.DeepEqual(got.Args, want) {
		t.Errorf("args = %q, want %q", got.Args, want)
	}
	if got.Env["HUB"] != "hub-{role}" || len(got.Unset) != 0 {
		t.Errorf("env = %v unset = %v, want the holder's block and nothing unset", got.Env, got.Unset)
	}
}

func TestRenderRefusesAServerWithNoCommandAndAnOddPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, part string
		recipe     Recipe
	}{
		{"a server with no command", "mcp.bus.command", Recipe{Adapter: "claude", MCP: map[string]MCPServer{"bus": {}}}},
		{"a part listed twice", "prompt", Recipe{Adapter: "claude", Prompt: []string{"definition", "definition"}}},
		{"an empty list", "does not list definition", Recipe{Adapter: "claude", Prompt: []string{}}},
	} {
		got, err := Render(withRecipe(tc.recipe))
		if err == nil || !strings.Contains(err.Error(), tc.part) {
			t.Errorf("%s: got %+v, %v, want a refusal holding %q", tc.name, got, err, tc.part)
		}
	}
}
