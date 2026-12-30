package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/shorttmp"
)

// The C3 tape (docs/media/c3.tape) and its committed transcript
// (docs/media/c3.txt, written by scripts/c3-transcript.sh) record a keepawake
// session on a Mac: marvel runs /usr/bin/caffeinate as a session, and the tape
// reads what pmset reports before a kill, after it, and while the cluster is
// suspended, then scales the role to 0 and reads pmset once more. The transcript
// records whatever the run printed; nothing in these tests decides what a page
// may claim from it, with one exception: the last pmset listing must hold no
// caffeinate entry, because the page's "how to stop it" line names the scale
// step and so claims the Mac can sleep after it (director's call 01M8MHPPC2).
// TestC3TranscriptEndsWithNoCaffeinateEntry holds that one outcome. The tests hold the tape and the
// transcript together, hold the manifest to the one marvel-demo carries, and
// keep the recording from changing the host it runs on. They share no helper
// with the E1 or M3 tests.

const (
	c3Key      = "host/keepawake-caffeinate-g1-0"
	c3Team     = "host/keepawake"
	c3Manifest = "examples/keepawake.toml"
)

// c3Beat is one command of the story: how the tape types it and how the
// transcript records it.
type c3Beat struct {
	name string
	cmd  string
}

var c3Beats = []c3Beat{
	{"apply the manifest", "marvel work " + c3Manifest},
	{"sessions before the kill", "marvel get sessions"},
	{"assertions before the kill", "pmset -g assertions"},
	{"kill the session", "marvel kill " + c3Key},
	{"sessions after the kill", "marvel get sessions"},
	{"assertions after the kill", "pmset -g assertions"},
	{"suspend", "marvel suspend --yes"},
	{"assertions while suspended", "pmset -g assertions"},
	{"resume", "marvel resume"},
	{"sessions after the resume", "marvel get sessions"},
	{"let the Mac sleep", "marvel scale " + c3Team + " --role caffeinate --replicas 0"},
	{"assertions after the scale to zero", "pmset -g assertions"},
}

// c3Commands returns the marvel and pmset commands a tape shows (each Type of a
// line entered while the recording is not hidden), or the "$ " lines of a
// transcript when transcript is true.
func c3Commands(text string, transcript bool) []string {
	var out []string
	hidden := false
	for _, line := range strings.Split(text, "\n") {
		if transcript {
			if cmd, ok := strings.CutPrefix(line, "$ "); ok && (strings.HasPrefix(cmd, "marvel ") || strings.HasPrefix(cmd, "pmset ")) {
				out = append(out, strings.TrimRight(cmd, " "))
			}
			continue
		}
		line = strings.TrimSpace(line)
		switch {
		case line == "Hide":
			hidden = true
		case line == "Show":
			hidden = false
		case !hidden && strings.HasPrefix(line, "Type"):
			_, rest, ok := strings.Cut(line, " ")
			rest = strings.TrimSpace(rest)
			if !ok || rest == "" || !strings.ContainsRune("\"'`", rune(rest[0])) {
				continue
			}
			end := strings.LastIndexByte(rest, rest[0])
			if end <= 0 || !strings.Contains(rest[end+1:], "Enter") {
				continue
			}
			if cmd := rest[1:end]; strings.HasPrefix(cmd, "marvel ") || strings.HasPrefix(cmd, "pmset ") {
				out = append(out, cmd)
			}
		}
	}
	return out
}

// c3Hidden returns the commands a tape types while the recording is hidden.
func c3Hidden(tape string) []string {
	var out []string
	hidden := false
	for _, line := range strings.Split(tape, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "Hide":
			hidden = true
		case line == "Show":
			hidden = false
		case hidden && strings.HasPrefix(line, "Type "):
			rest := strings.TrimSpace(strings.TrimPrefix(line, "Type "))
			if rest == "" || !strings.ContainsRune("\"'`", rune(rest[0])) {
				continue
			}
			if end := strings.LastIndexByte(rest, rest[0]); end > 0 && strings.Contains(rest[end+1:], "Enter") {
				out = append(out, rest[1:end])
			}
		}
	}
	return out
}

type c3Block struct {
	cmd string
	out []string
}

// c3Blocks splits a transcript into its commands and what each printed.
func c3Blocks(transcript string) []c3Block {
	var blocks []c3Block
	for _, line := range strings.Split(transcript, "\n") {
		switch {
		case strings.HasPrefix(line, "$ "):
			blocks = append(blocks, c3Block{cmd: strings.TrimPrefix(line, "$ ")})
		case strings.HasPrefix(line, "# "), len(blocks) == 0:
		default:
			blocks[len(blocks)-1].out = append(blocks[len(blocks)-1].out, line)
		}
	}
	return blocks
}

func readC3File(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "media", name))
	if err != nil {
		t.Fatalf("docs/media/%s cannot be read, and C3 needs it committed: %v", name, err)
	}
	return string(data)
}

