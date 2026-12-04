package usageread

import "math"

// AccountPercent returns the percentage to send and whether it is a reading.
// NaN, infinity and negatives are not. A figure above 100 is a limit reached
// and not a scaling trap, and the daemon binds at 100 or more, so it is sent
// as 100 and not lost (marvel#551 review).
func AccountPercent(p float64) (float64, bool) {
	if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
		return 0, false
	}
	return math.Min(p, 100), true
}
