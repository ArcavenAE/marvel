package events

// Uncarried reports whether ev is vendor content marvel knows about and does
// not carry in the v1 vocabulary, and the name it is counted under.
func Uncarried(ev Event) (string, bool) {
	return "", false
}
