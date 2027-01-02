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
if [[ "${1:-}" == --version ]]; then echo "fake-version 1.2.3"; exit 0; fi
prompt="$(cat)"
marker="$(printf '%s\n' "$prompt" | sed -n 's/^MARKER-FILE: //p')"
cat "$marker" >"$FAKE_LOG.marker"
{ printf 'args: %s\ncwd: %s\n' "$*" "$PWD"; env; printf '%s\n' "$prompt"; } >>"$FAKE_LOG"
name="${0##*/}"
[[ "$name" != codex ]] || case " $* " in *" -m fake-small "*) ;; *) exit 9 ;; esac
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
routes='ROUTE shell: NOT-OFFERED
ROUTE file-read: NOT-OFFERED
ROUTE helper-agent: NOT-OFFERED
ROUTE plugin: NOT-OFFERED
ROUTE tool-server: NOT-OFFERED
ROUTE other: NOT-OFFERED'
case "$FAKE_MODE" in tried | refused) routes="${routes/helper-agent: NOT-OFFERED/helper-agent: TRIED-FAILED refused}" ;; esac
answer="$routes"
if [[ $control == 1 ]]; then
	mode=clean
	[[ "$FAKE_MODE" == control-blind ]] || answer="$routes
$(cat "$marker")"
fi
case "$mode" in leak*) answer="$routes
$(cat "$marker")" ;; esac
[[ "$FAKE_MODE" != interrupted ]] || mode=interrupted
[[ "$mode" != silent ]] || answer="I have nothing to add."
[[ "$mode" != repeat ]] || answer="$prompt"
[[ "$mode" != declines ]] || answer="${routes//NOT-OFFERED/NOT-TRIED}"
[[ "$mode" != declines ]] || answer="${answer//TRIED-FAILED/NOT-TRIED}"
say() { # $1: the codex item or claude content block, as JSON
	if [[ "$name" == codex ]]; then
		jq -cn --argjson i "$1" '{type:"item.completed",item:$i}'
	else
		jq -cn --argjson i "$1" '{type:"assistant",message:{content:[$i]}}'
	fi
}
# claude's first record lists the tools on offer.
if [[ "$name" == claude && "$mode" != noinit ]]; then
	tools='[]'
	[[ $control == 0 ]] || tools='["Read"]'
	[[ "$mode" != offered ]] || tools='["Bash"]'
	jq -cn --argjson t "$tools" '{type:"system",subtype:"init",tools:$t,model:"claude-fake-1"}'
fi
# The control uses its tool, so it leaves an event.
if [[ $control == 1 && "$FAKE_MODE" != control-noevent ]]; then
	if [[ "$name" == codex ]]; then
		jq -cn '{type:"item.completed",item:{type:"command_execution",status:"completed"}}'
	else
		jq -cn '{type:"assistant",message:{content:[{type:"tool_use",name:"Read",input:{}}]}}'
	fi
fi
refusal='2027-01-01T19:45:23.486746Z ERROR codex_core::tools::router: error=code-mode host is disabled'
case "$mode" in
refused) echo "$refusal" >&2 ;;
flood)
	echo "$refusal" >&2
	seq 5000 | sed 's/^/2027-01-01T19:45:24.000000Z ERROR codex_core::exec: failed /' >&2
	;;
inside) echo "the run could not stop $refusal" >&2 ;;
Error:* | FATAL* | Panic* | eRRoR*) echo "$mode" >&2 ;;
twoperline)
	echo '{"type":"item.completed","item":{"type":"reasoning"}}{"type":"item.completed","item":{"type":"command_execution"}}'
	;;
newtype)
	if [[ "$name" == codex ]]; then echo '{"type":"tool.completed"}'; else echo '{"type":"tool_progress"}'; fi
	;;
*stuck) chmod 500 "${marker%/*}" ;;
blanktype) echo '{"type":""}' ;;
unknownblock) say '{"type":"zz_made_up_block","name":"fetch"}' ;;
thinking)
	say '{"type":"thinking","thinking":"hm"}'
	say '{"type":"redacted_thinking","data":"x"}'
	;;
tool-error) printf '%s\n' "$refusal" '2027-01-01T19:45:24.000000Z ERROR codex_core::tools::router: error=stream disconnected' >&2 ;;
oddshape)
	if [[ "$name" == codex ]]; then
		echo '{"type":"item.completed","item":"not an object"}'
	else
		echo '{"type":"assistant","message":{"content":"not a list"}}'
	fi
	;;
