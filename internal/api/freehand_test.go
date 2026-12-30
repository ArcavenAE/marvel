package api

import (
	"strings"
	"testing"
)

const freehandTOML = `
[workspace]
name = "w"

[[team]]
name = "t"

  [[team.role]]
  name = "r"
  replicas = 1

    [team.role.runtime]
    command = "freehand"

      [team.role.runtime.freehand]
      %s
`

func freehandManifest(t *testing.T, table string) (*Manifest, error) {
	t.Helper()
	return ParseManifestBytes([]byte(strings.Replace(freehandTOML, "%s", table, 1)))
}

func TestFreehandGuardIsReadFromTheManifestAndReachesTheRole(t *testing.T) {
	t.Parallel()
	m, err := freehandManifest(t, `guard = "/opt/guard"`)
	if err != nil {
		t.Fatal(err)
	}
	fh := m.Teams[0].Roles[0].Runtime.Freehand
	if fh == nil || fh.Guard != "/opt/guard" {
		t.Fatalf("runtime.freehand = %+v, want guard /opt/guard", fh)
	}
}

func TestFreehandTableRefusesAnUnknownKey(t *testing.T) {
	t.Parallel()
	_, err := freehandManifest(t, `sentry = "/opt/guard"`)
	if err == nil || !strings.Contains(err.Error(), `runtime.freehand: unknown key "sentry"`) {
		t.Fatalf("err = %v, want the unknown key named", err)
	}
}

func TestFreehandTableRefusesAnUnknownKeyInYAML(t *testing.T) {
	t.Parallel()
	_, err := ParseManifestBytes([]byte("workspace:\n  name: w\nteams:\n  - name: t\n    roles:\n      - name: r\n        replicas: 1\n        runtime:\n          command: freehand\n          freehand:\n            sentry: /opt/guard\n"))
	if err == nil || !strings.Contains(err.Error(), `runtime.freehand: unknown key "sentry"`) {
		t.Fatalf("err = %v, want the unknown key named", err)
	}
}

func TestFreehandTableChangeIsRuntimeDrift(t *testing.T) {
	t.Parallel()
	was := Runtime{Freehand: &FreehandRuntime{Guard: "/a"}}
	now := Runtime{Freehand: &FreehandRuntime{Guard: "/b"}}
	if got := RuntimeDrift(was, now); len(got) != 1 || got[0] != "freehand" {
		t.Errorf("drift = %v, want [freehand]", got)
	}
	if got := RuntimeDrift(Runtime{}, Runtime{Freehand: &FreehandRuntime{}}); len(got) != 0 {
		t.Errorf("an empty table against none drifts: %v", got)
	}
}

func TestFreehandKeySourceUnknownIsRefused(t *testing.T) {
	t.Parallel()
	for name, parse := range map[string]func(source string) (*Manifest, error){
		"toml": func(source string) (*Manifest, error) {
			return freehandManifest(t, `key_source = "`+source+`"`)
		},
		"yaml": func(source string) (*Manifest, error) {
			return ParseManifestBytes([]byte("workspace:\n  name: w\nteams:\n  - name: t\n    roles:\n      - name: r\n        replicas: 1\n        runtime:\n          command: freehand\n          freehand:\n            key_source: " + source + "\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, source := range []string{"seat_secret", "command"} {
				m, err := parse(source)
				if err != nil {
					t.Fatalf("key_source %q: %v", source, err)
				}
				if got := m.Teams[0].Roles[0].Runtime.Freehand.KeySource; got != source {
					t.Errorf("key_source = %q, want %q", got, source)
				}
			}
			if _, err := parse("vault"); err == nil || !strings.Contains(err.Error(), "runtime.freehand.key_source") {
				t.Errorf("err = %v, want the value of runtime.freehand.key_source refused", err)
			}
		})
	}
}

// The table is read only by the freehand adapter, so a role that resolves to
// another one would keep a guard nothing asks. A command path without
// image = "freehand" is such a role.
func TestFreehandTableNeedsTheFreehandAdapter(t *testing.T) {
	t.Parallel()
	for name, runtime := range map[string]string{
		"command by path": `command = "/opt/bin/freehand"`,
		"another image":   "image = \"claude\"\ncommand = \"claude\"",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseManifestBytes([]byte("[workspace]\nname = \"w\"\n[[team]]\nname = \"t\"\n[[team.role]]\nname = \"r\"\nreplicas = 1\n[team.role.runtime]\n" +
				runtime + "\n[team.role.runtime.freehand]\nguard = \"/opt/guard\"\n"))
			if err == nil || !strings.Contains(err.Error(), "runtime.freehand is read only by the freehand adapter") {
				t.Fatalf("err = %v, want the table refused", err)
			}
		})
	}
}
