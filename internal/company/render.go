package company

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// RenderInput is one launch of a checked role: what Check read, the launch's
// own names, and the host values a recipe may name.
type RenderInput struct {
	Workspace, Team, Role, Session string
	// RecipeName is empty for a role that names no recipe.
	RecipeName   string
	Recipe       *Recipe
	Company      Ident
	Entry        Definition
	Definition   []byte
	Templates    map[string][]byte
	Params       map[string]string
	GlobalHolder bool
	Env          Env
}

// NamedMCPServer is one MCP server of a launch.
type NamedMCPServer struct {
	Name    string
	Command string
	Args    []string
}

// Launch is what a role starts with.
type Launch struct {
	// Prompt is the one system prompt.
	Prompt []byte
	// Command is empty for the adapter's own.
	Command string
	Args    []string
	Env     map[string]string
	Unset   []string
	MCP     []NamedMCPServer
	// StrictMCP is true when any server asks for it.
	StrictMCP bool
}

// Render turns a checked role into its launch. It applies all of the recipe or
// refuses: a role never starts with a part left out. A refusal names keys and
// files, never a parameter or host value.
//
// The definition goes into the prompt byte for byte. Templates and recipe
// values expand the closed set of placeholders, once.
func Render(in RenderInput) (*Launch, error) {
	rec := in.Recipe
	if rec == nil {
		if len(in.Params) > 0 {
			return nil, refuse("N33", in.Team, in.Role)
		}
		if in.RecipeName != "" {
			return nil, fmt.Errorf("recipe %s was not read", quoteField(in.RecipeName, false))
		}
		return &Launch{Prompt: slices.Clone(in.Definition), Env: map[string]string{}}, nil
	}
	switch {
	case rec.Adapter != appliedAdapter:
		return nil, refuse("N32", in.RecipeName, rec.Adapter, appliedAdapter)
	case rec.Preflight != nil && len(rec.Preflight.Command) == 0:
		return nil, refuse("N24", in.RecipeName, "preflight.command", "a non-empty list of strings")
	}
	for _, name := range slices.Sorted(maps.Keys(in.Params)) {
		p, ok := rec.Params[name]
		switch {
		case !ok:
			return nil, refuse("16", in.RecipeName, "params", name)
		case p.Type == "bool" && in.Params[name] != "true" && in.Params[name] != "false":
			return nil, refuse("N34", in.Team, in.Role, name)
		}
	}
	out := &Launch{Env: map[string]string{}}
	var err error
	if out.Prompt, err = renderPrompt(in); err != nil {
		return nil, err
	}

	var fail error
	expand := func(key, value string) string {
		v, err := expandValue(in, key, value)
		if err != nil && fail == nil {
			fail = err
		}
		return v
	}
	command := func(key, value string) string {
		if name, ok := strings.CutPrefix(value, "tool:"); ok {
			path, set := in.Env.Tool(name)
			if !set && fail == nil {
				fail = refuse("7", in.RecipeName, name, name)
			}
			return path
		}
		return expand(key, value)
	}
	// A command the recipe names must still name a program once expanded.
	program := func(key, value string) string {
		v := command(key, value)
		if strings.TrimSpace(v) == "" && fail == nil {
			fail = refuse("N24", in.RecipeName, key, "a command that does not expand to nothing")
		}
		return v
	}
	add := func(block string, env map[string]string, args, unset []string) {
		for _, k := range slices.Sorted(maps.Keys(env)) {
			out.Env[k] = expand(block+"env."+k, env[k])
		}
		for _, a := range args {
			out.Args = append(out.Args, expand(block+"args", a))
		}
		out.Unset = append(out.Unset, unset...)
	}

	if rec.Command != "" {
		out.Command = program("command", rec.Command)
	}
	add("", rec.Env, rec.Args, nil)
	// The blocks this launch applies, in name order. The tier block is listed
	// beside the parameter blocks, never in one map with them.
	type block struct {
		name string
		when When
	}
	var blocks []block
	for name, w := range rec.When {
		if in.Params[name] == "true" {
			blocks = append(blocks, block{name, w})
		}
	}
	switch {
	case in.GlobalHolder && rec.Holder != nil:
		blocks = append(blocks, block{"global.holder", *rec.Holder})
	case !in.GlobalHolder && rec.NonHolder != nil:
		blocks = append(blocks, block{"global.non_holder", *rec.NonHolder})
	}
	slices.SortStableFunc(blocks, func(a, b block) int { return strings.Compare(a.name, b.name) })
	for _, b := range blocks {
		add("when."+b.name+".", b.when.Env, b.when.Args, b.when.Unset)
	}
	slices.Sort(out.Unset)
	for _, name := range slices.Sorted(maps.Keys(rec.MCP)) {
		server := rec.MCP[name]
		if server.Command == "" && fail == nil {
			fail = refuse("N24", in.RecipeName, "mcp."+name+".command", "a command")
		}
		s := NamedMCPServer{Name: name, Command: program("mcp."+name+".command", server.Command)}
		for _, a := range server.Args {
			s.Args = append(s.Args, expand("mcp."+name+".args", a))
		}
		out.MCP = append(out.MCP, s)
		out.StrictMCP = out.StrictMCP || server.Strict
	}
	if fail != nil {
		return nil, fail
	}
	return out, nil
}

