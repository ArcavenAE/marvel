package api

// FilePutRequest is the file.put RPC's wire shape, shared by the client that
// sends it and the daemon that consumes it (docs/design/marvel-cp.md, sections 2
// and 5). The file is one regular file, sent whole: Content is base64 on the
// wire, and the request as a whole stays under the daemon's request bound.
type FilePutRequest struct {
	// Workspace names the jail (section 3).
	Workspace string `json:"workspace"`
	// Path is relative to the jail.
	Path string `json:"path"`
	// Size is the size the sender declares. The daemon refuses a request whose
	// bytes differ from it.
	Size int64 `json:"size"`
	// SHA256 is the sender's digest of the bytes, in lower-case hex (I1).
	SHA256 string `json:"sha256"`
	// Replace lets the write take the place of an existing regular file (O2).
	// Without it an existing target is refused (O1).
	Replace bool `json:"replace,omitempty"`
	// Content is the file's bytes.
	Content []byte `json:"content"`
}

// FilePutResult is the daemon's answer to a file.put it placed. SHA256 is the
// receiver's own digest of the bytes it wrote, so the client can compare it
// end to end (I1).
type FilePutResult struct {
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	SHA256   string `json:"sha256"`
	Replaced bool   `json:"replaced,omitempty"`
	// OldSize and OldSHA256 describe the file a replace overwrote (O2).
	OldSize   int64  `json:"old_size,omitempty"`
	OldSHA256 string `json:"old_sha256,omitempty"`
}

// FileGetRequest is the file.get RPC's wire shape (docs/design/marvel-cp.md,
// sections 2 and 5): one regular file, named relative to the jail.
type FileGetRequest struct {
	// Workspace names the jail (section 3).
	Workspace string `json:"workspace"`
	// Path is relative to the jail.
	Path string `json:"path"`
}

// FileGetResult is the daemon's answer to a file.get. SHA256 is the digest of
// the bytes the daemon read from the opened file (I2), in lower-case hex, so
// the client can check it before it places the file. Content is base64 on the
// wire, and the whole reply stays under the client's reply bound (I3).
type FileGetResult struct {
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	SHA256  string `json:"sha256"`
	Content []byte `json:"content"`
}
