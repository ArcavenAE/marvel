package toolchain

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The lines goreleaser v2.18.3 prints for check, copied from a run at marvel
// 1e3b15c2: the bullet is U+2022 and the property sits between two spaces.
const (
	checkHead      = "  \u2022 checking                                  path=.goreleaser.yml\n"
	depBrews       = "  \u2022 DEPRECATED:  brews  should not be used anymore, check https://goreleaser.com/deprecations#brews for more info\n"
	depFormat      = "  \u2022 DEPRECATED:  archives.format  should not be used anymore, check https://goreleaser.com/deprecations#archivesformat for more info\n"
	depNfpms       = "  \u2022 DEPRECATED:  nfpms.builds  should not be used anymore, check https://goreleaser.com/deprecations#nfpmsbuilds for more info\n"
	depBrewsFolder = "  \u2022 DEPRECATED:  brews.folder  should not be used anymore, check https://goreleaser.com/deprecations#brewsfolder for more info\n"
	depTail        = "  \u2022 .goreleaser.yml                                  error=configuration is valid, but uses deprecated properties\n" +
		"  \u2a2f check failed                                     error=1 out of 1 configuration file(s) have issues\n"
)

// fakeGoreleaser is a goreleaser that prints one fixed output and exits with
// one status, whatever it is asked.
func fakeGoreleaser(t *testing.T, output string, status int) string {
	t.Helper()
	dir := t.TempDir()
	body := "#!/bin/bash\ncat <<'EOF_OUT'\n" + output + "EOF_OUT\nexit " + string(rune('0'+status)) + "\n"
	path := filepath.Join(dir, "goreleaser")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// runGoreleaserCheck runs scripts/goreleaser-check.sh against the fake and
// returns its exit status and combined output.
func runGoreleaserCheck(t *testing.T, output string, status int) (int, string) {
	t.Helper()
	cmd := exec.Command(filepath.Join("..", "..", "scripts", "goreleaser-check.sh"))
	// LANG is a UTF-8 locale, as on a developer host: BSD sed rejects the CSI byte
	// ranges there unless the script sets LC_ALL=C.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "LANG=en_US.UTF-8", "GORELEASER=" + fakeGoreleaser(t, output, status)}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("goreleaser-check.sh did not run: %v", err)
	}
	return ee.ExitCode(), string(out)
}

// Control: a config with nothing deprecated passes. This holds before the
// change too, so it shows the harness runs the script and reads its status.
func TestGoreleaserCheckPassesACleanConfig(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+"  \u2022 1 configuration file(s) validated\n", 0)
	if code != 0 {
		t.Fatalf("a clean check exited %d, want 0:\n%s", code, out)
	}
}

func TestGoreleaserCheckAllowsTheBrewsDeprecationAlone(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+depBrews+depTail, 2)
	if code != 0 {
		t.Fatalf("the brews notice alone is on the allow-list, want exit 0, got %d:\n%s", code, out)
	}
}

func TestGoreleaserCheckFailsANewDeprecationAndNamesIt(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+depFormat+depBrews+depTail, 2)
	if code == 0 {
		t.Fatalf("a deprecation beside brews passed:\n%s", out)
	}
	if !strings.Contains(out, "not on the allow-list: archives.format") {
		t.Fatalf("the failure does not name the property that is not on the allow-list:\n%s", out)
	}
	if strings.Contains(out, "not on the allow-list: brews") {
		t.Fatalf("brews is allowed and must not be named as a failure:\n%s", out)
	}
}

func TestGoreleaserCheckFailsADeprecationWhenBrewsIsAbsent(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+depNfpms+depTail, 2)
	if code == 0 {
		t.Fatalf("a new deprecation passed:\n%s", out)
	}
	if !strings.Contains(out, "not on the allow-list: nfpms.builds") {
		t.Fatalf("the failure does not name nfpms.builds:\n%s", out)
	}
}

// The allow-list matches a property whole: brews.folder is not brews.
func TestGoreleaserCheckAllowListMatchesAWholeProperty(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+depBrewsFolder+depTail, 2)
	if code == 0 {
		t.Fatalf("brews.folder passed on the strength of the brews entry:\n%s", out)
	}
	if !strings.Contains(out, "not on the allow-list: brews.folder") {
		t.Fatalf("the failure does not name brews.folder:\n%s", out)
	}
}

func TestGoreleaserCheckFailsAnInvalidConfig(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+"  \u2a2f check failed   error=yaml: line 3: mapping values are not allowed here\n", 1)
	if code == 0 {
		t.Fatalf("an invalid config passed:\n%s", out)
	}
	if !strings.Contains(out, "goreleaser check exited 1") {
		t.Fatalf("the failure does not say goreleaser check exited 1:\n%s", out)
	}
}