// appliedAdapter is the one adapter whose launch marvel can render today.
const appliedAdapter = "claude"

// renderPrompt joins the parts the recipe lists, in its order, with a newline
// between them. No list is the definition alone.
func renderPrompt(in RenderInput) ([]byte, error) {
	order := in.Recipe.Prompt
	if order == nil {
		return slices.Clone(in.Definition), nil
	}
	if !slices.Contains(order, "definition") {
		return nil, refuse("N29", in.RecipeName)
	}
	var parts [][]byte
	listed := map[string]bool{}
	for _, part := range order {
		if listed[part] {
			return nil, refuse("N24", in.RecipeName, "prompt", "a list that names each part once")
		}
		listed[part] = true
		template, isTemplate := strings.CutPrefix(part, "template:")
		switch {
		case part == "definition":
			parts = append(parts, in.Definition)
		case part == "identity":
			// An entry that carries an identity was refused at the check.
			return nil, refuse("N30", in.RecipeName, in.Entry.ID)
		case part == "notes":
			return nil, refuse("N28", in.RecipeName)
		case isTemplate:
			data, ok := in.Templates[template]
			if !ok {
				return nil, refuse("N6", in.RecipeName, template, in.Company.Name, in.Company.Version, template)
			}
			text, err := expandValue(in, part, string(data))
			if err != nil {
				return nil, err
			}
			parts = append(parts, []byte(text))
		default:
			return nil, fmt.Errorf("recipe %s: prompt part %s is not known", quoteField(in.RecipeName, false), quoteField(part, false))
		}
	}
	return bytes.Join(parts, []byte("\n")), nil
}

// expandValue expands the placeholders of one value or template, once.
func expandValue(in RenderInput, key, value string) (string, error) {
	var fail error
	out := placeholderRE.ReplaceAllStringFunc(value, func(ph string) string {
		name := ph[1 : len(ph)-1]
		switch name {
		case "role":
			return in.Role
		case "team":
			return in.Team
		case "workspace":
			return in.Workspace
		case "session":
			return in.Session
		}
		var v string
		var err error
		if p, ok := strings.CutPrefix(name, "param:"); ok && p != "" {
			set := false
			v, set = in.Params[p]
			if _, declared := in.Recipe.Params[p]; !declared {
				err = refuse("16", in.RecipeName, key, p)
			} else if !set {
				err = refuse("N27", in.Team, in.Role, p)
			}
		} else if n, ok := strings.CutPrefix(name, "var:"); ok && n != "" {
			set := false
			if v, set = in.Env.Var(n); !set {
				err = refuse("N7", in.RecipeName, key, n, n)
			}
		} else {
			err = refuse("15", in.RecipeName, key, ph)
		}
		if err != nil && fail == nil {
			fail = err
		}
		return v
	})
	return out, fail
}

// PreflightCommand expands the recipe's pre-flight command. shown is the same
// command as the recipe writes it, with only a tool: name resolved, so a report
// of it carries no parameter or host value.
func PreflightCommand(in RenderInput) (argv, shown []string, err error) {
	pf := in.Recipe.Preflight
	for i, word := range pf.Command {
		key := fmt.Sprintf("preflight.command[%d]", i)
		written := word
		var v string
		if name, ok := strings.CutPrefix(word, "tool:"); ok && i == 0 {
			path, set := in.Env.Tool(name)
			if !set {
				return nil, nil, refuse("7", in.RecipeName, name, name)
			}
			v, written = path, path
		} else if v, err = expandValue(in, key, word); err != nil {
			return nil, nil, err
		}
		argv, shown = append(argv, v), append(shown, written)
	}
	return argv, shown, nil
}
