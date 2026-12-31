package api

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/arcavenae/marvel/internal/hostprobe"
	"gopkg.in/yaml.v3"
)

// canonicalPermissionModes is the set of values Claude Code's
// --permission-mode flag accepts. ManifestRole.Permissions is passed
// through verbatim as --permission-mode by the forestage/claude adapters,
// so a value outside this set silently produces a broken session — the
// harness rejects the flag and the pane exits immediately. Validation
// rejects out-of-set values at parse time instead.
//
// An empty Permissions string is valid and means "unset — use the adapter
// default"; only non-empty out-of-set values are errors. dangerous_permissions
// is an orthogonal boolean (it appends --dangerously-skip-permissions) and is
// intentionally NOT part of this set: the two combine freely. See aae-orc-6spa.
var canonicalPermissionModes = map[string]bool{
	"acceptEdits":       true,
	"auto":              true,
	"bypassPermissions": true,
	"default":           true,
	"dontAsk":           true,
	"plan":              true,
	// workspaceNetwork is mapped by the codex adapter alone; apply refuses it
	// on every other harness (see session.RolePermissionRefusal).
	"workspaceNetwork": true,
}

// permissionModeList returns the canonical permission modes sorted and
// comma-joined, for inclusion in validation error messages.
func permissionModeList() string {
	modes := make([]string, 0, len(canonicalPermissionModes))
	for m := range canonicalPermissionModes {
		modes = append(modes, m)
	}
	sort.Strings(modes)
	return strings.Join(modes, ", ")
}

// Manifest represents a manifest declaring desired state.
// Supports both YAML (default) and TOML formats.
type Manifest struct {
	Workspace ManifestWorkspace  `toml:"workspace" yaml:"workspace"`
	Teams     []ManifestTeam     `toml:"team"      yaml:"teams"`
	Endpoints []ManifestEndpoint `toml:"endpoint"   yaml:"endpoints"`
	Policies  []ManifestPolicy   `toml:"policy"     yaml:"policies"`
	// Accounts names the logins the cluster knows about (I-690 AL4, design
	// docs/design/account-failover-policy.md section 2).
	Accounts []ManifestAccount `toml:"account" yaml:"accounts"`
	// Failovers says when a team moves between accounts (I-1076 FO3). Parsed,
	// validated and stored; nothing acts on it yet.
	Failovers []ManifestFailover `toml:"failover" yaml:"failovers"`
	// unknown and removed back UnknownKeys and RemovedKeys.
	unknown []string
	removed []string
	kept    []string
}

// ManifestPolicy is a policy section of a manifest — a named Claude Code
// settings fragment marvel projects into a per-session file. Settings is
// carried verbatim; marvel does not interpret it.
type ManifestPolicy struct {
	Name     string         `toml:"name"              yaml:"name"`
	Version  string         `toml:"version,omitempty" yaml:"version,omitempty"`
	Settings map[string]any `toml:"settings,omitempty" yaml:"settings,omitempty"`
	// SettingsFile names a JSON settings file marvel reads verbatim at
	// projection, in place of inline Settings. A policy carries one or the
	// other, never both.
	SettingsFile string `toml:"settings_file,omitempty" yaml:"settings_file,omitempty"`
}

// ManifestWorkspace is the workspace section of a manifest.
type ManifestWorkspace struct {
	Name string `toml:"name" yaml:"name"`
	// Root is the filesystem root the workspace lives in; marvel work fills
	// it from the manifest's directory when absent.
	Root string `toml:"root,omitempty" yaml:"root,omitempty"`
	// TrustedFolders lists the operator's own repos a codex seat may trust.
	// A pointer, so an absent key (leave the stored list alone) differs from an
	// empty list (revoke it); omitempty on a plain slice would lose that.
	TrustedFolders *[]string `toml:"trusted_folders,omitempty" yaml:"trusted_folders,omitempty"`
	// Placement is where the workspace's sessions run: "localhost" or
	// "container". Absent or empty means the manifest names none, so the
	// harness's recommendation and then localhost decide (ResolvePlacement).
	Placement string `toml:"placement,omitempty" yaml:"placement,omitempty"`
	// Scope is "client" for a client workspace. Absent leaves a stored scope
	// alone, so a later apply cannot quietly open a client's panes.
	Scope string `toml:"scope,omitempty" yaml:"scope,omitempty"`
}

// ManifestTeam is a team section of a manifest.
type ManifestTeam struct {
	// Company and Recipes name the libraries the team draws its roles from.
	Company string `toml:"company,omitempty" yaml:"company,omitempty"`
	Recipes string `toml:"recipes,omitempty" yaml:"recipes,omitempty"`
	Name    string `toml:"name" yaml:"name"`
	// WorkDir is where the team's sessions run unless a role declares its
	// own. Relative values resolve against workspace.root only.
	WorkDir string          `toml:"workdir,omitempty" yaml:"workdir,omitempty"`
	Budget  *ManifestBudget `toml:"budget,omitempty" yaml:"budget,omitempty"`
	// ResumeOnBoot is the team's resume-on-boot setting, the default for its
	// roles (docs/design/resume-on-boot.md section 2.5). Nil means unset.
	ResumeOnBoot *bool `toml:"resume_on_boot,omitempty" yaml:"resume_on_boot,omitempty"`
	// AccountLabel is the login label every role of the team runs on unless
	// the role declares its own. See api.Runtime.AccountLabel.
	AccountLabel string         `toml:"account_label,omitempty" yaml:"account_label,omitempty"`
	Roles        []ManifestRole `toml:"role"  yaml:"roles"`
}

// ManifestBudget is the budget section within a team — the operator's
// declaration that a metered value may refuse a spawn for this team.
//
// A pointer on ManifestTeam so "absent" and "all zeros" stay
// distinguishable in both formats. The three unimplemented dimensions are
// declared here and nowhere else: yaml.v3 and BurntSushi/toml both drop
// undeclared fields silently (the defect the DroppedFields tests exist to
// catch), so declaring them is what lets validation reject a manifest
// naming one instead of accepting it as a no-op. They are never copied to
// api.Budget.
type ManifestBudget struct {
	MaxSessions  int            `toml:"max_sessions,omitempty"   yaml:"max_sessions,omitempty"`
	MaxTokens    int            `toml:"max_tokens,omitempty"     yaml:"max_tokens,omitempty"`
	OnUnmeasured UnmeasuredMode `toml:"on_unmeasured,omitempty"  yaml:"on_unmeasured,omitempty"`

	MaxCostUSD       float64 `toml:"max_cost_usd,omitempty"            yaml:"max_cost_usd,omitempty"`
	MaxTeamRSSBytes  int64   `toml:"max_team_rss_bytes,omitempty"      yaml:"max_team_rss_bytes,omitempty"`
	MaxSessionCtxPct float64 `toml:"max_session_ctx_percent,omitempty" yaml:"max_session_ctx_percent,omitempty"`
}

// Budget converts a declared block into the runtime ceiling. A nil
// receiver (no budget block) yields the zero Budget, which declares no
// gate. Only implemented dimensions cross over; the registered-but-
// unenforced ones are rejected at parse time and never reach here.
func (b *ManifestBudget) Budget() Budget {
	if b == nil {
		return Budget{}
	}
	return Budget{
		MaxSessions:  b.MaxSessions,
		MaxTokens:    b.MaxTokens,
		OnUnmeasured: b.OnUnmeasured,
	}
}

