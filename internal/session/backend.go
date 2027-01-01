package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/runtime"
)

// The Layer A interim attach (design-backend-swaps.md, BT3): marvel writes a
// per-session Claude Code settings overlay and stamps its path into the pane
// environment as MARVEL_BACKEND_SETTINGS. cast-launch.sh, which owns the claude
// argv on the offline-wrapper path, passes it as `claude --settings`. A plain
// env value is a silent no-op against a settings.json that already selects a
// backend; --settings is the attach that reliably wins (measurement M2).

// MarvelBackendSettingsEnv is the env var carrying the overlay path to the
// launcher. cast-launch.sh reads it and adds --settings when it is set.
const MarvelBackendSettingsEnv = "MARVEL_BACKEND_SETTINGS"

// Reserved role-env keys the overlay writer lifts OUT of the pane environment
// and INTO the settings file as top-level pointers, rather than passing them as
// process env (they are Claude Code settings keys, not env vars). Their values
// are helper-script PATHS whose stdout is the secret, never a literal bearer.
const (
	backendAPIKeyHelperKey   = "MARVEL_BACKEND_API_KEY_HELPER"
	backendAWSCredExportKey  = "MARVEL_BACKEND_AWS_CREDENTIAL_EXPORT"
	backendAWSAuthRefreshKey = "MARVEL_BACKEND_AWS_AUTH_REFRESH"
)

// backendWorkspaceIDKey is the non-secret Platform-on-AWS workspace id an
// anthropic-aws role declares in its env; the builder also emits it into the
// overlay, so declaring it once here is enough.
const backendWorkspaceIDKey = "ANTHROPIC_AWS_WORKSPACE_ID"

// backendReserved reports whether a role-env key is lifted to a settings
// pointer rather than carried as a pane env var.
func backendReserved(k string) bool {
	return k == backendAPIKeyHelperKey || k == backendAWSCredExportKey || k == backendAWSAuthRefreshKey
}

// backendOverlayEnabled reports whether a session's declared backend warrants a
// Layer A overlay. An empty or "default" backend does not: it accepts the
// ambient environment, which is exactly what the shakedown's mode-6 default
// case exercises. Every other mode (including subscription, which must pin
// competitors OFF) gets one.
func backendOverlayEnabled(backend string) bool {
	return api.BackendOverlayWarranted(api.Backend(backend))
}

// backendOverlayPath is the deterministic overlay file for a session, so the
// writer and the sweep agree without storing the path on the session.
func (m *Manager) backendOverlayPath(sessionKey string) string {
	name := strings.ReplaceAll(sessionKey, "/", "-") + ".json"
	return filepath.Join(m.BackendOverlayDir, name)
}

// backendOverlayFor gathers the non-secret overlay inputs a role declared. It
// is the single place that reads the reserved keys out of the role env, so the
// overlay writer and the credential-source classifier cannot drift apart on
// what a role actually asked for.
func backendOverlayFor(sess *api.Session) api.BackendOverlay {
	return api.BackendOverlay{
		Mode:                api.Backend(sess.Runtime.Backend),
		WorkspaceID:         sess.Runtime.Env[backendWorkspaceIDKey],
		APIKeyHelper:        sess.Runtime.Env[backendAPIKeyHelperKey],
		AWSCredentialExport: sess.Runtime.Env[backendAWSCredExportKey],
		AWSAuthRefresh:      sess.Runtime.Env[backendAWSAuthRefreshKey],
		Extra:               backendExtraEnv(sess.Runtime.Env),
	}
}

