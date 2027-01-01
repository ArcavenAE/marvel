package session

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/runtime"
)

// A recipe's pre-flight check is a program a library picks the arguments for,
// run by marvel outside any session's sandbox. The host says which programs may
// run (docs/design/companies.md, "Pre-flight checks").

// CheckHost is what a host says about pre-flight checks: the programs that may
// run and the longest limit a recipe may name. A LibraryHost that does not
// implement it allows none.
type CheckHost interface {
	Checks() ([]config.AllowedCheck, time.Duration, error)
}

const (
	preflightDefaultLimit = 30 * time.Second
	// preflightRetryStatus is the exit status by which a check says what it
	// needs was unreachable (EX_TEMPFAIL). Every other failing status holds.
	preflightRetryStatus = 75
	preflightPath        = "/usr/bin:/bin:/usr/sbin:/sbin"
	preflightShownMax    = 300
	preflightStopped     = "the pre-flight check was ended because marvel is stopping"
)

var (
	// preflightOwner is the user that owns a program or folder on a check's
	// path, which must be root or the daemon's. A test replaces it, to stand in
	// for another user's file.
	preflightOwner = func(_ string, fi fs.FileInfo) (int, bool) {
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return 0, false
		}
		return int(st.Uid), true
	}
	// preflightBeforeReap is told of a check's leader after it has exited and
	// before it is reaped. A test replaces it.
	preflightBeforeReap = func(int) {}
	// preflightStep is told when a check's environment and password file are
	// made ("written") and when its command has been run ("ran"). A test
	// replaces it.
	preflightStep = func(string) {}
)

// StopChecks ends every pre-flight check still running, so none outlives the
// daemon that holds its time limit, and starts no other.
func (m *Manager) StopChecks() {
	m.preflightCalled("stop")
	m.libraryMu.Lock()
	if !m.checksStopped {
		m.checksStopped = true
		close(m.checkStopLocked())
	}
	for _, c := range m.libraryChecks {
		m.dropPass(c.passed)
		c.passed = nil
	}
	m.libraryMu.Unlock()
	m.checksRunning.Wait()
}

// checkStopLocked is the channel StopChecks closes. The caller holds libraryMu.
func (m *Manager) checkStopLocked() chan struct{} {
	if m.checkStop == nil {
		m.checkStop = make(chan struct{})
	}
	return m.checkStop
}

// ExpirePasses drops every passing check nobody used within libraryPassFresh,
// with the password file written for it. It reads the manager's clock; the
// reconcile loop calls it. A pass a launch has taken is no longer here.
func (m *Manager) ExpirePasses() {
	m.preflightCalled("expire")
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	for _, c := range m.libraryChecks {
		if !c.running && c.passed != nil && c.passed.passFile != "" && m.now().Sub(c.passed.at) >= libraryPassFresh {
			m.dropPass(c.passed)
			c.passed = nil
		}
	}
}

func (m *Manager) preflightCalled(call string) {
	if m.PreflightHook != nil {
		m.PreflightHook(call)
	}
}

// dropPass removes the password file of a pass no launch will take. A launch
// that takes a pass takes its file with it, so nothing here can reach a live
// seat's.
func (m *Manager) dropPass(pass *passedCheck) {
	if pass == nil || pass.passFile == "" {
		return
	}
	m.removeFile(pass.session.Key(), pass.passFile)
	pass.passFile = ""
}

// preflightResult is how a check that did not pass is to be treated.
type preflightResult struct {
	why  string
	mend bool
}

