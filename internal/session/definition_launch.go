package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/runtime"
)

// datedVersionRE is a library version that names its tree after the date.
var datedVersionRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-(.+)$`)

// definitionPlan is a rendered definition launch and, once written, its files.
type definitionPlan struct {
	rendered   *company.Launch
	promptSha  string
	promptFile string
	mcpFile    string
}

// launch is what the adapter is handed; nil for a role with no definition.
func (p *definitionPlan) launch() *runtime.DefinitionLaunch {
	if p == nil {
		return nil
	}
	r := p.rendered
	return &runtime.DefinitionLaunch{
		Command: r.Command, Args: r.Args, Env: r.Env, Unset: r.Unset,
		PromptFile: p.promptFile, PromptSha256: p.promptSha, MCPFile: p.mcpFile, StrictMCP: r.StrictMCP,
	}
}

// planDefinition renders the checked bytes into a launch, or says what marvel
// cannot apply yet. A part is never left out.
func (m *Manager) planDefinition(sess *api.Session, pass *passedCheck, inContainer bool) (*definitionPlan, error) {
	switch {
	case inContainer:
		return nil, errors.New("a definition is not yet applied to a seat placed in a container")
	case m.adapters.Resolve(sess.Runtime.Name).Name() != "claude":
		return nil, errors.New("marvel applies a definition to the claude adapter only")
	case backendOverlayEnabled(sess.Runtime.Backend):
		return nil, errors.New("a definition role does not yet take a runtime backend")
	}
	if _, set := pass.role.Runtime.Env["DIRECTOR_GLOBAL_DOMAIN"]; set && !pass.holder {
		return nil, errors.New("the role sets DIRECTOR_GLOBAL_DOMAIN and does not hold the global tier")
	}
	res := pass.result
	rendered, err := company.Render(company.RenderInput{
		Workspace: sess.Workspace, Team: sess.Team, Role: sess.Role, Session: sess.Name,
		RecipeName: pass.role.Recipe, Recipe: res.Recipe,
		Company: pass.company.Ident, Entry: res.Definition,
		Definition: res.DefinitionText, Templates: res.Templates,
		Params: pass.params, GlobalHolder: pass.holder, Env: m.Libraries,
	})
	if err != nil {
		return nil, err
	}
	if _, set := rendered.Env["DIRECTOR_GLOBAL_DOMAIN"]; set && !pass.holder {
		return nil, errors.New("the recipe sets DIRECTOR_GLOBAL_DOMAIN for a role that does not hold the global tier")
	}
	if len(rendered.Prompt) == 0 {
		return nil, errors.New("the definition and recipe make an empty prompt")
	}
	sum := sha256.Sum256(rendered.Prompt)
	return &definitionPlan{rendered: rendered, promptSha: hex.EncodeToString(sum[:])}, nil
}

// underAccount is the launch less the names the seat's failover account sets:
// an account's value wins over the recipe, in set and in unset.
func underAccount(def *runtime.DefinitionLaunch, session string, account map[string]string) *runtime.DefinitionLaunch {
	if def == nil || len(account) == 0 {
		return def
	}
	// Only what the account is allowed to set counts as set by it.
	held := map[string]string{}
	runtime.MergeDeclaredEnv(held, session, "account env", account)
	out := *def
	out.Env = maps.Clone(def.Env)
	maps.DeleteFunc(out.Env, func(k, _ string) bool { _, ok := held[k]; return ok })
	out.Unset = slices.DeleteFunc(slices.Clone(def.Unset), func(k string) bool { _, ok := held[k]; return ok })
	return &out
}

// launchDir holds one session's launch files.
func (m *Manager) launchDir(sessionKey string) string {
	// One folder per workspace: joined into one name, workspace a seat b-c and
	// workspace a-b seat c would share it.
	workspace, name, _ := strings.Cut(sessionKey, "/")
	return filepath.Join(m.ProjectionDir, "launch", workspace, name)
}

// writeLaunchFiles puts the prompt and the MCP servers in files only this user
// reads, so neither is on the command line.
func (m *Manager) writeLaunchFiles(sess *api.Session, p *definitionPlan) error {
	if m.ProjectionDir == "" {
		return errors.New("this daemon has no directory to write launch files in")
	}
	if why := m.requirePrivateDir(m.ProjectionDir); why != "" {
		return (&privateDirError{dir: m.ProjectionDir, why: why})
	}
	dir := m.launchDir(sess.Key())
	write := func(name string, data []byte) (string, error) {
		path, err := m.writeSecretFile(filepath.Join(dir, name), false, string(data))
		if err != nil {
			return "", fmt.Errorf("write a launch file: %w", err)
		}
		return path, nil
	}
	var err error
	if p.promptFile, err = write("prompt.md", p.rendered.Prompt); err != nil {
		return err
	}
	if len(p.rendered.MCP) == 0 {
		return nil
	}
	type server struct {
		Command string   `json:"command"`
		Args    []string `json:"args,omitempty"`
	}
	servers := map[string]server{}
	for _, s := range p.rendered.MCP {
		servers[s.Name] = server{Command: s.Command, Args: s.Args}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return fmt.Errorf("write the server file: %w", err)
	}
	p.mcpFile, err = write("mcp.json", data)
	return err
}

// sweepLaunchFiles removes a session's launch files, which are marvel's own.
func (m *Manager) sweepLaunchFiles(sessionKey string) {
	if m.ProjectionDir == "" {
		return
	}
	if err := os.RemoveAll(m.launchDir(sessionKey)); err != nil {
		log.Printf("warning: sweep launch files of %s: %v", sessionKey, err)
	}
}

// recordLaunch writes the session's library record, the spawn line and the one
// log line naming the marvel settings the recipe changed. A line that cannot be
// written refuses the launch.
func (m *Manager) recordLaunch(sess *api.Session, pass *passedCheck, p *definitionPlan) error {
	res := pass.result
	rec := &api.LaunchedLibrary{
		Company: pass.company.Name + "@" + pass.company.Version, CompanyHash: res.CompanyHash,
		Definition: res.Definition.ID + "@" + res.Definition.Version, PromptSha256: p.promptSha,
	}
	if pass.recipes.Name != "" {
		rec.Recipes, rec.RecipesHash = pass.recipes.Name+"@"+pass.recipes.Version, res.RecipesHash
		rec.Recipe = pass.role.Recipe
	}

	path, err := m.Libraries.SpawnLog()
	if err != nil {
		return fmt.Errorf("read the spawn log setting: %w", err)
	}
	if path != "" {
		if err := appendSpawnLine(path, m.spawnLine(sess, pass)); err != nil {
			return fmt.Errorf("write the spawn log: %w", err)
		}
		rec.SpawnLogged = true
	}
	sess.Library = rec

	var changed []string
	for k := range p.rendered.Env {
		if recipeMayChange(k) {
			changed = append(changed, k)
		}
	}
	for _, k := range p.rendered.Unset {
		if recipeMayChange(k) {
			changed = append(changed, k)
		}
	}
	if len(changed) > 0 {
		slices.Sort(changed)
		log.Printf("session %s: recipe %s sets or removes marvel settings: %s",
			sess.Key(), pass.role.Recipe, strings.Join(slices.Compact(changed), ", "))
	}
	return nil
}

// spawnLine is the line of wardrobe's slice.sh, in its order. slice and border
// are the index's own; prompt hashes the role file alone.
func (m *Manager) spawnLine(sess *api.Session, pass *passedCheck) string {
	res := pass.result
	entry := res.Definition
	// A paired entry is <role>--<identity>; the identity has its own field.
	id, _, _ := strings.Cut(entry.ID, "--")
	identity := entry.Identity
	if identity == "" {
		identity = "none"
	}
	// The part of the version after its date; source.commit is optional.
	tree := "none"
	if m := datedVersionRE.FindStringSubmatch(pass.company.Version); m != nil {
		tree = m[1]
	}
	role := sha256.Sum256(res.DefinitionText)
	return fmt.Sprintf("seat=%s %s %s@%s status=%s identity=%s tree=%s slice=%s border=%s prompt=sha256:%s\n",
		sess.Name, m.now().UTC().Format("2006-01-02T15:04:05Z"), id, entry.Version, entry.Status,
		identity, tree, entry.Slice, entry.Border, hex.EncodeToString(role[:]))
}

func appendSpawnLine(path, line string) error {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(path) {
		return errors.New("companies.spawn_log is not an absolute path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Asked before the open, which would wait on a pipe no one reads.
	if fi, err := os.Stat(path); err == nil && !fi.Mode().IsRegular() {
		return errors.New("companies.spawn_log is not a regular file")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(line)
	return errors.Join(werr, f.Close())
}
