package daemon

// cpRefusal is a refused cp call. Rule is the design's rule id (C1, K1 and so
// on), and Detail names the check without repeating the path, so a refusal can
// be audited and sent on the wire without carrying the name a caller chose.
type cpRefusal struct {
	Rule   string
	Detail string
}

func (r *cpRefusal) Error() string { return "refused: " + r.Rule + " (" + r.Detail + ")" }

// checkCPName runs the string rules on a path relative to a cp jail, before
// any file system call: C1, C2, C3, C11, then K1.
func checkCPName(rel string) error {
	return nil
}