// readC3Transcript reads docs/media/c3.txt. The transcript comes from the hosted
// macOS runner (the drift-macos job uploads it) and is committed after that run,
// so while the file is absent these checks skip and say why. Once it is
// committed they run in full, and any other unreadable input still fails.
func readC3Transcript(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat(filepath.Join("..", "..", "docs", "media", "c3.txt")); errors.Is(err, fs.ErrNotExist) {
		t.Skip("docs/media/c3.txt is absent: it is committed after the hosted macOS run of the drift-macos job writes it")
	}
	return readC3File(t, "c3.txt")
}

func readC3Script(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "c3-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/c3-transcript.sh cannot be read, and C3 needs it committed: %v", err)
	}
	return string(data)
}

// c3Code is a file's lines without whole-line comments and without a trailing
// comment that starts at a "#" after white space outside quotes, so a rule about
// what a file does neither fires on a comment that names the thing it avoids
// nor is met by a comment that names the thing it wants. Lines that only print
// text (an echo or printf) are dropped too, so a printed line does not satisfy
// a check for a command that runs.
func c3Code(text string) string { return c3Strip(text, true) }

// c3CodeAll is c3Code with the print lines kept. The host-safety guard reads it,
// since one leading echo or printf must not hide the rest of a line.
func c3CodeAll(text string) string { return c3Strip(text, false) }

func c3Strip(text string, dropPrints bool) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") || (dropPrints && (strings.HasPrefix(t, "echo ") || strings.HasPrefix(t, "printf "))) {
			continue
		}
		var quote rune
		cut := len(line)
	scan:
		for i, r := range line {
			switch {
			case quote != 0:
				if r == quote {
					quote = 0
				}
			case r == '\'' || r == '"' || r == '`':
				quote = r
			case r == '#' && i > 0 && (line[i-1] == ' ' || line[i-1] == '\t'):
				cut = i
				break scan
			}
		}
		out = append(out, strings.TrimRight(line[:cut], " \t"))
	}
	return strings.Join(out, "\n")
}

func TestC3TapeWritesOnlyIgnoredMedia(t *testing.T) {
	outputs := 0
	for _, line := range strings.Split(readC3File(t, "c3.tape"), "\n") {
		target, ok := strings.CutPrefix(strings.TrimSpace(line), "Output ")
		if !ok {
			continue
		}
		outputs++
		target = strings.Trim(strings.TrimSpace(target), "\"'`")
		if ext := path.Ext(target); ext == ".txt" || ext == ".ascii" {
			t.Errorf("c3.tape declares the text output %q; the transcript is written by scripts/c3-transcript.sh", target)
		}
		if !strings.HasPrefix(target, "out/") {
			t.Errorf("c3.tape writes %q; its media goes under out/", target)
		}
	}
	if outputs == 0 {
		t.Error("c3.tape declares no Output, so a render records nothing")
	}
}

func TestC3TapeShowsTheBeatsInOrder(t *testing.T) {
	shown := c3Commands(readC3File(t, "c3.tape"), false)
	if len(shown) != len(c3Beats) {
		t.Fatalf("c3.tape shows %d marvel and pmset commands, want the %d beats: %q", len(shown), len(c3Beats), shown)
	}
	for i, beat := range c3Beats {
		if shown[i] != beat.cmd {
			t.Errorf("command %d (%s): c3.tape shows %q, want %q", i+1, beat.name, shown[i], beat.cmd)
		}
	}
}

func TestC3TranscriptShowsTheTapesCommandsInOrder(t *testing.T) {
	got := c3Commands(readC3Transcript(t), true)
	if len(got) != len(c3Beats) {
		t.Fatalf("c3.txt runs %d marvel and pmset commands, want the %d beats: %q", len(got), len(c3Beats), got)
	}
	for i, beat := range c3Beats {
		if got[i] != beat.cmd {
			t.Errorf("command %d (%s): c3.txt has %q, want %q", i+1, beat.name, got[i], beat.cmd)
		}
	}
}

// The transcript is plain text a page can read, with no path from the machine
// that recorded it. An empty file holds no byte that could fail the scan, so the
// transcript must hold its commands first.
func TestC3TranscriptIsPlainASCIIWithNoHostPath(t *testing.T) {
	transcript := readC3Transcript(t)
	if got := len(c3Commands(transcript, true)); got != len(c3Beats) {
		t.Fatalf("c3.txt holds %d marvel and pmset command lines, want the %d beats, so there is nothing to scan", got, len(c3Beats))
	}
	for i, line := range strings.Split(transcript, "\n") {
		for _, r := range line {
			if r > 0x7e || (r < 0x20 && r != '\t') {
				t.Errorf("c3.txt line %d holds %U, which is not plain ASCII text", i+1, r)
				break
			}
		}
		for _, root := range []string{"/Users/", "/home/", "/private/tmp/", "/private/var/", "/var/folders/", "/tmp/", "/Library/"} {
			if strings.Contains(line, root) {
				t.Errorf("c3.txt line %d holds a %s path from the recording host", i+1, root)
				break
			}
		}
	}
}

