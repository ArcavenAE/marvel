package api

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// A role's write scope (docs/design/seat-write-scope.md). The manifest names
// write_paths; apply records what each entry is on this host, and a launch
// renders its profile from that record.

// ScopeEntry is one recorded entry of write_paths: its real path, and whether
// it is a folder or one file.
type ScopeEntry struct {
	Path   string `json:"path" toml:"path"`
	Folder bool   `json:"folder" toml:"folder"`
}

// WriteScope is what apply recorded for a role that declares write_paths.
// GitDir is the .git folder of the role's own clone when an entry lists it; it
// is not among Entries.
type WriteScope struct {
	WorkDir string       `json:"workdir" toml:"workdir"`
	Entries []ScopeEntry `json:"entries,omitempty" toml:"entries,omitempty"`
	GitDir  string       `json:"git_dir,omitempty" toml:"git_dir,omitempty"`
}

// StartRecord is what one launch was given: the write scope it was staged
// with, nil for a seat with none, and its per-session handoff folder.
type StartRecord struct {
	Scope      *WriteScope `json:"scope,omitempty" toml:"scope,omitempty"`
	HandoffDir string      `json:"handoff_dir,omitempty" toml:"handoff_dir,omitempty"`
	// Profile is the role's own profile text as a scoped start staged it,
	// empty when the role named none. A run of the seat is composed from it.
	Profile string `json:"profile,omitempty" toml:"profile,omitempty"`
}

// ScopeHost is what the scope checks need to know about the host.
type ScopeHost struct {
	// HomeBases are the folders marvel puts harness homes under.
	HomeBases  []string
	GOOS       string
	Home       string // the home of the user marvel runs as
	MarvelHome string
	// CodexOverride returns the first codex argument that would set a sandbox
	// or approval posture, or "".
	CodexOverride func(args []string) string
	// WorkspaceRoot is the stored root of a workspace, for a role that names no
	// working directory of its own.
	WorkspaceRoot func(workspace string) string
	// Sessions are the daemon's sessions. A live one with a start record is
	// held to what it was started with, whatever its role says today.
	Sessions []Session
	// asking is the role whose own live seats are no bar to it.
	asking string
}

// The paths refused at the top of each write path, in any letter case.
var scopeProtected = []string{".git", ".agents", ".codex", ".aws"}

// scopeRole is one role's reach: the folders and files another role's clone
// must not hold, lie in or be.
type scopeRole struct {
	name  string // workspace/team/role
	paths []string
	live  string // workspace/session, for the record of a live seat
}

func roleKey(s Session) string { return s.Workspace + "/" + s.Team + "/" + s.Role }

// started are the live sessions that carry a start record. One with none was
// launched before any seat held a write scope, so it claims no clone.
func (h ScopeHost) started() []Session {
	var out []Session
	for _, s := range h.Sessions {
		if s.State.CountsAsAlive() && s.Started != nil {
			out = append(out, s)
		}
	}
	return out
}

func liveReach(h ScopeHost) []scopeRole {
	var out []scopeRole
	for _, s := range h.started() {
		r := scopeRole{name: roleKey(s), live: s.Workspace + "/" + s.Name}
		if s.WorkDir != "" {
			r.paths = append(r.paths, s.WorkDir)
		}
		if scope := s.Started.Scope; scope != nil {
			r.paths = append(r.paths, scope.WorkDir)
			for _, e := range scope.Entries {
				r.paths = append(r.paths, e.Path)
			}
		}
		out = append(out, r)
	}
	return out
}

// throughTheOldSeat is the way past a live seat's claim.
const throughTheOldSeat = "apply without the old role (or scale it to 0), wait for the seat to end, then apply again"

// CheckLiveGit refuses a path that reaches a clone whose git folder a live
// seat of another role than self was started with.
func CheckLiveGit(h ScopeHost, paths []string, self string) error {
	for _, s := range h.started() {
		scope := s.Started.Scope
		if scope == nil || scope.GitDir == "" || roleKey(s) == self {
			continue
		}
		for _, p := range paths {
			if real := realOr(p); p != "" && (pathWithin(real, scope.WorkDir) || pathWithin(scope.WorkDir, real)) {
				return fmt.Errorf("%q is in the clone of live session %s/%s, which holds its git folder, is that clone or contains it; "+throughTheOldSeat, real, s.Workspace, s.Name)
			}
		}
	}
	return nil
}

func pathWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// realOr is the real path of p. Where p cannot be opened, the longest part
// that can is resolved and the rest is added as written.
func realOr(p string) string {
	clean := filepath.Clean(p)
	if p == "" {
		return clean
	}
	rest := ""
	for at := clean; ; at = filepath.Dir(at) {
		if r, err := RealPath(at); err == nil {
			return filepath.Join(r, rest)
		}
		if filepath.Dir(at) == at {
			return clean
		}
		rest = filepath.Join(filepath.Base(at), rest)
	}
}

func cleanBytes(p string) bool {
	for i := 0; i < len(p); i++ {
		if c := p[i]; c < 0x20 || c == 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// realAsWritten refuses a path that is not written as its real path.
func realAsWritten(p string) (fs.FileInfo, error) {
	real, err := RealPath(p)
	if err != nil {
		return nil, fmt.Errorf("%q does not exist or cannot be opened: %w", p, err)
	}
	if real != p {
		return nil, fmt.Errorf("%q is not written as its real path, %q", p, real)
	}
	return os.Lstat(p)
}

// forbidden refuses a path that is, or contains, the user's home, marvel's home
// or /, or that lies inside marvel's home.
func (h ScopeHost) forbidden(p string) error {
	home, marvel := realOr(h.Home), realOr(h.MarvelHome)
	switch {
	case p == "/":
		return errors.New(`"/" cannot be a write path`)
	case h.Home != "" && pathWithin(home, p):
		return fmt.Errorf("%q is, or contains, the home %q", p, home)
	case h.MarvelHome != "" && (pathWithin(p, marvel) || pathWithin(marvel, p)):
		return fmt.Errorf("%q is, contains or lies inside marvel's home %q", p, marvel)
	}
	for _, base := range h.HomeBases {
		if b := realOr(base); pathWithin(p, b) || pathWithin(b, p) {
			return fmt.Errorf("%q is, contains or lies inside a harness home base, %q", p, b)
		}
	}
	return nil
}

func linkCount(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink) //nolint:unconvert // uint16 on darwin
	}
	return 1
}

// RecordWriteScopes runs every apply refusal of section 3 for each role that
// declares write_paths, and records what each entry is. existing are the teams
// the daemon already holds. Nothing is followed, so a scope moves only when
// somebody writes another path in the manifest.
func (m *Manifest) RecordWriteScopes(h ScopeHost, existing []Team) error {
	replaced := m.replacedTeams()
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			paths := []string{m.workDirOf(t, r)}
			if r.WritePaths != nil {
				for _, p := range *r.WritePaths {
					if !filepath.IsAbs(p) {
						p = filepath.Join(paths[0], p)
					}
					paths = append(paths, p)
				}
			}
			h.asking = m.Workspace.Name + "/" + t.Name + "/" + r.Name
			if err := CheckStoredGit(h, paths, existing, replaced); err != nil {
				return fmt.Errorf("team %q role %q: %w", t.Name, r.Name, err)
			}
		}
	}
	for i := range m.Teams {
		for j := range m.Teams[i].Roles {
			r := &m.Teams[i].Roles[j]
			if r.WritePaths == nil {
				continue
			}
			scope, err := m.recordScope(h, m.Teams[i], *r, existing)
			if err != nil {
				return fmt.Errorf("team %q role %q: write_paths: %w", m.Teams[i].Name, r.Name, err)
			}
			r.writeScope = scope
		}
	}
	return m.checkProfileFiles(h, existing)
}

// replacedTeams are the stored teams this apply replaces. An apply replaces a
// team's whole role list, so none of its stored roles outlives it.
func (m *Manifest) replacedTeams() map[string]bool {
	out := map[string]bool{}
	for _, t := range m.Teams {
		out[m.Workspace.Name+"/"+t.Name] = true
	}
	return out
}