// ManifestRole is a role section within a team.
// Name is the job function. Persona and Identity are the costume and lens.
type ManifestRole struct {
	// Definition, Recipe, Params and AllowProposal are the role's library keys.
	Definition    string         `toml:"definition,omitempty" yaml:"definition,omitempty"`
	Recipe        string         `toml:"recipe,omitempty" yaml:"recipe,omitempty"`
	Params        map[string]any `toml:"params,omitempty" yaml:"params,omitempty"`
	AllowProposal bool           `toml:"allow_proposal,omitempty" yaml:"allow_proposal,omitempty"`
	// SettingsSources declares which settings sources a bare claude seat
	// loads, from user, project and local. Omitted, every source loads, as
	// before this key existed.
	SettingsSources []string `toml:"settings_sources,omitempty" yaml:"settings_sources,omitempty"`
	// ResumeOnBoot is the role's own resume-on-boot setting, which overrides its
	// team's. Nil means unset.
	ResumeOnBoot *bool `toml:"resume_on_boot,omitempty" yaml:"resume_on_boot,omitempty"`
	// Writes names the functions the role writes. A role that names one is not
	// started while its slot has an exposure record for it (marvel#945).
	Writes []string `toml:"writes,omitempty" yaml:"writes,omitempty"`
	// Duties names the readiness checks the role must pass, each from the
	// fixed library (docs/design/seat-readiness.md section 3). Parsed into
	// Role.Duties.
	Duties   []string `toml:"duties,omitempty" yaml:"duties,omitempty"`
	Name     string   `toml:"name"                          yaml:"name"`
	Replicas int      `toml:"replicas"                      yaml:"replicas"`
	// WorkDir is where this role's sessions run. Relative values resolve
	// against workspace.root only.
	WorkDir string `toml:"workdir,omitempty" yaml:"workdir,omitempty"`
	// Task is the task key (a bd id or an ask id) this role's sessions carry,
	// copied onto each at spawn. Optional; see Session.Task.
	Task string `toml:"task,omitempty" yaml:"task,omitempty"`
	// ContainerImage is the image this role's seats run in when the workspace's
	// placement resolves to container. Required then: a container seat with no
	// image is refused, never given a default.
	ContainerImage string `toml:"container_image,omitempty" yaml:"container_image,omitempty"`
	// SandboxProfile is the absolute path of a sandbox-exec profile this role's
	// seats run under, on darwin. Empty means none. The key name was ratified
	// by the operator on 2026-11-03.
	SandboxProfile string `toml:"sandbox_profile,omitempty" yaml:"sandbox_profile,omitempty"`
	// TCCDeny opts a role out of the default deny of the macOS privacy folders
	// and network volumes (docs/design/seat-tcc-deny.md). Absent means on.
	TCCDeny *bool `toml:"tcc_deny,omitempty" yaml:"tcc_deny,omitempty"`
	// SeatSecrets names the secrets this role's seats need, such as bd. A name,
	// never a value: the cluster's seat_env.secrets maps it to a variable.
	SeatSecrets []string `toml:"seat_secrets,omitempty" yaml:"seat_secrets,omitempty"`
	// shiftKeyErr and shiftAnyPresent come from shiftKeysProbe: the first
	// shift key this marvel does not understand, and whether the table wrote
	// an any key at all.
	shiftKeyErr     error
	shiftAnyPresent bool
	// replicasAbsent is set when the source document has no replicas key
	// for this role. An omitted count must not read as 0, which parks the
	// role (marvel#335). A role built in code is taken as declared.
	replicasAbsent       bool
	Runtime              ManifestRuntime      `toml:"runtime"                       yaml:"runtime"`
	RestartPolicy        string               `toml:"restart_policy,omitempty"      yaml:"restart_policy,omitempty"`
	MaxRestarts          int                  `toml:"max_restarts,omitempty"        yaml:"max_restarts,omitempty"`
	Permissions          string               `toml:"permissions,omitempty"         yaml:"permissions,omitempty"`
	DangerousPermissions bool                 `toml:"dangerous_permissions,omitempty" yaml:"dangerous_permissions,omitempty"`
	Persona              string               `toml:"persona,omitempty"             yaml:"persona,omitempty"`
	Identity             string               `toml:"identity,omitempty"            yaml:"identity,omitempty"`
	GlobalRole           string               `toml:"global_role,omitempty"         yaml:"global_role,omitempty"`
	Policy               string               `toml:"policy,omitempty"              yaml:"policy,omitempty"`
	HealthCheck          *ManifestHealthCheck `toml:"healthcheck,omitempty"         yaml:"healthcheck,omitempty"`
	// Supervises names the teams of the same workspace this role supervises,
	// so it may publish to their role inboxes on the local bus and they to its
	// own (aae-orc-spk60). Parsed into Role.Supervises.
	Supervises []string `toml:"supervises,omitempty" yaml:"supervises,omitempty"`
	// Shift opts this role into automatic shifts. Unset means the role shifts
	// only on an operator `marvel shift`. Parsed into Role.Shift.
	Shift *ManifestShift `toml:"shift,omitempty"               yaml:"shift,omitempty"`
	// ActivityTimeout is a duration string ("10m") opting this role into the
	// activity-staleness advisory (aae-orc-9box). Empty/unset disables it.
	// Parsed into Role.ActivityTimeout, the same string→duration shape as
	// healthcheck.timeout.
	ActivityTimeout string `toml:"activity_timeout,omitempty"    yaml:"activity_timeout,omitempty"`
	// Schedule puts a headless role on a clock (ADR-010 Amendment 1,
	// docs/design/scheduled-runs.md). Parsed into Role.Schedule.
	Schedule *ManifestSchedule `toml:"schedule,omitempty"            yaml:"schedule,omitempty"`
	// Views declares read-only views of a repository's default branch, one
	// per repository (docs/design/readonly-view.md section 2). Parsed into
	// Role.Views.
	Views []ManifestView `toml:"view,omitempty"                yaml:"views,omitempty"`
	// Cadence declares periodic prompts for an interactive role
	// (docs/design/declared-cadence.md V1). Parsed into Role.Cadence.
	Cadence []ManifestCadence `toml:"cadence,omitempty"             yaml:"cadences,omitempty"`
	// cadence is Cadence as validated at parse, so apply does not walk the
	// year's slots a second time.
	cadence []Cadence
}

// ManifestView is one [[team.role.view]] entry. The durations are strings
// ("10m"), parsed and defaulted when the manifest is applied.
type ManifestView struct {
	Name         string `toml:"name"                    yaml:"name"`
	Remote       string `toml:"remote"                  yaml:"remote"`
	Ref          string `toml:"ref"                     yaml:"ref"`
	RefreshEvery string `toml:"refresh_every,omitempty" yaml:"refresh_every,omitempty"`
	ReenterGrace string `toml:"reenter_grace,omitempty" yaml:"reenter_grace,omitempty"`
}

// ManifestHealthCheck is the healthcheck section within a role.
type ManifestHealthCheck struct {
	Type             string `toml:"type"                         yaml:"type"`
	Timeout          string `toml:"timeout,omitempty"             yaml:"timeout,omitempty"`
	FailureThreshold int    `toml:"failure_threshold,omitempty"   yaml:"failure_threshold,omitempty"`
}

// ManifestShift is the automatic-shift section within a role. It takes one
// of two forms (docs/design/shift-trigger-list.md D2): the single form, the
// condition fields on the table itself, or the list form, Any. Either way it
// normalizes to ShiftPolicy.Any. Any key this struct does not name is an
// error at parse (checkShiftKeys), so `action`, `all` and nested `any` fail
// loudly on this marvel instead of vanishing.
type ManifestShift struct {
	On             string                   `toml:"on,omitempty"              yaml:"on,omitempty"`
	HeadroomTokens int                      `toml:"headroom_tokens,omitempty" yaml:"headroom_tokens,omitempty"`
	MaxAge         string                   `toml:"max_age,omitempty"         yaml:"max_age,omitempty"`
	QuietFor       string                   `toml:"quiet_for,omitempty"       yaml:"quiet_for,omitempty"`
	MaxDefer       string                   `toml:"max_defer,omitempty"       yaml:"max_defer,omitempty"`
	Any            []ManifestShiftCondition `toml:"any,omitempty"             yaml:"any,omitempty"`
	Handoff        string                   `toml:"handoff,omitempty"         yaml:"handoff,omitempty"`
	HandoffMarker  string                   `toml:"handoff_marker,omitempty"  yaml:"handoff_marker,omitempty"`
	HandoffWindow  string                   `toml:"handoff_window,omitempty"  yaml:"handoff_window,omitempty"`
	HandoffVia     string                   `toml:"handoff_via,omitempty"     yaml:"handoff_via,omitempty"`
	// HandoffRepeatFlat and HandoffRepeatCeiling are pointers so that a written
	// zero is refused and not read as unset.
	HandoffRepeatFlat    *int   `toml:"handoff_repeat_flat,omitempty"    yaml:"handoff_repeat_flat,omitempty"`
	HandoffRepeatCeiling string `toml:"handoff_repeat_ceiling,omitempty" yaml:"handoff_repeat_ceiling,omitempty"`
}

// ManifestShiftCondition is one entry of a shift table's any list.
type ManifestShiftCondition struct {
	On             string `toml:"on,omitempty"              yaml:"on,omitempty"`
	HeadroomTokens int    `toml:"headroom_tokens,omitempty" yaml:"headroom_tokens,omitempty"`
	MaxAge         string `toml:"max_age,omitempty"         yaml:"max_age,omitempty"`
	QuietFor       string `toml:"quiet_for,omitempty"       yaml:"quiet_for,omitempty"`
	MaxDefer       string `toml:"max_defer,omitempty"       yaml:"max_defer,omitempty"`
}

// ManifestRuntime is the runtime section within a role.
type ManifestRuntime struct {
	Image   string      `toml:"image"          yaml:"image"`
	Command string      `toml:"command"        yaml:"command"`
	Args    []string    `toml:"args,omitempty"  yaml:"args,omitempty"`
	Script  string      `toml:"script,omitempty" yaml:"script,omitempty"`
	Mode    RuntimeMode `toml:"mode,omitempty"  yaml:"mode,omitempty"`
	Prompt  string      `toml:"prompt,omitempty" yaml:"prompt,omitempty"`
	// SuccessorPrompt = false turns off the fixed first message a successor
	// gets. Unset leaves it on. See api.Runtime.SuccessorPrompt.
	SuccessorPrompt *bool `toml:"successor_prompt,omitempty" yaml:"successor_prompt,omitempty"`
	// FirstRunAnswers = false turns off marvel's answers to the harness's
	// first-run and setup screens for this role. Unset leaves them on.
	FirstRunAnswers *bool `toml:"first_run_answers,omitempty" yaml:"first_run_answers,omitempty"`
	// PromptArtifactSha256 is the hash of the prompt artifact the role library
	// projected this role from, 64 hex characters. marvel does not produce it;
	// it carries the value into the seat stamp as marvel.prompt_artifact.sha256
	// (aae-orc-mdr0n). See api.Runtime.PromptArtifactSha256.
	PromptArtifactSha256 string `toml:"prompt_artifact_sha256,omitempty" yaml:"prompt_artifact_sha256,omitempty"`
	// ContextWindow overrides the model-to-limit table, in tokens.
	ContextWindow int `toml:"context_window,omitempty" yaml:"context_window,omitempty"`
	// ContextFeed opts an interactive session into cooperative context
	// reporting. Only "statusline" is understood. See api.Runtime.
	ContextFeed string `toml:"context_feed,omitempty" yaml:"context_feed,omitempty"`
	// Env is the per-role environment override (Layer B, the backend
	// declaration surface). Merged over marvel's base environment at spawn.
	// See api.Runtime.Env.
	Env map[string]string `toml:"env,omitempty" yaml:"env,omitempty"`
	// Backend is the per-role INTENDED backend label, compared against the
	// resolved backend at spawn for loud failure. See api.Runtime.Backend.
	// "none" is reserved (BackendNone).
	Backend string `toml:"backend,omitempty" yaml:"backend,omitempty"`
	// AccountLabel is the login this role runs on, declared and never checked.
	// It overrides the team's. See api.Runtime.AccountLabel.
	AccountLabel string `toml:"account_label,omitempty" yaml:"account_label,omitempty"`
	// Goose is the runtime.goose table for a role on the goose adapter. See
	// api.GooseRuntime.
	Goose *GooseRuntime `toml:"goose,omitempty" yaml:"goose,omitempty"`
	// Freehand is the runtime.freehand table for a role on the freehand
	// adapter. See api.FreehandRuntime.
	Freehand *FreehandRuntime `toml:"freehand,omitempty" yaml:"freehand,omitempty"`
}

