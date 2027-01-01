package events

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
// damaged line and a subtype with a similar name do not.
func Uncarried(ev Event) (string, bool) {
	d, ok := ev.Data.(ErrorData)
	if !ok || ev.Event != KindError || d.Kind != ErrKindUnmapped {
		return "", false
	}
	name, ok := uncarried[d.Message]
	return name, ok
}
