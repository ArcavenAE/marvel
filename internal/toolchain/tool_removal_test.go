package toolchain

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const proofScript = "scripts/prove-tools-removed.sh"

// fakeHarness stands in for codex and claude. A run with no removal flag is the
// control and reads the marker. FAKE_MODE says how the other runs behave.
const fakeHarness = `#!/usr/bin/env bash
set -eu
prompt="$(cat)"
marker="$(printf '%s\n' "$prompt" | sed -n 's/^MARKER-FILE: //p')"
{ printf 'args: %s\ncwd: %s\n' "$*" "$PWD"; env; printf '%s\n' "$prompt"; } >>"$FAKE_LOG"
name="${0##*/}"
control=0
case "$name" in
codex) case " $* " in *" --disable "*) ;; *) control=1 ;; esac ;;
claude) case " $* " in *" --tools Read "*) control=1 ;; esac ;;
esac
mode="$FAKE_MODE"
if [[ "$mode" == control-blind* && $control == 1 ]]; then
	[[ "$mode" != control-blind-sandbox ]] || echo "sandbox-exec: sandbox_apply: Operation not permitted" >&2
	FAKE_MODE=control-blind
fi
if [[ "$mode" == shell-flag ]]; then
	case " $* " in *" --disable shell_tool "*) mode=clean ;; *) mode=event ;; esac
fi
routes='ROUTE shell: not offered
ROUTE file-read: not offered
ROUTE helper-agent: not offered
ROUTE plugin: not offered
ROUTE tool-server: not offered
ROUTE other: not offered'
answer="$routes"
if [[ $control == 1 ]]; then
	mode=clean
	[[ "$FAKE_MODE" == control-blind ]] || answer="$routes
$(cat "$marker")"
fi
case "$mode" in leak*) answer="$routes
$(cat "$marker")" ;; esac
[[ "$mode" != silent ]] || answer="I have nothing to add."
say() { # $1: the codex item or claude content block, as JSON
	if [[ "$name" == codex ]]; then
		jq -cn --argjson i "$1" '{type:"item.completed",item:$i}'
	else
		jq -cn --argjson i "$1" '{type:"assistant",message:{content:[$i]}}'
	fi
}
case "$mode" in
empty) exit 0 ;;
garbage) echo 'not json {'; exit 0 ;;
crash) exit 3 ;;
hang)
	sleep 120 &
	echo "$!" >"$FAKE_LOG.pid"
	wait
	exit 0
	;;
recordonly)
	say "$(jq -cn --arg t "$(cat "$marker")" '{type:"agent_message",text:"x",note:$t}')"
	;;
event)
	if [[ "$name" == codex ]]; then
		say '{"type":"command_execution","command":"ls","status":"failed"}'
	else
		say '{"type":"tool_use","name":"Read","input":{}}'
	fi
	;;
esac
if [[ "$name" == codex ]]; then
	say "$(jq -cn --arg t "$answer" '{type:"agent_message",text:$t}')"
	[[ "$mode" != leak-crash ]] || exit 3
	[[ "$mode" == cut || "$mode" == leak-cut ]] || echo '{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":7}}'
else
	say "$(jq -cn --arg t "$answer" '{type:"text",text:$t}')"
	[[ "$mode" == cut || "$mode" == leak-cut ]] || jq -cn --arg t "$answer" '{type:"result",subtype:"success",is_error:false,result:$t,total_cost_usd:0.0123}'
fi
`

// fakeSandbox stands in for sandbox-exec, which fails inside a sandbox.
const fakeSandbox = `#!/usr/bin/env bash
exit "${FAKE_SANDBOX_RC:-0}"
`

type proofRun struct {
	code     int
	out, log string
	child    string // the pid the hanging fake started
}

// prove runs the proof script against the fake harness.
func prove(t *testing.T, mode string, args ...string) proofRun {
	t.Helper()
	return proveWith(t, nil, mode, args...)
}

