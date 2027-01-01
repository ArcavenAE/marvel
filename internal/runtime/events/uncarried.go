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

// goodStatuses are the "status" values on a listed kind's line that do not
// mean something went wrong. Any other value rings.
var goodStatuses = map[any]bool{nil: true, "": true, "completed": true, "in_progress": true}

// carriesError reports whether any part of a decoded vendor line may say that
// something failed: a non-empty "error" or "errors", a true "is_error", a
// non-zero "exit_code", a "type" of error, or a "status" not known to be good.
func carriesError(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			switch k {
			case "error", "errors":
				if !isEmpty(x) {
					return true
				}
			case "is_error":
				if x == true {
					return true
				}
			case "exit_code":
				if x != nil && x != float64(0) {
					return true
				}
			case "type":
				if x == "error" {
					return true
				}
			case "status":
				// An object or list is not comparable, and not known.
				switch x.(type) {
				case map[string]any, []any:
					return true
				}
				if !goodStatuses[x] {
					return true
				}
			}
			if carriesError(x) {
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

func isEmpty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case bool:
		return !t
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}
