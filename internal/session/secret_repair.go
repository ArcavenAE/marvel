package session

// SecretRepairTotals is the count of secret files this manager has restored
// since it started, by the cause that needed the repair. Stub for the S3 red
// tests: nothing counts yet.
func (m *Manager) SecretRepairTotals() map[string]int { return nil }