// Every command printed something the transcript keeps: a recording whose
// blocks are empty shows a command and nothing the run did.
func TestC3TranscriptKeepsWhatEachCommandPrinted(t *testing.T) {
	blocks := c3Blocks(readC3Transcript(t))
	if len(blocks) != len(c3Beats) {
		t.Fatalf("c3.txt has %d command blocks, want the %d beats", len(blocks), len(c3Beats))
	}
	for i, b := range blocks {
		printed := 0
		for _, l := range b.out {
			if strings.TrimSpace(l) != "" {
				printed++
			}
		}
		if printed == 0 {
			t.Errorf("the %q block (%s) kept no output", c3Beats[i].name, b.cmd)
		}
	}
}

// The story starts from a keepawake session that is up: the first listing must
// hold the manifest's session reading running, or the kill that follows has
// nothing to act on. This is the precondition of the recording, not an outcome
// the page may claim.
func TestC3TranscriptShowsTheKeepawakeSessionRunningBeforeTheKill(t *testing.T) {
	blocks := c3Blocks(readC3Transcript(t))
	if len(blocks) != len(c3Beats) {
		t.Fatalf("c3.txt has %d command blocks, want the %d beats", len(blocks), len(c3Beats))
	}
	rows := blocks[1].out
	header := -1
	for i, l := range rows {
		if strings.Contains(l, " STATE ") {
			header = i
			break
		}
	}
	if header < 0 {
		t.Fatalf("the first listing has no STATE column:\n%s", strings.Join(rows, "\n"))
	}
	col := strings.Index(rows[header], " STATE ") + 1
	found := false
	for _, l := range rows[header+1:] {
		if !strings.Contains(l, "keepawake-caffeinate-g1-0") {
			continue
		}
		found = true
		if col >= len(l) || len(strings.Fields(l[col:])) == 0 || strings.Fields(l[col:])[0] != "running" {
			t.Errorf("the keepawake session does not read running in the first listing: %q", l)
		}
	}
	if !found {
		t.Errorf("the first listing has no row for keepawake-caffeinate-g1-0:\n%s", strings.Join(rows, "\n"))
	}
}

// The story ends on the step that lets the Mac sleep: the last two commands
// are the scale of the keepawake role to 0 and one more look at pmset, and that
// last look holds no caffeinate entry. The page's "how to stop it" line names
// the scale step only, so a transcript whose last block still shows caffeinate
// holding an assertion cannot carry that line, and the tests fail until the run
// shows it gone. The assertion listing is the only place a caffeinate entry
// appears, since the script keeps those entries and counts the rest.
//
// An absence only means something if the listing ran, so the last block must
// hold the listing's own header, and an earlier listing must hold "(caffeinate)"
// to show the marker matches what the script keeps. A last block that is empty
// or holds only an error line fails the first; a marker that never matches
// fails the second.
func TestC3TranscriptEndsWithNoCaffeinateEntry(t *testing.T) {
	blocks := c3Blocks(readC3Transcript(t))
	if len(blocks) != len(c3Beats) {
		t.Fatalf("c3.txt has %d command blocks, want the %d beats", len(blocks), len(c3Beats))
	}
	last := blocks[len(blocks)-1]
	if want := c3Beats[len(c3Beats)-1].cmd; last.cmd != want {
		t.Fatalf("the last block runs %q, want %q", last.cmd, want)
	}
	if prev, want := blocks[len(blocks)-2].cmd, c3Beats[len(c3Beats)-2].cmd; prev != want {
		t.Errorf("the block before the last runs %q, want the scale of the role to 0, %q", prev, want)
	}
	const header = "Assertion status system-wide:"
	if !c3BlockHolds(last, header) {
		t.Fatalf("the last block holds no %q line, so it is not a pmset listing that ran:\n%s", header, strings.Join(last.out, "\n"))
	}
	// Positive control: the marker is found in a listing that shows the session.
	seen := false
	for _, b := range blocks[:len(blocks)-1] {
		if b.cmd == last.cmd && c3BlockHolds(b, "(caffeinate)") {
			seen = true
		}
	}
	if !seen {
		t.Fatal("no earlier pmset listing holds \"(caffeinate)\", so its absence from the last one shows nothing")
	}
	for _, l := range last.out {
		if strings.Contains(l, "(caffeinate)") {
			t.Errorf("the last pmset listing still holds a caffeinate entry: %q", l)
		}
	}
}

// c3BlockHolds says whether any output line of the block contains want.
func c3BlockHolds(b c3Block, want string) bool {
	for _, l := range b.out {
		if strings.Contains(l, want) {
			return true
		}
	}
	return false
}