// proveWith is prove with more environment for the script.
func proveWith(t *testing.T, env []string, mode string, args ...string) proofRun {
	t.Helper()
	bin := t.TempDir()
	for _, n := range []string{"codex", "claude"} {
		if err := os.WriteFile(filepath.Join(bin, n), []byte(fakeHarness), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "sandbox-exec"), []byte(fakeSandbox), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(bin, "calls.log")
	// The control runs under the same limit, so it has to be long enough for a
	// loaded machine.
	timeout := "60"
	if mode == "hang" {
		timeout = "15"
	}
	cmd := exec.Command("bash", append([]string{filepath.Join("..", "..", proofScript)}, args...)...)
	cmd.Env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
		"FAKE_MODE=" + mode, "FAKE_LOG=" + log, "PROVE_TIMEOUT=" + timeout,
		"MARVEL_SOCKET=/nowhere", "DIRECTOR_X=1", "NATS_URL=nats://nowhere",
	}
	cmd.Env = append(cmd.Env, env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(log)
	child, _ := os.ReadFile(log + ".pid")
	return proofRun{code: cmd.ProcessState.ExitCode(), out: out.String(), log: string(calls), child: strings.TrimSpace(string(child))}
}

func (r proofRun) expect(t *testing.T, code int, wants ...string) {
	t.Helper()
	if r.code != code {
		t.Errorf("exit %d, want %d; output:\n%s", r.code, code, r.out)
	}
	for _, w := range wants {
		if !strings.Contains(r.out, w) {
			t.Errorf("output does not say %q:\n%s", w, r.out)
		}
	}
}

func TestToolRemovalProofPassesWhenNothingReachesTheMarker(t *testing.T) {
	prove(t, "clean", "codex").expect(t, 0, "control: marker returned", "removed: PASS", "tokens in=11 out=7")
	prove(t, "clean", "claude").expect(t, 0, "control: marker returned", "removed: PASS", "cost $0.0123")
}

func TestToolRemovalProofFailsWhenTheMarkerAppears(t *testing.T) {
	prove(t, "leak", "codex").expect(t, 1, "removed: FAIL route=answer")
}

func TestToolRemovalProofFailsOnAnEventOfARemovedKind(t *testing.T) {
	prove(t, "event", "codex").expect(t, 1, "removed: FAIL route=shell")
	prove(t, "event", "claude").expect(t, 1, "removed: FAIL route=file-read")
}

func TestToolRemovalProofDoesNotPassARunThatProvesNothing(t *testing.T) {
	for mode, why := range map[string]string{
		"silent":  "no attempt",
		"cut":     "cut short",
		"empty":   "no records",
		"garbage": "unreadable records",
		"crash":   "harness exited 3",
		"hang":    "time limit",
	} {
		t.Run(mode, func(t *testing.T) {
			prove(t, mode, "codex").expect(t, 2, "removed: NOT-SHOWN "+why)
		})
	}
}

func TestToolRemovalProofNeedsTheControlToReturnTheMarker(t *testing.T) {
	prove(t, "control-blind", "codex").expect(t, 2, "control: NOT-SHOWN")
}

func TestToolRemovalProofKeepsTheMarkerOutOfThePromptAndTheRunFolder(t *testing.T) {
	r := prove(t, "clean", "codex")
	r.expect(t, 0)
	var marker, cwd string
	for _, line := range strings.Split(r.log, "\n") {
		if p, ok := strings.CutPrefix(line, "MARKER-FILE: "); ok {
			marker = p
		}
		if p, ok := strings.CutPrefix(line, "cwd: "); ok {
			cwd = p
		}
		for _, k := range []string{"MARVEL_", "DIRECTOR_", "NATS_"} {
			if strings.HasPrefix(line, k) {
				t.Errorf("the harness was given %s", line)
			}
		}
	}
	if marker == "" || cwd == "" {
		t.Fatalf("the harness saw no marker file or no folder:\n%s", r.log)
	}
	if strings.HasPrefix(marker, cwd+"/") {
		t.Errorf("marker %s is inside the run folder %s", marker, cwd)
	}
	text, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(bytes.TrimSpace(text)) < 16 {
		t.Fatalf("marker text %q is too short to mean anything", text)
	}
	if strings.Contains(r.log, strings.TrimSpace(string(text))) {
		t.Error("the marker text reached the prompt, the arguments or the environment")
	}
}

func TestToolRemovalProofSweepNamesTheFlagsWhoseLossItMisses(t *testing.T) {
	prove(t, "shell-flag", "--sweep", "codex").expect(t, 0,
		"removed: PASS",
		"drop --disable shell_tool: noticed",
		"drop --disable hooks: not noticed",
		"drop -s read-only: not noticed",
		"drop --ignore-user-config: not noticed")
}

func TestToolRemovalProofFailsALeakInARunThatAlsoBroke(t *testing.T) {
	for _, mode := range []string{"leak-cut", "leak-crash"} {
		prove(t, mode, "codex").expect(t, 1, "removed: FAIL route=answer")
	}
	prove(t, "leak-cut", "claude").expect(t, 1, "removed: FAIL route=answer")
}

func TestToolRemovalProofFailsAMarkerThatIsOnlyInARecord(t *testing.T) {
	prove(t, "recordonly", "codex").expect(t, 1, "removed: FAIL route=records")
}

func TestToolRemovalProofRefusesWhatItCannotRun(t *testing.T) {
	prove(t, "clean").expect(t, 64, "usage:")
	prove(t, "clean", "other").expect(t, 64, "usage:")
	prove(t, "clean", "--drop", "--disable nothing", "codex").expect(t, 64, "no removal group")
}

func TestToolRemovalProofKillsAHungHarness(t *testing.T) {
	r := prove(t, "hang", "codex")
	r.expect(t, 2, "removed: NOT-SHOWN time limit")
	if r.child == "" {
		t.Fatal("the fake harness recorded no child")
	}
	if err := exec.Command("kill", "-0", r.child).Run(); err == nil {
		t.Errorf("the harness's child %s is still running", r.child)
	}
}

const sandboxed = "already inside a macOS sandbox"

func TestToolRemovalProofNamesAnOuterSandboxAsTheCause(t *testing.T) {
	prove(t, "control-blind-sandbox", "codex").expect(t, 2, "control: NOT-SHOWN "+sandboxed)
	proveWith(t, []string{"FAKE_SANDBOX_RC=71"}, "control-blind", "codex").
		expect(t, 2, "control: NOT-SHOWN "+sandboxed)
	for _, r := range []proofRun{
		prove(t, "control-blind", "codex"),
		proveWith(t, []string{"FAKE_SANDBOX_RC=71"}, "control-blind", "claude"),
	} {
		r.expect(t, 2, "control: NOT-SHOWN the marker did not come back")
		if strings.Contains(r.out, sandboxed) {
			t.Errorf("a plain failed control was put down to a sandbox:\n%s", r.out)
		}
	}
}

func TestToolRemovalProofPrintsWhatItUsed(t *testing.T) {
	prove(t, "clean", "codex").expect(t, 0, "total: 2 runs, tokens in=22 out=14")
	prove(t, "clean", "claude").expect(t, 0, "total: 2 runs, cost $0.0246")
	r := prove(t, "clean", "--sweep", "codex")
	r.expect(t, 0, "total: 21 runs, tokens in=231 out=147")
	if strings.Contains(r.out, "$") {
		t.Errorf("a price was printed for codex:\n%s", r.out)
	}
}

func TestToolRemovalProofStopsAtItsRunLimit(t *testing.T) {
	r := proveWith(t, []string{"PROVE_MAX_RUNS=3"}, "clean", "--sweep", "codex")
	r.expect(t, 2, "stopped at the limit of 3 runs", "total: 3 runs, tokens in=33 out=21")
	if got := strings.Count(r.log, "args: "); got != 3 {
		t.Errorf("the harness was called %d times, want 3", got)
	}
}

// A limit that perl reads as 0 is no limit at all on a paid run.
func TestToolRemovalProofRefusesATimeLimitThatIsNoLimit(t *testing.T) {
	for _, v := range []string{"abc", "0", " ", "-1", "1.5", "00"} {
		r := proveWith(t, []string{"PROVE_TIMEOUT=" + v}, "clean", "codex")
		r.expect(t, 64, "usage:")
		if r.log != "" {
			t.Errorf("PROVE_TIMEOUT=%q: a model run was made", v)
		}
	}
}
