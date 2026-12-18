package daemon

import (
	"errors"
	"strings"
	"testing"
)

// The cp path rules (marvel-cp design, sections 3 and 8). Every case here is a
// string check: nothing touches the file system.

func refusalOf(t *testing.T, rel string) *cpRefusal {
	t.Helper()
	err := checkCPName(rel)
	if err == nil {
		return nil
	}
	var r *cpRefusal
	if !errors.As(err, &r) {
		t.Fatalf("checkCPName(%q) = %v, want a *cpRefusal", rel, err)
	}
	return r
}

func wantRefused(t *testing.T, rule string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		r := refusalOf(t, p)
		if r == nil {
			t.Errorf("checkCPName(%q) passed, want rule %s", p, rule)
			continue
		}
		if r.Rule != rule {
			t.Errorf("checkCPName(%q) refused by %s (%s), want %s", p, r.Rule, r.Detail, rule)
		}
	}
}

func wantAllowed(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if r := refusalOf(t, p); r != nil {
			t.Errorf("checkCPName(%q) refused by %s (%s), want it allowed", p, r.Rule, r.Detail)
		}
	}
}

func TestCPNameC1RelativeOnly(t *testing.T) {
	wantRefused(t, "C1", "", "/", "/etc/passwd", `\share\x`, "C:", "C:x", "c:/x", "z:\\x")
	wantAllowed(t, "a", "a/b.txt", "-lead", "-rf/x")
}

func TestCPNameC2ComponentsAndLengths(t *testing.T) {
	wantRefused(t, "C2",
		"..", ".", "a/..", "a/../b", "../a", "a/./b", "./a",
		"a//b", "a/", "a/b/", "a\x00b",
		strings.Repeat("x", 256), "d/"+strings.Repeat("x", 256),
		strings.Repeat("a/", 512)+"a")
	wantAllowed(t, strings.Repeat("x", 255), "d/"+strings.Repeat("x", 255),
		strings.Repeat("a/", 511)+"aa", "..a", "a..", "a.b", "...")
	if got := len(strings.Repeat("a/", 511) + "aa"); got != 1024 {
		t.Fatalf("test path is %d bytes, want 1024", got)
	}
}

// C3 is a fixed set, so the refusal does not move with the Unicode tables of
// the Go release that built marvel: Cc, the bidi and isolate controls, U+200B,
// U+2028, U+2029, U+FEFF,
// surrogates and noncharacters. Anything else passes, including the joiners
// that scripts and emoji need and code points the tables do not assign.
func TestCPNameC3PrintableUTF8(t *testing.T) {
	wantRefused(t, "C3",
		"a\xffb", "a\x01b", "a\nb", "a\tb", "a\rb", "a\x7fb", "a\u0085b", "a\x1fb",
		"a\u200eb", "a\u200fb", "a\u202ab", "a\u202bb", "a\u202cb", "a\u202db", "a\u202eb",
		"a\u2066b", "a\u2067b", "a\u2068b", "a\u2069b",
		"a\u200bb", "a\u2028b", "a\u2029b",
		"\ufeffa", "a\ufeffb",
		"a\xed\xa0\x80b", "a\xed\xbf\xbfb",
		"a\ufdd0b", "a\ufdefb", "a\ufffeb", "a\uffffb", "a\U0001fffeb", "a\U0001ffffb", "a\U0010fffeb", "a\U0010ffffb",
		"\xc0\xaf")
	wantAllowed(t, "café", "日本語.txt", "a b", "-x", "über/straße.md",
		"a\u200cb", "a\u200db", "\u0645\u200c\u06cc", "\U0001f468\u200d\U0001f469",
		"a\u0378b", "a\U000e0080b", "a\ufdcfb", "a\ufdf0b", "a\uf8ffb", "a\U000f0000b")
}

// The bidi override that makes "evil\u202egpj.txt" read as "evilt.txtjpg" is
// refused, and the zero width non-joiner a Persian word needs is not.
func TestCPNameC3RefusesRLOAndAcceptsZWNJ(t *testing.T) {
	wantRefused(t, "C3", "invoice\u202egpj.exe")
	wantAllowed(t, "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645.txt")
}

func TestCPNameC11ReservedDirectory(t *testing.T) {
	wantRefused(t, "C11", ".marvel-cp-tmp", ".marvel-cp-tmp/x", ".MARVEL-CP-TMP/x", ".Marvel-Cp-Tmp")
	// Only the first component is reserved: the jail's own reserved directory is
	// the one at its root.
	wantAllowed(t, "x/.marvel-cp-tmp", "a/.marvel-cp-tmp/b", ".marvel-cp-tmpx", "x.marvel-cp-tmp")
}