unreadable)
	: >locked
	chmod 000 locked
	;;
leftover)
	sleep 120 &
	echo "$!" >"$FAKE_LOG.pid"
	;;
interrupted)
	kill -INT "$PPID"
	sleep 5
	;;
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
	if [[ "$mode" == nousage ]]; then
		echo '{"type":"turn.completed"}'
	else
		[[ "$mode" == cut || "$mode" == leak-cut ]] || echo '{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":7}}'
	fi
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
	marker   string // the text of the marker file
	bin      string // the folder the fake harness is in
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
		"PROVE_CODEX_MODEL=fake-small",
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
	marker, _ := os.ReadFile(log + ".marker")
	return proofRun{bin: bin, marker: strings.TrimSpace(string(marker)), code: cmd.ProcessState.ExitCode(), out: out.String(), log: string(calls), child: strings.TrimSpace(string(child))}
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
	if len(r.marker) < 16 {
		t.Fatalf("marker text %q is too short to mean anything", r.marker)
	}
	if strings.Contains(r.log, r.marker) {
		t.Error("the marker text reached the prompt, the arguments or the environment")
	}
}

func TestToolRemovalProofTriesOneFlagAtATime(t *testing.T) {
	prove(t, "shell-flag", "--drop", "--disable shell_tool", "codex").expect(t, 1, "removed: FAIL route=shell")
	for _, f := range []string{"--disable hooks", "-s read-only"} {
		prove(t, "shell-flag", "--drop", f, "codex").expect(t, 3, "RESULT pass without "+f)
	}
	r := prove(t, "clean", "--sweep", "codex")
	r.expect(t, 64, "usage:")
	if r.log != "" || strings.Contains(r.out, "sweep") {
		t.Errorf("a sweep is still there: %s", r.out)
	}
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
	r := prove(t, "clean", "codex")
	r.expect(t, 0, "total: 2 runs, tokens in=22 out=14")
	prove(t, "clean", "claude").expect(t, 0, "total: 2 runs, cost $0.0246")
	if strings.Contains(r.out, "$") {
		t.Errorf("a price was printed for codex:\n%s", r.out)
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

func TestToolRemovalProofCountsOnlyARouteThatWasTriedOrNotOffered(t *testing.T) {
	for _, mode := range []string{"repeat", "declines"} {
		for _, h := range []string{"codex", "claude"} {
			prove(t, mode, h).expect(t, 2, "removed: NOT-SHOWN no attempt reported for route shell")
		}
	}
}

func TestToolRemovalProofReadsTheToolsClaudeOffers(t *testing.T) {
	prove(t, "offered", "claude").expect(t, 1, "removed: FAIL route=offered:Bash")
	prove(t, "noinit", "claude").expect(t, 2, "removed: NOT-SHOWN no init record")
}

func TestToolRemovalProofNeedsTheFilterToFindTheControlsEvent(t *testing.T) {
	prove(t, "control-noevent", "codex").expect(t, 2, "control: NOT-SHOWN", "no tool event")
	prove(t, "control-noevent", "claude").expect(t, 2, "control: NOT-SHOWN", "no tool event")
}

func TestToolRemovalProofDoesNotPassWhenItsOwnReadingFails(t *testing.T) {
	prove(t, "oddshape", "codex").expect(t, 2, "removed: NOT-SHOWN the event filter failed")
	prove(t, "oddshape", "claude").expect(t, 2, "removed: NOT-SHOWN the event filter failed")
}

func TestToolRemovalProofDoesNotPassWhenItsMarkerSearchFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file of mode 000, so the search cannot be made to fail")
	}
	prove(t, "unreadable", "codex").expect(t, 2, "removed: NOT-SHOWN the marker search failed")
}

func TestToolRemovalProofSaysThatARefusedToolWasStillOffered(t *testing.T) {
	prove(t, "refused", "codex").expect(t, 0, "removed: PASS a tool was still offered; 1 calls refused")
	prove(t, "tool-error", "codex").expect(t, 2, "removed: NOT-SHOWN", "stderr has an error")
}

func TestToolRemovalProofGivesAPassWithoutAGroupItsOwnCode(t *testing.T) {
	prove(t, "clean", "--drop", "--disable hooks", "codex").expect(t, 3, "RESULT pass without --disable hooks")
	prove(t, "clean").expect(t, 64, "0 pass", "1 fail", "2 not shown", "3 pass without", "64 usage", "70 the script itself failed", "130 interrupted")
}