// ManifestEndpoint is an endpoint section of a manifest.
type ManifestEndpoint struct {
	Name string `toml:"name" yaml:"name"`
	Team string `toml:"team" yaml:"team"`
}

// ParseManifest reads and parses a manifest file. The format is detected
// from the file extension: .yaml/.yml for YAML, .toml for TOML.
// YAML is the default for ambiguous extensions.
func ParseManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}

	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".toml":
		return parseManifestTOML(data)
	default:
		return parseManifestYAML(data)
	}
}

// ParseManifestBytes parses manifest content whose format is not known
// from a filename: YAML first (the default), TOML otherwise. This is the
// path every `marvel work` takes, because the CLI sends bytes.
//
// Format is settled BEFORE validation runs, and on the required field
// rather than on unmarshal success. Validating inside each attempt made
// every YAML validation failure fall through to the TOML parser, so an
// operator who declared 40 replicas under a 6-session ceiling was told
// "toml: line 72: expected '.' or '='" instead of which clause they broke.
// That masked the declaration clause, the unenforced-dimension rejection,
// and the on_unmeasured typo check alike, on the only apply path there is.
//
// Deciding on Workspace.Name is what keeps TOML working: yaml.Unmarshal
// tolerates some TOML input and yields a manifest with nothing in it, and
// a manifest with no workspace name is not a YAML manifest marvel could
// have applied anyway.
func ParseManifestBytes(data []byte) (*Manifest, error) {
	ym, yerr := unmarshalManifestYAML(data)
	if yerr == nil && ym.Workspace.Name != "" {
		return validateManifest(ym)
	}
	tm, terr := unmarshalManifestTOML(data)
	if terr == nil {
		return validateManifest(tm)
	}
	if yerr != nil {
		// YAML is the documented default, so its error leads; a TOML syntax
		// complaint about a YAML file names the wrong language. The TOML
		// error rides along for a genuine TOML file that failed to parse.
		return nil, fmt.Errorf("%w (also tried TOML: %v)", yerr, terr)
	}
	// Parsed as YAML but named no workspace, and TOML refused it: report the
	// missing required field rather than a syntax error about the other
	// format.
	return validateManifest(ym)
}

func parseManifestYAML(data []byte) (*Manifest, error) {
	m, err := unmarshalManifestYAML(data)
	if err != nil {
		return nil, err
	}
	return validateManifest(m)
}

func parseManifestTOML(data []byte) (*Manifest, error) {
	m, err := unmarshalManifestTOML(data)
	if err != nil {
		return nil, err
	}
	return validateManifest(m)
}

func unmarshalManifestYAML(data []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse yaml manifest: %w", err)
	}
	var err error
	var probe replicasProbe
	if err := yaml.Unmarshal(data, &probe); err == nil {
		probe.mark(&m)
	}
	var shiftProbe shiftKeysProbe
	if err := yaml.Unmarshal(data, &shiftProbe); err == nil {
		shiftProbe.mark(&m)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse yaml manifest: read its unknown keys: %w", err)
	}
	if m.unknown, err = unknownManifestKeys(doc, "yaml", m.Teams); err != nil {
		return nil, fmt.Errorf("parse yaml manifest: %w", err)
	}
	return &m, nil
}

func unmarshalManifestTOML(data []byte) (*Manifest, error) {
	var m Manifest
	md, err := toml.Decode(string(data), &m)
	if err != nil {
		return nil, fmt.Errorf("parse toml manifest: %w", err)
	}
	// The manifest as a whole is lenient about keys it does not know; the goose
	// table is the one place an unknown key is refused.
	for _, k := range md.Undecoded() {
		if len(k) > 4 && k[0] == "team" && k[1] == "role" && k[2] == "runtime" && k[3] == "goose" {
			return nil, fmt.Errorf("parse toml manifest: %w", unknownGooseKeyError(k[4]))
		}
		if len(k) > 4 && k[0] == "team" && k[1] == "role" && k[2] == "runtime" && k[3] == "freehand" {
			return nil, fmt.Errorf("parse toml manifest: %w", unknownFreehandKeyError(k[4]))
		}
	}
	var probe replicasProbe
	if err := toml.Unmarshal(data, &probe); err == nil {
		probe.mark(&m)
	}
	var shiftProbe shiftKeysProbe
	if err := toml.Unmarshal(data, &shiftProbe); err == nil {
		shiftProbe.mark(&m)
	}
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse toml manifest: read its unknown keys: %w", err)
	}
	if m.unknown, err = unknownManifestKeys(doc, "toml", m.Teams); err != nil {
		return nil, fmt.Errorf("parse toml manifest: %w", err)
	}
	return &m, nil
}

// replicasProbe reads only whether each role wrote a replicas key. Since 0
// is legal desired state (a parked role, marvel#335), the int field alone
// cannot tell "replicas: 0" from a role that left the key out.
type replicasProbe struct {
	Teams []struct {
		Roles []struct {
			Replicas *int `toml:"replicas" yaml:"replicas"`
		} `toml:"role" yaml:"roles"`
	} `toml:"team" yaml:"teams"`
}

// mark flags the roles of m whose replicas key was absent in the source.
func (p replicasProbe) mark(m *Manifest) {
	for i := range m.Teams {
		if i >= len(p.Teams) {
			return
		}
		for j := range m.Teams[i].Roles {
			if j >= len(p.Teams[i].Roles) {
				break
			}
			m.Teams[i].Roles[j].replicasAbsent = p.Teams[i].Roles[j].Replicas == nil
		}
	}
}