// Exit 2 is how goreleaser reports deprecations. An exit 2 that names none is
// something else, and must not read as the allowed case.
func TestGoreleaserCheckFailsAnExit2ThatNamesNoDeprecation(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+"  \u2a2f check failed   error=something new\n", 2)
	if code == 0 {
		t.Fatalf("an exit 2 with no deprecated property passed:\n%s", out)
	}
	if !strings.Contains(out, "exited 2 but named no deprecated property") {
		t.Fatalf("the failure does not say exit 2 named no property:\n%s", out)
	}
}

// On a CI runner goreleaser colors its output, and wraps the property name in
// escape codes. These are the bytes the marvel#1788 run printed for the brews
// notice (ESC written as \x1b), and the script must read the name through them.
const depBrewsColored = "\x1b[1;93m  \u2022 \x1b[m \x1b[1;93mDEPRECATED: \x1b[40m \x1b[m\x1b[94;40mbrews\x1b[m\x1b[40m \x1b[m should not be used anymore, check https://goreleaser.com/deprecations#brews for more info\x1b[m\n"

func TestGoreleaserCheckReadsAPropertyNameThroughColorCodes(t *testing.T) {
	code, out := runGoreleaserCheck(t, checkHead+depBrewsColored+depTail, 2)
	if code != 0 {
		t.Fatalf("the colored brews notice is on the allow-list, want exit 0, got %d:\n%s", code, out)
	}
	colored := strings.Replace(depBrewsColored, "brews", "nfpms.builds", 1)
	code, out = runGoreleaserCheck(t, checkHead+colored+depTail, 2)
	if code == 0 || !strings.Contains(out, "not on the allow-list: nfpms.builds") {
		t.Fatalf("a colored new deprecation must fail and be named; got exit %d:\n%s", code, out)
	}
}

// The strip removes CSI sequences in general, not only the color ones (SGR):
// an erase-line ESC[K or a cursor move beside the name must not garble it
// (review 6417748032, N2). OSC sequences, such as an OSC 8 hyperlink, are not
// stripped: the script fails closed on them, naming the garbled property.
func TestGoreleaserCheckReadsAPropertyNameThroughNonColorEscapes(t *testing.T) {
	for _, tc := range []struct{ name, line string }{
		{"erase-line before the name", strings.Replace(depBrews, "DEPRECATED:  brews", "DEPRECATED:  \x1b[Kbrews", 1)},
		{"erase-line after the name", strings.Replace(depBrews, "brews  should", "brews\x1b[K  should", 1)},
		{"cursor move and erase around the name", strings.Replace(depBrews, "DEPRECATED:  brews  should", "DEPRECATED:  \x1b[2K\x1b[1Gbrews\x1b[?25h  should", 1)},
	} {
		code, out := runGoreleaserCheck(t, checkHead+tc.line+depTail, 2)
		if code != 0 {
			t.Errorf("%s: brews is on the allow-list, want exit 0, got %d:\n%s", tc.name, code, out)
		}
	}
	// A new property through the same codes still fails and is named whole.
	line := strings.Replace(depNfpms, "nfpms.builds  should", "nfpms.builds\x1b[K  should", 1)
	code, out := runGoreleaserCheck(t, checkHead+line+depTail, 2)
	if code == 0 || !strings.Contains(out, "not on the allow-list: nfpms.builds") {
		t.Errorf("a new property beside an erase-line must fail and be named without the code; got exit %d:\n%s", code, out)
	}
}

// The stated limit: an OSC 8 hyperlink around the name is not stripped, so the
// name is read garbled and fails closed, never passes.
func TestGoreleaserCheckFailsClosedOnAnOSCLinkAroundTheName(t *testing.T) {
	line := strings.Replace(depBrews, "DEPRECATED:  brews", "DEPRECATED:  \x1b]8;;https://goreleaser.com\x1b\\brews\x1b]8;;\x1b\\", 1)
	code, out := runGoreleaserCheck(t, checkHead+line+depTail, 2)
	if code != 1 || !strings.Contains(out, "not on the allow-list") {
		t.Errorf("an OSC 8 link around the name must fail closed and name a property not on the allow-list; got exit %d:\n%s", code, out)
	}
}