// K1 is a fixed list, checked against every component, so a credential file is
// refused as the final name and as any parent, and whatever case it is spelled
// in, since the default macOS volume ignores case. The same check serves
// file.put and file.get; each method's own tests (P4, P5) cover the direction.
func TestCPNameK1RefusesCredentialNamesAtEveryComponent(t *testing.T) {
	wantRefused(t, "K1",
		"auth.json", "AUTH.JSON", "a/b/auth.json", "auth.json/x",
		"key.pem", "KEY.PEM", "d/cert.pem", "x.pem/y",
		"id_ed25519", "id_rsa", "id_", ".ssh/id_ed25519", ".ssh/id_ed25519/inner", "ID_RSA",
		"id_ed25519.pub.old", "id_ed25519.pub2",
		".env", "d/.env", ".ENV", ".env/x",
		"my-credentials.json", "credentials", "Credentials.txt", "secrets/credentials/x", "x/aws-credentials-old/y",
		"vault.kdbx", "VAULT.KDBX", "d/x.kdbx/y")
	// The list is the design's and no wider: a public key and an ordinary name
	// pass.
	wantAllowed(t, "id_ed25519.pub", "id_rsa.pub", ".ssh/id_ed25519.pub", "ID_RSA.PUB",
		"notes.txt", "pem", "kdbx", "env", "identity", "mid_x", "idx_a", "author.json", "auth.jsonl", "report.pemx")
}

func TestCPNameK1RefusalPointsToTheCredentialPlane(t *testing.T) {
	r := refusalOf(t, "secrets/credentials/x")
	if r == nil || r.Rule != "K1" {
		t.Fatalf("want a K1 refusal, got %+v", r)
	}
	if !strings.Contains(r.Error(), "marvel credential") {
		t.Errorf("K1 refusal %q does not point to marvel credential (K2)", r.Error())
	}
}

// A refusal names the rule and the check, never the path a caller chose: it is
// audited and sent on the wire, and events leave the host.
func TestCPNameRefusalCarriesNoPathText(t *testing.T) {
	for _, p := range []string{
		"/zz-marker-one", "a/../zz-marker-two", "zz-marker-three\x01", "zz-marker-four\xff",
		".marvel-cp-tmp/zz-marker-five", "zz-marker-six/auth.json", "zz-marker-seven/id_rsa",
		"zz-marker-eight//x", "C:zz-marker-nine", "zz-marker-ten-credentials/x", "a/zz-marker-eleven.pem",
	} {
		r := refusalOf(t, p)
		if r == nil {
			t.Errorf("checkCPName(%q) passed", p)
			continue
		}
		if strings.Contains(r.Error(), "zz-marker") {
			t.Errorf("refusal %q repeats the path %q", r.Error(), p)
		}
		if r.Rule == "" || r.Detail == "" {
			t.Errorf("refusal %+v for %q has an empty rule or detail", r, p)
		}
	}
}

// The order is the design's: the string shape first, the reserved name next,
// the credential list last, so a refusal names the earliest rule that applies.
func TestCPNameRulesApplyInOrder(t *testing.T) {
	wantRefused(t, "C1", "/.marvel-cp-tmp", "/auth.json")
	wantRefused(t, "C2", "a//auth.json", "../auth.json")
	wantRefused(t, "C3", "auth.json\x01")
	wantRefused(t, "C11", ".marvel-cp-tmp/auth.json")
}

// Noncharacters are refused in every plane, not only the three the first tests
// pinned: U+FDD0 to U+FDEF, and U+xFFFE and U+xFFFF for x = 0 to 16. The code
// point just before each pair is a character and passes.
func TestCPNameC3NoncharactersInEveryPlane(t *testing.T) {
	for plane := rune(0); plane <= 16; plane++ {
		base := plane << 16
		for _, nc := range []rune{base | 0xfffe, base | 0xffff} {
			wantRefused(t, "C3", "a"+string(nc)+"b")
		}
		wantAllowed(t, "a"+string(base|0xfffd)+"b")
	}
	for r := rune(0xfdd0); r <= 0xfdef; r++ {
		wantRefused(t, "C3", "a"+string(r)+"b")
	}
}

// The neighbours of the refused set pass: each sits next to a refused range,
// so a range written one code point too wide would refuse it.
func TestCPNameC3AllowsTheNeighboursOfTheRefusedSet(t *testing.T) {
	wantAllowed(t,
		"a\u202fb", // narrow no-break space, after U+202A to U+202E
		"a\u2065b", // unassigned, before U+2066 to U+2069
		"a\u206ab", // inhibit symmetric swapping, after U+2066 to U+2069
		"a\ufffdb", // replacement character, before U+FFFE
		"a\u200ab", // hair space, before U+200B
		"a\u200cb", // zero width non-joiner, after U+200B
		"a\u2027b", // hyphenation point, before U+2028
		"a\u2030b", // per mille sign, after U+202E and U+202F
		"a\ufefeb", // before U+FEFF
		"a\uff00b", // after U+FEFF
		"a\u00a0b", // no-break space, just past the control characters
	)
}
