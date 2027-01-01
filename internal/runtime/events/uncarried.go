package events

import "encoding/json"

// uncarried is the list of vendor content marvel knows about and does not
// carry in the v1 vocabulary, keyed by the adapter's exact unmapped message,
// with the name it is counted under. A kind belongs here only when one event
// per occurrence would crowd out real events. Anything not listed is still
// reported as it arrived.
var uncarried = map[string]string{
	`unknown system subtype: "thinking_tokens"`:   "claude thinking_tokens",
	"assistant thinking block (no v1 event kind)": "claude thinking block",
	"codex reasoning item (no v1 event kind)":     "codex reasoning item",
	"opencode reasoning part (no v1 event kind)":  "opencode reasoning part",
}

// Uncarried reports whether ev is on that list, and its name. Only an
// unmapped error with exactly a listed message matches: a parse error over a
// damaged line and a subtype with a similar name do not. Nor does a listed
// kind whose line also carries an error, or whose line cannot be read, since
// counting it would hide what went wrong.
func Uncarried(ev Event) (string, bool) {
	d, ok := ev.Data.(ErrorData)
	if !ok || ev.Event != KindError || d.Kind != ErrKindUnmapped {
		return "", false
	}
	name, ok := uncarried[d.Message]
	if !ok {
		return "", false
	}
	var line map[string]any
	if json.Unmarshal(ev.Raw, &line) != nil || line == nil || carriesError(line) {
		return "", false
	}
	return name, true
}

// carriesError reports whether any part of a decoded vendor line says that
// something failed: a non-empty "error", a true "is_error", or a failed
// "status".
func carriesError(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			switch {
			case k == "error" && x != nil && x != false && x != "":
				return true
			case k == "is_error" && x == true:
				return true
			case k == "status" && (x == "failed" || x == "error"):
				return true
			case carriesError(x):
				return true
			}
		}
	case []any:
		for _, x := range t {
			if carriesError(x) {
				return true
			}
		}
	}
	return false
}