// stepBlock returns the text of the named step of the goreleaser-check job in
// ci.yml, from its "- name:" line to the next step.
func stepBlock(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	start := strings.Index(text, "  goreleaser-check:\n")
	if start < 0 {
		t.Fatal("ci.yml has no goreleaser-check job")
	}
	job := text[start:]
	i := strings.Index(job, "      - name: "+name+"\n")
	if i < 0 {
		t.Fatalf("the goreleaser-check job has no step %q", name)
	}
	rest := job[i+len("      - name: "):]
	if j := strings.Index(rest, "\n      - "); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func TestGoreleaserCheckStepIsAGate(t *testing.T) {
	step := stepBlock(t, "Check the goreleaser config")
	if strings.Contains(step, "continue-on-error") {
		t.Fatalf("the check step cannot fail the job, it is continue-on-error:\n%s", step)
	}
	if !strings.Contains(step, "scripts/goreleaser-check.sh") {
		t.Fatalf("the check step does not run scripts/goreleaser-check.sh, so the allow-list is not applied:\n%s", step)
	}
}

// Each allow-list entry names the issue that will remove it, so an exception
// does not outlive its reason unnoticed.
func TestGoreleaserAllowListEntriesCiteAnIssue(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "goreleaser-deprecations.allow"))
	if err != nil {
		t.Fatalf("the allow-list file is missing: %v", err)
	}
	cite := regexp.MustCompile(`#\s*marvel#[0-9]+`)
	var entries []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		entries = append(entries, strings.Fields(line)[0])
		if !cite.MatchString(line) {
			t.Errorf("allow-list entry %q has no trailing comment citing an issue as marvel#<n>", line)
		}
	}
	if len(entries) != 1 || entries[0] != "brews" {
		t.Fatalf("the allow-list holds %v, want exactly [brews]", entries)
	}
}

func TestGoreleaserArchivesUseFormatsNotFormat(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".goreleaser.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "format:") {
			t.Errorf(".goreleaser.yml line %d uses the deprecated archives.format: %q", i+1, line)
		}
	}
}

// scriptCode returns the script's lines with comments and blank lines removed.
func scriptCode(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "goreleaser-check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var code []string
	for _, l := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			code = append(code, l)
		}
	}
	return code
}

// A here-string needs a temp file in bash 3.2 and in zsh. Where the shell
// cannot make one (a write-deny profile), the loop that reads the property
// names reads nothing, the failure count stays 0, and the script exits 0 for a
// deprecation that is not on the allow-list: the check passes open (review
// 6417748032 on #1788, N1). The script reads its lists without one. A run that
// could force the failure is not possible from a test here: sandbox-exec
// refuses to nest inside a seat, and an fd limit or TMPDIR change did not make
// bash 3.2 fail its here-string, so the test reads the script.
func TestGoreleaserCheckReadsItsListsWithoutAHereString(t *testing.T) {
	for _, l := range scriptCode(t) {
		if strings.Contains(l, "<<") {
			t.Errorf("the script feeds a loop from a here-string or here-document, which needs a temp file and reads nothing where the shell cannot make one, so a deprecation passes: %q", strings.TrimSpace(l))
		}
	}
}

// Control, passing before and after: the three outcomes the loops decide, read
// through the real script under /bin/bash 3.2 (the env bash on PATH here).
func TestGoreleaserCheckLoopsStillDecideAllowedAndNotAllowed(t *testing.T) {
	if code, out := runGoreleaserCheck(t, checkHead+depBrews+depTail, 2); code != 0 {
		t.Errorf("brews alone: exit %d, want 0:\n%s", code, out)
	}
	code, out := runGoreleaserCheck(t, checkHead+depNfpms+depFormat+depBrews+depTail, 2)
	if code != 1 {
		t.Errorf("two new properties beside brews: exit %d, want 1:\n%s", code, out)
	}
	for _, name := range []string{"nfpms.builds", "archives.format"} {
		if !strings.Contains(out, "not on the allow-list: "+name) {
			t.Errorf("%s is not named as failing:\n%s", name, out)
		}
	}
}

// A DEPRECATED line with no readable name beside a named one must fail. The for
// loops skip an empty field under a newline IFS, so without a count check the
// empty name is dropped and the script exits 0 where the earlier while-read loop
// failed it (review 6418385918 on #1789, N1).
func TestGoreleaserCheckFailsADeprecatedLineWithNoNameBesideBrews(t *testing.T) {
	empty := "  \u2022 DEPRECATED:  \n"
	for name, out := range map[string]string{
		"before brews": checkHead + empty + depBrews + depTail,
		"after brews":  checkHead + depBrews + empty + depTail,
	} {
		code, got := runGoreleaserCheck(t, out, 2)
		if code != 1 {
			t.Errorf("%s: a DEPRECATED line with no name exited %d, want 1:\n%s", name, code, got)
		}
		if !strings.Contains(got, "no readable name") {
			t.Errorf("%s: the failure does not say a name was unreadable:\n%s", name, got)
		}
	}
}