// WalkPath resolves p one part at a time from the root, following every link,
// so ".." is taken from where the link before it leads. visit is called for
// each part passed, with its place in the volume's own spelling, whether it is
// a link, and how many links were followed before it; an error from visit ends
// the walk and is returned. end and hops say where the walk got to and how many
// links it followed. A part that is not there, or too many links, is an error
// that wraps fs.ErrNotExist.
func WalkPath(p string, visit func(place string, link bool, hops int) error) (end string, hops int, err error) {
	sep := string(filepath.Separator)
	at, rest := sep, strings.Split(p, sep)
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, part)
		fi, lerr := os.Lstat(next)
		if lerr != nil {
			return at, hops, fmt.Errorf("%q: %w", next, fs.ErrNotExist)
		}
		link := fi.Mode()&fs.ModeSymlink != 0
		if err := visit(filepath.Join(realOr(at), part), link, hops); err != nil {
			return at, hops, err
		}
		if !link {
			at = next
			continue
		}
		to, rerr := os.Readlink(next)
		if hops++; rerr != nil || hops > 16 {
			return at, hops, fmt.Errorf("%q: %w", next, fs.ErrNotExist)
		}
		if filepath.IsAbs(to) {
			at = sep
		}
		rest = append(strings.Split(to, sep), rest...)
	}
	return realOr(at), hops, nil
}

// placesOnTheWay are where path leads, and every link on the way there with
// whatever is passed after the first. A walk that ends in an error after a link
// is an error, since what lies past that point was not seen.
func placesOnTheWay(path string) ([]string, error) {
	out := []string{realOr(path), filepath.Join(realOr(filepath.Dir(path)), filepath.Base(path))}
	end, hops, err := WalkPath(path, func(place string, link bool, hops int) error {
		if link || hops > 0 {
			out = append(out, place)
		}
		return nil
	})
	switch {
	case err == nil:
		out = append(out, end)
	case hops > 0:
		return nil, err
	}
	return out, nil
}

// RoleProfile is a role and a file it names that no seat may write: its
// sandbox profile or its guard.
type RoleProfile struct{ Role, Kind, Path string }

const (
	profileFile = "sandbox profile"
	guardFile   = "guard file"
)

// roleFiles are the files a role names.
func roleFiles(role, profile string, freehand *FreehandRuntime) []RoleProfile {
	var out []RoleProfile
	if profile != "" {
		out = append(out, RoleProfile{role, profileFile, profile})
	}
	if freehand != nil && freehand.Guard != "" {
		out = append(out, RoleProfile{role, guardFile, freehand.Guard})
	}
	return out
}

// StoredProfiles are the profile and guard files of the stored roles, skip
// holding the teams being replaced.
func StoredProfiles(teams []Team, skip map[string]bool) []RoleProfile {
	var out []RoleProfile
	for _, t := range teams {
		for _, r := range t.Roles {
			if !skip[t.Workspace+"/"+t.Name] {
				out = append(out, roleFiles(t.Workspace+"/"+t.Name+"/"+r.Name, r.SandboxProfile, r.Runtime.Freehand)...)
			}
		}
	}
	return out
}

// CheckProfileFiles refuses an entry or a handoff folder that covers a role's
// own profile or guard file, or any link on the way to it from the path the
// role names, and a path that cannot be followed to its end.
func CheckProfileFiles(entries []ScopeEntry, handoffDir string, profiles []RoleProfile) error {
	// A folder covers what is beneath it; the folder itself is not on the way.
	under := func(at, folder string) bool { return at != folder && pathWithin(at, folder) }
	for _, p := range profiles {
		places, err := placesOnTheWay(p.Path)
		if err != nil {
			return fmt.Errorf("the path to the %s of %s, %q, cannot be followed to its end: %w", p.Kind, p.Role, p.Path, err)
		}
		for _, at := range places {
			covered := handoffDir != "" && under(at, realOr(handoffDir))
			for _, e := range entries {
				covered = covered || (e.Folder && under(at, e.Path)) || (!e.Folder && at == e.Path)
			}
			if covered {
				return fmt.Errorf("the seat could write the %s of %s, %q, or a link on the way to it", p.Kind, p.Role, p.Path)
			}
		}
	}
	return nil
}

// checkProfileFiles is that rule at apply: every scope that will stand beside
// every profile that will.
func (m *Manifest) checkProfileFiles(h ScopeHost, existing []Team) error {
	replaced := m.replacedTeams()
	profiles := StoredProfiles(existing, replaced)
	var scopes []*WriteScope
	for _, t := range m.Teams {
		for _, r := range t.Roles {
			profiles = append(profiles, roleFiles(m.Workspace.Name+"/"+t.Name+"/"+r.Name, r.SandboxProfile, r.Runtime.Freehand)...)
			if r.writeScope != nil {
				scopes = append(scopes, r.writeScope)
			}
		}
	}
	for _, t := range existing {
		for _, r := range t.Roles {
			if r.WriteScope != nil && !replaced[t.Workspace+"/"+t.Name] {
				scopes = append(scopes, r.WriteScope)
			}
		}
	}
	for _, s := range h.started() {
		if s.Started.Scope != nil {
			scopes = append(scopes, s.Started.Scope)
		}
	}
	for _, scope := range scopes {
		if err := CheckProfileFiles(scope.Entries, "", profiles); err != nil {
			return fmt.Errorf("write_paths: %w", err)
		}
	}
	return nil
}

