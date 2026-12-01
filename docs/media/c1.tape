# C1, agents that ask instead of stalling, recorded with VHS
# (https://github.com/charmbracelet/vhs). Run it from the repository root, on
# linux amd64, inside a scratch container or VM:
#   vhs docs/media/c1.tape
# It fetches the pinned director-mcp shim, nats-server and the nats CLI with
# scripts/c1-setup.sh, starts a scratch NATS bus on localhost with
# director-tape-bus, and runs the shim for two identities, alice and bob. It
# stops before starting anything if a MARVEL_, DIRECTOR_ or NATS_ variable is
# set, and uses a fresh HOME and bus directory, so it cannot reach a live bus.
# It starts no marvel daemon.
#
# The plain-text transcript, docs/media/c1.txt, is written by
# scripts/c1-transcript.sh, which runs the same mcp commands in the same order.
# cmd/marvel/c1_tape_test.go fails if the two differ.

Output out/c1.mp4
Output out/c1.gif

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
# Setup, not shown: the guard, a scratch HOME and bus directory, the pinned tools,
# the scratch bus, and mcp, which launches the shim once for one identity, sends
# it one tool call, closes its stdin, and prints the reply text and the shim's
# exit status.
Hide
Type `if env | grep -qE '^(MARVEL|DIRECTOR|NATS)_'; then echo "unset every MARVEL_, DIRECTOR_ and NATS_ variable first"; exit 1; fi` Enter
Type `export PS1='$ ' HOME="$(mktemp -d /tmp/c1h.XXXXXX)" C1="$(mktemp -d /tmp/c1w.XXXXXX)"` Enter
Type `scripts/c1-setup.sh "$C1" || exit 1` Enter
Type `export PATH="$C1/bin:$PATH" DIRECTOR_TEAM=demo DIRECTOR_WORKSPACE=demo` Enter
Type `b=$(director-tape-bus start --dir "$C1/bus") || exit 1; export $b` Enter
Type `mcp() { local s; { echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"tape","version":"0"}}}'; echo '{"jsonrpc":"2.0","method":"notifications/initialized"}'; echo '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"'"$2"'","arguments":'"$3"'}}'; sleep 2; } | DIRECTOR_AGENT_ID=$1 director-mcp 2>/dev/null | sed -n '/"id":2/{s/.*"text":"//;s/"}\],.*$//;s/"}\]}}$//;s/\\n/\n/g;s/\\"/"/g;p;}'; s=${PIPESTATUS[1]}; echo "shim exit: $s"; }` Enter
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Sleep 500ms
Show

# Beat 1: alice asks, and bob is not there to hear it.
Type `mcp alice send_message '{"to":"agent://demo/bob","workspace":"demo","cold":true,"performative":"REQUEST","text":"Deploy to staging now, or wait for the freeze to lift?"}'` Enter
Sleep 6s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 2: bob starts, and his inbox already holds the question.
Type `mcp bob inbox_summary '{}'` Enter
Sleep 6s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 3: bob reads it.
Type `mcp bob wait_for_message '{"max":1}'` Enter
Sleep 6s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 4: bob answers.
Type `mcp bob send_message '{"to":"agent://demo/alice","workspace":"demo","cold":true,"performative":"INFORM","text":"Wait. The freeze lifts at 14:00."}'` Enter
Sleep 6s
Hide
Type "clear" Enter
Wait+Screen@2m /\A\$\n*\z/
Show

# Beat 5: alice reads the answer.
Type `mcp alice wait_for_message '{"max":1}'` Enter
Sleep 8s

# Teardown, not shown.
Hide
Type `director-tape-bus stop "$C1/bus"` Enter
Sleep 3s