// set -f keeps a name that holds a glob character from being expanded against
// the working directory: with a file named brews present, the name * must stay
// a literal, fail the allow-list and be named (review 6418385918, N2).
func TestGoreleaserCheckDoesNotExpandAGlobInAName(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "brews"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "goreleaser-check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	star := "  \u2022 DEPRECATED:  *  should not be used anymore\n"
	cmd := exec.Command(script)
	cmd.Dir = work
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "GORELEASER=" + fakeGoreleaser(t, checkHead+star+depTail, 2)}
	out, err := cmd.CombinedOutput()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 1 {
		t.Fatalf("a glob name beside a file named brews: err %v, want exit 1:\n%s", err, out)
	}
	if !strings.Contains(string(out), "not on the allow-list: *") {
		t.Errorf("the glob name is not named as failing:\n%s", out)
	}
}

// A CSI sequence is ESC [, parameter bytes 0x30-0x3f, intermediate bytes
// 0x20-0x2f and a final byte 0x40-0x7e. The strip must take all of it, so a
// colon parameter, a space or dollar intermediate, or a punctuation final beside
// the name does not garble an allow-listed property (review 6418419531, S1).
func TestGoreleaserCheckReadsAPropertyNameThroughTheWholeCSIGrammar(t *testing.T) {
	for _, tc := range []struct{ name, seq string }{
		{"colon parameter", "\x1b[38:5:93m"},
		{"space intermediate", "\x1b[1 q"},
		{"dollar intermediate", "\x1b[1$p"},
		{"tilde final", "\x1b[3~"},
		{"at-sign final", "\x1b[1@"},
		{"angle parameter", "\x1b[>4;1m"},
		{"slash intermediate", "\x1b[1/p"},
	} {
		line := strings.Replace(depBrews, "DEPRECATED:  brews", "DEPRECATED:  "+tc.seq+"brews", 1)
		code, out := runGoreleaserCheck(t, checkHead+line+depTail, 2)
		if code != 0 {
			t.Errorf("%s: brews is on the allow-list, want exit 0, got %d:\n%s", tc.name, code, out)
		}
	}
}

// An ESC [ straight before a letter takes that letter as the final byte, so a
// bare ESC[ in front of a name eats its first letter and the name fails closed.
func TestGoreleaserCheckFailsClosedOnABareCSIBeforeTheName(t *testing.T) {
	line := strings.Replace(depBrews, "DEPRECATED:  brews", "DEPRECATED:  \x1b[brews", 1)
	code, out := runGoreleaserCheck(t, checkHead+line+depTail, 2)
	if code != 1 {
		t.Errorf("a bare ESC[ before the name exited %d, want 1:\n%s", code, out)
	}
}

// Two DEPRECATED markers on one line must each be read. A greedy match took the
// name after the last marker and the count held one per line, so nfpms.builds
// hid behind brews and the script exited 0 (director 01MA5M3GVE, codex 6418944355, M1).
func TestGoreleaserCheckReadsEveryMarkerOnALine(t *testing.T) {
	for name, line := range map[string]string{
		"new first": "  \u2022 DEPRECATED:  nfpms.builds  should not be used anymore DEPRECATED:  brews  should not be used anymore\n",
		"new last":  "  \u2022 DEPRECATED:  brews  should not be used anymore DEPRECATED:  nfpms.builds  should not be used anymore\n",
	} {
		code, out := runGoreleaserCheck(t, checkHead+line+depTail, 2)
		if code != 1 {
			t.Errorf("%s: two markers on one line exited %d, want 1:\n%s", name, code, out)
		}
		if !strings.Contains(out, "not on the allow-list: nfpms.builds") {
			t.Errorf("%s: nfpms.builds is not named as failing:\n%s", name, out)
		}
	}
}

// A second marker with no name must fail, not be dropped beside a named one.
func TestGoreleaserCheckFailsAnEmptySecondMarkerOnALine(t *testing.T) {
	line := "  \u2022 DEPRECATED:  brews  should not be used anymore DEPRECATED:  \n"
	code, out := runGoreleaserCheck(t, checkHead+line+depTail, 2)
	if code != 1 {
		t.Errorf("an empty second marker exited %d, want 1:\n%s", code, out)
	}
}