// The manifest is the one marvel-demo carries, used as it is: workspace host,
// team keepawake, one caffeinate role that restarts always and runs
// /usr/bin/caffeinate with -i and -s, no timeout and no workdir.
func TestC3ManifestIsTheDemoKeepawakeAsIs(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(c3Manifest)))
	if err != nil {
		t.Fatalf("%s cannot be read, and C3 applies it as it is: %v", c3Manifest, err)
	}
	m, err := api.ParseManifestBytes(data)
	if err != nil {
		t.Fatalf("%s does not parse: %v", c3Manifest, err)
	}
	if m.Workspace.Name != "host" {
		t.Errorf("workspace = %q, want host", m.Workspace.Name)
	}
	if len(m.Teams) != 1 || m.Teams[0].Name != "keepawake" || len(m.Teams[0].Roles) != 1 {
		t.Fatalf("teams = %+v, want one team keepawake with one role", m.Teams)
	}
	team, role := m.Teams[0], m.Teams[0].Roles[0]
	if role.Name != "caffeinate" || role.Replicas != 1 {
		t.Errorf("role = %q with %d replicas, want caffeinate with 1", role.Name, role.Replicas)
	}
	if role.RestartPolicy != "always" {
		t.Errorf("restart_policy = %q, want always", role.RestartPolicy)
	}
	if role.Runtime.Image != "shell" || role.Runtime.Command != "/usr/bin/caffeinate" {
		t.Errorf("runtime = image %q command %q, want shell and /usr/bin/caffeinate", role.Runtime.Image, role.Runtime.Command)
	}
	if got := strings.Join(role.Runtime.Args, " "); got != "-i -s" {
		t.Errorf("args = %q, want exactly -i -s (no -t, no other flag)", got)
	}
	if role.WorkDir != "" || team.WorkDir != "" {
		t.Errorf("workdir = %q on the role and %q on the team, want none", role.WorkDir, team.WorkDir)
	}
	if role.MaxRestarts != 0 {
		t.Errorf("max_restarts = %d, want none, so the session is restarted without a cap", role.MaxRestarts)
	}
}

// "As is" means byte for byte: examples/keepawake.toml is a copy of
// manifests/keepawake.toml in ArcavenAE/marvel-demo at commit
// e2757a1ddfe34cfdc04077fd5c415bda8a866edd, header caveats included (no
// Maintenance Sleep, no closed lid on battery). The field checks above name what
// the story relies on; this pin refuses any added field, healthcheck, script or
// edited comment. The hash is of that file's raw bytes, read with `gh api`.
const c3ManifestSHA256 = "b581e38bd11420b8749a068b7d31fbaa559b69559439e72bcbabea10e1fce04b"

func TestC3ManifestIsByteIdenticalToTheDemoFile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(c3Manifest)))
	if err != nil {
		t.Fatalf("%s cannot be read, and C3 applies it as it is: %v", c3Manifest, err)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != c3ManifestSHA256 {
		t.Errorf("%s has sha256 %s, want %s, the bytes of marvel-demo manifests/keepawake.toml at e2757a1d", c3Manifest, got, c3ManifestSHA256)
	}
}

// A source guard, outside the RED count: it reads the tape and the script for
// words that would change the host, and cannot show that the recording changes
// nothing. A script that holds none of these words passes it, and so does one
// that builds the name pmset at run time; the drift job runs the script, and the
// recording is read by a person before the page lands. It fails now on the beat
// count: the tape does not yet show the scale and the last pmset.
//
// pmset may only be asked for its assertions. Each command of a line is read on
// its own (a line is split at ; && || | and the parentheses and backticks of a
// substitution), and print lines are read too, so neither
// `pmset -g assertions; pmset -a sleep 0` nor `echo x; pmset -a sleep 0` passes
// as one allowed command. Nothing runs under sudo, the tape and script never run
// caffeinate themselves (marvel does), and no process is stopped by name or
// forced (kill -9, -n 9, -KILL, -SIGKILL, -s KILL in any case, --signal KILL).
// Another user's caffeinate belongs to someone else, so a kill is refused unless
// it is `marvel kill`, a `kill -0` check, or a plain or TERM or INT signal to the
// daemon the script started, held in $daemon_pid, or to the one call the script's
// bounded helper started, held in $bounded_pid.
func TestC3RecordingChangesNothingOnTheHostSourceGuard(t *testing.T) {
	tape, script := readC3File(t, "c3.tape"), readC3Script(t)
	if got := len(c3Commands(tape, false)); got != len(c3Beats) {
		t.Fatalf("c3.tape shows %d marvel and pmset commands, want the %d beats, so there is nothing to scan", got, len(c3Beats))
	}
	if !strings.Contains(c3Code(script), "c3.txt") {
		t.Fatal("scripts/c3-transcript.sh does not write c3.txt, so there is nothing to scan")
	}
	for name, text := range map[string]string{"c3.tape": tape, "c3-transcript.sh": script} {
		for _, v := range c3HostViolations(c3CodeAll(text)) {
			t.Errorf("%s: %s", name, v)
		}
	}
}

