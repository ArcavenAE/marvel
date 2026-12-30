package api

// rekeyShiftRequests moves requests an earlier version stored by role name, one
// per role, to the session key they are held under now, in Team.ShiftRequests
// and in a shift in flight's Shift.HandoffRequests. The role the old key named
// is kept on the request. The store runs it as it loads, so no reader, tick or
// verb, sees a role key.
func (t *Team) rekeyShiftRequests() {
	for _, m := range []map[string]ShiftRequest{t.ShiftRequests, t.Shift.HandoffRequests} {
		for key, req := range m {
			if key == req.Session {
				continue
			}
			if req.Role == "" {
				req.Role = key
			}
			delete(m, key)
			m[req.Session] = req
		}
	}
}
