# E2, keep a team running while you are away, recorded with VHS
# (https://github.com/charmbracelet/vhs). Run it from the repository root,
# inside a scratch container or VM, after `just build`:
#   vhs docs/media/e2.tape
# It starts a real daemon, two simulator workers and a cat scribe, so it needs
# no model login. It stops before starting anything if a MARVEL_ variable is
# set, and uses a fresh HOME and tmux directory, so it cannot reach another
# daemon.
#
# The plain-text transcript, docs/media/e2.txt, is written by
# scripts/e2-transcript.sh, which runs the same marvel commands in the same
# order. cmd/marvel/e2_tape_test.go fails if the two differ.

Output out/e2.mp4
Output out/e2.gif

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
# Setup, not shown: the guard, a scratch HOME and the daemon.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' PATH="$PWD/bin:$PATH" HOME="$(mktemp -d /tmp/e2h.XXXXXX)" TMUX_TMPDIR="$(mktemp -d /tmp/e2t.XXXXXX)"` Enter
Type `marvel daemon >/dev/null 2>&1 &` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

# Beat 1: declare the team and bring it up.
Type "marvel work examples/e2.toml" Enter
Sleep 12s
Type "marvel get sessions" Enter
Sleep 5s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 2: a worker dies while nobody is looking, and the team replaces it.
Type "marvel kill away/crew-worker-g1-0" Enter
Sleep 10s
Type "marvel get sessions" Enter
Sleep 5s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 3: read the scribe's pane, type into it, read it again.
Type "marvel capture away/crew-scribe-g1-0" Enter
Sleep 3s
Type "marvel inject away/crew-scribe-g1-0 'back from lunch' --key Enter" Enter
Sleep 3s
Type "marvel capture away/crew-scribe-g1-0" Enter
Sleep 5s

# Teardown, not shown.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