// c3Separators splits a line into the commands it chains or nests.
var c3Separators = regexp.MustCompile("[;|&()`]+")

var (
	c3PmsetWord = regexp.MustCompile(`\bpmset\b`)
	c3Redirect  = regexp.MustCompile(`^\d*[<>]+\S*$`)
	c3Forced    = regexp.MustCompile(`(?i)\bkill\s+(?:-s\s+(?:9|KILL|SIGKILL)|-n\s+(?:9|KILL|SIGKILL)|-(?:9|KILL|SIGKILL)|--signal[= ](?:9|KILL|SIGKILL))\b`)
	c3KillWord  = regexp.MustCompile(`\bkill\b`)
	// A kill that is allowed: a liveness check, or a plain, TERM or INT signal to
	// the daemon pid the script started.
	c3KillOK = regexp.MustCompile(`^kill\s+(?:-0\s+\S+|(?:-(?:TERM|INT|15|2)\s+|-s\s+(?:TERM|INT)\s+)?"?\$\{?(?:daemon_pid|bounded_pid)\}?"?)\s*(?:2>/dev/null)?$`)
	c3Caff   = regexp.MustCompile(`^(?:Type\s+["'` + "`" + `]?)?(?:/usr/bin/)?caffeinate\b`)
	c3Other  = map[string]*regexp.Regexp{
		"sudo":             regexp.MustCompile(`\bsudo\b`),
		"a stop by name":   regexp.MustCompile(`\b(pkill|killall|pgrep)\b`),
		"launchctl":        regexp.MustCompile(`\blaunchctl\b`),
		"a defaults write": regexp.MustCompile(`\bdefaults\s+write\b`),
	}
)

// c3HostViolations returns what in the code could change the host. Print lines
// are in it, since a leading echo must not hide the rest of a line.
func c3HostViolations(code string) []string {
	var out []string
	for what, re := range c3Other {
		if re.MatchString(code) {
			out = append(out, "holds "+what+": "+re.FindString(code))
		}
	}
	if m := c3Forced.FindString(code); m != "" {
		out = append(out, "holds a forced kill: "+m)
	}
	for _, line := range strings.Split(code, "\n") {
		for _, part := range c3Separators.Split(line, -1) {
			part = strings.TrimSpace(part)
			if c3Caff.MatchString(part) {
				out = append(out, "runs caffeinate itself, which marvel does: "+part)
			}
			if i := c3PmsetWord.FindStringIndex(part); i != nil && !c3AllowedPmset(part[i[0]:]) {
				out = append(out, "runs "+part[i[0]:]+"; pmset may only be asked for its assertions (pmset -g assertions)")
			}
			if i := c3KillWord.FindStringIndex(part); i != nil && !strings.HasSuffix(strings.TrimSpace(part[:i[0]]), "marvel") {
				cmd := strings.TrimSpace(strings.Trim(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(part[i[0]:]), "Enter")), "\"'` "))
				if !c3KillOK.MatchString(cmd) {
					out = append(out, "runs a kill that is not marvel kill, kill -0 or a signal to $daemon_pid or $bounded_pid: "+cmd)
				}
			}
		}
	}
	return out
}

// c3AllowedPmset reports whether a pmset command is "pmset -g assertions",
// with at most a closing quote or a Type line's Enter after it, a quoted
// "assertions", and redirections such as 2>&1, >file or > file (the splitter has
// cut a 2>&1 at the &).
func c3AllowedPmset(cmd string) bool {
	cmd = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(cmd), "Enter"))
	cmd = strings.Trim(cmd, "\"'` ")
	fields := strings.Fields(cmd)
	if len(fields) < 3 || fields[0] != "pmset" || fields[1] != "-g" || strings.Trim(fields[2], "\"'") != "assertions" {
		return false
	}
	for i := 3; i < len(fields); i++ {
		if !c3Redirect.MatchString(fields[i]) {
			return false
		}
		// A bare ">" or "2>" is followed by its target.
		if strings.Trim(fields[i], "0123456789") == strings.TrimLeft(fields[i], "0123456789") && strings.HasSuffix(fields[i], ">") && i+1 < len(fields) {
			i++
		}
	}
	return true
}