func (m *Manifest) workDirOf(t ManifestTeam, r ManifestRole) string {
	for _, d := range []string{r.WorkDir, t.WorkDir} {
		if d != "" {
			return joinWorkDir(m.Workspace.Root, d)
		}
	}
	return m.Workspace.Root
}

func (m *Manifest) recordScope(h ScopeHost, t ManifestTeam, r ManifestRole, existing []Team) (*WriteScope, error) {
	codex := r.Runtime.AdapterName() == "codex"
	switch {
	case h.Home == "" || h.MarvelHome == "":
		return nil, errors.New("the user's home or marvel's home is not known, so no path can be checked against it")
	case h.GOOS != "darwin":
		return nil, errors.New("the key works on macOS only")
	case r.TCCDeny != nil && !*r.TCCDeny:
		return nil, errors.New("tcc_deny = false cannot be used with it")
	case codex && r.Permissions != "":
		return nil, errors.New("a codex role cannot also set permissions")
	case codex && h.CodexOverride != nil && h.CodexOverride(r.Runtime.Args) != "":
		return nil, fmt.Errorf("a codex role cannot also pass %s", h.CodexOverride(r.Runtime.Args))
	case Placement(m.Workspace.Placement) == PlacementContainer:
		return nil, errors.New("it cannot be used with a container placement")
	}
	work := m.workDirOf(t, r)
	if work == "" {
		return nil, errors.New("the role has no working directory")
	}
	if !cleanBytes(work) {
		return nil, errors.New("the working directory holds a quote, a backslash or a control character")
	}
	if fi, err := realAsWritten(work); err != nil {
		return nil, fmt.Errorf("the working directory: %w", err)
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("the working directory %q is not a folder", work)
	}
	scope := &WriteScope{WorkDir: work}
	ownGit := filepath.Join(work, ".git")
	for _, raw := range *r.WritePaths {
		if !cleanBytes(raw) {
			return nil, fmt.Errorf("%q holds a quote, a backslash or a control character", raw)
		}
		if raw == "" || filepath.Clean(raw) != raw {
			return nil, fmt.Errorf("%q is not a clean path", raw)
		}
		p := raw
		if !filepath.IsAbs(p) {
			p = filepath.Join(work, p)
		}
		fi, err := realAsWritten(p)
		if err != nil {
			return nil, err
		}
		if err := h.forbidden(p); err != nil {
			return nil, err
		}
		inGit := slices.ContainsFunc(strings.Split(p, "/"), func(c string) bool { return strings.EqualFold(c, ".git") })
		switch {
		case p == ownGit && fi.IsDir():
			scope.GitDir = p
			continue
		case inGit:
			return nil, fmt.Errorf("%q is in a .git folder; only the .git folder of the role's own clone can be listed, whole", p)
		case !fi.IsDir() && !fi.Mode().IsRegular():
			return nil, fmt.Errorf("%q is neither a folder nor a file", p)
		case !fi.IsDir() && linkCount(fi) > 1:
			return nil, fmt.Errorf("%q has more than one hard link", p)
		}
		scope.Entries = append(scope.Entries, ScopeEntry{Path: p, Folder: fi.IsDir()})
	}
	for _, outer := range scope.Entries {
		for _, e := range scope.Entries {
			rel, err := filepath.Rel(outer.Path, e.Path)
			if err != nil || !outer.Folder || rel == "." || !pathWithin(e.Path, outer.Path) {
				continue
			}
			top, _, _ := strings.Cut(rel, "/")
			if slices.ContainsFunc(scopeProtected, func(n string) bool { return strings.EqualFold(n, top) }) {
				return nil, fmt.Errorf("%q is in a protected path of %q", e.Path, outer.Path)
			}
		}
	}
	if err := h.recordHandoff(t, r, scope); err != nil {
		return nil, fmt.Errorf("the handoff path: %w", err)
	}
	if scope.GitDir != "" {
		self := m.Workspace.Name + "/" + t.Name + "/" + r.Name
		roles := append(m.reach(h, existing), liveReach(h)...)
		if err := checkGitFolder(scope.GitDir, work, r.Replicas, self, roles); err != nil {
			return nil, err
		}
	}
	return scope, nil
}

