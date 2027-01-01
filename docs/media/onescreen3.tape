# onescreen3: Down, Enter, inside the agent, Ctrl-B d, back at the list. Recorded with VHS (https://github.com/charmbracelet/vhs)
# for the front door pages of docs.darkatelier.org. Run from the repository root,
# inside a scratch container or VM, after `just build`:
#   vhs docs/media/onescreen3.tape
# No model login and no model call. It stops before starting anything if a
# MARVEL_ variable is set, and uses a fresh HOME and tmux directory. The terminal
# is about 100 columns by 30 rows, so it stays readable on a phone.

Output out/onescreen3.mp4
Output out/onescreen3.gif

Set Shell bash
Set Width 880
Set Height 600
Set FontSize 14
Set TypingSpeed 35ms
Set Padding 16
Set WindowBar Colorful

# Setup, not shown: the guard, a scratch HOME and the daemon. tmux's own status
# bar shows the computer's name, so its right side is set empty.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' R="$PWD" PATH="$PWD/bin:$PATH" HOME="$(mktemp -d /tmp/osh.XXXXXX)" TMUX_TMPDIR="$(mktemp -d /tmp/ost.XXXXXX)"` Enter
Type `printf 'set -g status-right ""\n' > "$HOME/.tmux.conf"; cd "$HOME"` Enter
# The lines above the list name the computer. The Tapes workflow crops them out
# of this render, and the page's caption will say so.
Type `cp "$R/docs/media/onescreen-demo.toml" marvel-demo.toml` Enter
Type `marvel daemon >marvel.log 2>&1 &` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type "marvel work marvel-demo.toml >/dev/null" Enter
Sleep 5s
# The wait lets the agents print enough lines to fill their screens.
Sleep 60s
Type "clear; marvel get sessions --columns name,state,health -w" Enter
# The crop is a fixed height, made for ten lines above the list. A longer header
# times out here and fails the render, so no uncropped name is kept.
Wait+Screen@30s /\A(?:[^\n]*\n){0,10}AGENT NAME/
Show

Sleep 3s
Down
Sleep 1s
Down
Sleep 2s
Enter
Sleep 5s
Ctrl+B
Type "d"
Sleep 4s

Hide
Type "q"
Sleep 1s

# Teardown, not shown.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
