package api

// FailWritesForTest makes each later store write ask fn first and fail with its
// error; nil restores them. Only tests call it: it lets a test outside this
// package see what a caller does when a write to a real store fails.
func (s *Store) FailWritesForTest(fn func() error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failWrite = fn
}
