# mismatch: a backend that does not match what was declared, on a stand-in for claude. Recorded with VHS (https://github.com/charmbracelet/vhs)
# for the front door pages of docs.darkatelier.org. Run from the repository root,
# inside a scratch container or VM, after `just build`:
#   vhs docs/media/mismatch.tape
# No model login and no model call. It stops before starting anything if a
# MARVEL_ variable is set, and uses a fresh HOME and tmux directory. The terminal
# is about 100 columns by 30 rows, so it stays readable on a phone.

Output out/mismatch.mp4
Output out/mismatch.gif

Set Shell bash
Set Width 880
Set Height 600
Set FontSize 14
Set TypingSpeed 35ms
Set Padding 16
Set WindowBar Colorful

# In a terminal the list has lines above it, and one names the computer. The
# typed "| cat" leaves them out, in view; no output is edited.
# Setup, not shown: the guard, a scratch HOME and the daemon. tmux's own status
# bar shows the computer's name, so its right side is set empty.
Hide
Type `if env | grep -q '^MARVEL_'; then echo "unset every MARVEL_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' R="$PWD" PATH="$PWD/bin:$PATH" HOME="$(mktemp -d /tmp/osh.XXXXXX)" TMUX_TMPDIR="$(mktemp -d /tmp/ost.XXXXXX)"` Enter
Type `printf 'set -g status-right ""\n' > "$HOME/.tmux.conf"; cd "$HOME"` Enter
Type `export PATH="$R/docs/media/mismatch-bin:$PATH"; cp "$R/docs/media/mismatch.toml" mismatch.toml` Enter
Type `marvel daemon >marvel.log 2>&1 &` Enter
Type `ok=0; for i in $(seq 100); do if marvel reap >/dev/null 2>&1; then ok=1; break; fi; sleep 0.3; done; [[ $ok = 1 ]] || { echo "daemon never answered"; exit 1; }` Enter
Type "marvel work mismatch.toml >/dev/null" Enter
Sleep 5s
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

Type "marvel get sessions --columns name,state,health,backend | cat" Enter
Sleep 4s
Type "marvel backend verify" Enter
Sleep 6s

# Teardown, not shown.
Hide
Type "marvel stop --teardown" Enter
Sleep 4s