// applyBackendOverlay builds and writes the per-session backend overlay for a
// session whose role declared a non-default backend, stamps its path into
// plan.env, and returns the overlay's env block for the caller to classify the
// effective backend through (Layer A wins over the pane env). A nil env block
// and a nil error mean no overlay was warranted (default/undeclared backend).
// A build or write error is returned so the caller can fail the launch loudly
// rather than run on the wrong backend (the finding-166 shape; BT5 extends the
// gate with the credential and STS checks).
func (m *Manager) applyBackendOverlay(sess *api.Session, plan *launchPlan) (map[string]string, error) {
	if !backendOverlayEnabled(sess.Runtime.Backend) {
		return nil, nil
	}
	if m.containerSeat(sess) {
		return nil, fmt.Errorf("backend %s: a seat in a container placement cannot read the settings file that selects it; remove the backend or the container placement", sess.Runtime.Backend)
	}
	settings, err := m.launchOverlay(sess, plan)
	if err != nil {
		return nil, err
	}
	m.logMovedBackend(sess, plan.accountName, settings)
	path := m.backendOverlayPath(sess.Key())
	if m.BackendOverlayDir != "" {
		if why := m.requirePrivateDir(m.BackendOverlayDir); why != "" {
			return nil, &privateDirError{dir: m.BackendOverlayDir, why: why}
		}
	}
	passed, err := m.passedSettings(sess, plan.command)
	if err != nil {
		return nil, err
	}
	if _, err := writeProjectionFile(path, settings); err != nil {
		return nil, fmt.Errorf("write backend overlay %s: %w", path, err)
	}
	if passed != "" {
		if err := layOverFile(passed, settings); err != nil {
			return nil, fmt.Errorf("write backend into %s: %w", passed, err)
		}
	}
	if plan.env == nil {
		plan.env = map[string]string{}
	}
	plan.env[MarvelBackendSettingsEnv] = path
	// Record it on the session as well as in the pane env. Both the sweep
	// and the verification read it back: the file this session was actually
	// launched with is the one to remove and the one to classify, even if
	// BackendOverlayDir has moved since (design R5).
	sess.BackendOverlayPath = path
	if passed != "" {
		// The file the harness was given is the one to verify against.
		sess.BackendOverlayPath = passed
	}

	// Return the env block the harness will actually see through --settings, so
	// the caller classifies the effective backend, not the pane env alone.
	if raw, ok := settings["env"].(map[string]string); ok {
		return raw, nil
	}
	return nil, nil
}

// runsShellCommand reports whether words run a shell with -c, alone or joined
// with other flags, by name or by path.
func runsShellCommand(words []string) bool {
	shell := false
	for _, word := range words {
		word = strings.Trim(word, `'"`)
		switch filepath.Base(word) {
		case "sh", "bash", "zsh", "dash", "ash", "ksh", "fish", "csh", "tcsh":
			shell = true
			continue
		}
		if shell && strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "--") && strings.Contains(word, "c") {
			return true
		}
	}
	return false
}

// dashesAfterClaude reports whether words, a command's then its args, hold a
// bare -- with no claude after it. A launcher's -- before claude passes.
func dashesAfterClaude(words []string) bool {
	claudeLater := false
	for i := len(words) - 1; i >= 0; i-- {
		switch word := strings.Trim(words[i], `'"`); {
		case filepath.Base(word) == "claude":
			claudeLater = true
		case word == "--" && !claudeLater:
			return true
		}
	}
	return false
}

// hasShellSyntax reports whether command holds shell syntax that would keep
// flags appended to it from reaching the program: an unquoted operator,
// redirect, line break or comment. Quoted text, variables and command
// substitutions are left alone.
func hasShellSyntax(command string) bool {
	var quote byte
	depth := 0
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == '\\' && quote != '\'':
			// As the last byte it escapes the space before the appended flags.
			if i == len(command)-1 {
				return true
			}
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '$' && i+1 < len(command) && command[i+1] == '(':
			depth++
			i++
		case depth > 0:
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
		case strings.IndexByte("|;&<>\n", c) >= 0:
			return true
		case c == '#' && (i == 0 || command[i-1] == ' ' || command[i-1] == '\t'):
			return true
		}
	}
	return false
}

// containerSeat reports whether the session is placed in a container, where the
// directories the settings files live in are not mounted.
func (m *Manager) containerSeat(sess *api.Session) bool {
	if m.store == nil || m.adapters == nil {
		return false
	}
	var explicit api.Placement
	if ws, err := m.store.GetWorkspace(sess.Workspace); err == nil {
		explicit = ws.Placement
	}
	placement, err := api.ResolvePlacement(explicit, m.adapters.RecommendedPlacement(sess.Runtime.Name))
	return err == nil && placement == api.PlacementContainer
}

// launchOverlay builds the overlay of a launch so that it agrees with the pane
// for every key a failover account set: the account's value is laid over the
// role's, and over the overlay's own pins, since the file outranks the pane.
func (m *Manager) launchOverlay(sess *api.Session, plan *launchPlan) (map[string]any, error) {
	account := map[string]string{}
	for k := range plan.account {
		// A key the account env was refused is not in the pane.
		if v, ok := plan.env[k]; ok {
			account[k] = v
		}
	}
	with := *sess
	with.Runtime.Env = map[string]string{}
	maps.Copy(with.Runtime.Env, sess.Runtime.Env)
	maps.Copy(with.Runtime.Env, account)
	settings, err := api.BuildBackendOverlay(backendOverlayFor(&with))
	if err != nil {
		return nil, err
	}
	if env, ok := settings["env"].(map[string]string); ok {
		// An account that selects a backend of its own replaces the role's
		// selector, or the file would select both.
		if selectsBackend(account) {
			for k := range env {
				if strings.HasPrefix(k, backendSelectorPrefix) {
					env[k] = "0"
				}
			}
		}
		for k, v := range account {
			if !backendReserved(k) {
				env[k] = v
			}
		}
	}
	return settings, nil
}

