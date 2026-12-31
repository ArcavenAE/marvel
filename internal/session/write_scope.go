package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/runtime"
)

// The launch half of a role's write_paths (docs/design/seat-write-scope.md).
// The scope was recorded at apply; a start checks it again, renders the block
// after the harness home exists, and holds the launch on anything missing.

// closeScript closes every inherited descriptor above 2 and then runs its
// arguments. It holds no single quote, so it can be quoted whole.
const closeScript = `for f in /dev/fd/*; do n=${f##*/}; case $n in 0|1|2|*[!0-9]*) ;; *) eval "exec $n>&-";; esac; done; exec "$@"`

// closeDescriptorsArgv goes in front of sandbox-exec. -p keeps bash from
// reading BASH_ENV.
func closeDescriptorsArgv() []string {
	return []string{"/bin/bash", "-p", "-c", closeScript, "marvel-scope"}
}

// closeDescriptors is the same as the text of a pane command.
var closeDescriptors = "/bin/bash -p -c " + shellQuote(closeScript) + " marvel-scope "

const ownProfileRefusal = "a role's own profile cannot use import or a narrower file-write allow with write_paths, " +
	"and a regex or a backslash string can't be judged"

func scopeFailure(sess *api.Session, why string) *sandboxFailure {
	return &sandboxFailure{reason: RefusalSandboxProfile, msg: fmt.Sprintf("not started: %s/%s declares write_paths and %s; nothing is started without the write rule", sess.Team, sess.Role, why)}
}

// ScopeHost is what the scope checks read from this host and this daemon.
func (m *Manager) ScopeHost() api.ScopeHost {
	h := api.ScopeHost{GOOS: m.goos()}
	if home, err := m.realHome(); err == nil {
		h.Home = home
	}
	if layout, err := paths.Default(); err == nil {
		h.MarvelHome = layout.Home
	}
	if o, ok := m.adapters.Resolve("codex").(runtime.PermissionMapper); ok {
		h.CodexOverride = o.OverridingArg
	}
	_, h.HomeBases = harnessHomeDirs()
	if m.HarnessHomeDir != "" {
		h.HomeBases = append(h.HomeBases, m.HarnessHomeDir)
	}
	h.Sessions = m.store.ListSessions()
	h.WorkspaceRoot = func(name string) string {
		ws, err := m.store.GetWorkspace(name)
		if err != nil {
			return ""
		}
		return ws.Root
	}
	return h
}

// tmpOutside says why a temporary directory of the launch is outside what the
// seat may write, or "".
func tmpOutside(env map[string]string, writable []string) string {
	for _, k := range []string{"TMPDIR", "TMPPREFIX"} {
		v := env[k]
		if v == "" {
			continue
		}
		inside := false
		for _, dir := range writable {
			inside = inside || within(filepath.Clean(v), dir)
		}
		if !inside {
			return fmt.Sprintf("%s=%q is outside what it may write", k, v)
		}
	}
	return ""
}

// makeNoLink makes dir and what is above it, one element at a time, and refuses
// a link or a file anywhere in the path.
func makeNoLink(dir string) error {
	cur := string(filepath.Separator)
	for _, part := range strings.Split(filepath.Clean(dir), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			if err := os.Mkdir(cur, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			fi, err = os.Lstat(cur)
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("%q is a link or not a folder", cur)
		}
	}
	return nil
}