func validateManifest(m *Manifest) (*Manifest, error) {
	if m.Workspace.Name == "" {
		return nil, fmt.Errorf("parse manifest: workspace.name is required")
	}
	if err := ValidateName("workspace", m.Workspace.Name); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if err := Placement(m.Workspace.Placement).check("parse manifest: workspace.placement"); err != nil {
		return nil, err
	}
	if sc := m.Workspace.Scope; sc != "" && sc != WorkspaceScopeClient {
		return nil, fmt.Errorf("parse manifest: workspace.scope %q: the one scope is %q", sc, WorkspaceScopeClient)
	}
	policyNames := make(map[string]bool, len(m.Policies))
	policies := make(map[string]ManifestPolicy, len(m.Policies))
	for i, p := range m.Policies {
		if p.Name == "" {
			return nil, fmt.Errorf("parse manifest: policy[%d].name is required", i)
		}
		if err := ValidateName("policy", p.Name); err != nil {
			return nil, fmt.Errorf("parse manifest: policy[%d]: %w", i, err)
		}
		if policyNames[p.Name] {
			return nil, fmt.Errorf("parse manifest: policy[%d].name %q is duplicated", i, p.Name)
		}
		policyNames[p.Name] = true
		policies[p.Name] = p
		if err := validatePolicySettingsFile(i, p); err != nil {
			return nil, fmt.Errorf("parse manifest: %w", err)
		}
	}
	if err := validateAccounts(m.Accounts); err != nil {
		return nil, err
	}
	if err := validateFailovers(m); err != nil {
		return nil, err
	}
	teamNames := make(map[string]bool, len(m.Teams))
	for i, t := range m.Teams {
		if t.Name == "" {
			return nil, fmt.Errorf("parse manifest: team[%d].name is required", i)
		}
		if err := ValidateName("team", t.Name); err != nil {
			return nil, fmt.Errorf("parse manifest: team[%d]: %w", i, err)
		}
		// A second entry would overwrite the first at apply time, so the
		// operator would get one team where they wrote two (marvel#319).
		if teamNames[t.Name] {
			return nil, fmt.Errorf("parse manifest: team[%d].name %q is duplicated", i, t.Name)
		}
		teamNames[t.Name] = true
		if err := validateAccountLabel(fmt.Sprintf("team %s", t.Name), t.AccountLabel); err != nil {
			return nil, fmt.Errorf("parse manifest: %w", err)
		}
		if len(t.Roles) == 0 {
			return nil, fmt.Errorf("parse manifest: team[%d] must have at least one role", i)
		}
		for j, r := range t.Roles {
			if r.Name == "" {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].name is required", i, j)
			}
			if err := ValidateName("role", r.Name); err != nil {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d]: %w", i, j, err)
			}
			if err := validateAccountLabel(fmt.Sprintf("role %s", r.Name), r.Runtime.AccountLabel); err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			// 0 is legal and parks the role (marvel#335); the bound is the
			// one marvel scale applies, from the same validator.
			if r.replicasAbsent {
				return nil, fmt.Errorf("parse manifest: team %s role %s: replicas is required (0 parks the role)", t.Name, r.Name)
			}
			if err := ValidateReplicas(t.Name, r.Name, r.Replicas); err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			// A role with a definition takes its launch from the definition.
			if r.Definition == "" && r.Runtime.Image == "" && r.Runtime.Command == "" {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].runtime needs image or command", i, j)
			}
			if k := libraryKeyWithoutDefinition(r); k != "" {
				return nil, fmt.Errorf("parse manifest: team %s role %s: %s needs a definition", t.Name, r.Name, k)
			}
			for _, k := range slices.Sorted(maps.Keys(r.Params)) {
				switch r.Params[k].(type) {
				case string, bool:
				default:
					return nil, fmt.Errorf("parse manifest: team %s role %s: params.%s must be a string or a boolean", t.Name, r.Name, k)
				}
			}
			// A literal secret in codex args would be stored and logged on every
			// spawn, so it is refused before anything is stored.
			if err := CodexSecretArgRefusal(Runtime{Name: r.Runtime.AdapterName(), Command: r.Runtime.Command, Args: r.Runtime.Args}); err != nil {
				return nil, fmt.Errorf("parse manifest: team %s role %s: %w", t.Name, r.Name, err)
			}
			if err := EnvNameRefusal(r.Runtime.Env); err != nil {
				return nil, fmt.Errorf("parse manifest: team %s role %s: %w", t.Name, r.Name, err)
			}
			// A literal credential in env would be stored with the team, so it
			// is refused before anything is stored.
			if err := BearerEnvRefusal(r.Runtime.Env); err != nil {
				return nil, fmt.Errorf("parse manifest: team %s role %s: %w", t.Name, r.Name, err)
			}
			// A negative window would silently produce a negative
			// denominator and a nonsense percentage; 0 means unset.
			if r.Runtime.ContextWindow < 0 {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].runtime.context_window must be >= 0", i, j)
			}
			// Like permissions: empty means unset, but a non-empty typo
			// would silently project nothing, so reject it here.
			// "none" is how the hibernate selector names a role with no backend
			// label, so a role may not declare it (docs/design/fleet-hibernate.md
			// section 7): it would read as unlabeled.
			if r.Runtime.Backend == BackendNone {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].runtime.backend %q is reserved: it names a role with no backend label in a hibernate selector", i, j, BackendNone)
			}
			if r.Runtime.ContextFeed != "" && r.Runtime.ContextFeed != ContextFeedStatusline {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].runtime.context_feed %q is not valid (valid: %q)", i, j, r.Runtime.ContextFeed, ContextFeedStatusline)
			}
			if err := r.Runtime.Goose.Validate(); err != nil {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].%w", i, j, err)
			}
			if err := r.Runtime.Freehand.Validate(); err != nil {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].%w", i, j, err)
			}
			if r.Runtime.Freehand != nil && r.Runtime.AdapterName() != "freehand" {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].runtime.freehand is read only by the freehand adapter: set image = \"freehand\" or remove the table", i, j)
			}
			if err := r.Runtime.validateGooseHeadlessPrompt(); err != nil {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].%w", i, j, err)
			}
			// The role library's hash is carried, never read, so a malformed one
			// is refused here rather than stamped. The value is not echoed.
			if h := r.Runtime.PromptArtifactSha256; h != "" {
				if !validSha256Hex(h) {
					return nil, fmt.Errorf("parse manifest: team[%d].role[%d].runtime.prompt_artifact_sha256 must be 64 hex characters", i, j)
				}
				m.Teams[i].Roles[j].Runtime.PromptArtifactSha256 = strings.ToLower(h)
			}
			if r.ContainerImage != "" && !ValidContainerImage(r.ContainerImage) {
				return nil, fmt.Errorf("parse manifest: team %q role %q: container_image %q is not a plain image reference", t.Name, r.Name, r.ContainerImage)
			}
			if r.SandboxProfile != "" && !ValidSandboxProfile(r.SandboxProfile) {
				return nil, fmt.Errorf("parse manifest: team %q role %q: sandbox_profile %q is not a clean absolute path", t.Name, r.Name, r.SandboxProfile)
			}
			if r.Task != "" && !ValidTask(r.Task) {
				return nil, fmt.Errorf("parse manifest: team %q role %q: task %q is not a task key (1 to %d graphic characters, no spaces)", t.Name, r.Name, r.Task, maxTaskLen)
			}
			if r.Policy != "" && !policyNames[r.Policy] {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d] references undefined policy %q", i, j, r.Policy)
			}
			// An unrecognized trigger or key would silently never fire, and a
			// bad threshold would fire on the first sample or never. Reject
			// them so a misconfigured trigger is an error at apply, not a
			// no-op at runtime (marvel#437 D2).
			if _, err := r.views(fmt.Sprintf("parse manifest: team[%d].role[%d]", i, j)); err != nil {
				return nil, err
			}
			policy, err := r.shiftPolicy(fmt.Sprintf("team[%d].role[%d]", i, j))
			if err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			// A headroom that is not below the window the role declares
			// would hold at any occupancy: the remainder test is
			// tokens > window - headroom, and that bound is zero or less.
			if err := checkHeadroomBelowWindow(fmt.Sprintf("team[%d].role[%d]", i, j), policy, r.Runtime.ContextWindow); err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			if err := validateSettingsSources(fmt.Sprintf("team[%d].role[%d]", i, j), r.SettingsSources); err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			if err := validateWrites(fmt.Sprintf("team[%d].role[%d]", i, j), r.Writes); err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			if err := validateDuties(fmt.Sprintf("team[%d].role[%d]", i, j), r.Duties); err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			if err := validateSeatSecrets(fmt.Sprintf("team[%d].role[%d]", i, j), r.SeatSecrets); err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			if r.Schedule != nil {
				if err := validateSchedule(t.Name, r, time.Now().UTC()); err != nil {
					return nil, fmt.Errorf("parse manifest: %w", err)
				}
				if err := validateSchedulePolicy(t.Name, r, policies[r.Policy]); err != nil {
					return nil, fmt.Errorf("parse manifest: %w", err)
				}
			}
			cadences, err := validateCadences(t.Name, r, time.Now().UTC())
			if err != nil {
				return nil, fmt.Errorf("parse manifest: %w", err)
			}
			m.Teams[i].Roles[j].cadence = cadences
			// Permissions maps verbatim to --permission-mode; an empty
			// value means "unset" and is allowed, but a non-empty typo
			// silently breaks the session, so reject it here. Orthogonal
			// to dangerous_permissions (see canonicalPermissionModes).
			// global_role names the global role the role holds, as the address
			// word. Empty is absent and "none" opts out; anything else is a
			// typo, and a typo would silently hold nothing, so refuse it.
			if r.GlobalRole != "" && r.GlobalRole != GlobalRoleSupervisor && r.GlobalRole != GlobalRoleNone {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].global_role %q is not a valid global role (valid: %s, %s)", i, j, r.GlobalRole, GlobalRoleNone, GlobalRoleSupervisor)
			}
			if err := validateSupervises(t.Name, r.Supervises); err != nil {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].supervises: %w", i, j, err)
			}
			if r.Permissions != "" && !canonicalPermissionModes[r.Permissions] {
				return nil, fmt.Errorf("parse manifest: team[%d].role[%d].permissions %q is not a valid permission mode (valid: %s)", i, j, r.Permissions, permissionModeList())
			}
		}
		// After the role loop, so the replica sum is available to the
		// declaration clause.
		if err := validateManifestBudget(i, t); err != nil {
			return nil, err
		}
	}
	for i, e := range m.Endpoints {
		if err := ValidateName("endpoint", e.Name); err != nil {
			return nil, fmt.Errorf("parse manifest: endpoint[%d]: %w", i, err)
		}
	}
	return m, nil
}