// Outside the RED count, with the source guard above: this table holds the
// guard's own reading, and passes now by design.
func TestC3PmsetGuardReadsEveryCommandOfALine(t *testing.T) {
	for _, c := range []struct {
		line string
		ok   bool
	}{
		{`Type "pmset -g assertions" Enter`, true},
		{`pmset -g assertions >"$out" 2>&1`, true},
		{`pmset -g assertions > "$out"`, true},
		{`pmset -g assertions | sed 's/x/y/'`, true},
		{`pmset -g assertions | grep caffeinate`, true},
		{`marvel kill "$key"`, true},
		{`Type "marvel kill host/keepawake-caffeinate-g1-0" Enter`, true},
		{`kill -0 "$daemon_pid" 2>/dev/null`, true},
		{`kill "$daemon_pid"`, true},
		{`kill -TERM "$daemon_pid"`, true},
		{`kill -TERM "$bounded_pid" 2>/dev/null`, true},
		{`kill -9 "$bounded_pid"`, false},
		{`echo started`, true},
		{`Type "pmset -g assertions; pmset -a sleep 0" Enter`, false},
		{`pmset -g assertions && pmset -a sleep 0`, false},
		{`echo $(pmset -a sleep 0)`, false},
		{`echo start; pmset -a sleep 0`, false},
		{`printf x && sudo pmset -a sleep 0`, false},
		{`pmset -g`, false},
		{`pmset -a sleep 0`, false},
		{`kill -9 1`, false},
		{`kill -n 9 1`, false},
		{`kill -s kill 1`, false},
		{`kill -s sigkill 1`, false},
		{`kill -SIGKILL 1`, false},
		{`kill --signal=KILL 1`, false},
		{`kill "$pid"`, false},
		{`kill $caff_pid`, false},
		{`Type "kill 123" Enter`, false},
		{`caffeinate -i -s &`, false},
		{`/usr/bin/caffeinate -t 5`, false},
		{`pkill caffeinate`, false},
	} {
		if got := len(c3HostViolations(c.line)) == 0; got != c.ok {
			t.Errorf("the guard reads %q as allowed = %v, want %v (%q)", c.line, got, c.ok, c3HostViolations(c.line))
		}
	}
}