// preflight runs the recipe's check for the session that asked. It writes the
// seat's password file first when the check is to have it, names it on the
// pass, and removes it unless the check passes.
func (m *Manager) preflight(c *libraryCheck, req libraryRequest, pass *passedCheck, checks []config.AllowedCheck, ceiling time.Duration) preflightResult {
	rec := pass.result.Recipe
	in := company.RenderInput{
		Workspace: req.session.Workspace, Team: req.session.Team, Role: req.session.Role, Session: req.session.Name,
		RecipeName: pass.role.Recipe, Recipe: rec,
		Company: pass.company.Ident, Entry: pass.result.Definition,
		Definition: pass.result.DefinitionText, Templates: pass.result.Templates,
		Params: pass.params, GlobalHolder: pass.holder, Env: m.Libraries,
	}
	// The same rendering the launch makes, so a check never runs for a start
	// that cannot happen.
	rendered, err := company.Render(in)
	if err != nil {
		return preflightResult{why: err.Error(), mend: localFault(err)}
	}
	argv, shown, err := company.PreflightCommand(in)
	if err != nil {
		return preflightResult{why: err.Error(), mend: localFault(err)}
	}
	// The refusals below name the program from shown, since argv carries values.
	// safeProgram's own errors name the file it resolved the listed path to.
	allowed, why := allowedCheck(checks, argv[0], shown[0])
	if why != "" {
		return preflightResult{why: why}
	}
	program, err := safeProgram(argv[0])
	if err != nil {
		return preflightResult{why: fmt.Sprintf("pre-flight program %s: %v", shown[0], err), mend: localFault(err)}
	}

	// Counted from before the password file is written until it is removed or
	// handed on with the pass, so a stop returns with none left. The library
	// reads above are not counted: a stop does not wait for them.
	if !m.countCheck() {
		return preflightResult{why: preflightStopped}
	}
	defer func() {
		if !pass.counted {
			m.dropPass(pass)
			m.checksRunning.Done()
		}
	}()

	extra := map[string]string{}
	maps.Copy(extra, rendered.Env)
	maps.Copy(extra, pass.role.Runtime.Env)
	env, passFile, withheld, err := m.preflightEnv(req, pass, allowed, extra)
	if err != nil {
		return preflightResult{why: fmt.Sprintf("prepare the pre-flight check: %v", err), mend: true}
	}
	pass.passFile = passFile
	preflightStep("written")

	limit := rec.Preflight.Timeout
	if limit == 0 {
		limit = preflightDefaultLimit
		if ceiling > 0 {
			limit = min(limit, ceiling)
		}
	}
	res := m.runPreflight(c, program, argv, env, limit)
	preflightStep("ran")
	if res.why == "" {
		pass.counted = true
		return res
	}
	if res.why == preflightStopped {
		return res
	}
	res.why += "; run it by hand: " + shownCommand(shown)
	if len(withheld) > 0 {
		res.why += "; not passed to it: " + strings.Join(withheld, ", ")
	}
	return res
}

// countCheck adds a check to those StopChecks waits for, unless a stop has
// begun. Both under one hold of the lock, so a stop cannot land between.
func (m *Manager) countCheck() bool {
	m.libraryMu.Lock()
	defer m.libraryMu.Unlock()
	if m.checksStopped {
		return false
	}
	m.checksRunning.Add(1)
	return true
}

// shownCommand is the command as the recipe writes it, quoted and cut.
func shownCommand(shown []string) string {
	words := make([]string, len(shown))
	for i, w := range shown {
		words[i] = w
		if w == "" || strings.ContainsFunc(w, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune(`'"\$;&|<>()*?`, r) }) {
			words[i] = strconv.QuoteToASCII(w)
		}
	}
	s := strings.Join(words, " ")
	if len(s) > preflightShownMax {
		s = s[:preflightShownMax] + "..."
	}
	return s
}

// loaderName reports a variable that loads code or moves a lookup.
func loaderName(name string) bool {
	switch name {
	case "PATH", "HOME", "SHELL", "IFS", "CDPATH", "ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS", "ZDOTDIR", "TMPDIR":
		return true
	}
	return slices.ContainsFunc([]string{"DYLD_", "LD_", "PYTHON", "PERL5", "RUBY", "NODE_", "GIT_", "XDG_"},
		func(p string) bool { return strings.HasPrefix(name, p) })
}

// allowedCheck finds program on the host's list, compared byte for byte. A list
// that names a loader variable anywhere allows nothing.
func allowedCheck(checks []config.AllowedCheck, program, shown string) (config.AllowedCheck, string) {
	for _, c := range checks {
		if i := slices.IndexFunc(c.Env, loaderName); i >= 0 {
			return config.AllowedCheck{}, fmt.Sprintf("the host's allowed checks name %q, which loads code or moves a lookup; no check runs", c.Env[i])
		}
	}
	for _, c := range checks {
		if c.Path == program && filepath.IsAbs(program) {
			return c, ""
		}
	}
	return config.AllowedCheck{}, fmt.Sprintf("pre-flight program %q is not on the host's list of allowed checks", shown)
}

// preflightLinksMax is how many links one program's path may lead through.
const preflightLinksMax = 40

