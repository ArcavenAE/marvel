package company

import (
	"strings"
	"testing"
)

type emptyPathEnv struct{ renderEnv }

func (emptyPathEnv) Tool(string) (string, bool) { return "", true }

type emptyVarEnv struct{ renderEnv }

func (emptyVarEnv) Var(string) (string, bool) { return " ", true }

func TestRenderRefusesACommandThatExpandsToNothing(t *testing.T) {
	x := map[string]Param{"x": {Type: "string"}}
	server := func(c string) map[string]MCPServer { return map[string]MCPServer{"bus": {Command: c}} }
	for _, tc := range []struct {
		name, key string
		recipe    Recipe
		env       Env
	}{
		{"an empty parameter at the top", "command", Recipe{Adapter: "claude", Command: "{param:x}", Params: x}, renderEnv{}},
		{"an empty parameter in a server", "mcp.bus.command", Recipe{Adapter: "claude", MCP: server("{param:x}"), Params: x}, renderEnv{}},
		{"a blank var", "command", Recipe{Adapter: "claude", Command: "{var:bus.domain}"}, emptyVarEnv{}},
		{"an empty tool path", "mcp.bus.command", Recipe{Adapter: "claude", MCP: server("tool:bus-shim")}, emptyPathEnv{}},
		{"an empty tool path at the top", "command", Recipe{Adapter: "claude", Command: "tool:seat-start"}, emptyPathEnv{}},
	} {
		in := withRecipe(tc.recipe)
		in.Env = tc.env
		if tc.recipe.Params != nil {
			in.Params = map[string]string{"x": ""}
		}
		got, err := Render(in)
		if err == nil || !strings.Contains(err.Error(), ": "+tc.key+": must be") {
			t.Errorf("%s: got %+v, %v, want a refusal naming %s", tc.name, got, err, tc.key)
		}
	}
}

func TestRecipeRefusesAParameterNamedLikeATierBlock(t *testing.T) {
	for _, name := range []string{"global.holder", "global.non_holder", "global.x"} {
		doc := "schema = 1\nadapter = \"claude\"\n[params.\"" + name + "\"]\ntype = \"bool\"\n"
		err := decodeRecipeRefused(t, recipeCtx(), doc)
		if err == nil || !strings.Contains(err.Error(), "params."+name+": must be") {
			t.Errorf("%s: err = %v, want the parameter name refused", name, err)
		}
	}
}

func TestRenderKeepsATierBlockApartFromAParameterBlock(t *testing.T) {
	for name, holder := range map[string]bool{"global.holder": true, "global.non_holder": false} {
		tier := &When{Env: map[string]string{"TIER": "1"}}
		r := Recipe{
			Adapter: "claude", Params: map[string]Param{name: {Type: "bool"}},
			When: map[string]When{name: {Env: map[string]string{"PARAM": "1"}}},
		}
		if holder {
			r.Holder = tier
		} else {
			r.NonHolder = tier
		}
		in := withRecipe(r)
		in.Params, in.GlobalHolder = map[string]string{name: "true"}, holder
		got, err := Render(in)
		if err != nil {
			t.Fatal(err)
		}
		if got.Env["TIER"] != "1" || got.Env["PARAM"] != "1" {
			t.Errorf("%s: env = %v, want both blocks", name, got.Env)
		}
	}
}

func TestRecipeRefusesAPlaceholderAfterTool(t *testing.T) {
	doc := "schema = 1\nadapter = \"claude\"\ncommand = \"tool:{param:x}\"\n[params.x]\ntype = \"string\"\n"
	err := decodeRecipeRefused(t, recipeCtx(), doc)
	if err == nil || !strings.Contains(err.Error(), "command: must be") {
		t.Errorf("err = %v, want the placeholder after tool: refused at read", err)
	}
}

func TestRenderOfANamedRecipeThatIsMissingFails(t *testing.T) {
	in := renderInput()
	in.RecipeName = "bus-seat"
	if got, err := Render(in); err == nil {
		t.Errorf("got %+v, want an error for a recipe name with no recipe", got)
	}
	got, err := Render(renderInput())
	if err != nil {
		t.Fatal(err)
	}
	if got.Env == nil {
		t.Error("Env is nil with no recipe, want an empty map")
	}
}

func TestRenderKeepsOddTextAsItIs(t *testing.T) {
	in := withRecipe(Recipe{
		Adapter: "claude", Prompt: []string{"template:empty", "template:open", "definition"},
		Env: map[string]string{"Q": "a \"b\" 'c'", "L": "one\ntwo"},
		MCP: map[string]MCPServer{"bus": {Command: "tool:bus-shim"}},
	})
	in.Templates = map[string][]byte{"empty": {}, "open": []byte("no newline")}
	got, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := "\nno newline\n" + roleText; string(got.Prompt) != want {
		t.Errorf("prompt = %q, want %q", got.Prompt, want)
	}
	if got.Env["Q"] != "a \"b\" 'c'" || got.Env["L"] != "one\ntwo" {
		t.Errorf("env = %q", got.Env)
	}
	if got.StrictMCP {
		t.Error("strict with no strict server")
	}
}
