# Mixed team, one supervisor and one more seat, recorded with VHS
# (https://github.com/charmbracelet/vhs). Run it from the repository root,
# inside a scratch container or VM, after `just build`:
#   vhs docs/media/mixed1.tape
# The harnesses are SIMULATED: scripts/mixed1-swap.sh copies
# examples/mixed-team.toml with each seat running marvel-simulator, so no model
# login is needed and no model answers. It stops before starting anything if a
# MARVEL_ variable is set, and uses a fresh HOME and tmux directory, so it
# cannot reach another daemon.
#
# The plain-text transcript, docs/media/mixed1.txt, is written by
# scripts/mixed1-transcript.sh, which runs the same commands in the same order.
# cmd/marvel/mixed1_tape_test.go holds the two together.

Output out/mixed1.mp4
Output out/mixed1.gif

Set Shell bash
Set Width 1300
Set Height 900
Set FontSize 14
Set TypingSpeed 35ms
Set Padding 16
Set WindowBar Colorful

# VHS does not wait for the shell, so every Show follows a clear and a wait for
# the cleared screen, and the first also follows a hidden Sleep 500ms
# (cmd/marvel/tape_hidden_test.go, cmd/marvel/tape_settle_test.go).
# Setup, not shown: the guard, a scratch HOME, the swapped manifest and the daemon.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' PATH="$PWD/bin:$PATH" MIXED="$(mktemp -d /tmp/mx.XXXXXX)"` Enter
Type `export HOME="$MIXED/h" TMUX_TMPDIR="$MIXED/t"; mkdir -p "$HOME" "$TMUX_TMPDIR"` Enter
Type `scripts/mixed1-swap.sh examples/mixed-team.toml $MIXED/mixed-team.toml` Enter
Type `mx_cleanup() { trap - EXIT; marvel stop --teardown >/dev/null 2>&1 & s=$!; e=$((SECONDS + 20)); while kill -0 $s 2>/dev/null && ((SECONDS < e)); do sleep 0.2; done; kill -KILL $s 2>/dev/null; if [[ -n "${MXPID:-}" ]] && kill -0 "$MXPID" 2>/dev/null; then kill -TERM "$MXPID" 2>/dev/null; sleep 3; kill -KILL "$MXPID" 2>/dev/null; fi; tmux -L "$(marvel config tmux-server)" kill-server >/dev/null 2>&1; }` Enter
Type `trap mx_cleanup EXIT` Enter
Type `marvel daemon >/dev/null 2>&1 &` Enter
Type `export MXPID=$!` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

# Beat 1: say what this is, then declare the team.
Type `echo "SIMULATED: each seat is marvel-simulator; no model answers, CTX% is made up"` Enter
Sleep 3s
Type `grep 'command =' examples/mixed-team.toml` Enter
Sleep 4s
Type "marvel work $MIXED/mixed-team.toml" Enter
Sleep 8s
Type "marvel get sessions --columns name,role,state,age" Enter
Sleep 5s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 2: the same two commands reach each seat.
Type `marvel inject mixed/crew-supervisor-g1-0 "list the team" -e` Enter
Sleep 2s
Type "marvel capture mixed/crew-supervisor-g1-0" Enter
Sleep 4s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show
Type `marvel inject mixed/crew-opencode-g1-0 "say ready" -e` Enter
Sleep 2s
Type "marvel capture mixed/crew-opencode-g1-0" Enter
Sleep 4s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 3: a seat ends, marvel replaces it, and the replacement takes work.
Type "marvel kill mixed/crew-opencode-g1-0" Enter
Sleep 10s
Type "marvel get sessions --columns name,role,state,age" Enter
Sleep 5s
Type `marvel inject mixed/crew-opencode-g1-0 "say again" -e` Enter
Sleep 2s
Type "marvel capture mixed/crew-opencode-g1-0" Enter
Sleep 5s

# Teardown, not shown.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
Type `tmux -L "$(marvel config tmux-server)" kill-server >/dev/null 2>&1` Enter
Sleep 1s
