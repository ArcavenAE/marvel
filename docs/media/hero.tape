# The README hero: a session is killed and replaced, then the team shifts to
# a new generation, with the session list in a watch view above the prompt, recorded
# with VHS (https://github.com/charmbracelet/vhs). Run it from the repository
# root, inside a scratch container or VM, after `just build`:
#   vhs docs/media/hero.tape
# It starts a real daemon and real sessions on the simulator, so it needs no
# model login. It stops before starting anything if a MARVEL_ variable is set,
# and uses a fresh HOME and tmux directory, so it cannot reach another daemon.
#
# The plain-text transcript, docs/media/hero.txt, is written by
# scripts/hero-transcript.sh, which runs the same marvel commands in the same
# order, with the watch view as a listing taken at each step. The test file
# cmd/marvel/hero_tape_test.go fails if the two differ.

Output out/hero.mp4
Output out/hero.gif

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
# The watch view is a tmux split, so it is opened after Show, in view: attached
# before the clear, it would leave a screen the wait never matches, and its
# border would be ink in the first frames. Nothing is entered within 240 ms of
# Show; the tmux line is typed fast and entered well after.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' PATH="$PWD/bin:$PATH" HOME="$(mktemp -d /tmp/hero-h.XXXXXX)" TMUX_TMPDIR="$(mktemp -d /tmp/hero-t.XXXXXX)"` Enter
Type `marvel daemon >/dev/null 2>&1 &` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

# Beat 0: open the watch view above the prompt.
Sleep 1s
Type@5ms `tmux -f /dev/null new-session -s hero 'marvel get sessions -w 1 --columns role,generation,name,state,health,context,age' \; split-window -v -l 6 "PS1='$ ' bash --norc" \; set status off` Enter
Sleep 2s

# Beat 1: declare the team and bring it up.
Type "marvel work examples/tour.toml" Enter
Sleep 8s

# Beat 2: a worker dies, and the team replaces it.
Type "marvel kill demo/crew-worker-g1-1" Enter
Sleep 6s

# Beat 3: the team shifts to a fresh generation.
Type "marvel shift demo/crew" Enter
Sleep 22s

# Teardown, not shown.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
