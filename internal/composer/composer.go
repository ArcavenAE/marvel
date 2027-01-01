// Package composer reads what state a harness's input composer is in from a
// pane capture, so an inject can be checked by its effect and a clear is only
// ever sent where it is safe (aae-orc-dgb35, aae-orc-g88i1).
//
// The reading is deliberately a separate, pure step from the capture: a Reader
// sees one plain capture string and returns a State, so it is testable without
// tmux and a harness upgrade changes one reader.
package composer

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

// State is what a composer is showing.
type State string

const (
	// Empty is an idle composer holding no draft.
	Empty State = "empty"
	// HoldsText is an idle composer with a staged draft in it.
	HoldsText State = "holds_text"
	// MidTurn is a harness working on a turn. An empty composer does NOT mean
	// idle: while text streams the composer can read empty.
	MidTurn State = "mid_turn"
	// MenuUnsafe is a menu or prompt where Enter, a newline or a key does
	// something other than edit a draft (codex's update menu runs the vendor's
	// installer on one Enter, marvel#477).
	MenuUnsafe State = "menu_unsafe"
	// Shell is a shell prompt with no harness in the foreground.
	Shell State = "shell"
	// Unknown is anything a reader cannot place. It is never treated as safe.
	Unknown State = "unknown"
)

// Reader reads one harness's composer.
type Reader interface {
	// Name is the harness this reader is for.
	Name() string
	// Read places a plain pane capture in a State. A reader that cannot tell
	// returns Unknown, never a guess.
	Read(capture string) State
	// Escapes reports whether Read needs the capture taken with escape
	// sequences (tmux capture-pane -e): a reader that tells a placeholder from
	// typed text by its attributes does.
	Escapes() bool
	// Preflight reports whether every inject to this harness is preceded by a
	// capture and refused on MenuUnsafe: true where the harness has a state in
	// which a keystroke is dangerous.
	Preflight() bool
}

// ReaderFor returns the reader for a runtime (harness) name. A runtime without
// a contract yet gets a reader that reads Unknown and never clears; Unknown is
// never treated as safe by a caller.
func ReaderFor(runtime string) Reader {
	// The harness is the program, so a path or a wrapper directory does not hide
	// it: "/opt/homebrew/bin/codex" is codex.
	switch filepath.Base(strings.TrimSpace(runtime)) {
	case "codex":
		return codexReader{}
	case "claude":
		return claudeReader{}
	}
	return unknownReader{}
}

var shells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "fish": true,
	"ksh": true, "tcsh": true, "csh": true,
}

// ShellTarget reports whether a foreground command name is a shell, which
// means no harness is running in the pane.
func ShellTarget(name string) bool {
	return shells[strings.TrimPrefix(name, "-")]
}

type unknownReader struct{}

func (unknownReader) Name() string      { return "unknown" }
func (unknownReader) Read(string) State { return Unknown }
func (unknownReader) Escapes() bool     { return false }
func (unknownReader) Preflight() bool   { return false }

// menuLine is the start of a screen line up to its first letter or digit: the
// indent, the cursor mark, a border or a leading symbol.
const menuLine = `(?m)^[^\p{L}\p{N}\n]*`

// codexHazards match the lines of codex's startup "Update available" menu and
// of the installer it starts (measured on codex-cli 0.157.0, marvel#477). The
// menu's default option runs the vendor's curl | sh installer on one Enter, so
// a capture that matches one of these lines is refused. Of the numbered forms,
// the option patterns know "1. Update now" and "3. Skip until next version",
// and under the cursor "Update now" with any one digit and a dot; a menu
// numbered another way is matched only by its other lines.
//
// Each pattern matches a line of the menu or of the installer, not its words
// wherever they appear: an idle codex screen does not scroll, so refusing on a
// mention of "install.sh" or "Update now" left the seat unreachable. Any run of
// ASCII whitespace between words, a line break included, matches, since a narrow
// pane wraps the menu. Text that reproduces a menu line at the start of a screen
// line cannot be told from the menu and is refused.
var codexHazards = []*regexp.Regexp{
	// The header.
	regexp.MustCompile(menuLine + `Update\s+available[ \t]*(?:$|[·!:→\x{2014}\x{2013}-]|v?\d)`),
	// The first option: with its command, cut after its words, or under the cursor.
	regexp.MustCompile(menuLine + `(?:1\.\s*)?Update\s+now\s*\(`),
	regexp.MustCompile(menuLine + `1\.\s*Update\s+now[ \t]*$`),
	regexp.MustCompile(menuLine + `›[^\p{L}\p{N}\n]*(?:\d\.\s*)?Update\s+now\b`),
	// The last option, which is what shows when the top is cut off.
	regexp.MustCompile(menuLine + `(?:3\.\s*)?Skip\s+until\s+next\s+version[^\p{L}\p{N}\n]*$`),
	// The end of the option's command, which a narrow pane puts on its own line.
	regexp.MustCompile(`CODEX_NON_INTERACTIVE=1\s+sh\b`),
	// The installer's progress line.
	regexp.MustCompile(menuLine + `Updating\s+Codex[ \t]*(?:$|\.\.\.|…|via\b|(?:to\s+)?v?\d)`),
}

// codexReader reads codex. It recognizes the one state research has measured as
// dangerous; every other capture is Unknown until the codex composer states are
// grounded (aae-orc-g88i1). It has no clear key: C-c on an empty codex composer
// exits the harness.
type codexReader struct{}

func (codexReader) Name() string { return "codex" }

func (codexReader) Read(capture string) State {
	for _, h := range codexHazards {
		if h.MatchString(capture) {
			return MenuUnsafe
		}
	}
	return Unknown
}

func (codexReader) Escapes() bool   { return false }
func (codexReader) Preflight() bool { return true }

// Intent is what an inject meant to do, so its effect can be checked.
type Intent string

const (
	// Submit sends the draft: the composer should read empty afterwards, or the
	// harness should be mid-turn.
	Submit Intent = "submit"
	// Stage types text without sending it: the composer should hold it.
	Stage Intent = "stage"
)

// Confirms reports whether a composer state is the expected effect of an
// intent. Unknown, MenuUnsafe and Shell never confirm anything: a reading that
// cannot place the composer is not evidence that the inject landed.
func Confirms(i Intent, s State) bool {
	switch i {
	case Submit:
		return s == Empty || s == MidTurn
	case Stage:
		return s == HoldsText
	}
	return false
}

// CanClear says whether a clear may be sent to a composer a reader just read.
// clearKey is the harness's contract key (runtime.ComposerContract); harness
// names it in a refusal. It needs a key and a composer known to hold text. A
// composer that reads anything else, Unknown included, is refused: the key
// exits codex and opencode on an empty composer, arms exit on claude, and
// interrupts a running turn, so a misread must never reach it.
func CanClear(harness, clearKey string, s State) error {
	if clearKey == "" {
		return errors.New("no safe clear key is known for " + harness)
	}
	if s != HoldsText {
		return errors.New("the composer reads " + string(s) + ", not " + string(HoldsText))
	}
	return nil
}