// backendSelectorPrefix starts every boolean backend selector Claude Code
// reads.
const backendSelectorPrefix = "CLAUDE_CODE_USE_"

// selectsBackend reports whether env turns a backend selector on.
func selectsBackend(env map[string]string) bool {
	for k, v := range env {
		if strings.HasPrefix(k, backendSelectorPrefix) && api.BackendFlagTruthy(v) {
			return true
		}
	}
	return false
}

// logMovedBackend says in one line that a failover account leaves the seat on
// another backend than its role declares. That is allowed, an account overrides
// a role, but not in silence. It names no value from the account env.
func (m *Manager) logMovedBackend(sess *api.Session, account string, settings map[string]any) {
	declared := api.Backend(sess.Runtime.Backend)
	resolved := api.ClassifySettingsBackend(settings)
	if account == "" || api.BackendMatches(declared, resolved) {
		return
	}
	log.Printf("session %s: declares backend %s, and with account %s it resolves to %s", sess.Key(), declared, account, resolved)
}

// layOverFile lays overlay over the settings file at path and writes it back.
func layOverFile(path string, overlay map[string]any) error {
	settings, err := readBackendOverlay(path)
	if err != nil {
		return err
	}
	if err := layOver(settings, overlay); err != nil {
		return err
	}
	_, err = writeProjectionFile(path, settings)
	return err
}

// passedSettings returns the settings file command hands the harness, which
// carries the backend (projectPolicy). It refuses a launch that would start
// without it: an adapter with no settings surface, a command that lacks the
// file, or a role that passes a --settings of its own, since the harness keeps
// one. A plan with no command starts nothing and returns "".
func (m *Manager) passedSettings(sess *api.Session, command string) (string, error) {
	if command == "" {
		return "", nil
	}
	if hasShellSyntax(sess.Runtime.Command) {
		return "", fmt.Errorf("backend %s: the role's command is shell text, which can take away the --settings marvel appends; run claude or forestage alone", sess.Runtime.Backend)
	}
	own := slices.Clone(sess.Runtime.Args)
	for _, word := range strings.Fields(sess.Runtime.Command) {
		own = append(own, strings.Trim(word, `'"`))
	}
	if (sess.Runtime.Name == "claude" || sess.Runtime.Name == "forestage") && slices.Contains(own, "eval") {
		return "", fmt.Errorf("backend %s: the role uses eval, which can run the harness without the --settings marvel appends; run claude or forestage directly", sess.Runtime.Backend)
	}
	if sess.Runtime.Name == "claude" && dashesAfterClaude(append(strings.Fields(sess.Runtime.Command), sess.Runtime.Args...)) {
		return "", fmt.Errorf("backend %s: the role's command or args hold a bare -- with no later word naming claude, so claude may read --settings as prompt text; remove it", sess.Runtime.Backend)
	}
	if runsShellCommand(append(strings.Fields(sess.Runtime.Command), sess.Runtime.Args...)) {
		return "", fmt.Errorf("backend %s: the role runs a shell with -c, which drops the --settings marvel appends; run claude or forestage directly", sess.Runtime.Backend)
	}
	for _, word := range own {
		if word == "--settings" || strings.HasPrefix(word, "--settings=") {
			return "", fmt.Errorf("backend %s: the role passes its own --settings, and the harness keeps one; remove it or drop the backend", sess.Runtime.Backend)
		}
	}
	target := m.adapters.Resolve(sess.Runtime.Name).ProjectionFor(&runtime.LaunchContext{Session: sess}, m.ProjectionDir)
	if !target.Supported || !strings.Contains(command, shellQuote("--settings")+" "+shellQuote(target.Path)) {
		return "", fmt.Errorf("backend %s: the %s launch cannot be handed the settings file that selects it", sess.Runtime.Backend, sess.Runtime.Name)
	}
	return target.Path, nil
}

