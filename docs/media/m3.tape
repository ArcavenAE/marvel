# Read and type into a running agent's pane
# The demo agent is the marvel simulator, which does not read input, so the typed line shows in the pane and the agent does not answer it.
#
# Recorded with VHS (https://github.com/charmbracelet/vhs). Run it from the
# repository root, inside a scratch container or VM, after `just build`:
#   vhs docs/media/m3.tape
# The story: marvel capture reads the pane of a running agent, marvel inject
# types into it, and tmux capture-pane and tmux send-keys do the same on the
# tmux server marvel started. It starts a real daemon and one real session on
# marvel-simulator, so it needs no model login. ThreeDoors is a directory the
# recording makes in scratch and works from; nothing is fetched. It stops
# before starting anything if a MARVEL_ variable is set, and uses a fresh HOME
# and tmux directory, so it cannot reach another daemon.
#
# The plain-text transcript, docs/media/m3.txt, is written by
# scripts/m3-transcript.sh, which runs the same marvel and tmux commands in the
# same order. cmd/marvel/m3_tape_test.go fails if the two differ.

Output out/m3.mp4
Output out/m3.gif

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
# Setup, not shown: the guard, a scratch HOME and tmux directory, the ThreeDoors
# fixture, the daemon and one simulator session.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' PATH="$PWD/bin:$PATH" HOME="$(mktemp -d /tmp/m3h.XXXXXX)" TMUX_TMPDIR="$(mktemp -d /tmp/m3t.XXXXXX)"` Enter
Type `mkdir -p "$HOME/ThreeDoors" && cd "$HOME/ThreeDoors"` Enter
Type `srv=$(marvel config tmux-server)` Enter
Type `marvel daemon >/dev/null 2>&1 &` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

# Beat 1: launch one agent.
Type "marvel run marvel-simulator" Enter
Sleep 5s

# Beat 2: find its name. The key is the workspace and that name.
Type "marvel get sessions --columns name" Enter
Sleep 3s
Hide
Type `key=default/$(marvel get sessions --columns name | awk '/^run-/ {print $1; exit}')` Enter
Type `pane=%$(marvel get sessions --columns name,desk | awk '/^run-/ {print $2; exit}')` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 3: read the pane.
Type "marvel capture $key" Enter
Sleep 4s

# Beat 4: type into it.
Type `marvel inject $key "note to self, ThreeDoors is a scratch fixture" --enter` Enter
Sleep 4s

# Beat 5: read the pane again. The typed line is in it.
Type "marvel capture $key" Enter
Sleep 4s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 6: the same pane through tmux, then a line typed with send-keys.
Type "tmux -L $srv capture-pane -p -t $pane" Enter
Sleep 4s
Type `tmux -L $srv send-keys -t $pane -l "typed straight into the pane"` Enter
Sleep 2s
Type "tmux -L $srv capture-pane -p -t $pane" Enter
Sleep 5s

# Teardown, not shown.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
