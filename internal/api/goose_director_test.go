package api

import (
	"strings"
	"testing"
)

func TestGooseTableTakesADirectorCommand(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{
		"toml": `posture = "auto"
director_command = "/opt/director/bin/director-mcp-seat"`,
		"yaml": `posture: auto
director_command: /opt/director/bin/director-mcp-seat`,
	}
	for format, body := range bodies {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			m, err := parseGoose(t, format, body)
			if err != nil {
				t.Fatalf("a goose role with director_command does not parse: %v", err)
			}
			g := m.Teams[0].Roles[0].Runtime.Goose
			if g == nil || g.DirectorCommand != "/opt/director/bin/director-mcp-seat" {
				t.Errorf("runtime.goose = %+v, want the declared director_command", g)
			}
		})
	}
}

// The command reaches goose's --with-extension string, which splits on spaces
// and reads a first word holding "=" as an env assignment, so only a plain
// absolute path is one command there.
func TestGooseDirectorCommandMustBeAPlainAbsolutePath(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]string{
		"relative":  "director-mcp-seat",
		"blank":     "   ",
		"space":     "/opt/dir ector/bin/director-mcp-seat",
		"arguments": "/opt/director/bin/director-mcp unread",
		"equals":    "/opt/a=b/director-mcp-seat",
		"quote":     "/opt/it's/director-mcp-seat",
		"dblquote":  `/opt/"x"/director-mcp-seat`,
		"backslash": `/opt/a\b/director-mcp-seat`,
		"tab":       "/opt/a\tb/director-mcp-seat",
		"linebreak": "/opt/a\nb/director-mcp-seat",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := (&GooseRuntime{Posture: GoosePostureAuto, DirectorCommand: command}).Validate()
			if err == nil || !strings.Contains(err.Error(), "runtime.goose.director_command") {
				t.Errorf("Validate(%q) = %v, want a refusal naming runtime.goose.director_command", command, err)
			}
		})
	}
}

func TestGooseDirectorCommandIsPartOfTheTable(t *testing.T) {
	t.Parallel()
	a := &GooseRuntime{Posture: GoosePostureAuto, DirectorCommand: "/a/director"}
	b := &GooseRuntime{Posture: GoosePostureAuto, DirectorCommand: "/b/director"}
	if a.equal(b) {
		t.Error("two tables with different director_command compare equal, so an apply that changes it is not seen")
	}
	if got := a.clone().DirectorCommand; got != a.DirectorCommand {
		t.Errorf("clone dropped director_command: %q", got)
	}
}

// The key is loaded as the extension named director, so a builtin of that name
// beside it would be overwritten in config.yaml and named twice on the line.
func TestGooseRefusesABuiltinNamedDirectorBesideTheKey(t *testing.T) {
	t.Parallel()
	g := &GooseRuntime{Posture: GoosePostureAuto, DirectorCommand: "/a/director", Extensions: []string{"developer", "director"}}
	if err := g.Validate(); err == nil || !strings.Contains(err.Error(), "runtime.goose.extensions") {
		t.Errorf("Validate = %v, want a refusal naming runtime.goose.extensions", err)
	}
}