// backendExtraEnv is the role's declared env minus the reserved settings-pointer
// keys, so operator passthrough (AWS_PROFILE, a service tier, an OTEL
// attribute) reaches the overlay.
//
// It no longer drops the keys the builder owns. Doing so filtered
// ANTHROPIC_API_KEY out before BuildBackendOverlay could refuse it, so the one
// bearer the design names first was the one key silently accepted while the
// AWS trio was refused. The builder now ignores selectors and refuses bearers
// itself, which is where that decision belongs.
func backendExtraEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range env {
		if backendReserved(k) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// backendClassifyLookup resolves a backend-selecting variable through the layers
// in the order Claude Code applies them: the --settings overlay env wins, then
// the constructed pane env, then marvel's own process environment (which the
// pane inherits). This is the effective environment the harness launches into,
// so it is what BackendResolved must be classified against.
func backendClassifyLookup(overlayEnv, planEnv map[string]string) func(string) string {
	base := backendEnvLookup(planEnv) // pane env, then marvel's process env
	return func(k string) string {
		if v, ok := overlayEnv[k]; ok {
			return v
		}
		return base(k)
	}
}

// VerifyBackend answers, for one session, which backend it is actually on and
// whether every layer agrees (BT7). It runs daemon-side because the overlay
// directory is the manager's own state: a CLI cannot recompute a path that
// MARVEL_BACKEND_OVERLAY_DIR may have moved, and guessing it would report a
// missing overlay that is merely somewhere else.
//
// macOS cannot read a sibling process's environ, so this verifies against
// artifacts marvel controls - the settings file it wrote and the intent/actual
// pair it recorded at spawn - rather than against the live pane.
func (m *Manager) VerifyBackend(sess api.Session) api.BackendVerification {
	in := api.BackendVerifyInput{
		Session:          sess.Key(),
		Intended:         sess.BackendIntended,
		Resolved:         sess.BackendResolved,
		CredentialSource: sess.BackendCredentialSource,
	}
	var readErr error
	// The recorded path wins over the computed one: it is what this session was
	// actually launched with (design R5). Falling back to the computed path
	// keeps sessions that predate the field verifiable.
	switch {
	case sess.BackendOverlayPath != "":
		in.OverlayPath = sess.BackendOverlayPath
	case m.BackendOverlayDir != "":
		in.OverlayPath = m.backendOverlayPath(sess.Key())
	}
	if in.OverlayPath != "" {
		settings, err := readBackendOverlay(in.OverlayPath)
		switch {
		case err == nil:
			in.OverlaySettings = settings
		case errors.Is(err, os.ErrNotExist):
			// Absent. VerifyBackend reports that only when the declared
			// backend warranted an overlay in the first place.
		default:
			readErr = err
		}
	}
	v := api.VerifyBackend(in)
	// A seat recorded with the overlay file, not a projected settings file, was
	// started before marvel passed the backend that way: marvel did not pass the
	// file itself then, and cannot show whether anything else did.
	if m.ProjectionDir != "" && api.BackendOverlayWarranted(in.Intended) &&
		sess.BackendOverlayPath != "" && !strings.HasSuffix(sess.BackendOverlayPath, ".settings.json") {
		v.Problems = append(v.Problems, "it cannot be shown for a seat started before marvel passed the backend this way that the harness was passed the file that selects this backend; restart the seat to be sure")
		v.OK = false
	}
	if readErr != nil {
		// An unreadable overlay is not a pass. The file is what the harness
		// launched with, so being unable to read it means the verdict cannot
		// be vouched for either way.
		v.Problems = append(v.Problems, fmt.Sprintf("cannot read backend overlay %s: %v", in.OverlayPath, readErr))
		v.OK = false
	}
	return v
}

// readBackendOverlay reads a written overlay back as the harness would see it.
// The env block returns as map[string]any here rather than the map[string]string
// the builder produced, which is why ClassifySettingsBackend accepts both.
func readBackendOverlay(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("parse backend overlay %s: %w", path, err)
	}
	// JSON null decodes without an error into a nil map, which cannot be merged
	// into.
	if settings == nil {
		return nil, fmt.Errorf("parse backend overlay %s: not a JSON object", path)
	}
	return settings, nil
}

// sweepBackendOverlay removes a session's overlay (design: ephemeral, swept
// with the session). Best-effort: a missing file is not an error, and a failure
// is logged rather than blocking teardown.
//
// It prefers the path recorded at spawn, for the reason the record exists: if
// MARVEL_BACKEND_OVERLAY_DIR moved between launch and delete, a recomputed path
// names a file that was never written, the ErrNotExist is swallowed by the
// best-effort contract, and the real overlay survives the session permanently.
// Read honoured the recorded path before delete did.
func (m *Manager) sweepBackendOverlay(sess api.Session) {
	// A definition launch's files go where the overlay goes.
	m.sweepLaunchFiles(sess.Key())
	paths := []string{sess.BackendOverlayPath}
	// The overlay itself, when the record names the projected file it was
	// merged into or nothing at all. Its path is not recorded then, so it is
	// computed from the current BackendOverlayDir: if that moved since the
	// launch, the old <session>.json stays behind.
	if m.BackendOverlayDir != "" && (sess.BackendOverlayPath == "" || strings.HasSuffix(sess.BackendOverlayPath, ".settings.json")) {
		paths = append(paths, m.backendOverlayPath(sess.Key()))
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("warning: sweep backend overlay %s: %v", path, err)
		}
	}
}
