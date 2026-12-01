package session

// SweepSecretFiles is the start-up sweep of the secrets directory (I-872 S7).
// This is a declaration only; the sweep is not written yet.
func (m *Manager) SweepSecretFiles() int { return 0 }

// releaseSweepLock gives up the sweep lock a manager holds for its life. Tests
// call it; the daemon never does. Declaration only.
func (m *Manager) releaseSweepLock() {}