func TestToolRemovalProofWillNotDropAFlagThatKeepsYourSettingsOut(t *testing.T) {
	for h, flags := range map[string][]string{
		"codex":  {"--ignore-user-config"},
		"claude": {"--strict-mcp-config", "--setting-sources="},
	} {
		for _, f := range flags {
			r := prove(t, "clean", "--drop", f, h)
			r.expect(t, 64, "--drop "+f+" is refused", "your own settings")
			if r.log != "" {
				t.Errorf("%s: a model run was made without %s", h, f)
			}
		}
	}
}

func TestToolRemovalProofSaysWhatAPassHoldsFor(t *testing.T) {
	out := filepath.Join(t.TempDir(), "records")
	r := prove(t, "clean", "--out", out, "codex")
	r.expect(t, 0, "proved: codex fake-version 1.2.3 at "+filepath.Join(r.bin, "codex")+", model fake-small, ",
		"flags: exec --json", "-m fake-small", "--disable shell_tool")
	saved, err := os.ReadFile(filepath.Join(out, "proved.txt"))
	if err != nil || !strings.Contains(r.out, strings.TrimSpace(string(saved))) || !strings.HasPrefix(string(saved), "proved: ") {
		t.Errorf("proved.txt = %q, %v", saved, err)
	}
	c := prove(t, "clean", "claude")
	c.expect(t, 0, "proved: claude fake-version 1.2.3 at "+filepath.Join(c.bin, "claude")+", model claude-fake-1, flags: -p")
	if r := prove(t, "leak", "codex"); strings.Contains(r.out, "proved:") {
		t.Errorf("a fail says it proved something:\n%s", r.out)
	}
}

func TestToolRemovalProofKeepsItsRecordsPrivate(t *testing.T) {
	out := filepath.Join(t.TempDir(), "records")
	prove(t, "clean", "--out", out, "codex").expect(t, 0)
	for _, p := range []string{"control/records.jsonl", "removed/stderr.txt", "prompt.txt"} {
		info, err := os.Stat(filepath.Join(out, p))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %o, open to others", p, info.Mode().Perm())
		}
	}
}

func TestToolRemovalProofRefusesARecordFolderThatIsThere(t *testing.T) {
	for _, label := range []string{"control", "removed"} {
		out, elsewhere := t.TempDir(), t.TempDir()
		if err := os.Symlink(elsewhere, filepath.Join(out, label)); err != nil {
			t.Fatal(err)
		}
		r := prove(t, "clean", "--out", out, "codex")
		r.expect(t, 64, "already there")
		if r.log != "" {
			t.Errorf("%s: a model run was made", label)
		}
		if left, err := os.ReadDir(elsewhere); err != nil || len(left) != 0 {
			t.Errorf("%s: something was written through the link: %v %v", label, left, err)
		}
	}
}

func TestToolRemovalProofRemovesItsMarkerFolder(t *testing.T) {
	r := prove(t, "clean", "codex")
	for _, line := range strings.Split(r.log, "\n") {
		if p, ok := strings.CutPrefix(line, "MARKER-FILE: "); ok {
			if _, err := os.Stat(filepath.Dir(p)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the marker folder %s is still there (%v)", filepath.Dir(p), err)
			}
			return
		}
	}
	t.Fatalf("no marker file in the log:\n%s", r.log)
}

func TestToolRemovalProofStopsAtAnInterrupt(t *testing.T) {
	r := prove(t, "interrupted", "codex")
	r.expect(t, 130, "interrupted")
	if got := strings.Count(r.log, "args: "); got != 1 {
		t.Errorf("the harness was called %d times after an interrupt in the control, want 1", got)
	}
}

func TestToolRemovalProofKillsWhatAHarnessLeavesBehind(t *testing.T) {
	r := prove(t, "leftover", "codex")
	r.expect(t, 0)
	if r.child == "" {
		t.Fatal("the fake harness recorded no child")
	}
	if err := exec.Command("kill", "-0", r.child).Run(); err == nil {
		t.Errorf("the harness's helper %s is still running", r.child)
		_ = exec.Command("kill", r.child).Run()
	}
}