// The tape and the script reach no other daemon and no other tmux server. Each
// safeguard is matched in its working form on a line that runs, never on a
// comment or a printed line.
func TestC3RecordingStaysInScratch(t *testing.T) {
	info, err := os.Stat(filepath.Join("..", "..", "scripts", "c3-transcript.sh"))
	if err != nil {
		t.Fatalf("scripts/c3-transcript.sh cannot be read, and C3 needs it committed: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Error("scripts/c3-transcript.sh is not executable, and the drift job runs it by name")
	}
	code := c3Code(readC3Script(t))
	for name, re := range map[string]string{
		"set -euo pipefail": `(?m)^set -euo pipefail$`,
		"the MARVEL_ guard": `(?m)^\s*if env \| grep '\^MARVEL_' >/dev/null; then\s*$`,
	} {
		if !regexp.MustCompile(re).MatchString(code) {
			t.Errorf("scripts/c3-transcript.sh has no line that runs %s (%s), which keeps the run away from a live daemon", name, re)
		}
	}
	hidden := strings.Join(c3Hidden(readC3File(t, "c3.tape")), "\n")
	for name, re := range map[string]string{
		"the MARVEL_ guard":     `(?m)^if env \| grep -q '\^MARVEL_'; then .*\bexit 1; fi$`,
		"a scratch HOME":        `(?m)^export .*\bHOME="\$\(mktemp -d [^)]+\)"`,
		"a scratch TMUX_TMPDIR": `(?m)^export .*\bTMUX_TMPDIR="\$\(mktemp -d [^)]+\)"`,
		"the teardown":          `(?m)^marvel stop --teardown$`,
	} {
		if !regexp.MustCompile(re).MatchString(hidden) {
			t.Errorf("c3.tape types no hidden line for %s (%s), which keeps the recording away from a live daemon:\n%s", name, re, hidden)
		}
	}
}

// A source guard, outside the RED count: it reads the script for three
// safeguards a run needs and cannot show that they work, since a heredoc body
// that starts a line with one of them would pass. It fails now only because the
// script is absent. TestC3ScriptRefusesAHostWithAMarvelVariable holds the
// MARVEL_ guard by running it, and the drift job runs the script for the rest.
func TestC3ScriptSourceGuards(t *testing.T) {
	code := c3Code(readC3Script(t))
	for name, re := range map[string]string{
		"env -i":                      `(?m)^\s*(?:exec\s+|\w+=\()?env -i(?:\s|$)`,
		"an explicit --socket":        `(?m)^\s*[^:\s#][^\n]*\s--socket[ =]\S`,
		"a teardown of what it began": `(?m)^\s*[^:\s#][^\n]*\bstop --teardown\b`,
	} {
		if !regexp.MustCompile(re).MatchString(code) {
			t.Errorf("scripts/c3-transcript.sh has no line that runs %s (%s), which keeps the run away from a live daemon", name, re)
		}
	}
}

// The guard is run, not only read: a copy of the script in a layout with no
// build, started with one MARVEL_ variable set, stops at the guard and names the
// variable family; the same copy without it stops at something else.
func TestC3ScriptRefusesAHostWithAMarvelVariable(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	root := shorttmp.Dir(t)
	for _, d := range []string{"scripts", "h"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(root, "scripts", "c3-transcript.sh")
	if err := os.WriteFile(script, []byte(readC3Script(t)), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) (string, int) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bash, script)
		cmd.Env = append([]string{"HOME=" + filepath.Join(root, "h"), "TMPDIR=" + root, "PATH=/usr/bin:/bin"}, extra...)
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	out, code := run("MARVEL_X=1")
	if code == 0 || !strings.Contains(out, "MARVEL_") {
		t.Errorf("with MARVEL_X=1 the script exited %d and printed %q, want a nonzero exit and a refusal that names MARVEL_", code, out)
	}
	out, code = run()
	if code == 0 || strings.Contains(out, "MARVEL_") {
		t.Errorf("with no MARVEL_ variable the script exited %d and printed %q, want a nonzero exit (no build here) that does not name MARVEL_", code, out)
	}
}

// The transcript keeps only caffeinate's pmset entries, and the video is the
// release media, so it must show the same listing. The tape types a bare
// "pmset -g assertions" (TestC3TapeShowsTheBeatsInOrder), so the filter sits in
// front of it: one hidden export puts docs/media/c3-bin first on PATH, and that
// directory's pmset is a file whose bytes are fixed here, so the test compares
// bytes and does not try to read shell.
//
// Residuals, ruled by director (01M8MQAFTT) as not worth a longer static check;
// the backstop is the reviewer reading the decoded frames before a tag publishes.
// Each needs a tape author who writes the evasion on purpose:
//   - a Type with no Enter just before the export joins it into one line, such as
//     an echo of it, and the export is never run;
//   - a second file in docs/media/c3-bin, such as an awk or sed, shadows what
//     redact calls by name;
//   - a pmset typed while hidden, before the export, leaves its listing on the
//     screen when the recording resumes;
//   - export -f of a function that redefines awk, sed or redact's inputs is
//     imported by the wrapper's bash;
//   - BASH_ENV, or a login shell (bash -l, which runs path_helper on macOS),
//     changes the PATH or the functions the wrapper sees;
//   - the VHS commands Source, Copy and Paste enter text this test never reads.

// c3ExportLine is the one Type line that puts the wrapper directory first on PATH.
const c3ExportLine = "Type `export PATH=\"$PWD/docs/media/c3-bin:$PATH\"` Enter"

// c3WrapperHeader opens the wrapper; the script's redact block follows it byte
// for byte, then one blank line and c3WrapperPipe.
const c3WrapperHeader = "#!/bin/bash\n" +
	"# The C3 tape puts this directory first on PATH, so the pmset it types prints\n" +
	"# what the transcript keeps. redact below is the transcript script's own.\n" +
	"set -euo pipefail\n\n"

const c3WrapperPipe = "/usr/bin/pmset -g assertions 2>&1 | redact\n"

// c3ResetWords are what no Type line may hold once the wrapper directory is on
// PATH: each can put another pmset first or start a shell without the PATH.
var c3ResetWords = []string{"PATH=", "unset", "exec", "env ", "hash -r"}

// c3WrapperWant returns the bytes docs/media/c3-bin/pmset must hold, built from
// the script's redact block.
func c3WrapperWant(script string) (string, error) {
	lines := strings.Split(script, "\n")
	start, defs := -1, 0
	for i, l := range lines {
		if l == "redact() {" {
			defs++
			if start < 0 {
				start = i
			}
		}
	}
	if defs != 1 {
		return "", errors.New("scripts/c3-transcript.sh holds a number of redact definitions other than one, so there is no one filter to copy")
	}
	for i := start; i < len(lines); i++ {
		if lines[i] == "}" {
			return c3WrapperHeader + strings.Join(lines[start:i+1], "\n") + "\n\n" + c3WrapperPipe, nil
		}
	}
	return "", errors.New("the redact definition in scripts/c3-transcript.sh has no closing brace line")
}

// c3TypeLine reports whether a tape line types text, in either VHS form.
func c3TypeLine(line string) bool {
	return strings.HasPrefix(line, "Type ") || strings.HasPrefix(line, "Type@")
}

// c3ExportProblems reads a tape's Type lines, raw, and returns what keeps the
// wrapper directory from being first on PATH for every pmset it shows.
func c3ExportProblems(tape string) []string {
	var out []string
	hidden, exported, early := false, false, false
	exports := 0
	for _, raw := range strings.Split(tape, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "Hide":
			hidden = true
			continue
		case line == "Show":
			hidden = false
			continue
		case !c3TypeLine(line):
			continue
		}
		if line == c3ExportLine {
			exports++
			exported = true
			continue
		}
		if !exported {
			if !hidden && !early {
				early = true
				out = append(out, "it shows "+line+" before the export that puts docs/media/c3-bin first on PATH, so a pmset shown from here on is not filtered")
			}
		} else {
			for _, w := range c3ResetWords {
				if strings.Contains(line, w) {
					out = append(out, "it types "+line+" after the export, and the text "+strconv.Quote(w)+" can put another pmset ahead of the wrapper")
				}
			}
		}
		if c3PmsetWord.MatchString(line) && line != `Type "pmset -g assertions" Enter` {
			out = append(out, "it types "+line+"; a pmset typed other than as the bare Type \"pmset -g assertions\" skips the wrapper on PATH")
		}
	}
	if exports != 1 {
		out = append(out, "it holds "+strconv.Itoa(exports)+" Type lines equal to "+c3ExportLine+", want exactly 1, so the video shows the unfiltered pmset listing")
	}
	return out
}

