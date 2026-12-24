package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	stdruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/events"
	"github.com/arcavenae/marvel/internal/paths"
)

// The launch half of a sandbox-exec profile: a role that names a profile runs its
// prepared command under /usr/bin/sandbox-exec with that profile, on darwin, and
// the adapter is told the profile is in force (LaunchContext.SandboxProfile), so
// its posture rule can read what is in force and not a recommendation. The shape
// is the container placement's (container_launch.go): a refusal at spawn with no
// session record, a standing record with its own reason, one event per change,
// and the refusal ends on its own once the cause is fixed. The key name,
// sandbox_profile, was ratified by the operator on 2026-11-03.
//
// Two sites, because the profile must be known before the adapter prepares the
// launch (its posture rule reads it there) and the container wrap, the model for
// the other half, runs after:
//
//  1. checkSandbox, before the session record exists: every check, and the
//     refusal record.
//  2. planLaunch, at the point the adapter's launch context is built: the same
//     checks again, quietly, then a copy of the profile into marvel's own
//     per-launch directory. The copy is what sandbox-exec is pointed at, and its
//     sha256 is the sha256 of the bytes sandbox-exec reads. A failure here holds
//     the launch; nothing is ever started without the profile.
//
// wrapInSandbox then prefixes the planned command after planLaunch. The prefix
// is plain text in front of the command, so the pane shell opens the command's
// own redirections (the stream sink, </dev/null) outside the sandbox and the
// profile need not allow writes to marvel's run directory.

// sandboxRefusalSuffix keys the sandbox refusal apart from the directory and
// container refusals of the same role, so each keeps its own record and neither
// clears the other.
const sandboxRefusalSuffix = "#sandbox"

// defaultSandboxExec is a fixed path, not a PATH lookup, so a shadowing binary
// cannot stand in for the real one.
const defaultSandboxExec = "/usr/bin/sandbox-exec"

// The director shim parameter: filled only for a profile that names it (an
// opencode seat's, which launches director-mcp as its MCP server).
const (
	sandboxShimParam   = "DIRECTOR_MCP_BIN"
	sandboxShimCommand = "director-mcp"
	// sandboxBusPortParam and sandboxBusPassParam are filled only for a profile
	// that names them: the bus port, read from the seat's NATS_URL, and the seat's
	// bus password file. sandboxStateEnv is the director shim's state directory,
	// which a profile that names the shim gets inside the seat's own tree.
	sandboxBusPortParam = "BUS_PORT"
	sandboxBusPassParam = "BUS_PASS_FILE"
	sandboxStateEnv     = "DIRECTOR_STATE"
	sandboxStateDir     = "director-state"
)

// maxSandboxProfileBytes bounds the profile marvel copies.
const maxSandboxProfileBytes = 1 << 20

// sandboxExecutable is the seam for marvel's own binary, as gooseExecutable is
// for the goose adapter.
var sandboxExecutable = os.Executable

// currentHome is the home of the user marvel runs as, read from the user
// database and not from $HOME, which a test or a wrapper may have repointed.
var currentHome = func() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// sandboxFailure is one reason a profiled launch cannot start.
type sandboxFailure struct {
	reason string
	msg    string
}

// sandboxLaunch is what site 1 resolved: the role's profile as named, and the
// two binaries the profile must allow to exec.
type sandboxLaunch struct {
	profile    string
	harnessBin string
	marvelBin  string
	// shimBin is the director-mcp binary, symlinks resolved. It is set only when
	// the profile names the DIRECTOR_MCP_BIN parameter, so a profile that does
	// not name it never needs the shim installed.
	shimBin string
}

// sbplCode returns profile text with its comments removed. A comment starts at a
// semicolon outside a double-quoted string and ends at the line's end, so a
// semicolon inside a path literal is kept.
func sbplCode(text []byte) string { return sbplScan(text, false) }

// sbplCodeBlanked is sbplCode with the inside of every string literal replaced
// by spaces, the quotes kept. It is for matching a form by its shape: a form
// that appears only inside a literal is not a form. It shares sbplCode's one
// scanner, so a backslash escape ends a literal the same way in both.
func sbplCodeBlanked(text []byte) string { return sbplScan(text, true) }

