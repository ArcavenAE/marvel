package api

// FileStat is the fingerprint of a secret file taken by lstat after it is
// written: enough to tell a replaced, truncated or copied-over file from the
// one the daemon wrote. ctime is the field a copy onto the live file cannot
// keep (docs/design/secret-file-lifecycle.md section 4). The zero value means
// no fingerprint was taken.
type FileStat struct {
	Dev     uint64
	Ino     uint64
	Size    int64
	Mode    uint32
	UID     uint32
	MtimeNs int64
	CtimeNs int64
}

// IsZero reports whether no fingerprint was taken.
func (s FileStat) IsZero() bool { return s == FileStat{} }