// seatsFolder is the folder of marvel's home that seats own; marvel keeps
// nothing of its own in it.
const seatsFolder = "seats"

// CheckHandoffOwner holds a start whose per-session handoff folder is also
// another live session's, or, inside marvel's home, is not this session's own.
func CheckHandoffOwner(h ScopeHost, folder string, sess Session, sessions []Session, teams []Team) error {
	inMarvel := h.MarvelHome != "" && pathWithin(folder, realOr(h.MarvelHome))
	if inMarvel && folder != filepath.Join(realOr(h.MarvelHome), seatsFolder, sess.Name) {
		return fmt.Errorf("%q is not this session's folder under %s/", folder, seatsFolder)
	}
	for _, o := range sessions {
		if o.Key() == sess.Key() || !o.State.CountsAsAlive() {
			continue
		}
		if !inMarvel && o.Started == nil && o.PaneID != "" {
			if why := unrecordedClaim(folder, sess, o, teams); why != "" {
				return fmt.Errorf("live session %s/%s has no record of its start and %s; restart it", o.Workspace, o.Name, why)
			}
		}
		// Under seats/ the name is the folder; elsewhere what the other seat
		// was started with, and its role's template, say where it writes.
		started := o.Started != nil && o.Started.HandoffDir != "" && realOr(o.Started.HandoffDir) == folder
		if theirs, known := handoffFolderOf(o, teams); started || (inMarvel && o.Name == sess.Name) || (known && realOr(theirs) == folder) {
			return fmt.Errorf("another live session has the same handoff folder, %s/%s", o.Workspace, o.Name)
		}
	}
	return nil
}

// unrecordedClaim says why a live seat with no start record could own folder,
// or "" when it cannot.
func unrecordedClaim(folder string, sess, o Session, teams []Team) string {
	if o.Name == sess.Name {
		return "this folder carries its name"
	}
	for _, t := range teams {
		if t.Workspace != o.Workspace || t.Name != o.Team {
			continue
		}
		for _, r := range t.Roles {
			if r.Name != o.Role {
				continue
			}
			if r.Shift == nil || r.Shift.Handoff == "" {
				return ""
			}
			p, err := ExpandHandoffPath(r.Shift.Handoff, o.Name)
			switch {
			case err != nil || !filepath.IsAbs(p):
				return "its role's handoff template cannot be read"
			case realOr(filepath.Dir(p)) == folder:
				return "its role's template gives this folder"
			}
			return ""
		}
	}
	return "its role is gone"
}

// handoffFolderOf is where a session's role has it write its handoff.
func handoffFolderOf(s Session, teams []Team) (string, bool) {
	for _, t := range teams {
		if t.Workspace != s.Workspace || t.Name != s.Team {
			continue
		}
		for _, r := range t.Roles {
			if r.Name != s.Role || r.Shift == nil || r.Shift.Handoff == "" {
				continue
			}
			p, err := ExpandHandoffPath(r.Shift.Handoff, s.Name)
			if err != nil {
				return "", false
			}
			return filepath.Dir(p), true
		}
	}
	return "", false
}

// ProtectedNames are refused at the top of each write path (section 4).
var ProtectedNames = []string{".git", ".agents", ".codex", ".aws"}

// inProtectedName reports whether any element of p is a protected name, in any
// spelling the volume folds to it.
func inProtectedName(p string) bool {
	return slices.ContainsFunc(strings.Split(p, "/"), func(c string) bool {
		return slices.ContainsFunc(ProtectedNames, func(n string) bool { return strings.EqualFold(c, n) })
	})
}

// CheckStoredGit refuses a working directory or write path that reaches a clone
// whose git folder a stored role lists, or a live seat was started with. skip
// holds the stored teams being replaced; it does not reach live seats.
func CheckStoredGit(h ScopeHost, paths []string, teams []Team, skip map[string]bool) error {
	for _, t := range teams {
		for _, r := range t.Roles {
			owner := t.Workspace + "/" + t.Name + "/" + r.Name
			if skip[t.Workspace+"/"+t.Name] || r.WriteScope == nil || r.WriteScope.GitDir == "" {
				continue
			}
			clone := r.WriteScope.WorkDir
			for _, p := range paths {
				if real := realOr(p); p != "" && (pathWithin(real, clone) || pathWithin(clone, real)) {
					return fmt.Errorf("%q is in the clone of %s, which lists its git folder, is that clone or contains it", real, owner)
				}
			}
		}
	}
	return CheckLiveGit(h, paths, h.asking)
}

