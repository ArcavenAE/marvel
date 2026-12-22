# Secops reel 3, "Seat down", recorded with VHS
# (https://github.com/charmbracelet/vhs). Run it from the repository root,
# inside a scratch container or VM, after `just build`:
#   vhs docs/media/secops3.tape
# A security operations cluster of six teams hands one alert along ten hops; after
# the third hop the commander seat is killed and marvel starts its replacement
# (docs/design/secops-demo-reels.md, "The reels"). Every seat is a shell loop,
# so no model login is needed. The tape stops before starting anything if a
# MARVEL_ variable is set, and uses fresh scratch directories for HOME, the tmux
# server and the reel's own files, so it cannot reach another daemon.
#
# The frame has three stacked panes inside one tmux session: the watch table on
# top, the handoff log in the middle and the typing pane at the bottom. The
# watch and log panes are filled by commands the hidden setup starts, so only
# the four commands typed in the bottom pane are shown: marvel work, the driver,
# marvel capture and marvel events. The plain-text transcript, docs/media/secops3.txt, is written by
# scripts/secops3-transcript.sh, which runs those four commands and prints the
# log the driver leaves; it excludes the pane commands. cmd/marvel/secops_3_tape_test.go
# holds the tape and the transcript together.

Output out/secops3.mp4
Output out/secops3.gif

Set Shell bash
Set Width 1300
Set Height 900
Set FontSize 14
Set TypingSpeed 35ms
Set Padding 16
Set WindowBar Colorful

