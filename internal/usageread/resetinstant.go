package usageread

import (
	"encoding/json"
	"time"
)

// ResetInstant parses a reset instant from either shape the SAME claude
// binary emits, because 2.1.226 uses two and they disagree:
//
//	statusline payload   resets_at is an INTEGER unix epoch
//	                     (Math.round(Number(header)))
//	get_usage response   resets_at is an ISO 8601 STRING
//	                     (new Date(x*1000).toISOString())
//
// The level field diverges the same way and worse: the statusline calls
// it used_percentage and pre-scales it (utilization*100, from a header
// carrying a 0-to-1 fraction), while get_usage calls it utilization and
// documents it as already 0-100. A consumer that reads one channel's
// documentation and parses the other gets a type error on the instant
// and a 100x error on the level. Hence both shapes here, and the range
// check in formatRateLimits for the other half of the trap.
//
// UnmarshalJSON never returns an error, which is the load-bearing part.
// This type sits inside the same struct as the context figure, so a
// strict parse would let an unfamiliar reset-instant shape fail the
// WHOLE payload and take the CTX% feed down with it. An unreadable
// instant is recorded as absent instead, exactly as an unresolved window
// reports absence rather than a guess.
type ResetInstant struct {
	Time  time.Time
	Valid bool
}

// UnmarshalJSON parses either shape. Its always-nil error is the point, not an oversight: json.Unmarshaler
// fixes this signature, and returning a real error here would reintroduce
// the whole-payload failure the type exists to prevent.
//
//nolint:unparam // json.Unmarshaler mandates the error return; never non-nil by design
func (r *ResetInstant) UnmarshalJSON(b []byte) error {
	// null must be checked before the number, not after: unmarshalling
	// null into a float64 succeeds and leaves it zero, so the fallthrough
	// would silently report 1970 as a valid reset instant. The get_usage
	// schema declares every window nullable, so this is a shape the
	// harness family really emits rather than a hypothetical.
	if string(b) == "null" {
		return nil
	}
	var epoch float64
	if err := json.Unmarshal(b, &epoch); err == nil {
		r.Time = time.Unix(int64(epoch), 0).UTC()
		r.Valid = true
		return nil
	}
	var iso string
	if err := json.Unmarshal(b, &iso); err == nil {
		if t, err := time.Parse(time.RFC3339, iso); err == nil {
			r.Time = t.UTC()
			r.Valid = true
		}
	}
	return nil
}