func sbplScan(text []byte, blank bool) string {
	var b strings.Builder
	inString := false
	put := func(c byte) {
		if blank && inString {
			c = ' '
		}
		b.WriteByte(c)
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case inString:
			if c == '\\' && i+1 < len(text) {
				put(c)
				i++
				put(text[i])
			} else if c == '"' {
				inString = false
				b.WriteByte(c)
			} else {
				put(c)
			}
		case c == '"':
			inString = true
			b.WriteByte(c)
		case c == ';':
			for i < len(text) && text[i] != '\n' {
				i++
			}
			b.WriteByte('\n')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// sbplNames reports whether the comment-free code of a profile names the
// parameter, with any whitespace between the form's parts. At least one space
// follows param: sandbox-exec reads param"X" as one unbound symbol and rejects
// the profile, so that spelling is never a naming.
func sbplNames(code, param string) bool {
	return regexp.MustCompile(`\(\s*param\s+"` + regexp.QuoteMeta(param) + `"\s*\)`).MatchString(code)
}

// sbplAllowStartRE finds the start of an allow and captures its operations,
// which come before the first filter.
var sbplAllowStartRE = regexp.MustCompile(`\(\s*allow\s+([^()"]*)`)

// sbplExecAllows reports whether an allow of running a program names the
// parameter. Naming it in a deny, in a read rule or inside a string literal
// does not let the program run. Forms are found in the text with its literals
// blanked, so an allow written inside a string is not an allow.
func sbplExecAllows(text []byte, param string) bool {
	code, shape := sbplCode(text), sbplCodeBlanked(text)
	for _, loc := range sbplAllowStartRE.FindAllStringSubmatchIndex(shape, -1) {
		ops := strings.Fields(shape[loc[2]:loc[3]])
		if !slices.ContainsFunc(ops, func(op string) bool {
			return op == "process-exec" || op == "process-exec*" || op == "process*"
		}) {
			continue
		}
		end := loc[0] + len(sbplFormAt(shape, loc[0]))
		if sbplNames(code[loc[0]:end], param) {
			return true
		}
	}
	return false
}

var sbplDenyPortRE = regexp.MustCompile(`\(\s*deny\s+network(?:-outbound|\*)\s*\(\s*remote\s+ip\s+"localhost:(\d+)"\s*\)\s*\)`)

// sbplDeniedPorts returns the localhost ports the profile's code denies for
// outbound network. A bus on one of them would be allowed by the bus rule and
// then cancelled by the deny when it comes later (the last match wins), so the
// launch refuses it. The reading is conservative: a deny anywhere counts.
func sbplDeniedPorts(code string) []int {
	var ports []int
	for _, m := range sbplDenyPortRE.FindAllStringSubmatch(code, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			ports = append(ports, n)
		}
	}
	return ports
}

// sbplBusPortDenyProblem reports a network deny in the staged code that the
// launch cannot read as one localhost port and that comes after the last use of
// the bus parameter. The last matching rule wins, so such a deny (a wildcard
// port, a bare network deny, a deny with more than one filter) would cancel the
// bus allow at run time; the launch refuses the profile and quotes the deny.
// A deny before the allow is overridden by it, and a deny of another operation
// is not an outbound deny. It returns "" when there is none.
func sbplBusPortDenyProblem(code string) string {
	use := strings.LastIndex(code, `"`+sandboxBusPortParam+`"`)
	if use < 0 {
		return ""
	}
	rest := code[use:]
	for _, loc := range sbplNetworkDenyRE.FindAllStringIndex(rest, -1) {
		form := sbplFormAt(rest, loc[0])
		if sbplDenyPortRE.FindString(form) == form {
			continue
		}
		return strings.Join(strings.Fields(form), " ")
	}
	return ""
}

// sbplNetworkDenyRE finds the start of a deny of outbound network: the
// operations network-outbound and network*, followed by a space, a form or the
// end of the deny. sandbox-exec ends a symbol at a parenthesis, so no space is
// needed before a filter (measured in scratch).
var sbplNetworkDenyRE = regexp.MustCompile(`\(\s*deny\s+network(?:-outbound|\*)(?:[\s()])`)

// sbplFormAt returns the balanced parenthesised form that starts at code[i].
func sbplFormAt(code string, i int) string {
	depth := 0
	inString := false
	for j := i; j < len(code); j++ {
		c := code[j]
		switch {
		case inString:
			switch c {
			case '\\':
				j++
			case '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return code[i : j+1]
			}
		}
	}
	return code[i:]
}

// openPrivateDir opens path as a directory without following a link at its last
// element, so a link swapped in after the directory was made is refused and
// never reaches a chmod through the path.
func openPrivateDir(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
}

// sandboxPlan is what site 2 staged for one launch.
type sandboxPlan struct {
	launch   sandboxLaunch
	copyPath string
	sha      string
	// code is the staged copy with its comments removed: the bytes sandbox-exec
	// reads decide which optional parameters the launch fills.
	code string
	// tccOnly marks the default deny of the privacy folders, staged for a role
	// that names no profile of its own. It is not containment, so it is never
	// handed to an adapter as the profile in force.
	tccOnly bool
	// scoped marks a plan that carries the write block. env is what the block
	// needs set, and writable the folders a temporary directory may lie in.
	scoped   bool
	env      map[string]string
	writable []string
	// homeUnchanged says whether the home the block names is still the one
	// that was prepared. Asked as the last act before the launch.
	homeUnchanged func() bool
}

// roleOf finds the role a session belongs to.
func (m *Manager) roleOf(sess *api.Session) (api.Role, bool) {
	if m.roleReader != nil {
		return m.roleReader(sess)
	}
	team, err := m.store.GetTeam(sess.Workspace + "/" + sess.Team)
	if err != nil {
		return api.Role{}, false
	}
	for _, r := range team.Roles {
		if r.Name == sess.Role {
			return r, true
		}
	}
	return api.Role{}, false
}

func (m *Manager) sandboxExecPath() string {
	if m.SandboxExec != "" {
		return m.SandboxExec
	}
	return defaultSandboxExec
}

func (m *Manager) goos() string {
	if m.GOOS != "" {
		return m.GOOS
	}
	return stdruntime.GOOS
}

// sandboxDir is marvel's own directory for the per-launch profile copies.
func (m *Manager) sandboxDir() (string, error) {
	if m.SandboxDir != "" {
		return m.SandboxDir, nil
	}
	layout, err := paths.Default()
	if err != nil {
		return "", err
	}
	return filepath.Join(layout.RunDir(), "sandbox"), nil
}

// roleNamesSandbox reports whether sess's role names a sandbox profile. Create
// asks it once, at site 1, and keeps the answer for unwrappedProfiledLaunch: a
// seat that was profiled when it was checked is never started from a plan that
// carries no sandbox.
func (m *Manager) roleNamesSandbox(sess *api.Session) bool {
	role, ok := m.roleOf(sess)
	return ok && (role.SandboxProfile != "" || role.WritePaths != nil)
}

// unwrappedProfiledLaunch is the fail-closed check after planLaunch. A seat
// that was profiled at site 1 must reach the wrap with a staged sandbox, or
// leave planLaunch with its own failure; a plan with neither is the bare
// command, which planLaunch returns when its team, role or workspace lookup
// misses, and when its role read and resolveSandbox's read disagree about the
// profile. It returns the refusal for such a plan, and nil for every other.
func (m *Manager) unwrappedProfiledLaunch(sess *api.Session, profiled bool, plan launchPlan) *sandboxFailure {
	if !profiled || plan.sandbox != nil || plan.sandboxFail != nil {
		return nil
	}
	return &sandboxFailure{
		reason: RefusalSandboxChanged,
		msg: fmt.Sprintf("not started: %s/%s was to start under a sandbox when it was checked, and the planned launch carries none (its team, role or workspace changed before the launch was planned); nothing is started unsandboxed",
			sess.Team, sess.Role),
	}
}

// resolveSandbox runs every check for a profiled role and records nothing. It
// returns nil, nil for a role with no profile.
func (m *Manager) resolveSandbox(sess *api.Session) (*sandboxLaunch, *sandboxFailure) {
	role, ok := m.roleOf(sess)
	if !ok || role.SandboxProfile == "" {
		return nil, nil
	}
	fail := func(reason, format string, a ...any) (*sandboxLaunch, *sandboxFailure) {
		return nil, &sandboxFailure{reason: reason, msg: fmt.Sprintf("not started: %s/%s names a sandbox profile and %s; nothing is started without it", sess.Team, sess.Role, fmt.Sprintf(format, a...))}
	}

	if g := m.goos(); g != "darwin" {
		return fail(RefusalSandboxHost, "this host is %s, and a sandbox-exec profile runs on darwin only (remove sandbox_profile from the role)", g)
	}
	exe := m.sandboxExecPath()
	if info, err := os.Stat(exe); err != nil || !info.Mode().IsRegular() {
		return fail(RefusalSandboxHost, "%s is not present", exe)
	}

	profile := role.SandboxProfile
	if !api.ValidSandboxProfile(profile) {
		return fail(RefusalSandboxProfile, "sandbox_profile is not a clean absolute path")
	}
	info, err := os.Stat(profile)
	if err != nil || !info.Mode().IsRegular() {
		return fail(RefusalSandboxProfile, "its profile is not a regular file at the path the role names")
	}
	f, err := os.Open(profile)
	if err != nil {
		return fail(RefusalSandboxProfile, "its profile is not readable")
	}
	profileText, err := io.ReadAll(io.LimitReader(f, maxSandboxProfileBytes+1))
	_ = f.Close()
	if err != nil {
		return fail(RefusalSandboxProfile, "its profile is not readable")
	}

	var explicit api.Placement
	if ws, err := m.store.GetWorkspace(sess.Workspace); err == nil {
		explicit = ws.Placement
	}
	placement, err := api.ResolvePlacement(explicit, m.adapters.RecommendedPlacement(sess.Runtime.Name))
	if err != nil {
		return fail(RefusalSandboxContainer, "its placement does not resolve: %v", err)
	}
	if placement == api.PlacementContainer {
		return fail(RefusalSandboxContainer, "its placement is also container; whether the two layers stack is not settled, so both together are refused (set placement = \"localhost\" or drop the profile)")
	}

	raw := sess.Runtime.Command
	if raw == "" {
		raw = sess.Runtime.Name
	}
	if issue := shapeIssue(sess.Runtime.Command, false); issue != "" && sess.Runtime.Command != "" {
		return fail(RefusalSandboxShape, "the role's command holds %s, so the profile cannot be put in front of one simple command", issue)
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return fail(RefusalSandboxHarness, "the role names no harness command")
	}
	harness, err := m.resolveBinary(fields[0])
	if err != nil {
		return fail(RefusalSandboxHarness, "the harness binary %q cannot be resolved: %v", fields[0], err)
	}
	self, err := sandboxExecutable()
	if err != nil {
		return fail(RefusalSandboxHarness, "the marvel binary was not found: %v", err)
	}
	marvelBin, err := filepath.EvalSymlinks(self)
	if err != nil || !filepath.IsAbs(marvelBin) {
		return fail(RefusalSandboxHarness, "the marvel binary cannot be resolved")
	}
	launch := &sandboxLaunch{profile: profile, harnessBin: harness, marvelBin: marvelBin}
	director := m.gooseDirectorCommand(sess)
	if director != "" && !sbplExecAllows(profileText, sandboxShimParam) {
		return fail(RefusalSandboxHarness, "it has no allow of process-exec that names %[1]s in the form marvel reads, so the program in runtime.goose.director_command could not run and the seat would be off the bus. Add the line (allow process-exec (literal (param \"%[1]s\"))), with the operation straight after allow and the parameter written in the rule", sandboxShimParam)
	}
	if sbplNames(sbplCode(profileText), sandboxShimParam) {
		word := shimWord(director)
		shim, err := m.resolveBinary(word)
		if err != nil {
			return fail(RefusalSandboxHarness, "its profile names %s and %s cannot be resolved: %v", sandboxShimParam, word, err)
		}
		launch.shimBin = shim
	}
	return launch, nil
}

// gooseDirectorCommand is the role's runtime.goose.director_command when the
// seat runs goose, and empty otherwise.
func (m *Manager) gooseDirectorCommand(sess *api.Session) string {
	if sess.Runtime.Goose == nil || m.adapters.Resolve(sess.Runtime.Name).Name() != "goose" {
		return ""
	}
	return sess.Runtime.Goose.DirectorCommand
}

// shimWord is what the DIRECTOR_MCP_BIN parameter is filled from: a goose
// seat's own director command, else director-mcp on PATH.
func shimWord(director string) string {
	if director != "" {
		return director
	}
	return sandboxShimCommand
}

// resolveBinary turns a command word into the absolute, symlink-free path of an
// executable regular file, as the profile's exec rule matches the resolved file.
func (m *Manager) resolveBinary(word string) (string, error) {
	path := word
	if !strings.Contains(word, "/") {
		found, err := m.lookPath()(word)
		if err != nil {
			return "", errors.New("not found on PATH")
		}
		path = found
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("not an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", errors.New("does not resolve")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("not an executable regular file")
	}
	return resolved, nil
}

// checkSandbox is site 1: the checks, and the refusal record, before the session
// record exists. A role with no profile, or one whose cause is fixed, clears its
// standing record.
func (m *Manager) checkSandbox(sess *api.Session) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + sandboxRefusalSuffix
	_, fail := m.resolveSandbox(sess)
	if fail == nil {
		// A scoped role's standing refusal ends when a launch gets through,
		// not here: this check does not look at write_paths.
		if role, ok := m.roleOf(sess); ok && role.WritePaths != nil {
			return nil
		}
		m.refusedMu.Lock()
		delete(m.refused, key)
		m.refusedMu.Unlock()
		return nil
	}
	return m.refuseSandbox(sess, fail)
}

// refuseSandbox records the refusal and returns the error that ends the spawn.
func (m *Manager) refuseSandbox(sess *api.Session, f *sandboxFailure) error {
	key := sess.Workspace + "/" + sess.Team + "/" + sess.Role + sandboxRefusalSuffix
	m.refusedMu.Lock()
	m.noteRefusal(sess, key, f.reason, events.KindSessionSandboxRefused, "", f.msg)
	m.refusedMu.Unlock()
	return fmt.Errorf("refuse to start session %s: %s: %s: %w", sess.Key(), f.reason, f.msg, ErrPlacementRefused)
}

// stageSandboxProfile is site 2's copy: the profile is read once, written to a
// marvel-owned per-launch file, and read back, and the hash is of the file
// sandbox-exec will read.
func (m *Manager) stageSandboxProfile(sess *api.Session, l *sandboxLaunch) (*sandboxPlan, *sandboxFailure) {
	f := func(format string, a ...any) *sandboxFailure {
		return &sandboxFailure{reason: RefusalSandboxProfile, msg: fmt.Sprintf("not started: %s/%s: the profile cannot be staged for this launch: %s; nothing is started without it", sess.Team, sess.Role, fmt.Sprintf(format, a...))}
	}
	src, err := os.ReadFile(l.profile)
	if err != nil {
		return nil, f("read: %v", err)
	}
	if len(src) == 0 || len(src) > maxSandboxProfileBytes {
		return nil, f("its size is outside 1 byte to %d bytes", maxSandboxProfileBytes)
	}
	// The default deny of the privacy folders goes last, so a rule of the role's
	// own cannot allow a folder back (docs/design/seat-tcc-deny.md).
	// A scoped role's blocks are added later, after the harness home is made.
	if role, ok := m.roleOf(sess); ok && role.WritePaths == nil && m.tccApplies(role) {
		block, berr := m.tccBlock(sess)
		if berr != nil {
			return nil, f("the privacy-folder deny: %v", berr)
		}
		src = append(append(src, '\n'), block...)
	}
	plan, fail := m.writeSandboxCopy(sess, src, f)
	if plan != nil {
		plan.launch = *l
	}
	return plan, fail
}

// writeSandboxCopy writes src to a marvel-owned per-launch file, reads it back
// and hashes what sandbox-exec will read.
func (m *Manager) writeSandboxCopy(sess *api.Session, src []byte, f func(string, ...any) *sandboxFailure) (*sandboxPlan, *sandboxFailure) {
	dir, err := m.sandboxDir()
	if err != nil {
		return nil, f("no directory: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, f("directory: %v", err)
	}
	base := strings.ReplaceAll(sess.Key(), "/", "-")
	name := base + "-" + strconv.FormatInt(m.now().UnixNano(), 36) + ".sb"
	copyPath := filepath.Join(dir, name)
	if strings.ContainsAny(copyPath, " \t\r\n") {
		return nil, f("marvel's profile directory path holds whitespace")
	}
	out, err := os.OpenFile(copyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, f("create: %v", err)
	}
	_, werr := out.Write(src)
	cerr := out.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(copyPath)
		return nil, f("write")
	}
	back, err := os.ReadFile(copyPath)
	if err != nil {
		_ = os.Remove(copyPath)
		return nil, f("read back: %v", err)
	}
	sum := sha256.Sum256(back)
	// An older launch's copy of the same session is done with.
	if old, err := filepath.Glob(filepath.Join(dir, base+"-*.sb")); err == nil {
		for _, p := range old {
			if p != copyPath {
				_ = os.Remove(p)
			}
		}
	}
	return &sandboxPlan{copyPath: copyPath, sha: hex.EncodeToString(sum[:]), code: sbplCode(back)}, nil
}

// wrapInSandbox is the counterpart of wrapInContainer: it prefixes the planned
// command with sandbox-exec, the staged copy and the fixed -D set. Every branch
// of the plan is wrapped, so no fallback starts a profiled seat unsandboxed. The
// environment stays the pane's own.
//
// A /bin/sh refusal stub (the goose adapter's, when marvel's own binary cannot be
// found) is unreachable under a profile: resolveSandbox refuses a missing marvel
// binary first. If it were ever reached, the sandbox would kill the stub before
// it prints its reason or exits 78, which is why that check must come first.
func (m *Manager) wrapInSandbox(sess *api.Session, plan *launchPlan) *sandboxFailure {
	sb := plan.sandbox
	if sb.tccOnly {
		m.wrapTCCOnly(sess, plan)
		return nil
	}
	if sb.scoped && sb.launch.profile == "" {
		if issue := shapeIssue(plan.command, true); issue != "" {
			return scopeFailure(sess, "the launch command holds "+issue)
		}
		plan.command = closeDescriptors + shellQuote(m.sandboxExecPath()) + " -f " + shellQuote(sb.copyPath) + " " + plan.command
		return nil
	}
	f := func(reason, format string, a ...any) *sandboxFailure {
		return &sandboxFailure{reason: reason, msg: fmt.Sprintf("not started: %s/%s names a sandbox profile and %s; nothing is started without it", sess.Team, sess.Role, fmt.Sprintf(format, a...))}
	}
	if issue := shapeIssue(plan.command, true); issue != "" {
		return f(RefusalSandboxShape, "its launch command holds %s, so the profile cannot be put in front of one simple command", issue)
	}
	realHome, err := m.realHome()
	if err != nil || !filepath.IsAbs(realHome) {
		return f(RefusalSandboxHarness, "the home of the user marvel runs as is not known")
	}
	home, work := sandboxSessionDir(sess, realHome), sess.WorkDir
	if !filepath.IsAbs(home) || !filepath.IsAbs(work) {
		return f(RefusalSandboxHarness, "the seat's harness home or directory is not an absolute path, and the profile's write rule cannot be stated for it")
	}
	for _, tree := range []string{home, work} {
		if within(sb.copyPath, tree) {
			return f(RefusalSandboxProfile, "marvel's own profile directory sits inside a tree the seat may write (%s)", tree)
		}
	}
	params := map[string]string{
		"SESSION_DIR": home,
		"WORKDIR":     work,
		"MARVEL_BIN":  sb.launch.marvelBin,
		"HARNESS_BIN": sb.launch.harnessBin,
		"REALHOME":    realHome,
	}
	if sbplNames(sb.code, sandboxShimParam) {
		shim := sb.launch.shimBin
		if shim == "" {
			var err error
			word := shimWord(m.gooseDirectorCommand(sess))
			if shim, err = m.resolveBinary(word); err != nil {
				return f(RefusalSandboxHarness, "its profile names %s and %s cannot be resolved: %v", sandboxShimParam, word, err)
			}
		}
		if sess.HarnessHome == "" {
			return f(RefusalSandboxHarness, "its profile names %s and the seat has no private harness home to keep the shim's state in", sandboxShimParam)
		}
		params[sandboxShimParam] = shim
		state := filepath.Join(home, sandboxStateDir)
		if err := os.MkdirAll(state, 0o700); err != nil {
			return f(RefusalSandboxHarness, "the shim's state directory cannot be made: %v", err)
		}
		dir, err := openPrivateDir(state)
		if err != nil {
			return f(RefusalSandboxHarness, "the shim's state directory is not a directory of its own (a link is refused): %v", err)
		}
		cerr := dir.Chmod(0o700)
		_ = dir.Close()
		if cerr != nil {
			return f(RefusalSandboxHarness, "the shim's state directory cannot be made private: %v", cerr)
		}
		if plan.env == nil {
			plan.env = map[string]string{}
		}
		plan.env[sandboxStateEnv] = state
	}
	if sbplNames(sb.code, sandboxBusPortParam) {
		if deny := sbplBusPortDenyProblem(sb.code); deny != "" {
			return f(RefusalSandboxHarness, "its profile names %s and holds a network deny after it that the launch cannot read as one localhost port, which would cancel the bus rule (write it as (deny network-outbound (remote ip \"localhost:N\"))): %s", sandboxBusPortParam, deny)
		}
		port, err := loopbackPort(plan.env["NATS_URL"], sbplDeniedPorts(sb.code))
		if err != nil {
			return f(RefusalSandboxHarness, "its profile names %s and NATS_URL %v", sandboxBusPortParam, err)
		}
		params[sandboxBusPortParam] = port
	}
	if sbplNames(sb.code, sandboxBusPassParam) {
		pass, err := m.busPassFile(plan.env["DIRECTOR_NATS_PASS_FILE"])
		if err != nil {
			return f(RefusalSandboxHarness, "its profile names %s and the bus password file %v", sandboxBusPassParam, err)
		}
		params[sandboxBusPassParam] = pass
	}
	names := make([]string, 0, len(params))
	for k := range params {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(shellQuote(m.sandboxExecPath()) + " -f " + shellQuote(sb.copyPath))
	for _, k := range names {
		b.WriteString(" -D " + shellQuote(k+"="+params[k]))
	}
	plan.command = b.String() + " " + plan.command
	if sb.scoped {
		plan.command = closeDescriptors + plan.command
	}
	return nil
}

// sandboxSessionDir is the directory the profile's SESSION_DIR names: the seat's
// private harness home when marvel made one (codex, goose and opencode), and
// otherwise the config directory claude keeps its state in. A claude seat has
// no private home; that directory is CLAUDE_CONFIG_DIR when the role sets it,
// and ~/.claude of the user marvel runs as when it does not. Stating the write
// rule for it, and not refusing the launch for want of a home, is what lets a
// claude seat run under a role profile. A non-absolute result is left as it is,
// so wrapInSandbox still refuses it.
//
// The directory is not everything claude writes. With CLAUDE_CONFIG_DIR unset,
// claude also keeps ~/.claude.json in the home directory, outside SESSION_DIR,
// and this rule does not cover it; a profile that must let the seat write that
// file grants it itself, through the REALHOME parameter every launch carries.
// A limit: CLAUDE_CONFIG_DIR is read from the role's Runtime.Env only, so a
// value a launch wrapper sets for itself is not seen.
func sandboxSessionDir(sess *api.Session, realHome string) string {
	if sess.HarnessHome != "" {
		return sess.HarnessHome
	}
	if sess.Runtime.Name != "claude" {
		return ""
	}
	if dir := sess.Runtime.Env["CLAUDE_CONFIG_DIR"]; dir != "" {
		return filepath.Clean(dir)
	}
	return filepath.Join(realHome, ".claude")
}

// loopbackPort returns the port of a NATS URL that names this host by a loopback
// address, and an error for anything else, so the profile never opens a port on
// another machine.
func loopbackPort(raw string, denied []int) (string, error) {
	if raw == "" {
		return "", errors.New("is not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("is not a URL")
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		return "", errors.New("does not name a loopback host")
	}
	n, err := strconv.Atoi(u.Port())
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("does not carry a port from 1 to 65535")
	}
	if slices.Contains(denied, n) {
		return "", fmt.Errorf("names port %d, which the profile denies for another local service (the last matching rule wins, so the bus allow would be cancelled)", n)
	}
	return strconv.Itoa(n), nil
}

// busPassFile returns the resolved path of the seat's bus password file when it
// is an absolute, clean path to a regular file (not a link) inside the private
// token directory marvel wrote it to, and an error otherwise.
func (m *Manager) busPassFile(path string) (string, error) {
	switch {
	case path == "":
		return "", errors.New("is not set")
	case !filepath.IsAbs(path) || filepath.Clean(path) != path:
		return "", errors.New("is not an absolute, clean path")
	case m.secretsDir() == "":
		return "", errors.New("has no token directory to be inside")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("is not a regular file")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", errors.New("does not resolve")
	}
	tokens, err := filepath.EvalSymlinks(m.secretsDir())
	if err != nil || !within(real, tokens) {
		return "", errors.New("is not inside the token directory")
	}
	return real, nil
}

func (m *Manager) realHome() (string, error) {
	if m.RealHome != "" {
		return m.RealHome, nil
	}
	return currentHome()
}

// within reports whether path is dir or lies under it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

var assignmentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// shapeIssue reports why text is not one simple command with at most trailing
// redirections, in a few words, or "" when it is. It is the one check behind both
// refusals of the "sandbox shape" reason: the raw Runtime.Command at site 1
// (quotes false: a quote or a backslash is itself the issue), and the planned
// command in wrapInSandbox (quotes true: the adapters quote with single quotes
// only, so a single-quoted span may hold anything and `\'` may sit between two
// spans). Redirections (< and >) are allowed, since the prefix goes in front of
// them. Outside single quotes, a shell operator, a substitution, a double quote,
// any other backslash, a newline, a comment or a leading VAR= is an issue.
func shapeIssue(text string, quotes bool) string {
	if strings.TrimSpace(text) == "" {
		return "no command"
	}
	inSingle := false
	wordStart := true
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '\'':
			if !quotes {
				return "a quote"
			}
			inSingle = true
		case '\\':
			if !quotes || i+1 >= len(text) || text[i+1] != '\'' {
				return "a backslash"
			}
			i++
		case '"':
			return "a double quote"
		case ';', '&', '|', '(', ')', '`', '$':
			return "the shell character " + strconv.Quote(string(c))
		case '\n', '\r':
			return "a line break"
		case '#':
			if wordStart {
				return "a comment"
			}
		}
		wordStart = c == ' ' || c == '\t'
	}
	if inSingle {
		return "an unterminated quote"
	}
	if assignmentRE.MatchString(strings.TrimSpace(text)) {
		return "a leading variable assignment"
	}
	return ""
}

// The fixed suffix session.created carries for a profiled launch. One function
// builds it and one parses it back, so the text is a record and not prose.
const sandboxEventPrefix = "; sandbox profile "

// sandboxEventSuffix is `; sandbox profile <copy path> sha256 <64 hex>`.
func sandboxEventSuffix(copyPath, sha string) string {
	return sandboxEventPrefix + copyPath + " sha256 " + sha
}

var sandboxEventRE = regexp.MustCompile(`; sandbox profile (/\S+) sha256 ([0-9a-f]{64})$`)

// ParseSandboxEventSuffix reads the suffix back from a session.created message.
func ParseSandboxEventSuffix(msg string) (copyPath, sha string, ok bool) {
	mm := sandboxEventRE.FindStringSubmatch(msg)
	if mm == nil {
		return "", "", false
	}
	return mm[1], mm[2], true
}

// sandboxKey says which key of a role calls for a sandbox.
func sandboxKey(r api.Role) string {
	if r.SandboxProfile != "" {
		return "names a sandbox profile"
	}
	return "sets write_paths"
}
