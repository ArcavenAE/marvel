package daemon

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The cp string rules (docs/design/marvel-cp.md, sections 3 and 8). They run on
// a path relative to a jail before any file system call, and they are the same
// for file.put and file.get. They make no file system call themselves, so they
// say nothing about links, parents or the jail: that is the jail's work (C4 to
// C10).

const (
	// cpReservedDir is the jail's reserved directory for temporary files (C11).
	cpReservedDir = ".marvel-cp-tmp"
	// cpMaxComponent and cpMaxPath are the C2 limits, in bytes.
	cpMaxComponent = 255
	cpMaxPath      = 1024
)

// cpRefusal is a refused cp call. Rule is the design's rule id (C1, K1 and so
// on), and Detail names the check without repeating the path, so a refusal can
// be audited and sent on the wire without carrying the name a caller chose.
type cpRefusal struct {
	Rule   string
	Detail string
	// Check is a short word for which check failed, such as "owner" or "off". It
	// holds no policy text and no path, so the daemon log can carry it.
	Check string
}

func (r *cpRefusal) Error() string { return "refused: " + r.Rule + " (" + r.Detail + ")" }

func cpRefuse(rule, detail string) error { return &cpRefusal{Rule: rule, Detail: detail} }

func cpRefuseCheck(rule, check, detail string) *cpRefusal {
	return &cpRefusal{Rule: rule, Check: check, Detail: detail}
}

// checkCPName runs the string rules on a path relative to a cp jail: C1, C2,
// C3, C11, then K1, and returns a *cpRefusal for the first that applies.
func checkCPName(rel string) error {
	if err := checkCPRelative(rel); err != nil {
		return err
	}
	if err := checkCPComponents(rel); err != nil {
		return err
	}
	if err := checkCPPrintable(rel); err != nil {
		return err
	}
	parts := strings.Split(rel, "/")
	// C11 reserves the name at the jail's root only. The jail's default volume
	// ignores case, so ".MARVEL-CP-TMP" is the same directory and is refused too.
	if strings.EqualFold(parts[0], cpReservedDir) {
		return cpRefuse("C11", "the first component is the reserved directory")
	}
	if CPCredentialPath(rel) {
		return cpRefuse("K1", "credential file name; use marvel credential for key material")
	}
	return nil
}

// CPCredentialPath reports whether a component of a slash-separated path is one
// of K1's credential file names. The client asks it too, so that a digest of
// such a file is kept out of its output whatever the daemon answered.
func CPCredentialPath(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "/"), cpCredentialName)
}

// C1: relative only. A leading slash or backslash, a drive form such as "C:",
// and an empty path are refused.
func checkCPRelative(rel string) error {
	switch {
	case rel == "":
		return cpRefuse("C1", "the path is empty")
	case rel[0] == '/' || rel[0] == '\\':
		return cpRefuse("C1", "the path is not relative to the jail")
	case len(rel) >= 2 && rel[1] == ':' && cpASCIILetter(rel[0]):
		return cpRefuse("C1", "the path has a drive or volume form")
	}
	return nil
}

func cpASCIILetter(b byte) bool { return b|0x20 >= 'a' && b|0x20 <= 'z' }

// C2: no empty, "." or ".." component, no NUL, no component over 255 bytes, no
// path over 1024 bytes.
func checkCPComponents(rel string) error {
	if len(rel) > cpMaxPath {
		return cpRefuse("C2", "the path is over 1024 bytes")
	}
	if strings.IndexByte(rel, 0) >= 0 {
		return cpRefuse("C2", "the path has a NUL")
	}
	for _, c := range strings.Split(rel, "/") {
		switch {
		case c == "":
			return cpRefuse("C2", "the path has an empty component")
		case c == "." || c == "..":
			return cpRefuse("C2", "the path has a dot component")
		case len(c) > cpMaxComponent:
			return cpRefuse("C2", "a component is over 255 bytes")
		}
	}
	return nil
}

// C3: each component is valid UTF-8 with no character from a fixed refused set:
// the control characters (Cc), the zero width space U+200B, the line and
// paragraph separators U+2028 and U+2029, the bidi and isolate controls (U+200E, U+200F,
// U+202A to U+202E, U+2066 to U+2069), U+FEFF, surrogates and noncharacters.
// Everything else passes, including U+200C and U+200D, which scripts and emoji
// need, and code points the Unicode tables of the Go release that built marvel
// do not assign. The set is written out here, and not taken from
// unicode.IsGraphic, so a Go upgrade never moves the refusal. A leading "-" is
// allowed, since the name is never passed to a shell. A surrogate is not valid
// UTF-8, so the first check refuses it; the set names it as well.
func checkCPPrintable(rel string) error {
	if !utf8.ValidString(rel) {
		return cpRefuse("C3", "the path is not valid UTF-8")
	}
	for _, r := range rel {
		if cpRefusedRune(r) {
			return cpRefuse("C3", "the path has a control or non-printing character")
		}
	}
	return nil
}

func cpRefusedRune(r rune) bool {
	switch {
	case unicode.Is(unicode.Cc, r):
		return true
	case r == 0x200b, r == 0x2028, r == 0x2029:
		return true
	case r == 0x200e || r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0xfeff:
		return true
	case r >= 0xd800 && r <= 0xdfff:
		return true
	case r >= 0xfdd0 && r <= 0xfdef, r&0xfffe == 0xfffe && r <= 0x10ffff:
		return true
	}
	return false
}

// cpCredentialName is K1's fixed list of credential file names, matched on one
// component without regard to case: auth.json, *.pem, id_* without .pub, .env,
// *credentials*, *.kdbx. The owner cannot change it (V7).
func cpCredentialName(component string) bool {
	n := strings.ToLower(component)
	switch {
	case n == "auth.json", n == ".env":
		return true
	case strings.HasSuffix(n, ".pem"), strings.HasSuffix(n, ".kdbx"):
		return true
	case strings.HasPrefix(n, "id_") && !strings.HasSuffix(n, ".pub"):
		return true
	case strings.Contains(n, "credentials"):
		return true
	}
	return false
}
