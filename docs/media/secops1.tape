# Secops reel 1, "Night shift", recorded with VHS
# (https://github.com/charmbracelet/vhs). Run it from the repository root,
# inside a scratch container or VM, after `just build`:
#   vhs docs/media/secops1.tape
# A security operations cluster of six teams hands one alert along ten hops,
# from the triager's escalation to the commander closing the incident
# (docs/design/secops-demo-reels.md, "The reels"). Every seat is a shell loop,
# so no model login is needed. The tape stops before starting anything if a
# MARVEL_ variable is set, and uses fresh scratch directories for HOME, the tmux
# server and the reel's own files, so it cannot reach another daemon.
#
# The frame has three stacked panes inside one tmux session: the watch table on
# top, the handoff log in the middle and the typing pane at the bottom. The
# watch and log panes are filled by commands the hidden setup starts, so only
# the two commands typed in the bottom pane are shown: marvel work and the
# driver. The plain-text transcript, docs/media/secops1.txt, is written by
# scripts/secops1-transcript.sh, which runs those two commands and prints the
# log the driver leaves; it excludes the pane commands. cmd/marvel/secops_1_tape_test.go
# holds the tape and the transcript together.

Output out/secops1.mp4
Output out/secops1.gif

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
# with one pane and no status line, running a bash that reads only a one-line file that sets the prompt, so the
# runner's startup file cannot replace it. A background job, started before that and
# ended by its own deadline, splits the other two panes in once the team is up.
# Setup, not shown: the guard, scratch directories, the cleanup function with its
# EXIT trap (the shell enters tmux without exec, so the trap stays), and the daemon.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' PATH="$PWD/bin:$PATH" TAPE_SCRATCH="$(mktemp -d /tmp/s1.XXXXXX)"` Enter
Type `export HOME="$TAPE_SCRATCH/h" TMUX_TMPDIR="$TAPE_SCRATCH/t" SECOPS_DIR="$TAPE_SCRATCH/d"; export SECOPS_LOG="$SECOPS_DIR/handoff.log"; mkdir -p "$HOME" "$TMUX_TMPDIR" "$SECOPS_DIR"; : >"$SECOPS_LOG"` Enter
Type@5ms `secops1_cleanup() { local rc=0 end p s b c r st said f_rc=0 d sock; trap - EXIT; p=${TAPE_DAEMON_PID:-}; if [[ -n "$p" ]] && kill -0 "$p" 2>/dev/null; then marvel stop --teardown >/dev/null 2>&1 & s=$!; end=$((SECONDS + 20)); while kill -0 "$s" 2>/dev/null && ((SECONDS < end)); do sleep 0.2; done; if kill -0 "$s" 2>/dev/null; then kill -KILL "$s" 2>/dev/null; fi; end=$((SECONDS + 5)); while kill -0 "$p" 2>/dev/null && ((SECONDS < end)); do sleep 0.2; done; if kill -0 "$p" 2>/dev/null; then kill -TERM "$p" 2>/dev/null; end=$((SECONDS + 3)); while kill -0 "$p" 2>/dev/null && ((SECONDS < end)); do sleep 0.2; done; kill -KILL "$p" 2>/dev/null; end=$((SECONDS + 3)); while kill -0 "$p" 2>/dev/null && ((SECONDS < end)); do sleep 0.2; done; if kill -0 "$p" 2>/dev/null; then echo "the daemon $p is still running after KILL" >&2; rc=1; fi; fi; fi; for c in kill-server list-sessions; do tmux -L reel "$c" >/dev/null 2>"$TAPE_SCRATCH/tmux.$c" & b=$!; end=$((SECONDS + 5)); while kill -0 "$b" 2>/dev/null && ((SECONDS < end)); do sleep 0.2; done; if kill -0 "$b" 2>/dev/null; then kill -TERM "$b" 2>/dev/null; sleep 1; kill -KILL "$b" 2>/dev/null; r=124; else wait "$b" 2>/dev/null; r=$?; fi; done; f_rc=$r; d=$(cd -P "$TMUX_TMPDIR" 2>/dev/null && pwd -P) || d=$TMUX_TMPDIR; sock="$d/tmux-$(id -u)/reel"; said=$(cat "$TAPE_SCRATCH/tmux.list-sessions" 2>/dev/null); if [[ "$f_rc" != 1 || ( "$said" != "no server running on $sock" && "$said" != "error connecting to $sock (No such file or directory)" ) ]]; then echo "tmux server reel is not shown to be gone (status $f_rc); tmux said: $said" >&2; rc=1; fi; return "$rc"; }` Enter
Type `trap secops1_cleanup EXIT` Enter
Type `marvel daemon >/dev/null 2>&1 &` Enter
Type `export TAPE_DAEMON_PID=$!` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type `( end=$((SECONDS + 90)); until marvel get sessions 2>/dev/null | grep -q triager; do ((SECONDS < end)) || exit 0; sleep 0.2; done; tmux -L reel split-window -v -b -l 35 -t reel:0.0 'tail -f "$SECOPS_LOG"'; tmux -L reel split-window -v -b -l 23 -t reel:0.0 'marvel get sessions -w 1 --columns team,role,name,state,age'; tmux -L reel select-pane -t reel:0.2 ) >/dev/null 2>&1 &` Enter
Type `echo "PS1='\$ '" >"$TAPE_SCRATCH/rc"` Enter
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
Type "scripts/secops-reel.sh 1" Enter
Sleep 22s

# The last frame holds the PASS, the closed vulnerability, the quiet source and
# the closed incident.
Sleep 6s

# Teardown, not shown: stop the seats and the daemon from the pane, end the
# scratch tmux server, which returns the outer shell, and run the cleanup there.
# The EXIT trap runs it once more when the shell ends. The marker is built by
# arithmetic, so the typed text does not spell it: a cleanup that fails leaves the
# Wait to time out and fails the render.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
Type "tmux -L reel kill-server" Enter
Sleep 2s
Type "secops1_cleanup && echo cleanup-ok-$((40+2))" Enter
Wait+Screen@2m /cleanup-ok-42/