// stageWriteScope stages the profile of a role with write_paths: the role's own
// profile when it names one (own, already staged), then the write block, then
// the privacy block.
func (m *Manager) stageWriteScope(sess *api.Session, lctx *runtime.LaunchContext, adapter runtime.Adapter, team api.Team, role api.Role, own *sandboxPlan, prepared *preparedHome) (*sandboxPlan, *sandboxFailure) {
	fail := func(format string, a ...any) (*sandboxPlan, *sandboxFailure) {
		if own != nil {
			_ = os.Remove(own.copyPath)
		}
		return nil, scopeFailure(sess, fmt.Sprintf(format, a...))
	}
	switch {
	case m.goos() != "darwin":
		return fail("this host is %s, and the key works on macOS only", m.goos())
	case lctx.Placement == api.PlacementContainer:
		return fail("its placement is container")
	case !m.tccApplies(role):
		return fail("the privacy-folder deny cannot be staged (it is switched off, the role opts out, or %s is absent)", m.sandboxExecPath())
	case sess.HarnessHome == "":
		return fail("the seat has no private harness home")
	}
	if err := api.CheckScopeAtStart(m.ScopeHost(), team, role, m.store.ListTeams()); err != nil {
		return fail("its scope is not as apply recorded it: %v", err)
	}
	self := team.Workspace + "/" + team.Name + "/" + role.Name
	paths := []string{role.WriteScope.WorkDir}
	for _, e := range role.WriteScope.Entries {
		paths = append(paths, e.Path)
	}
	if err := api.CheckLiveGit(m.ScopeHost(), paths, self); err != nil {
		return fail("its scope reaches a live seat's clone: %v", err)
	}
	dir := sess.HarnessHome
	if !samePreparedHome(dir, prepared) {
		return fail("its harness home is not the folder that was prepared")
	}
	// The kernel compares real paths.
	home := prepared.real
	rule := writeRule{HarnessHome: home, Scope: *role.WriteScope}
	if role.Shift != nil && strings.Contains(filepath.Dir(role.Shift.Handoff), "{session}") {
		path, err := api.ExpandHandoffPath(role.Shift.Handoff, sess.Name)
		if err != nil {
			return fail("its handoff path: %v", err)
		}
		rule.HandoffDir = filepath.Dir(path)
		if err := api.CheckHandoffOwner(m.ScopeHost(), rule.HandoffDir, *sess, m.store.ListSessions(), m.store.ListTeams()); err != nil {
			return fail("its handoff folder: %v", err)
		}
		if err := makeNoLink(rule.HandoffDir); err != nil {
			return fail("its handoff folder cannot be made: %v", err)
		}
	}
	if err := api.CheckProfileFiles(role.WriteScope.Entries, rule.HandoffDir, api.StoredProfiles(m.store.ListTeams(), nil)); err != nil {
		return fail("its scope: %v", err)
	}
	if login, err := loginFile(lctx, adapter, home); err != nil {
		return fail("its login file: %v", err)
	} else {
		rule.LoginFile = login
	}
	tmp, state := filepath.Join(home, "tmp"), filepath.Join(home, sandboxStateDir)
	for _, dir := range []string{tmp, state} {
		if err := makeNoLink(dir); err != nil {
			return fail("%v", err)
		}
	}
	block, err := writeBlock(rule)
	if err != nil {
		return fail("its write rule cannot be rendered: %v", err)
	}
	privacy, err := m.tccBlock(sess)
	if err != nil {
		return fail("the privacy-folder deny: %v", err)
	}
	base := []byte("(version 1)\n(allow default)\n")
	if own != nil {
		if base, err = os.ReadFile(own.copyPath); err != nil {
			return fail("the role's staged profile: %v", err)
		}
		if opensByName(string(base)) {
			return fail("%s", ownProfileRefusal)
		}
	}
	src := string(base) + "\n" + block + privacy
	plan, bad := m.writeSandboxCopy(sess, []byte(src), func(format string, a ...any) *sandboxFailure {
		return scopeFailure(sess, "the profile cannot be staged: "+fmt.Sprintf(format, a...))
	})
	if bad != nil {
		return nil, bad
	}
	// The adapter is told only what is on disk.
	back, err := os.ReadFile(plan.copyPath)
	if err != nil || !strings.Contains(string(back), block+privacy) {
		_ = os.Remove(plan.copyPath)
		return fail("the staged profile does not hold both blocks")
	}
	plan.scoped = true
	plan.env = map[string]string{"TMPDIR": tmp, "TMPPREFIX": filepath.Join(tmp, "zsh"), sandboxStateEnv: state}
	plan.writable = []string{home}
	for _, e := range role.WriteScope.Entries {
		if e.Folder {
			plan.writable = append(plan.writable, e.Path)
		}
	}
	// A value the role sets itself is held to the same folders.
	declared := map[string]string{}
	for _, k := range []string{"TMPDIR", "TMPPREFIX"} {
		if v := sess.Runtime.Env[k]; v != "" {
			declared[k] = v
			plan.env[k] = v
		}
	}
	if why := tmpOutside(declared, plan.writable); why != "" {
		_ = os.Remove(plan.copyPath)
		return fail("%s", why)
	}
	if own != nil {
		plan.launch = own.launch
		lctx.SandboxProfile = plan.copyPath
	}
	lctx.WriteScoped = true
	sess.WriteBlock = block
	scope := *role.WriteScope
	sess.Started.Scope = &scope
	sess.Started.HandoffDir = rule.HandoffDir
	if own != nil {
		sess.Started.Profile = string(base)
	}
	plan.homeUnchanged = func() bool { return samePreparedHome(dir, prepared) }
	return plan, nil
}

