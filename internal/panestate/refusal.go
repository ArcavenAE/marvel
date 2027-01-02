package panestate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// The session-record follower's reading of one line of claude's transcript
// (docs/design/blocked-state.md section 4). It decodes the entry's time, each
// call's id and tool name, and each result's call id and failed mark. The one
// text it looks at is a failed result's, which is compared with the refusal
// sentence and dropped: nothing returned here holds it, apart from the
// category, which is kept only when it is letters and spaces.

// refusalSentence starts the text of a result claude's auto mode refused.
const refusalSentence = "Permission for this action was denied by the Claude Code auto mode classifier"

// plainMax bounds a category, a tool name and a call id that are kept.
const plainMax = 64

// NoCategory is the reason of a refusal whose category is absent or not plain.
const NoCategory = "none"

// RecordEntry is one entry's calls and results. Message is the key of the
// message they belong to, empty when the entry names none.
type RecordEntry struct {
	At      time.Time
	Message string
	Calls   []RecordCall
	Results []RecordResult
}

// RecordCall is a tool call. ID is the record's, in the form recordKey gives,
// to match its result: pass it through PlainName before it is shown. Tool is
// already plain.
type RecordCall struct{ ID, Tool string }

// RecordResult is a call's result. Category is set only on a refusal.
type RecordResult struct {
	CallID   string
	Refused  bool
	Category string
}

type recordBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// ReadRecordLine reads one line. ok is false for a line that does not decode,
// that holds no call and no result, or whose time is missing or unreadable.
func ReadRecordLine(line []byte) (RecordEntry, bool) {
	var raw struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			ID      string          `json:"id"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &raw); err != nil || (raw.Type != "assistant" && raw.Type != "user") {
		return RecordEntry{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, raw.Timestamp)
	if err != nil {
		return RecordEntry{}, false
	}
	// A content that is a plain string is a message, with no call or result.
	var blocks []recordBlock
	if err := json.Unmarshal(raw.Message.Content, &blocks); err != nil {
		return RecordEntry{}, false
	}
	out := RecordEntry{At: at, Message: recordKey(raw.Message.ID)}
	for _, b := range blocks {
		switch {
		case raw.Type == "assistant" && b.Type == "tool_use":
			out.Calls = append(out.Calls, RecordCall{ID: recordKey(b.ID), Tool: PlainName(b.Name)})
		case raw.Type == "user" && b.Type == "tool_result":
			res := RecordResult{CallID: recordKey(b.ToolUseID)}
			if b.IsError {
				res.Category, res.Refused = refusal(b.Content)
			}
			out.Results = append(out.Results, res)
		}
	}
	return out, len(out.Calls)+len(out.Results) > 0
}

// refusal reports whether a failed result's content is a refusal, and its
// category. The content is a string or a list of text blocks.
func refusal(content json.RawMessage) (category string, ok bool) {
	var text string
	if json.Unmarshal(content, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(content, &blocks) != nil || len(blocks) == 0 || blocks[0].Type != "text" {
			return "", false
		}
		text = blocks[0].Text
	}
	rest, ok := strings.CutPrefix(text, refusalSentence)
	if !ok {
		return "", false
	}
	_, rest, ok = strings.Cut(rest, "Reason:")
	if !ok {
		return NoCategory, true
	}
	rest, ok = strings.CutPrefix(strings.TrimLeft(rest, " "), "[")
	if !ok {
		return NoCategory, true
	}
	word, _, ok := strings.Cut(rest, "]")
	if !ok || word == "" || len(word) > plainMax || strings.ContainsFunc(word, func(r rune) bool {
		return r != ' ' && !asciiLetter(r)
	}) {
		return NoCategory, true
	}
	// A copy, so the kept word does not hold the whole text in memory.
	return strings.Clone(word), true
}

func asciiLetter(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }

// recordKey is an id in the form it is held in: as written when short, and its
// hash when long, so that no id of any length stays in memory. A hash is longer
// than PlainName takes, so it is never shown.
func recordKey(v string) string {
	if len(v) <= plainMax {
		return v
	}
	sum := sha256.Sum256([]byte(v))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PlainName is v when it can be a tool name or a call id: at most 64 bytes of
// letters, digits and "_.:-". A call to a tool that does not exist carries
// whatever a model wrote, so anything else is dropped.
func PlainName(v string) string {
	if len(v) > plainMax || strings.ContainsFunc(v, func(r rune) bool {
		return !asciiLetter(r) && (r < '0' || r > '9') && !strings.ContainsRune("_.:-", r)
	}) {
		return ""
	}
	return v
}
