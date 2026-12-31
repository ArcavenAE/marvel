//go:build !unix

package session

// homePathRefusal has no owner or mode to read here.
func homePathRefusal(string, int) string { return "" }