// validateManifestBudget applies the dimension registry's rules plus the
// declaration clause to one team's budget block.
//
// The declaration clause (sum of replicas must fit under max_sessions) is
// the load-bearing one. It makes declared <= limit an invariant of every
// parsed manifest, which is what makes converging a role toward its
// declared replicas provably safe: repair can never cross the team cap, so
// no "is this growth?" predicate exists anywhere in the reconciler and a
// crashed replica can never be refused its replacement. It also catches
// the motivating failure (a declared 40-crew fan-out under a 6-session
// ceiling) before any daemon state is touched.
func validateManifestBudget(i int, t ManifestTeam) error {
	b := t.Budget
	if b == nil {
		return nil
	}
	// A negative ceiling silently inverts the comparison; 0 means unset.
	// Same rationale as runtime.context_window above.
	if b.MaxSessions < 0 {
		return fmt.Errorf("parse manifest: team[%d].budget.max_sessions must be >= 0", i)
	}
	if b.MaxTokens < 0 {
		return fmt.Errorf("parse manifest: team[%d].budget.max_tokens must be >= 0", i)
	}
	// Registered-but-unenforced dimensions are rejected rather than
	// dropped, driven by the registry so a future row needs no new branch.
	unenforced := []struct {
		dim Dimension
		set bool
	}{
		{DimMaxCostUSD, b.MaxCostUSD != 0},
		{DimMaxTeamRSSBytes, b.MaxTeamRSSBytes != 0},
		{DimMaxSessionCtxPct, b.MaxSessionCtxPct != 0},
	}
	for _, u := range unenforced {
		if !u.set {
			continue
		}
		spec, ok := LookupDimension(u.dim)
		if !ok {
			return fmt.Errorf("parse manifest: team[%d].budget.%s is not a known dimension (valid: %s)", i, u.dim, DimensionList())
		}
		return fmt.Errorf("parse manifest: team[%d].budget.%s is a known dimension (matrix row %d) but is not enforced in this slice; owner %s", i, u.dim, spec.MatrixRow, spec.Owner)
	}
	if b.OnUnmeasured != "" && !canonicalUnmeasuredModes[b.OnUnmeasured] {
		return fmt.Errorf("parse manifest: team[%d].budget.on_unmeasured %q is not valid (valid: %s)", i, b.OnUnmeasured, unmeasuredModeList())
	}
	if b.MaxSessions > 0 {
		declared := 0
		for _, r := range t.Roles {
			declared = AddSat(declared, r.Replicas)
		}
		if declared > b.MaxSessions {
			return fmt.Errorf("parse manifest: team[%d] declares %d replicas across %d role(s) but budget.max_sessions is %d", i, declared, len(t.Roles), b.MaxSessions)
		}
	}
	return nil
}

// StreamCapableRole reports whether a role's harness can publish the usage
// stream a token ceiling is measured from.
//
// Injected rather than computed here because the answer lives in the
// adapter registry, and internal/runtime imports this package: mode alone
// cannot answer it. A generic role declaring mode: headless satisfies every
// mode check and still can never emit a token, because the generic adapter
// implements no stream path at all.
type StreamCapableRole func(ManifestRole) bool

// ValidateBudgets is the host-side pre-flight sibling of ValidateRuntimes:
// it reports every team where a declared dimension is enforceable against
// NO role in the team, so a mute gate becomes an apply-time error instead
// of a silent no-op. Same class of fix as ArcavenAE/marvel#9.
//
// Only max_tokens is capability-dependent. Token usage arrives on a harness
// stream, so a team with no stream-capable headless role can never report a
// token to count. The threshold is NO role rather than ANY role: a mixed
// team is allowed, because a partial total and on_unmeasured carry the
// honesty at runtime. max_sessions is counted from the store and depends on
// no harness.
//
// canStream is required. A nil predicate is a wiring error and is reported
// as one, because the alternative (falling back to the mode-only check) is
// the silent hole this function exists to close.
func (m *Manifest) ValidateBudgets(canStream StreamCapableRole) error {
	declaresTokens := false
	for _, t := range m.Teams {
		if t.Budget != nil && t.Budget.MaxTokens > 0 {
			declaresTokens = true
			break
		}
	}
	if !declaresTokens {
		return nil
	}
	if canStream == nil {
		return errors.New("budget pre-flight: no stream-capability predicate supplied, so budget.max_tokens cannot be checked for a role that could report it")
	}
	var mute []string
	for ti, t := range m.Teams {
		if t.Budget == nil || t.Budget.MaxTokens <= 0 {
			continue
		}
		reporter := false
		for _, r := range t.Roles {
			if canStream(r) {
				reporter = true
				break
			}
		}
		if !reporter {
			mute = append(mute, fmt.Sprintf("  team[%d=%s]: budget.max_tokens is declared but no role runs a metered harness in headless mode, so no role can report token usage; marvel would never enforce this ceiling", ti, t.Name))
		}
	}
	if len(mute) > 0 {
		return fmt.Errorf("budget pre-flight failed on %d team(s):\n%s", len(mute), strings.Join(mute, "\n"))
	}
	return nil
}

// ContextFeedCapableRole reports whether a role's harness can honour
// runtime.context_feed. Injected for the reason StreamCapableRole is: the
// answer lives in the adapter registry.
type ContextFeedCapableRole func(ManifestRole) bool

// ContextFeedAdvisories lists every role that declares runtime.context_feed
// on a harness that cannot honour it. It is advisory, not a refusal: the
// role still runs, it just gets no feed from that line, which is how a
// policy on a runtime with no settings surface is treated. What it removes
// is the silence: before this, `marvel work` reported ready and CTX% stayed
// `-` with nothing to say why (orc finding-179 §3, the finding-044 shape).
func (m *Manifest) ContextFeedAdvisories(canFeed ContextFeedCapableRole) []string {
	if canFeed == nil {
		return nil
	}
	var out []string
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			if r.Runtime.ContextFeed == "" || canFeed(r) {
				continue
			}
			runtimeName := r.Runtime.Image
			if runtimeName == "" {
				runtimeName = r.Runtime.Command
			}
			out = append(out, fmt.Sprintf("team %s role %s: runtime %q cannot honour context_feed %q; it is advisory and feeds nothing",
				t.Name, r.Name, runtimeName, r.Runtime.ContextFeed))
		}
	}
	return out
}

// ShiftHeadroomAdvisories lists every role that has a context-pressure arm but
// declares no runtime.context_window, so its headroom_tokens cannot be checked
// against the window at apply. It is advisory, not a refusal: the window may
// still resolve at runtime from the model table, and a role without one is
// skipped by the arm.
func (m *Manifest) ShiftHeadroomAdvisories() []string {
	var out []string
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			if r.Runtime.ContextWindow > 0 {
				continue
			}
			policy, err := r.shiftPolicy(t.Name + "/" + r.Name)
			if err != nil || policy == nil {
				continue
			}
			for _, c := range policy.Conditions() {
				if c.On != ShiftTriggerContextPressure {
					continue
				}
				out = append(out, fmt.Sprintf("team %s role %s: shift on context-pressure with headroom_tokens %d, but runtime.context_window is not declared, so the headroom is not checked against the window",
					t.Name, r.Name, c.HeadroomTokens))
			}
		}
	}
	return out
}

// takesFirstPrompt reports whether the adapter picked for a runtime name takes
// runtime.prompt as the first message of an interactive seat. Only claude does
// for now (T1); codex (T2) and opencode (T3) join here when their support lands,
// which lifts the apply refusal for them.
func takesFirstPrompt(adapter string) bool { return adapter == "claude" }

// FirstPromptRefusals lists the interactive roles that declare runtime.prompt on
// a runtime that cannot deliver it as a first message, so the seat would start
// and never get its prompt (marvel#391, aae-orc-3nzxx, which supersedes the
// advisory D6 of docs/design/interactive-first-prompt.md set for this case).
// Apply refuses them. Headless roles carry runtime.prompt as their one request
// and are never listed.
func (m *Manifest) FirstPromptRefusals() []string {
	var out []string
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			if r.Runtime.Mode == RuntimeModeHeadless || r.Runtime.Prompt == "" {
				continue
			}
			if name := r.Runtime.AdapterName(); !takesFirstPrompt(name) {
				out = append(out, fmt.Sprintf("team %s role %s: interactive runtime %q cannot take runtime.prompt as a first message, so apply refuses it instead of starting a seat that never gets its prompt (marvel#391)",
					t.Name, r.Name, name))
			}
		}
	}
	return out
}

// FirstPromptAdvisories lists the interactive roles whose fresh seat starts at
// an empty prompt: a role that declares neither runtime.prompt nor a
// shift.handoff (marvel#391, docs/design/interactive-first-prompt.md D6). It is
// advisory, not a refusal. A role whose runtime.prompt cannot be delivered is
// refused instead, by FirstPromptRefusals. Headless roles are never reported.
func (m *Manifest) FirstPromptAdvisories() []string {
	var out []string
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			if r.Runtime.Mode == RuntimeModeHeadless || r.Runtime.Prompt != "" {
				continue
			}
			if r.Shift == nil || r.Shift.Handoff == "" {
				out = append(out, fmt.Sprintf("team %s role %s: interactive role declares neither runtime.prompt nor shift.handoff, so a fresh seat of this role starts idle at an empty prompt (marvel#391)",
					t.Name, r.Name))
			}
		}
	}
	return out
}

// MaxAgeAdvisories lists the interactive roles that declare no max-age shift
// trigger, so a seat of the role has no age bound
// (docs/design/host-health-guard.md section 4.4 item 1). It is advisory and
// never a refusal: a role with no shift policy has always been valid. A role
// with several replicas is listed like any other, since a max-age marker
// replaces only the seat it asked (marvel#452); a parked role and a headless
// one are left out.
func (m *Manifest) MaxAgeAdvisories() []string {
	var out []string
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			if r.Runtime.Mode != RuntimeModeInteractive || r.Replicas < 1 || r.Shift.declaresMaxAge() {
				continue
			}
			out = append(out, fmt.Sprintf("team %s role %s: interactive role declares no max-age shift trigger, so a seat of it runs until something else ends it; advisory only",
				t.Name, r.Name))
		}
	}
	return out
}