// safeProgram follows path one part at a time, as the system does, and returns
// the file it leads to. It refuses a program another user could replace: every
// folder and link passed through, and the file, belong to root or the daemon's
// user, and none of the folders or the file is writable by everyone, a folder
// with the sticky bit aside. A group that can write is trusted: Homebrew's
// folders on a Mac are writable by the admin group.
func safeProgram(path string) (string, error) {
	owned := func(p string, fi fs.FileInfo) error {
		uid, ok := preflightOwner(p, fi)
		if !ok || (uid != 0 && uid != os.Getuid()) {
			return fmt.Errorf("%s is owned by neither root nor marvel's user", p)
		}
		return nil
	}
	folder := func(p string, fi fs.FileInfo) error {
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a folder", p)
		}
		if fi.Mode().Perm()&0o002 != 0 && fi.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("folder %s is writable by everyone", p)
		}
		return nil
	}
	const sep = string(filepath.Separator)
	at := sep
	fi, err := os.Lstat(at)
	if err != nil {
		return "", err
	}
	if err := errors.Join(folder(at, fi), owned(at, fi)); err != nil {
		return "", err
	}
	links := 0
	for rest := strings.Split(path, sep); len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			// at is a real folder, already checked, so its parent is too.
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, part)
		if fi, err = os.Lstat(next); err != nil {
			return "", err
		}
		if err := owned(next, fi); err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if links++; links > preflightLinksMax {
				return "", errors.New("it leads through too many links")
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(target) {
				at = sep
			}
			// A relative target starts from the real folder, and is not
			// cleaned first: ".." after a link is the target's parent.
			rest = append(strings.Split(target, sep), rest...)
			continue
		}
		if len(rest) > 0 {
			if err := folder(next, fi); err != nil {
				return "", err
			}
		}
		at = next
	}
	if fi, err = os.Lstat(at); err != nil {
		return "", err
	}
	switch {
	case !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0:
		return "", errors.New("it is not an executable file")
	case fi.Mode().Perm()&0o002 != 0:
		return "", errors.New("it is writable by everyone")
	}
	return at, nil
}

// withoutUserinfo removes a user and password from each address of a bus URL.
// An address still holding an "@" after that is left out whole: without a
// scheme its userinfo does not parse apart.
func withoutUserinfo(urls string) string {
	var out []string
	for _, raw := range strings.Split(urls, ",") {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
			u.User = nil
			if s := u.String(); !strings.Contains(s, "@") {
				out = append(out, s)
			}
		}
	}
	return strings.Join(out, ",")
}

// preflightEnv builds a check's environment from nothing: a fixed base, the
// session's names and bus settings as a launch builds them, and from the
// recipe and the role only the names the host lists for this program. withheld
// names what those set and was not passed.
func (m *Manager) preflightEnv(req libraryRequest, pass *passedCheck, allowed config.AllowedCheck, extra map[string]string) (env []string, passFile string, withheld []string, err error) {
	me, err := user.Current()
	if err != nil {
		return nil, "", nil, err
	}
	sess := req.session
	ws, err := m.store.GetWorkspace(sess.Workspace)
	if err != nil {
		return nil, "", nil, err
	}
	lctx := &runtime.LaunchContext{
		Session: &sess, Role: &pass.role, Team: &pass.team, Workspace: &ws, Cluster: m.SeatCluster,
	}
	var password string
	if m.Bus != nil {
		lctx.BusURL = m.Bus.URL()
		lctx.GlobalRole = m.Bus.GlobalRole(pass.role)
		if u, pw, ok := m.Bus.Credential(pass.team.Name, sess.Role); ok {
			lctx.BusUser, password = u, pw
		}
	}
	seat := runtime.SeatEnv(lctx)

	vars := map[string]string{"HOME": me.HomeDir, "USER": me.Username, "LOGNAME": me.Username, "PATH": preflightPath}
	marvels := []string{
		"MARVEL_SESSION", "MARVEL_TEAM", "MARVEL_ROLE", "MARVEL_WORKSPACE", "NATS_URL", "DIRECTOR_AGENT_ID",
		"DIRECTOR_TEAM", "DIRECTOR_WORKSPACE", "DIRECTOR_CLUSTER", "DIRECTOR_GLOBAL_ROLE", "DIRECTOR_NATS_USER",
	}
	for _, k := range marvels {
		if v, ok := seat[k]; ok {
			vars[k] = v
		}
	}
	if v, ok := vars["NATS_URL"]; ok && v != "" {
		// An empty address would send the check to director-mcp's default bus.
		if vars["NATS_URL"] = withoutUserinfo(v); vars["NATS_URL"] == "" {
			return nil, "", nil, errors.New("the bus address has no part that can be passed on without a password")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		switch {
		case slices.Contains(marvels, k):
		case !slices.Contains(allowed.Env, k) || checkSecretName(k) || loaderName(k):
			withheld = append(withheld, k)
		default:
			vars[k] = extra[k]
		}
	}
	// The seat's own password file, under a name picked here that the launch
	// then records and uses.
	if password != "" && m.TokenDir != "" {
		name, err := newSecretName()
		if err != nil {
			return nil, "", nil, err
		}
		if passFile, err = m.writeSecretFile(filepath.Join(m.TokenDir, name), true, password); err != nil {
			return nil, "", nil, err
		}
		vars[busPassFileEnv] = passFile
	}
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		env = append(env, k+"="+vars[k])
	}
	return env, passFile, withheld, nil
}