// loginFile is the login's auth.json when the seat's home links to it, taken
// from the login's directory and not from the link, or "". A link anywhere in
// that path holds the launch.
func loginFile(lctx *runtime.LaunchContext, adapter runtime.Adapter, home string) (string, error) {
	assigner, ok := adapter.(runtime.SessionHomeAssigner)
	if !ok {
		return "", nil
	}
	spec, want := assigner.SessionHome(lctx)
	if !want {
		return "", nil
	}
	for _, name := range spec.LinkIn {
		fi, err := os.Lstat(filepath.Join(home, name))
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		path := filepath.Join(spec.Source, name)
		real, err := api.RealPath(path)
		if err != nil {
			return "", fmt.Errorf("%q cannot be read: %w", path, err)
		}
		if real != path {
			return "", fmt.Errorf("%q is not its real path, %q", path, real)
		}
		return path, nil
	}
	return "", nil
}

// preparedHome is the harness home as it was made for one launch: the folder
// itself and the path the kernel knows it by.
type preparedHome struct {
	info os.FileInfo
	real string
}

func snapshotHome(home string) (*preparedHome, error) {
	info, err := os.Lstat(home)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q is a link or not a folder", home)
	}
	real, err := api.RealPath(home)
	if err != nil {
		return nil, err
	}
	return &preparedHome{info: info, real: real}, nil
}

// samePreparedHome reports whether home is still the folder that was prepared,
// under the same resolved path. With no snapshot it is not.
func samePreparedHome(home string, prepared *preparedHome) bool {
	if prepared == nil {
		return false
	}
	now, err := snapshotHome(home)
	return err == nil && now.real == prepared.real && os.SameFile(prepared.info, now.info)
}

// opensByName reports whether a role's own profile holds something the write
// block cannot be judged against: an import, or an allow that names one
// file-write operation, at any depth, since a later deny of the whole class may
// not take it back. A profile that cannot be read as forms counts as one.
func opensByName(profile string) bool {
	forms, err := readForms(profile)
	if err != nil {
		return true
	}
	var names func(n sexp) bool
	names = func(n sexp) bool {
		return strings.HasPrefix(n.atom, "file-write-") || slices.ContainsFunc(n.list, names)
	}
	var opens func(n sexp) bool
	opens = func(n sexp) bool {
		return n.head() == "import" || (n.head() == "allow" && names(n)) || slices.ContainsFunc(n.list, opens)
	}
	return slices.ContainsFunc(forms, opens)
}

// RunProfileText is the profile text a run of sess is composed from: what a
// scoped seat was started with, and else the role's file as it is now.
func RunProfileText(sess api.Session, role api.Role) (string, error) {
	if sess.Started != nil && sess.Started.Scope != nil {
		return sess.Started.Profile, nil
	}
	return RoleProfileText(role)
}