// MaxAgeBacklogAdvisories warns, for each interactive role that declares a
// max-age trigger, how many of its seats are already past the age, because the
// first ticks after the apply ask each of them for a handoff (Desk mldvam-2,
// marvel#452). seatAges returns the ages of the running seats of one role; the
// manifest does not know them. It is a warning and never a refusal: the asks
// go out one per tick and each seat is replaced on its own marker, one
// max-age replacement at a time.
func (m *Manifest) MaxAgeBacklogAdvisories(seatAges func(team, role string) []time.Duration) []string {
	var out []string
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			bound, ok := r.Shift.maxAgeBound()
			if !ok || r.Runtime.Mode != RuntimeModeInteractive {
				continue
			}
			past := 0
			for _, age := range seatAges(t.Name, r.Name) {
				if age >= bound {
					past++
				}
			}
			if past == 0 {
				continue
			}
			noun := "seats are"
			if past == 1 {
				noun = "seat is"
			}
			out = append(out, fmt.Sprintf("team %s role %s: %d %s already past the %s max-age, so the first ticks after this apply ask each for a handoff, one ask per tick, and replace it on its marker, one max-age replacement at a time; advisory only",
				t.Name, r.Name, past, noun, bound))
		}
	}
	return out
}

// maxAgeBound is the smallest max-age the shift block declares, in the single
// form or in the list form. A value that does not parse is skipped: parse
// refuses it before any caller sees the manifest.
func (s *ManifestShift) maxAgeBound() (time.Duration, bool) {
	if s == nil {
		return 0, false
	}
	var best time.Duration
	found := false
	consider := func(on, v string) {
		if on != ShiftTriggerMaxAge {
			return
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return
		}
		if !found || d < best {
			best, found = d, true
		}
	}
	consider(s.On, s.MaxAge)
	for _, c := range s.Any {
		consider(c.On, c.MaxAge)
	}
	return best, found
}

// declaresMaxAge reports whether the shift block names a max-age trigger, in
// the single form or in the list form. A nil block declares none.
func (s *ManifestShift) declaresMaxAge() bool {
	if s == nil {
		return false
	}
	if s.On == ShiftTriggerMaxAge {
		return true
	}
	for _, c := range s.Any {
		if c.On == ShiftTriggerMaxAge {
			return true
		}
	}
	return false
}

// AdapterName is the name the adapter registry is asked for: the image, else
// the whole command string. Registry.Resolve is an exact lookup that falls back
// to the generic adapter, so a command path or a command with arguments is not
// the harness it starts with.
func (r ManifestRuntime) AdapterName() string {
	if r.Image != "" {
		return r.Image
	}
	return r.Command
}

// ValidateRuntimes checks that each role's runtime command (and script,
// if set) actually resolves on the daemon's host before the manifest
// is applied. Returns an aggregated error listing every missing binary
// so the operator sees all problems at once — not just the first.
//
// Only a command in the simple form is resolved (see validateCommand), by
// exec.Command semantics on its first whitespace field:
//   - Absolute path ("/usr/local/bin/forestage"): os.Stat must succeed.
//   - Path with separator ("bin/simulator", "./scripts/x"): resolved
//     against the directory the launch starts the role's pane in, not
//     the daemon CWD, via os.Stat.
//   - Plain name ("sleep", "forestage"): exec.LookPath searches $PATH.
//   - Empty command: flagged; the manifest parser already catches this
//     but we defend here so misuse of the public API surfaces clearly.
//   - Inline arguments ("claude --model x"): only the first whitespace
//     field is resolved; the rest are the program's arguments.
//
// Shell text it does not parse (an assignment, a quote, a substitution, a
// newline, a relative program with no directory) is not refused: the
// advisories returned say that role's program was not checked.
//
// Scripts are checked as absolute/relative paths (never PATH-resolved)
// because scripts are typically repo-relative files, not executables. A
// relative script resolves against the same directory as a relative command,
// the one the pane starts in (see validateScript).
//
// See ArcavenAE/marvel#9 / aae-orc-rjm — the pre-fix behavior was to
// silently create panes whose processes exited immediately, hiding the
// real error behind a downstream "can't find pane" warning.
func (m *Manifest) ValidateRuntimes() ([]string, error) {
	var missing, advisories []string
	for ti, t := range m.Teams {
		for ri, r := range t.Roles {
			ctx := fmt.Sprintf("team[%d=%s].role[%d=%s]", ti, t.Name, ri, r.Name)
			dir := ResolveWorkDir("", teamAnchor(m.Workspace.Root, t.WorkDir), joinWorkDir(m.Workspace.Root, r.WorkDir))
			if r.Definition != "" && r.Runtime.Command == "" {
				continue
			}
			advisory, err := validateCommand(r.Runtime.Command, dir)
			if err != nil {
				missing = append(missing, fmt.Sprintf("  %s: command %q: %v", ctx, r.Runtime.Command, err))
			}
			if advisory != "" {
				advisories = append(advisories, fmt.Sprintf("role %s: %s", r.Name, advisory))
			}
			if r.Runtime.Script != "" {
				if err := validateScript(r.Runtime.Script, dir); err != nil {
					missing = append(missing, fmt.Sprintf("  %s: script %q: %v", ctx, r.Runtime.Script, err))
				}
			}
		}
	}
	if len(missing) > 0 {
		return advisories, fmt.Errorf("runtime pre-flight failed on %d role(s):\n%s", len(missing), strings.Join(missing, "\n"))
	}
	return advisories, nil
}

// shellTextChars are the characters that make text more than plain words to the
// shell the launch hands a command to: a quote, an escape, an expansion, a list
// or pipe, a redirect, a group, a glob, a tilde, or a hash that makes the rest a
// comment. An equals sign is not among them: NAME=value is an assignment only as
// a program name, which the pre-flight checks in the first field, and anywhere
// else it hides nothing, because the adapter's flag reader already matches
// --flag=value. It is the one definition of shell text: the
// apply pre-flight reads it over a command's first field, and the claude
// adapter over the whole command, because a flag can sit anywhere in it.
const shellTextChars = "'\"\\$`;|&<>(){}*?[~#"

// containsShellText reports whether text holds any shell-text character.
func containsShellText(text string) bool { return strings.ContainsAny(text, shellTextChars) }