// recordHandoff applies section 4's rule for the handoff path: with {session}
// in its folder part the folder is the seat's own and is refused as an entry
// would be; any other path must be covered by write_paths.
func (h ScopeHost) recordHandoff(t ManifestTeam, r ManifestRole, scope *WriteScope) error {
	policy, err := r.shiftPolicy("team " + t.Name + " role " + r.Name)
	if err != nil || policy == nil || policy.Handoff == "" {
		return err
	}
	path := policy.Handoff
	// "~/" is the home marvel itself reads the handoff from (ExpandHandoffPath).
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, rest)
	}
	if inProtectedName(filepath.Dir(path)) {
		return fmt.Errorf("%q is in a protected path (%s)", path, strings.Join(ProtectedNames, ", "))
	}
	if !cleanBytes(path) {
		return errors.New("it holds a quote, a backslash or a control character")
	}
	// Inside marvel's home, one folder is allowed and no other.
	inMarvel := h.MarvelHome != "" && (pathWithin(path, h.MarvelHome) || pathWithin(path, realOr(h.MarvelHome)))
	if inMarvel {
		if filepath.Dir(path) != filepath.Join(realOr(h.MarvelHome), seatsFolder, "{session}") {
			return fmt.Errorf("%q lies inside marvel's home: only %s/{session}/ may hold a handoff there", path, seatsFolder)
		}
	}
	before, _, perSeat := strings.Cut(filepath.Dir(path), "{session}")
	if !perSeat {
		for _, e := range scope.Entries {
			if path == e.Path || (e.Folder && pathWithin(path, e.Path)) {
				return nil
			}
		}
		return fmt.Errorf("%q has no {session} in its folder part and write_paths does not cover it", path)
	}
	// The part before the {session} element is checked as far as it exists; the
	// rest is made at the start without following a link.
	fixed := filepath.Clean(before)
	if !strings.HasSuffix(before, "/") {
		fixed = filepath.Dir(before)
	}
	for p := fixed; p != "/"; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if _, err := realAsWritten(p); err != nil {
			return err
		}
		break
	}
	// The folder itself is one level or more below fixed, so fixed may hold
	// neither home only when it is not above them.
	if h.Home != "" && pathWithin(realOr(h.Home), filepath.Dir(path)) {
		return fmt.Errorf("the folder of %q is, or contains, the home", path)
	}
	return nil
}

// reach is what every other role may write or starts in: the roles of this
// apply, and those of the stored teams it does not replace.
func (m *Manifest) reach(h ScopeHost, existing []Team) []scopeRole {
	var out []scopeRole
	replaced := map[string]bool{}
	for _, t := range m.Teams {
		replaced[m.Workspace.Name+"/"+t.Name] = true
		for _, r := range t.Roles {
			work := m.workDirOf(t, r)
			s := scopeRole{name: m.Workspace.Name + "/" + t.Name + "/" + r.Name, paths: []string{work}}
			if r.WritePaths != nil {
				for _, p := range *r.WritePaths {
					if !filepath.IsAbs(p) {
						p = filepath.Join(work, p)
					}
					s.paths = append(s.paths, p)
				}
			}
			out = append(out, s)
		}
	}
	for _, s := range storedReach(h, existing) {
		if !replaced[s.name[:strings.LastIndex(s.name, "/")]] {
			out = append(out, s)
		}
	}
	return out
}

func storedReach(h ScopeHost, teams []Team) []scopeRole {
	var out []scopeRole
	for _, t := range teams {
		for _, r := range t.Roles {
			work := r.WorkDir
			if work == "" {
				work = t.WorkDir
			}
			if work == "" && h.WorkspaceRoot != nil {
				work = h.WorkspaceRoot(t.Workspace)
			}
			s := scopeRole{name: t.Workspace + "/" + t.Name + "/" + r.Name}
			if work != "" {
				s.paths = append(s.paths, work)
			}
			if r.WriteScope != nil {
				for _, e := range r.WriteScope.Entries {
					s.paths = append(s.paths, e.Path)
				}
			}
			out = append(out, s)
		}
	}
	return out
}

