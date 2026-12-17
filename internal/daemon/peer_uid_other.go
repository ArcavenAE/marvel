//go:build !darwin && !linux

package daemon

// socketPeerUID has no peer credential to read on this platform, so every peer
// is unknown and sameUserLocal refuses.
func socketPeerUID(_ int) (uint32, bool) { return 0, false }