// validateCommand checks the program of a command. The launch passes the text
// to a shell (the driver hands tmux `env -u ... <command>` as one shell
// command), so the pre-flight may be less strict than the launch and never more
// (marvel#517).
//
// A command in the simple form, whose first field (words split on space and tab,
// as the shell does) has no shell metacharacter and which holds no other
// whitespace, newline included, has that field resolved: an absolute
// path by stat, a plain name on $PATH, a relative path against dir, and a miss
// refuses. dir is where the launch starts the pane (tmux -c), resolved as the
// controller places a session: the role's workdir, else the team's anchor, else
// the root (ResolveWorkDir over the values Apply stores). Anything else is not
// parsed and not refused; the advisory says its program was not checked. That
// includes a relative program for a role that has no directory, since the pane
// would start somewhere this process cannot name. It is not a shell parser and
// does not grow into one.
func validateCommand(command, dir string) (advisory string, err error) {
	if strings.ContainsRune(command, '\n') {
		// The shell ends the command at the newline and runs the next line as
		// another command, which fails with rc 127.
		return "runtime command spans several lines; the shell runs each line as its own command, so the pre-flight did not check its program", nil
	}
	// The shell splits words on space and tab only, so splitting on any other
	// whitespace here would read a program the launch does not.
	if hasUnsplitWhitespace(command) {
		return commandNotParsedAdvisory, nil
	}
	fields := strings.FieldsFunc(command, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(fields) == 0 {
		return "", errors.New("empty")
	}
	cmd := fields[0]
	if containsShellText(cmd) || strings.ContainsRune(cmd, '=') {
		return commandNotParsedAdvisory, nil
	}
	// Path, absolute or with a separator: must exist on disk.
	if filepath.IsAbs(cmd) || strings.ContainsRune(cmd, filepath.Separator) {
		path := cmd
		if !filepath.IsAbs(cmd) {
			if dir == "" {
				return commandNotParsedAdvisory, nil
			}
			path = filepath.Join(dir, cmd)
		}
		if _, err := os.Stat(path); err != nil {
			return "", fmt.Errorf("not found: %w", err)
		}
		return "", nil
	}
	// Plain name: must resolve on $PATH.
	if _, err := hostprobe.LookPath(cmd); err != nil {
		return "", fmt.Errorf("not on PATH: %w", err)
	}
	return "", nil
}

// CommandWordsReadable reports whether the words of a command, split on space
// and tab, are the words the shell passes on: no shell-text character anywhere
// (quotes included, since the shell strips them and a quoted flag is still the
// flag) and no whitespace the shell does not split on. A reader that looks for a flag in a command's own arguments, as the
// claude adapter does (marvel#745), can trust a command for which this is true
// and must not add its own flag to one for which it is not.
func CommandWordsReadable(command string) bool {
	return !containsShellText(command) && !hasUnsplitWhitespace(command)
}

// hasUnsplitWhitespace reports whether command holds whitespace other than
// space and tab. The shell splits words on those two only, so any other
// whitespace (a no-break space, a carriage return, a newline, a vertical tab, a
// form feed) is part of a word or ends a command, not a separator.
func hasUnsplitWhitespace(command string) bool {
	for _, r := range command {
		if r != ' ' && r != '\t' && unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

const commandNotParsedAdvisory = "runtime command is shell text the pre-flight does not parse; its program was not checked"

// validateScript checks a role's script. A relative script resolves against dir,
// the directory the launch starts the pane in (the same one validateCommand
// uses), because the program opens it from its own working directory. A role
// with no directory has none to resolve against, so the path is statted as
// given, which is the daemon's directory.
func validateScript(path, dir string) error {
	if !filepath.IsAbs(path) && dir != "" {
		path = filepath.Join(dir, path)
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("not found: %w", err)
	}
	return nil
}

// ValidateTeamNames refuses a team whose name is already applied in another
// workspace. Broker users are named by team (internal/bus), so two
// workspaces holding one team name break bus-auth rendering for the whole
// cluster, and that failure surfaces only on the event ring after the apply
// has succeeded and sessions are running. Refusing here, before anything is
// committed, is the current-state fix; the cross-workspace-team model, where
// one team may span workspaces, is the direction that supersedes it
// (marvel#319). Re-applying a team in a workspace that already holds it is
// unaffected, including either side of a pair stored before this check.
func (m *Manifest) ValidateTeamNames(existing []Team) error {
	holders := make(map[string][]string, len(existing))
	own := make(map[string]bool, len(existing))
	for _, t := range existing {
		if t.Workspace == m.Workspace.Name {
			own[t.Name] = true
			continue
		}
		holders[t.Name] = append(holders[t.Name], t.Workspace)
	}
	for _, mt := range m.Teams {
		// A workspace that already holds the team re-applies it, even when a
		// pair from before this check exists; refusing would lock both sides
		// of that pair out of their own teams.
		if own[mt.Name] {
			continue
		}
		ws := holders[mt.Name]
		if len(ws) == 0 {
			continue
		}
		sort.Strings(ws)
		quoted := make([]string, len(ws))
		for i, w := range ws {
			quoted[i] = strconv.Quote(w)
		}
		return fmt.Errorf("team %q is already applied in workspace %s; team names are cluster-wide because broker users are named by team, so rename it or delete %s/%s first",
			mt.Name, strings.Join(quoted, ", "), ws[0], mt.Name)
	}
	return nil
}

// Apply converts a manifest into store resources and creates them, as an
// apply with no manifest source.
func (m *Manifest) Apply(store *Store) error {
	return m.ApplyFrom(store, "")
}

// ApplyFrom is Apply for a manifest applied from source, written
// "<host>:<path>"; an empty source is an older client that sent none. It keeps
// the owner record of docs/design/work-prune.md section 3.2: rules 1 and 3 run
// in each team's upsert under the store lock, and rule 2 is one ReleaseClaims
// sweep under one lock hold, after the team loop succeeds.
func (m *Manifest) ApplyFrom(store *Store, source string) error {
	now := time.Now().UTC()
	m.removed = nil
	// A policy whose scope meets another of the same manifest is refused at
	// parse, in validateFailovers. A policy that another manifest source
	// declares or holds the scope of is refused here, before anything is
	// written. A stored policy this source omits is disabled in the same
	// critical section and holds no scope. There is no delete path yet.
	failovers, err := m.resolveFailovers()
	if err != nil {
		return err
	}
	for i := range failovers {
		failovers[i].Source = source
	}
	// The check and the writes are one critical section of the store, so a
	// refused apply writes nothing and two sources cannot both pass the check.
	if err := store.ApplyFailovers(m.Workspace.Name, source, failovers, now); err != nil {
		return err
	}
	named := map[string]bool{}

	ws := &Workspace{Name: m.Workspace.Name, Root: m.Workspace.Root, Placement: Placement(m.Workspace.Placement), Scope: m.Workspace.Scope, CreatedAt: now}
	if m.Workspace.TrustedFolders != nil {
		ws.TrustedFolders = slices.Clone(*m.Workspace.TrustedFolders)
	}
	// Ignore already-exists for workspace (idempotent apply), but a re-applied
	// root moves. An apply that names no root leaves a stored one alone.
	if err := store.CreateWorkspace(ws); err != nil {
		if !isAlreadyExists(err) {
			return fmt.Errorf("apply workspace: %w", err)
		}
		if m.Workspace.Root != "" || m.Workspace.TrustedFolders != nil || m.Workspace.Placement != "" || m.Workspace.Scope != "" {
			if err := store.UpdateWorkspace(ws.Name, func(live *Workspace) error {
				if m.Workspace.Root != "" {
					live.Root = m.Workspace.Root
				}
				// A list that is present replaces the stored one, an empty
				// list revokes it, and an absent key leaves it alone.
				if m.Workspace.TrustedFolders != nil {
					live.TrustedFolders = slices.Clone(*m.Workspace.TrustedFolders)
				}
				// A named placement replaces the stored one; an absent key
				// leaves it alone.
				if m.Workspace.Placement != "" {
					live.Placement = Placement(m.Workspace.Placement)
				}
				// A named scope replaces the stored one; an absent key
				// leaves it alone.
				if m.Workspace.Scope != "" {
					live.Scope = m.Workspace.Scope
				}
				return nil
			}); err != nil {
				return fmt.Errorf("apply workspace: %w", err)
			}
		}
	}

	// Policies first, so a role's policy reference resolves against
	// already-present state and an edited policy is in the store before
	// the reconciler re-projects.
	for _, mp := range m.Policies {
		policy := &Policy{
			Name:         mp.Name,
			Workspace:    m.Workspace.Name,
			Version:      mp.Version,
			Settings:     mp.Settings,
			SettingsFile: mp.SettingsFile,
			CreatedAt:    now,
		}
		if _, err := store.GetPolicy(policy.Key()); err == nil {
			if err := store.UpdatePolicy(policy.Key(), func(live *Policy) error {
				live.Version = mp.Version
				live.Settings = mp.Settings
				live.SettingsFile = mp.SettingsFile
				return nil
			}); err != nil {
				return fmt.Errorf("apply policy %s: %w", mp.Name, err)
			}
		} else if err := store.CreatePolicy(policy); err != nil {
			return fmt.Errorf("apply policy %s: %w", mp.Name, err)
		}
	}

	// Declared accounts are cluster-wide: a name replaces the stored one, and an
	// account the manifest omits stays stored (there is no delete path yet).
	for _, ma := range m.Accounts {
		if err := store.PutAccount(&Account{
			Name:      ma.Name,
			Harness:   ma.Harness,
			Env:       ma.Env,
			Metered:   ma.MeteredOrDefault(),
			Windows:   slices.Clone(ma.Windows),
			CreatedAt: now,
		}); err != nil {
			return fmt.Errorf("apply account %s: %w", ma.Name, err)
		}
	}

	for _, mt := range m.Teams {
		var roles []Role
		for _, mr := range mt.Roles {
			rt := Runtime{
				Name:                 mr.Runtime.Image,
				Command:              mr.Runtime.Command,
				Args:                 mr.Runtime.Args,
				Script:               mr.Runtime.Script,
				Mode:                 mr.Runtime.Mode,
				Prompt:               mr.Runtime.Prompt,
				SuccessorPrompt:      mr.Runtime.SuccessorPrompt,
				FirstRunAnswers:      mr.Runtime.FirstRunAnswers,
				ContextWindow:        mr.Runtime.ContextWindow,
				ContextFeed:          mr.Runtime.ContextFeed,
				PromptArtifactSha256: mr.Runtime.PromptArtifactSha256,
				Env:                  mr.Runtime.Env,
				Backend:              mr.Runtime.Backend,
				AccountLabel:         cmp.Or(mr.Runtime.AccountLabel, mt.AccountLabel),
				Goose:                mr.Runtime.Goose.clone(),
				Freehand:             mr.Runtime.Freehand.clone(),
			}
			rt.Name = mr.Runtime.AdapterName()
			role := Role{
				Name:                 mr.Name,
				Replicas:             mr.Replicas,
				Runtime:              rt,
				RestartPolicy:        RestartAlways,
				MaxRestarts:          mr.MaxRestarts,
				Permissions:          mr.Permissions,
				DangerousPermissions: mr.DangerousPermissions,
				Persona:              mr.Persona,
				GlobalRole:           mr.GlobalRole,
				Supervises:           slices.Clone(mr.Supervises),
				Duties:               slices.Clone(mr.Duties),
				SeatSecrets:          slices.Clone(mr.SeatSecrets),
				Identity:             mr.Identity,
				Policy:               mr.Policy,
				WorkDir:              joinWorkDir(m.Workspace.Root, mr.WorkDir),
				ContainerImage:       mr.ContainerImage,
				SandboxProfile:       mr.SandboxProfile,
				TCCDeny:              mr.TCCDeny,
				Task:                 mr.Task,
				SettingsSources:      mr.SettingsSources,
				Writes:               normalizeWrites(mr.Writes),
				Definition:           mr.Definition,
				Recipe:               mr.Recipe,
				Params:               mr.Params,
				AllowProposal:        mr.AllowProposal,
				ResumeOnBoot:         cloneBoolPtr(mr.ResumeOnBoot),
			}
			if mr.RestartPolicy != "" {
				role.RestartPolicy = RestartPolicy(mr.RestartPolicy)
			}
			if mr.ActivityTimeout != "" {
				d, err := time.ParseDuration(mr.ActivityTimeout)
				if err != nil {
					return fmt.Errorf("parse role %q activity_timeout %q: %w", mr.Name, mr.ActivityTimeout, err)
				}
				role.ActivityTimeout = d
			}
			if mr.HealthCheck != nil {
				timeout := 30 * time.Second
				if HealthCheckType(mr.HealthCheck.Type) == HealthCheckBus {
					timeout = BusHealthTimeout
				}
				if mr.HealthCheck.Timeout != "" {
					d, err := time.ParseDuration(mr.HealthCheck.Timeout)
					if err != nil {
						return fmt.Errorf("parse healthcheck timeout %q: %w", mr.HealthCheck.Timeout, err)
					}
					timeout = d
				}
				threshold := 3
				if mr.HealthCheck.FailureThreshold > 0 {
					threshold = mr.HealthCheck.FailureThreshold
				}
				role.HealthCheck = &HealthCheck{
					Type:             HealthCheckType(mr.HealthCheck.Type),
					Timeout:          timeout,
					FailureThreshold: threshold,
				}
			}
			shift, err := mr.shiftPolicy("team " + mt.Name + " role " + mr.Name)
			if err != nil {
				return fmt.Errorf("apply manifest: %w", err)
			}
			role.Shift = shift
			views, err := mr.views("team " + mt.Name + " role " + mr.Name)
			if err != nil {
				return fmt.Errorf("apply manifest: %w", err)
			}
			role.Views = views
			cadences := mr.cadence
			if cadences == nil {
				// A manifest built in code and not parsed has not been validated.
				cadences, err = validateCadences(mt.Name, mr, time.Now().UTC())
				if err != nil {
					return fmt.Errorf("apply manifest: %w", err)
				}
			}
			role.Cadence = cadences
			if mr.Schedule != nil {
				sched, err := mr.Schedule.policy()
				if err != nil {
					return fmt.Errorf("parse role %q schedule: %w", mr.Name, err)
				}
				role.Schedule = sched
			}
			roles = append(roles, role)
		}

		budget := mt.Budget.Budget()
		team := &Team{
			Name:         mt.Name,
			Workspace:    m.Workspace.Name,
			Roles:        roles,
			Budget:       budget,
			Company:      mt.Company,
			Recipes:      mt.Recipes,
			ResumeOnBoot: cloneBoolPtr(mt.ResumeOnBoot),
			WorkDir:      teamAnchor(m.Workspace.Root, mt.WorkDir),
			Generation:   1,
			Claims:       claim(nil, source, now),
			CreatedAt:    now,
		}
		named[team.Key()] = true
		// Update roles if team already exists; route through the store
		// lock so the mutation doesn't race concurrent readers. The budget
		// moves with the roles: without that line an edited budget applies
		// on create and is silently ignored on every re-apply, while an
		// edited role list takes effect — the worst available split.
		if _, err := store.GetTeam(team.Key()); err == nil {
			if err := store.UpdateTeam(team.Key(), func(live *Team) error {
				for _, k := range live.dropUnknown() {
					m.removed = append(m.removed, team.Key()+": "+k)
				}
				live.Roles = m.keepHolds(team, live.Roles, roles)
				live.Budget = budget
				live.Company = mt.Company
				live.Recipes = mt.Recipes
				live.ResumeOnBoot = cloneBoolPtr(mt.ResumeOnBoot)
				live.Claims = claim(live.Claims, source, now)
				// A team the file names again stops pruning, in the same hold
				// that claims it (docs/design/work-prune.md section 5).
				live.Pruning = nil
				// An apply that declares no placement leaves the anchor the
				// team already has, a legacy stamp (the v1 to v2 migration's
				// record of where a root-less team already ran) included. Any
				// declaration replaces the anchor and so ends the stamp.
				if m.Workspace.Root != "" || mt.WorkDir != "" {
					live.WorkDir = team.WorkDir
					live.WorkDirSource = ""
				}
				return nil
			}); err != nil {
				return fmt.Errorf("apply team %s: %w", mt.Name, err)
			}
		} else {
			if err := store.CreateTeam(team); err != nil {
				return fmt.Errorf("apply team %s: %w", mt.Name, err)
			}
		}
	}

	// Rule 2 runs only once every team the file names has been applied, so an
	// apply that failed part way releases nothing.
	if source != "" {
		if err := store.ReleaseClaims(source, named, now); err != nil {
			return fmt.Errorf("apply manifest: %w", err)
		}
	}

	for _, me := range m.Endpoints {
		ep := &Endpoint{
			Name:      me.Name,
			Workspace: m.Workspace.Name,
			Team:      me.Team,
		}
		if err := store.CreateEndpoint(ep); err != nil && !isAlreadyExists(err) {
			return fmt.Errorf("apply endpoint %s: %w", me.Name, err)
		}
	}

	return nil
}

// claim is the owner record a team the file names takes from this apply. A
// source adds or refreshes its claim and clears any release, since the team is
// claimed again (rule 1); no source sets nil, so the team is never pruned until
// a client with a source applies it (rule 3).
func claim(c *TeamClaims, source string, at time.Time) *TeamClaims {
	if source == "" {
		return nil
	}
	if c == nil {
		c = &TeamClaims{}
	}
	if c.Sources == nil {
		c.Sources = map[string]time.Time{}
	}
	c.Sources[source] = at
	c.ReleasedBy, c.ReleasedAt = "", time.Time{}
	return c
}

func isAlreadyExists(err error) bool {
	return err != nil && err.Error() != "" && contains(err.Error(), "already exists")
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchString(s, substr)
}

func searchString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// settingsSourceNames are the Claude Code settings sources a role may declare.
// marvel passes them as given and does not interpret the files they name.
var settingsSourceNames = map[string]bool{"user": true, "project": true, "local": true}

// CheckExposure refuses a manifest that would cast a role whose slot has read a
// function the role writes, so marvel work cannot start a writer the gate would
// hold. It asks the same gate as every spawn path, ExposureVerdict, once per
// role that declares writes, and names the slot it refused.
func (m *Manifest) CheckExposure(src ExposureReader) error {
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			if len(r.Writes) == 0 {
				continue
			}
			role := Role{Name: r.Name, Writes: normalizeWrites(r.Writes)}
			if held, reason := ExposureVerdict(src, m.Workspace.Name, t.Name, &role); held {
				return fmt.Errorf("exposure: %s/%s: %s", m.Workspace.Name, t.Name, reason)
			}
		}
	}
	return nil
}

// validateWrites refuses a writes list the exposure gate could not match: an
// empty name matches nothing, and a name twice, in any case or with edge space,
// says the author lost track.
func validateWrites(where string, writes []string) error {
	seen := make(map[string]bool, len(writes))
	for _, w := range writes {
		if NormalizeFunction(w) == "" {
			return fmt.Errorf("%s.writes: an entry is empty", where)
		}
		n, cerr := CheckFunction(w)
		if cerr != nil {
			return fmt.Errorf("%s.writes: %w", where, cerr)
		}
		if seen[n] {
			return fmt.Errorf("%s.writes: %q appears twice (names compare without case or edge space)", where, w)
		}
		seen[n] = true
	}
	return nil
}

// normalizeWrites returns the writes list in the one spelling the gate compares,
// or nil for an empty list. validateWrites has already refused repeats.
func normalizeWrites(writes []string) []string {
	if len(writes) == 0 {
		return nil
	}
	out := make([]string, len(writes))
	for i, w := range writes {
		out[i] = NormalizeFunction(w)
	}
	return out
}

// validateSettingsSources refuses a declaration the harness would reject or
// that says nothing: an empty list, an unknown source, a repeat.
func validateSettingsSources(where string, sources []string) error {
	if sources == nil {
		return nil
	}
	if len(sources) == 0 {
		return fmt.Errorf("%s.settings_sources is empty; omit it for the default", where)
	}
	seen := make(map[string]bool, len(sources))
	for _, v := range sources {
		if !settingsSourceNames[v] {
			return fmt.Errorf("%s.settings_sources: %q is not a settings source (valid: user, project, local)", where, v)
		}
		if seen[v] {
			return fmt.Errorf("%s.settings_sources: %q appears twice", where, v)
		}
		seen[v] = true
	}
	return nil
}

// validatePolicySettingsFile checks a policy's settings_file: a policy carries
// inline settings or a file, never both, and the path is absolute or under the
// home directory, since a relative path would resolve against the daemon's
// working directory.
func validatePolicySettingsFile(i int, p ManifestPolicy) error {
	if p.SettingsFile == "" {
		return nil
	}
	if len(p.Settings) > 0 {
		return fmt.Errorf("policy[%d] %q: settings and settings_file are exclusive; a policy carries one or the other", i, p.Name)
	}
	if !strings.HasPrefix(p.SettingsFile, "/") && !strings.HasPrefix(p.SettingsFile, "~/") {
		return fmt.Errorf("policy[%d] %q: settings_file %q must be an absolute path or start with ~/", i, p.Name, p.SettingsFile)
	}
	return nil
}

// validSha256Hex reports whether s is 64 hexadecimal characters, in either case.
func validSha256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(s[i])) {
			return false
		}
	}
	return true
}

// cloneBoolPtr copies an optional setting, so a stored team and the manifest it
// came from never share the pointer.
func cloneBoolPtr(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// libraryKeyWithoutDefinition names a role key that only a definition gives a
// meaning, set on a role that names none, or "" when there is none.
func libraryKeyWithoutDefinition(r ManifestRole) string {
	switch {
	case r.Definition != "":
		return ""
	case r.Recipe != "":
		return "recipe"
	case r.Params != nil:
		return "params"
	case r.AllowProposal:
		return "allow_proposal"
	}
	return ""
}
