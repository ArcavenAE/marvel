# C3, keep a Mac awake with a caffeinate session that marvel runs, recorded with
# VHS (https://github.com/charmbracelet/vhs). Run it from the repository root, on
# a Mac, inside a scratch account or VM, after `just build`:
#   vhs docs/media/c3.tape
# It starts a real daemon and one real /usr/bin/caffeinate session from
# examples/keepawake.toml, and reads what pmset reports about power assertions
# before a kill, after it, and while the cluster is suspended, then scales the
# role to 0 and reads pmset once more. pmset is only ever asked for its
# assertions. The tape stops before starting anything if a MARVEL_
# variable is set, and uses a fresh HOME and tmux directory, so it cannot reach
# another daemon.
#
# The plain-text transcript, docs/media/c3.txt, is written by
# scripts/c3-transcript.sh, which runs the same commands in the same order.
# cmd/marvel/c3_tape_test.go holds the two together.

Output out/c3.mp4
Output out/c3.gif

Set Shell bash
Set Width 1300
Set Height 900
Set FontSize 14
Set TypingSpeed 35ms
Set Padding 16
Set WindowBar Colorful

# VHS does not wait for the shell, so the typed setup is still on screen when
# Show starts recording. Every Show follows a clear and a wait for the cleared
# screen (a lone prompt), so no hidden line reaches a frame. The Tapes workflow
# checks the first frames of each render, and cmd/marvel/tape_hidden_test.go
# holds the tapes to it.
# The first Show also follows a hidden Sleep 500ms: the wait reads the terminal's
# text buffer, and the canvases the frames come from can still be repainting
# (cmd/marvel/tape_settle_test.go).
# Setup, not shown: the guard, a scratch HOME and tmux directory, and the daemon.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' PATH="$PWD/bin:$PATH" HOME="$(mktemp -d /tmp/c3h.XXXXXX)" TMUX_TMPDIR="$(mktemp -d /tmp/c3t.XXXXXX)"` Enter
Type `export PATH="$PWD/docs/media/c3-bin:$PATH"` Enter
Type `marvel daemon >/dev/null 2>&1 &` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

# Beat 1: apply the keepawake manifest.
Type "marvel work examples/keepawake.toml" Enter
Sleep 2s
Hide
Type `for i in $(seq 100); do marvel get sessions --columns name,state 2>/dev/null | grep -q running && break; sleep 0.3; done` Enter
Sleep 3s
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 2: the session is running.
Type "marvel get sessions" Enter
Sleep 4s

# Beat 3: what pmset reports with the session up.
Type "pmset -g assertions" Enter
Sleep 5s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 4: kill the session; marvel restarts it.
Type "marvel kill host/keepawake-caffeinate-g1-0" Enter
Sleep 6s

# Beat 5: the listing after the kill.
Type "marvel get sessions" Enter
Sleep 4s

# Beat 6: what pmset reports after the kill.
Type "pmset -g assertions" Enter
Sleep 5s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 7: suspend the cluster.
Type "marvel suspend --yes" Enter
Sleep 4s

# Beat 8: what pmset reports while the cluster is suspended.
Type "pmset -g assertions" Enter
Sleep 5s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 9: resume.
Type "marvel resume" Enter
Sleep 4s

# Beat 10: the listing after the resume.
Type "marvel get sessions" Enter
Sleep 5s

# Beat 11: let the Mac sleep. A killed session is restarted and a suspended one
# keeps its assertions, so the role is scaled to 0. marvel first gives the seat a
# handoff window of about five minutes, and a caffeinate session cannot answer
# it, so the wait below is that window and the Mac can sleep after it.
Type "marvel scale host/keepawake --role caffeinate --replicas 0" Enter
Sleep 2s
Hide
Type `for i in $(seq 1600); do marvel get sessions --columns name 2>/dev/null | grep -q keepawake-caffeinate || break; sleep 0.3; done; printf 'ret%s\n' ired` Enter
Wait+Screen@10m /retired/
Sleep 1s
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 12: what pmset reports after the scale to 0.
Type "pmset -g assertions" Enter
Sleep 5s

# Teardown, not shown.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