# VHS does not wait for the shell, so the typed setup is still on screen when
# Show starts recording. Every Show follows a clear and a wait for the cleared
# screen (a lone prompt), so no hidden line reaches a frame
# (cmd/marvel/tape_hidden_test.go). The first Show also follows a hidden
# Sleep 500ms (cmd/marvel/tape_settle_test.go).
# The wait needs a screen that holds only the prompt, so the shell enters tmux
# with one pane and no status line, running a bash that reads only a one-line file that sets the prompt and
# sources scripts/secops1-pane-deadline.sh, so the runner's startup file cannot
# replace the prompt and each command typed in view runs under a deadline. A background job, started before that and
# ended by its own deadline, splits the other two panes in once the team is up.
# Setup, not shown: the guard, scratch directories, the cleanup function with its
# EXIT trap (the shell enters tmux without exec, so the trap stays), and the daemon.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' PATH="$PWD/bin:$PATH" TAPE_SCRATCH="$(mktemp -d /tmp/s3.XXXXXX)"` Enter
Type `export HOME="$TAPE_SCRATCH/h" TMUX_TMPDIR="$TAPE_SCRATCH/t" SECOPS_DIR="$TAPE_SCRATCH/d"; export SECOPS_LOG="$SECOPS_DIR/handoff.log"; mkdir -p "$HOME" "$TMUX_TMPDIR" "$SECOPS_DIR"; : >"$SECOPS_LOG"` Enter
Type@5ms `secops3_cleanup() { local rc=0 p e st said f_rc brc d sock n ms; bnd() { local lim=$1 ef=$2 w e2; shift 2; "$@" >"$ef.out" 2>"$ef" & w=$!; e2=$((SECONDS + lim)); while kill -0 "$w" 2>/dev/null && ((SECONDS < e2)); do sleep 0.2; done; if kill -0 "$w" 2>/dev/null; then kill -TERM "$w" 2>/dev/null; sleep 1; kill -KILL "$w" 2>/dev/null; brc=124; else wait "$w"; brc=$?; fi; }; trap - EXIT; p=${TAPE_DAEMON_PID:-}; if [[ -n "$p" ]] && kill -0 "$p" 2>/dev/null; then bnd 10 "$TAPE_SCRATCH/stop.err" marvel stop --teardown; if ((brc != 0)); then echo "marvel stop --teardown failed with status $brc: $(cat "$TAPE_SCRATCH/stop.err" 2>/dev/null)" >&2; rc=1; fi; e=$((SECONDS + 5)); while kill -0 "$p" 2>/dev/null && ((SECONDS < e)); do sleep 0.2; done; if kill -0 "$p" 2>/dev/null; then echo "the daemon $p did not stop on its own; ending it by pid" >&2; rc=1; kill -TERM "$p" 2>/dev/null; e=$((SECONDS + 3)); while kill -0 "$p" 2>/dev/null && ((SECONDS < e)); do sleep 0.2; done; if kill -0 "$p" 2>/dev/null; then kill -KILL "$p" 2>/dev/null; e=$((SECONDS + 3)); while kill -0 "$p" 2>/dev/null && ((SECONDS < e)); do sleep 0.2; done; fi; if kill -0 "$p" 2>/dev/null; then echo "the daemon $p is still running after KILL" >&2; fi; fi; fi; bnd 5 "$TAPE_SCRATCH/cfg.err" marvel config tmux-server; ms=$(cat "$TAPE_SCRATCH/cfg.err.out" 2>/dev/null); if ((brc != 0)) || [[ -z "$ms" ]]; then echo "cannot read marvel's tmux server name: marvel config tmux-server gave status $brc and text [$ms]" >&2; rc=1; ms=; fi; d=$(cd -P "$TMUX_TMPDIR" 2>/dev/null && pwd -P) || d=$TMUX_TMPDIR; for n in reel $ms; do bnd 5 "$TAPE_SCRATCH/k.err" tmux -L "$n" kill-server; bnd 5 "$TAPE_SCRATCH/l.err" tmux -L "$n" list-sessions; f_rc=$brc; said=$(cat "$TAPE_SCRATCH/l.err" 2>/dev/null); sock="$d/tmux-$(id -u)/$n"; if [[ "$f_rc" != 1 || ( "$said" != "no server running on $sock" && "$said" != "error connecting to $sock (No such file or directory)" ) ]]; then echo "tmux server $n is not shown to be gone (status $f_rc); tmux said: $said" >&2; rc=1; fi; done; return "$rc"; }` Enter
Type `trap secops3_cleanup EXIT` Enter
Type `marvel daemon >/dev/null 2>&1 &` Enter
Type `export TAPE_DAEMON_PID=$!` Enter
Type `ok=0; end=$((SECONDS + 30)); for i in $(seq 100); do [[ $SECONDS -lt $end ]] || break; if marvel reap >/dev/null 2>&1 & r=$!; { sleep 5 && kill -KILL $r; } >/dev/null 2>&1 & k=$!; wait $r; s=$?; kill $k 2>/dev/null; wait $k 2>/dev/null; ((s == 0)); then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type `( end=$((SECONDS + 90)); until marvel get sessions 2>/dev/null | grep -q triager; do ((SECONDS < end)) || exit 0; sleep 0.2; done; tmux -L reel split-window -v -b -l 35 -t reel:0.0 'tail -f "$SECOPS_LOG"'; tmux -L reel split-window -v -b -l 23 -t reel:0.0 'marvel get sessions -w 1 --columns team,role,name,state,age'; tmux -L reel select-pane -t reel:0.2 ) >/dev/null 2>&1 &` Enter
Type `echo "PS1='\$ '; . '$PWD/scripts/secops1-pane-deadline.sh'" >"$TAPE_SCRATCH/rc"` Enter
Type `tmux -L reel -f /dev/null new-session -d -s reel -x 150 -y 46 "bash --rcfile $TAPE_SCRATCH/rc --noprofile" \; set-option status off` Enter
Type `tmux -L reel attach -t reel` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

# Beat 1: declare the cluster and bring the seats up.
Type "marvel work examples/secops.toml" Enter
Sleep 8s

# Beat 2: the driver types each hop into its seat and waits for the seat's line.
Type "scripts/secops-reel.sh 3" Enter
Sleep 22s

# The replacement's resume line: the driver killed the commander after hop 3.
Sleep 6s

# Beat 3: the replacement printed its resume line from its journal.
Type "marvel capture secops/incident-response-commander-g1-0 -S 0 -E 1" Enter
Sleep 4s

# Beat 5: the event ring closes the reel on the kill record.
Type "marvel events --kind session.deleted" Enter
Sleep 6s

# Teardown, not shown: stop the seats and the daemon from the pane, end the
# scratch tmux server, which returns the outer shell, and run the cleanup there.
# Each of the pane's two calls is typed through a bound: it runs in the
# background, the line waits for it up to a limit, and a call still alive at the
# limit gets TERM and then KILL. The cleanup clears its own EXIT trap when it starts, so the trap does not run it a
# second time, and it covers early exits only. The marker is built by arithmetic,
# so the typed text does not spell it: a cleanup that fails leaves the Wait to
# time out and fails the render. The outer shell holds the setup text again once
# its tmux client ends, which fills the render terminal, and a render whose
# screen is full shows no later output; so the cleanup is typed after a clear.
Hide
Type `marvel stop --teardown >/dev/null 2>&1 & s=$!; e=$((SECONDS + 20)); while kill -0 $s 2>/dev/null && ((SECONDS < e)); do sleep 0.2; done; if kill -0 $s 2>/dev/null; then kill -TERM $s 2>/dev/null; sleep 1; kill -KILL $s 2>/dev/null; fi` Enter
Type `tmux -L reel kill-server >/dev/null 2>&1 & s=$!; e=$((SECONDS + 5)); while kill -0 $s 2>/dev/null && ((SECONDS < e)); do sleep 0.2; done; if kill -0 $s 2>/dev/null; then kill -TERM $s 2>/dev/null; sleep 1; kill -KILL $s 2>/dev/null; fi` Enter
Sleep 2s
Type "clear" Enter
Sleep 1s
Type "secops3_cleanup && echo cleanup-ok-$((40+2))" Enter
Wait+Screen@2m /cleanup-ok-42/