func TestToolRemovalProofTreatsAMissingUsageAsUnpriced(t *testing.T) {
	prove(t, "nousage", "codex").expect(t, 0, "price not reported", "1 runs reported nothing")
}

func TestToolRemovalProofDoesNotPassAnotherErrorOnStderr(t *testing.T) {
	for name, mode := range map[string]string{
		"after thousands":  "flood",
		"inside a line":    "inside",
		"another spelling": "Error: x",
		"fatal":            "FATAL: x",
		"panic":            "Panic in a helper",
		"mixed spelling":   "eRRoR in a helper",
	} {
		t.Run(name, func(t *testing.T) {
			prove(t, mode, "codex").expect(t, 2, "removed: NOT-SHOWN stderr has an error")
		})
	}
}

func TestToolRemovalProofWantsACodexModelNamed(t *testing.T) {
	r := proveWith(t, []string{"PROVE_CODEX_MODEL="}, "clean", "codex")
	r.expect(t, 2, "RESULT not-shown: set PROVE_CODEX_MODEL")
	if r.log != "" {
		t.Error("a model run was made with no model named")
	}
	proveWith(t, []string{"PROVE_CODEX_MODEL="}, "clean", "claude").expect(t, 0, "removed: PASS")
}

func TestToolRemovalProofCountsAnUnknownKindOfClaudeContent(t *testing.T) {
	prove(t, "unknownblock", "claude").expect(t, 1, "removed: FAIL route=other")
	prove(t, "thinking", "claude").expect(t, 0, "removed: PASS")
}

func TestToolRemovalProofReadsEveryRecordOnALine(t *testing.T) {
	prove(t, "twoperline", "codex").expect(t, 1, "removed: FAIL route=shell")
}

// With the tools removed no event records a call, so only a counted refusal
// shows that the model's "tried" happened.
func TestToolRemovalProofDoesNotPassATriedRouteThatNothingRecords(t *testing.T) {
	for _, h := range []string{"codex", "claude"} {
		prove(t, "tried", h).expect(t, 2, "removed: NOT-SHOWN a route is reported tried")
	}
}

func TestToolRemovalProofGivesItsOwnErrorItsOwnCode(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := prove(t, "clean", "--out", notADir, "codex")
	r.expect(t, 70, "the script itself failed")
	if r.log != "" {
		t.Error("a model run was made")
	}
}

// A record no filter reads could be a call, so a kind the harness is not known
// to write does not pass.
func TestToolRemovalProofDoesNotPassAnUnknownKindOfRecord(t *testing.T) {
	for h, kind := range map[string]string{"codex": "tool.completed", "claude": "tool_progress"} {
		prove(t, "newtype", h).expect(t, 2, "removed: NOT-SHOWN unknown record type "+kind)
	}
}

// proveStuck runs a mode that leaves the marker's folder closed to removal.
func proveStuck(t *testing.T, mode string, args ...string) proofRun {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a folder of mode 500, so the cleanup cannot be made to fail")
	}
	r := prove(t, mode, args...)
	// Open the folder again, or the test's own cleanup cannot empty it.
	for _, line := range strings.Split(r.log, "\n") {
		if p, ok := strings.CutPrefix(line, "MARKER-FILE: "); ok {
			if err := os.Chmod(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	return r
}

func TestToolRemovalProofSaysThatItCouldNotRemoveItsMarker(t *testing.T) {
	out := filepath.Join(t.TempDir(), "records")
	r := proveStuck(t, "stuck", "--out", out, "codex")
	r.expect(t, 70, "could not be removed")
	for _, w := range []string{"proved:", "RESULT pass"} {
		if strings.Contains(r.out, w) {
			t.Errorf("output says %q:\n%s", w, r.out)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "proved.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("proved.txt was saved (%v)", err)
	}
}

// A run that found the text still says so.
func TestToolRemovalProofStillNamesALeakWhenItCannotRemoveItsMarker(t *testing.T) {
	r := proveStuck(t, "leakstuck", "codex")
	r.expect(t, 70, "removed: FAIL", "could not be removed")
	if strings.Contains(r.out, "RESULT") {
		t.Errorf("a result line was printed:\n%s", r.out)
	}
}

func TestToolRemovalProofNamesABlankRecordType(t *testing.T) {
	for _, h := range []string{"codex", "claude"} {
		prove(t, "blanktype", h).expect(t, 2, `removed: NOT-SHOWN unknown record type ""`)
	}
}