func TestC3TapeShowsPmsetOnlyThroughTheTranscriptFilter(t *testing.T) {
	for _, p := range c3ExportProblems(readC3File(t, "c3.tape")) {
		t.Errorf("c3.tape: %s", p)
	}
	want, err := c3WrapperWant(readC3Script(t))
	if err != nil {
		t.Fatal(err)
	}
	wrapperPath := filepath.Join("..", "..", "docs", "media", "c3-bin", "pmset")
	info, err := os.Stat(wrapperPath)
	if err != nil {
		t.Fatalf("docs/media/c3-bin/pmset cannot be read, so the video's pmset is not filtered: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("docs/media/c3-bin/pmset is not an executable file (mode %v), so PATH skips it", info.Mode())
	}
	got, err := os.ReadFile(wrapperPath)
	if err != nil {
		t.Fatalf("docs/media/c3-bin/pmset cannot be read, so the video's pmset is not filtered: %v", err)
	}
	if string(got) != want {
		t.Errorf("docs/media/c3-bin/pmset is not the header, the transcript script's redact block and the one pmset line, byte for byte, so the video filter may differ from the transcript's:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// A guard self-test, outside the RED count: each way past the two checks above
// is refused, and the real shape is accepted.
func TestC3PmsetFilterGuardReadsWhatItClaims(t *testing.T) {
	script := "#!/bin/bash\nredact() {\n  awk '1'\n}\n"
	want, err := c3WrapperWant(script)
	if err != nil {
		t.Fatal(err)
	}
	const block = "redact() {\n  awk '1'\n}\n"
	for name, got := range map[string]string{
		"an extra definition":   c3WrapperHeader + block + "redact() { cat; }\n\n" + c3WrapperPipe,
		"an echo line":          c3WrapperHeader + block + "\necho x; /usr/bin/pmset -g assertions\n" + c3WrapperPipe,
		"an extra stage":        c3WrapperHeader + block + "\n/usr/bin/pmset -g assertions 2>&1 | redact | cat\n",
		"a changed redact":      c3WrapperHeader + "redact() {\n  awk '2'\n}\n\n" + c3WrapperPipe,
		"a pipe into cat":       c3WrapperHeader + block + "\n/usr/bin/pmset -g assertions 2>&1 | cat\n",
		"a missing final lines": c3WrapperHeader + block,
	} {
		if got == want {
			t.Errorf("%s equals the wanted wrapper bytes", name)
		}
	}
	if _, err := c3WrapperWant("redact() {\n}\nredact() {\n}\n"); err == nil {
		t.Error("a script with two redact definitions gives wanted bytes")
	}

	const open = "Hide\nType `export PS1='$ ' PATH=\"$PWD/bin:$PATH\"` Enter\n"
	const mid = c3ExportLine + "\n"
	const shown = "Show\nType \"pmset -g assertions\" Enter\n"
	if got := c3ExportProblems(open + mid + shown); len(got) != 0 {
		t.Errorf("a tape with the one export and a bare pmset has problems: %q", got)
	}
	for name, tape := range map[string]string{
		"no export":                      open + shown,
		"a shown line before the export": "Type \"marvel get sessions\" Enter\n" + open + mid + shown,
		"a shown Type@ before it":        "Type@10ms \"marvel get sessions\" Enter\n" + open + mid + shown,
		"a later export":                 open + mid + mid + shown,
		"a same-line reset":              open + "Type `export PATH=\"$PWD/docs/media/c3-bin:$PATH\"; export PATH=/usr/bin:/bin` Enter\n" + shown,
		"a later reset":                  open + mid + "Type `PATH=/usr/bin:/bin` Enter\n" + shown,
		"a later reset with Type@":       open + mid + "Type@5ms `PATH=/usr/bin:/bin` Enter\n" + shown,
		"an unset":                       open + mid + "Type `unset PATH` Enter\n" + shown,
		"an exec":                        open + mid + "Type `exec bash` Enter\n" + shown,
		"env -i":                         open + mid + "Type `env -i bash` Enter\n" + shown,
		"env with a dash":                open + mid + "Type `env - bash` Enter\n" + shown,
		"env with a long flag":           open + mid + "Type `env --ignore-environment bash` Enter\n" + shown,
		"hash -r":                        open + mid + "Type `hash -r` Enter\n" + shown,
		"pmset by path":                  open + mid + "Show\nType \"/usr/bin/pmset -g assertions\" Enter\n",
		"pmset by Type@":                 open + mid + "Show\nType@10ms \"pmset -g assertions\" Enter\n",
	} {
		if len(c3ExportProblems(tape)) == 0 {
			t.Errorf("%s passes the export checks", name)
		}
	}
}