// checkSecretName reports a variable whose value is a secret, or whose name
// says it is, which no list passes. The password file's name comes from marvel
// only.
func checkSecretName(k string) bool {
	switch k {
	case busPassEnv, busPassFileEnv, "DIRECTOR_NATS_CREDS", "MARVEL_HEARTBEAT_TOKEN", "MARVEL_HEARTBEAT_TOKEN_FILE":
		return true
	}
	upper := strings.ToUpper(k)
	says := func(part string) bool { return strings.Contains(upper, part) }
	if slices.ContainsFunc([]string{"TOKEN", "PASSWORD", "PASSWD", "PASSPHRASE", "SECRET", "CREDENTIAL", "APIKEY"}, says) ||
		slices.ContainsFunc([]string{"_KEY", "_PASS", "_CREDS", "_PAT"}, func(end string) bool { return strings.HasSuffix(upper, end) }) {
		return true
	}
	return api.BackendBearerEnv(k)
}

// preflightKillSlow is how long a killed check may take to end before that is
// logged.
const preflightKillSlow = 5 * time.Second

// awaitExit waits for a check that was just killed. after is how long it may
// take before that is said. The wait itself has no limit.
func awaitExit(exited <-chan error, after time.Duration) error {
	slow := time.NewTimer(after)
	defer slow.Stop()
	select {
	case err := <-exited:
		return err
	case <-slow.C:
		log.Printf("session: pre-flight check: a killed check has not ended after %s; still waiting", after)
		return <-exited
	}
}

// runPreflight runs the check in its own process group with nothing to read and
// nowhere to print, and ends the group at the limit, at a stop, and again
// before the leader is reaped.
func (m *Manager) runPreflight(c *libraryCheck, program string, argv, env []string, limit time.Duration) preflightResult {
	m.libraryMu.Lock()
	if m.checksStopped {
		m.libraryMu.Unlock()
		return preflightResult{why: preflightStopped}
	}
	stop := m.checkStopLocked()
	// The check of the libraries has its own limit; the command's is added.
	c.limit = limit
	m.libraryMu.Unlock()

	// The file that was checked is the one run, under the name as written.
	cmd := exec.Command(program, argv[1:]...) //nolint:gosec // a program on the host's allowed list
	cmd.Args[0] = argv[0]
	cmd.Dir, cmd.Env = "/", env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	began := time.Now()
	if err := cmd.Start(); err != nil {
		return preflightResult{why: fmt.Sprintf("pre-flight check did not start: %v", err), mend: localFault(err)}
	}
	pid := cmd.Process.Pid
	killGroup := func() {
		if pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
	exited := make(chan error, 1)
	go func() { exited <- waitExited(pid) }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var timedOut, stopped bool
	var watch error
	select {
	case watch = <-exited:
	case <-timer.C:
		timedOut = true
		killGroup()
		watch = awaitExit(exited, preflightKillSlow)
	case <-stop:
		stopped = true
		killGroup()
		watch = awaitExit(exited, preflightKillSlow)
	}
	if watch != nil {
		log.Printf("session: pre-flight check: %v", watch)
	} else {
		preflightBeforeReap(pid)
	}
	killGroup()
	werr := cmd.Wait()
	took := time.Since(began).Round(100 * time.Millisecond)

	var ee *exec.ExitError
	switch {
	case stopped:
		return preflightResult{why: preflightStopped}
	case watch != nil:
		return preflightResult{why: "pre-flight check could not be watched", mend: true}
	case timedOut:
		return preflightResult{why: fmt.Sprintf("pre-flight check timed out after %s", took), mend: true}
	case werr == nil:
		return preflightResult{}
	case errors.As(werr, &ee) && ee.ExitCode() >= 0:
		return preflightResult{
			why:  fmt.Sprintf("pre-flight check exited %d after %s", ee.ExitCode(), took),
			mend: ee.ExitCode() == preflightRetryStatus,
		}
	case errors.As(werr, &ee):
		return preflightResult{why: fmt.Sprintf("pre-flight check was ended by a signal after %s", took), mend: true}
	}
	return preflightResult{why: "pre-flight check could not be waited for", mend: true}
}