// gitFiles are the granted files of a listed git folder, each also with .lock.
var gitFiles = []string{"index", "HEAD", "ORIG_HEAD", "COMMIT_EDITMSG", "FETCH_HEAD", "AUTO_MERGE", "packed-refs"}

// secondLookWait is how long the check waits before it looks again at an object
// with a second link: git gives a new object one for a moment.
const secondLookWait = 200 * time.Millisecond

// checkGitFolder is section 4's conditions for a listed git folder, at apply
// and at every start.
func checkGitFolder(git, work string, replicas int, self string, roles []scopeRole) error {
	if git != filepath.Join(work, ".git") {
		return fmt.Errorf("%q is not the .git folder of the role's own working directory", git)
	}
	if replicas > 1 {
		return fmt.Errorf("a role that lists its git folder has one replica, not %d", replicas)
	}
	for _, r := range roles {
		if r.name == self {
			continue
		}
		for _, p := range r.paths {
			if real := realOr(p); pathWithin(real, work) || pathWithin(work, real) {
				if r.live != "" {
					return fmt.Errorf("live session %s has %q, which is in the clone, is the clone or contains it; "+throughTheOldSeat, r.live, real)
				}
				return fmt.Errorf("the other role %s has %q, which is in the clone, is the clone or contains it", r.name, real)
			}
		}
	}
	if _, err := realAsWritten(git); err != nil {
		return err
	}
	if e, err := os.ReadDir(filepath.Join(git, "worktrees")); err == nil && len(e) > 0 {
		return fmt.Errorf("%q has worktrees", git)
	}
	for name, what := range map[string]string{
		"objects/info/alternates": "uses alternates",
		"shallow":                 "is shallow",
		"reftable":                "uses reftable",
	} {
		if _, err := os.Lstat(filepath.Join(git, name)); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%q %s", git, what)
		}
	}
	// Listed and matched by name: the clone's path is not a pattern.
	var names []string
	listing, err := os.ReadDir(git)
	if err != nil {
		return err
	}
	for _, e := range listing {
		if n := e.Name(); strings.HasPrefix(n, "next-index-") && strings.HasSuffix(n, ".lock") {
			names = append(names, filepath.Join(git, n))
		}
	}
	for _, f := range gitFiles {
		names = append(names, filepath.Join(git, f), filepath.Join(git, f+".lock"))
	}
	for _, p := range append(names, filepath.Join(git, "packed-refs.new")) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%q is a symbolic link", p)
		}
	}
	for _, dir := range []string{"objects", "refs", "logs"} {
		err := filepath.WalkDir(filepath.Join(git, dir), func(p string, d fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				return err
			case d.Type()&fs.ModeSymlink != 0:
				return fmt.Errorf("%q is a symbolic link", p)
			case dir != "objects" || !d.Type().IsRegular():
				return nil
			}
			fi, err := d.Info()
			if err == nil && linkCount(fi) > 1 {
				time.Sleep(secondLookWait)
				fi, err = os.Lstat(p)
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err == nil && linkCount(fi) > 1 {
				return fmt.Errorf("object %q has more than one hard link", p)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// CheckScopeAtStart holds a launch whose recorded scope is no longer what apply
// recorded. all are the daemon's teams.
func CheckScopeAtStart(h ScopeHost, team Team, role Role, all []Team) error {
	if h.Home == "" || h.MarvelHome == "" {
		return errors.New("the user's home or marvel's home is not known")
	}
	s := role.WriteScope
	if s == nil {
		return errors.New("no write scope was recorded at apply; apply the manifest again")
	}
	if fi, err := realAsWritten(s.WorkDir); err != nil {
		return fmt.Errorf("the working directory: %w", err)
	} else if !fi.IsDir() {
		return fmt.Errorf("the working directory %q is not a folder", s.WorkDir)
	}
	for _, e := range s.Entries {
		fi, err := realAsWritten(e.Path)
		switch {
		case err != nil:
			return err
		case fi.IsDir() != e.Folder:
			return fmt.Errorf("%q is no longer the kind apply recorded", e.Path)
		case !e.Folder && linkCount(fi) > 1:
			return fmt.Errorf("%q has more than one hard link", e.Path)
		}
	}
	if s.GitDir == "" {
		return nil
	}
	self := team.Workspace + "/" + team.Name + "/" + role.Name
	return checkGitFolder(s.GitDir, s.WorkDir, role.Replicas, self, append(storedReach(h, all), liveReach(h)...))
}
