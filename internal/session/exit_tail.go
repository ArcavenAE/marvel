package session

import (
	"regexp"
	"strings"
)

// An interactive pane that dies inside the early-exit window leaves its exit
// status and its last output for the reap pass (aae-orc-2t0sg, I-1074). The
// output goes onto the session.crashed event, so it is capped, and anything
// that reads as a credential is replaced before it is stored or logged.

const (
	// exitTailLines is how many of the last non-empty lines are kept.
	exitTailLines = 10
	// exitTailLineBytes caps one kept line.
	exitTailLineBytes = 200
	// exitTailBytes caps the whole tail after the lines are joined.
	exitTailBytes = 1024

	// exitTailHistory is how many lines of scrollback are read before the
	// tail is cut to its last lines.
	exitTailHistory = 200
	// exitTailScreenEnd reaches past the bottom of the visible area, which
	// tmux clamps to the last line.
	exitTailScreenEnd = 10000

	redacted = "[redacted]"
)

var (
	// A key or token prefix, as vendors print them.
	secretPrefixRE = regexp.MustCompile(`\b(?:sk|pk|rk|ghp|gho|ghu|ghs|github_pat|xox[abprs])[-_][A-Za-z0-9_-]{8,}`)
	// An Authorization or Bearer value, including a JWT after it.
	bearerRE = regexp.MustCompile(`(?i)\bbearer\s+\S+`)
	// A JWT standing alone.
	jwtRE = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]+)*`)
	// NAME=value or NAME: value where the name says it holds a secret. The
	// name stays and the value goes. A closing quote may sit between the name
	// and the colon, as in a JSON dump, and a value that opens with a quote
	// ends at the closing one, so the brace after it stays. A name that pairs
	// "tokens" with a counter word (tokens_used, max_tokens) is left alone by
	// secretName.
	secretAssignRE = regexp.MustCompile(`(?i)(([A-Za-z0-9_.-]*(?:token|secret|passw(?:or)?d|[_.-]pass\b|api[_-]?key|credential|private[_-]?key)[A-Za-z0-9_.-]*)"?\s*[=:]\s*)(?:"[^"]*"?|\S+)`)
	// A secret keyword other than "token", for a name that also holds "tokens".
	secretOtherRE = regexp.MustCompile(`(?i)secret|passw(?:or)?d|[_.-]pass\b|api[_-]?key|credential|private[_-]?key|token[^s]|token$`)
	// The password in the userinfo of a URL, scheme://user:password@host. The
	// user may be empty, and the password runs to the last "@" before
	// whitespace, so a "/" or an "@" inside it does not end it. The scheme, the
	// user and the host stay so the line still says what failed. The cost: a
	// URL with a port and a later "@" in the same word, http://host:8080/a@b,
	// reads as a password and loses "8080/a".
	urlUserinfoRE = regexp.MustCompile(`(\b[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]*:)\S+(@)`)
	// A flag that takes a secret after a space or an equals sign: --password x,
	// --token=x. A longer flag such as --token-file is not one.
	secretFlagRE = regexp.MustCompile(`(?i)(--(?:password|passwd|token|secret|api[-_]?key)(?:\s+|=))\S+`)
	// A long run of base64-like characters. Checked by mixedOpaque so that a
	// seat name or a file name made of lower-case words is left alone.
	opaqueRE = regexp.MustCompile(`[A-Za-z0-9+/_=-]{40,}`)
)

// mixedOpaque reports whether a long run has upper case, lower case and a
// digit, which a key does and a seat name, a path or a word list does not.
func mixedOpaque(s string) bool {
	var upper, lower, digit bool
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= '0' && r <= '9':
			digit = true
		}
	}
	return upper && lower && digit
}

// counterWords are the words that make a "tokens" name a counter: tokens_used,
// max_tokens, total_tokens, api_tokens_count.
var counterWords = map[string]bool{
	"used": true, "max": true, "total": true, "count": true, "limit": true,
	"remaining": true, "input": true, "output": true, "prompt": true, "completion": true,
}

// secretName reports whether a name matched by secretAssignRE holds a secret.
// A name with no "tokens" in it does. A name that holds "tokens" does not only
// when it pairs it with a counter word and holds no other secret keyword, so
// access_tokens and tokens_used_secret are scrubbed and tokens_used is not.
func secretName(name string) bool {
	lower := strings.ToLower(name)
	if !strings.Contains(lower, "tokens") {
		return true
	}
	rest := strings.ReplaceAll(lower, "tokens", "")
	if secretOtherRE.MatchString(rest) {
		return true
	}
	for _, w := range strings.FieldsFunc(rest, func(r rune) bool { return r == '_' || r == '.' || r == '-' }) {
		if counterWords[w] {
			return false
		}
	}
	return true
}

// scrubCredentials replaces what reads as a credential in one line.
func scrubCredentials(line string) string {
	line = bearerRE.ReplaceAllString(line, "Bearer "+redacted)
	line = urlUserinfoRE.ReplaceAllString(line, "${1}"+redacted+"${2}")
	line = secretFlagRE.ReplaceAllString(line, "${1}"+redacted)
	line = secretAssignRE.ReplaceAllStringFunc(line, func(m string) string {
		sub := secretAssignRE.FindStringSubmatch(m)
		if !secretName(sub[2]) {
			return m
		}
		return sub[1] + redacted
	})
	line = secretPrefixRE.ReplaceAllString(line, redacted)
	line = jwtRE.ReplaceAllString(line, redacted)
	return opaqueRE.ReplaceAllStringFunc(line, func(m string) string {
		if mixedOpaque(m) {
			return redacted
		}
		return m
	})
}

// paneJoinedRanger and paneRanger are the parts of the real driver that read
// scrollback. The session driver interface carries neither, and a fake that
// lacks both is read by its visible area.
type paneJoinedRanger interface {
	CapturePaneRangeJoined(paneID string, start, end int) (string, error)
}

type paneRanger interface {
	CapturePaneRange(paneID string, start, end int) (string, error)
}

// capturePaneTail reads a dead pane with its scrollback. tmux writes its own
// "Pane is dead" line over the visible area of a kept pane, so the visible
// area alone can miss the launcher's last words. The read joins lines the
// terminal wrapped, so a value wider than the pane reaches the scrub as one
// line and is not split into pieces that no name marks.
func capturePaneTail(d TmuxDriver, paneID string) (string, error) {
	if r, ok := d.(paneJoinedRanger); ok {
		return r.CapturePaneRangeJoined(paneID, -exitTailHistory, exitTailScreenEnd)
	}
	if r, ok := d.(paneRanger); ok {
		return r.CapturePaneRange(paneID, -exitTailHistory, exitTailScreenEnd)
	}
	return d.CapturePane(paneID)
}

// exitTail turns a captured pane into the capped, scrubbed tail an event
// carries: the last non-empty lines, each trimmed and capped, joined with
// " | ". An empty capture gives an empty tail.
func exitTail(capture string) string {
	var lines []string
	for _, l := range strings.Split(capture, "\n") {
		l = strings.TrimSpace(l)
		// tmux prints its own "Pane is dead" line into a kept pane; the
		// status it names is already on the record.
		if l != "" && !strings.HasPrefix(l, "Pane is dead") {
			lines = append(lines, l)
		}
	}
	if len(lines) > exitTailLines {
		lines = lines[len(lines)-exitTailLines:]
	}
	for i, l := range lines {
		l = scrubCredentials(l)
		if len(l) > exitTailLineBytes {
			l = l[:exitTailLineBytes]
		}
		lines[i] = l
	}
	out := strings.Join(lines, " | ")
	if len(out) > exitTailBytes {
		// Keep the end: the last line is the reason.
		out = out[len(out)-exitTailBytes:]
	}
	return strings.ToValidUTF8(out, "")
}
