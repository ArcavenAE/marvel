package config

import (
	"os"
	"strings"
	"testing"
)

func readDoc(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile("../../docs/" + rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// section returns the text from a heading to the next heading of the same or a
// higher level, or to the end of the file.
func section(t *testing.T, doc, heading string) string {
	t.Helper()
	i := strings.Index(doc, heading)
	if i < 0 {
		t.Fatalf("no heading %q", heading)
	}
	level := len(heading) - len(strings.TrimLeft(heading, "#"))
	rest := doc[i+len(heading):]
	for _, line := range strings.SplitAfter(rest, "\n") {
		if strings.HasPrefix(line, strings.Repeat("#", level)+" ") || (level > 1 && strings.HasPrefix(line, "## ") && level >= 2) {
			rest = rest[:strings.Index(rest, line)]
			break
		}
	}
	return rest
}

// A new user who starts the daemon the way the guide shows gets seats that can
// log in, or is told why not (finding-041): the admin guide has a macOS start
// paragraph that states the keychain-session rule, names one way to start the
// daemon, and points at marvel doctor.
func TestAdminGuideStatesTheKeychainSessionRule(t *testing.T) {
	t.Parallel()
	guide := readDoc(t, "admin-guide.md")
	body := section(t, guide, "### Starting the daemon on macOS")
	for _, want := range []string{
		"login keychain",
		"login terminal",
		"detached tmux",
		"marvel doctor",
		"finding-041",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the macOS start paragraph does not mention %q", want)
		}
	}
}

// The background-daemon hint named systemd and launchd with no unit file or
// plist behind it. The guide now says what is supported today: marvel ships no
// unit file or plist, and a launchd agent's keychain access has not been
// measured here.
func TestAdminGuideNoLongerHintsAtAnUnshippedUnit(t *testing.T) {
	t.Parallel()
	guide := readDoc(t, "admin-guide.md")
	if strings.Contains(guide, "# or with systemd, launchd, etc.") {
		t.Error("the admin guide still says \"or with systemd, launchd, etc.\"")
	}
	body := section(t, guide, "### Background daemon")
	for _, want := range []string{
		"ships no systemd unit and no launchd plist",
		"has not been measured",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the background daemon section does not say %q", want)
		}
	}
}

// First-run Stage 1 is where a new user first starts a real harness, so the
// rule is stated there too, before the marvel doctor step.
func TestFirstRunStage1StatesTheKeychainRule(t *testing.T) {
	t.Parallel()
	first := readDoc(t, "first-run.md")
	body := section(t, first, "## Stage 1: one real harness")
	for _, want := range []string{"keychain", "login terminal", "admin guide"} {
		if !strings.Contains(body, want) {
			t.Errorf("first-run Stage 1 does not mention %q", want)
		}
	}
	if k, d := strings.Index(body, "cannot reach the keychain"), strings.Index(body, "marvel doctor first-seat.toml"); k < 0 || d < 0 || k > d {
		t.Errorf("the keychain rule (at %d) does not come before the doctor step (at %d)", k, d)
	}
}
