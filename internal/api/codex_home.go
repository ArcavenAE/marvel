package api

// CodexHome returns the codex home marvel recorded for the seat with this full
// session key and this login directory.
func (s *Store) CodexHome(session, login string) (path string, ok bool) { return "", false }
