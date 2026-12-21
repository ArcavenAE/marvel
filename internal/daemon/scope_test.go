package daemon

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/arcavenae/marvel/internal/daemonrpc"
	"github.com/arcavenae/marvel/internal/paths"
)

func TestParseScope(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    Scope
		wantErr bool
	}{
		{"", ScopeAdmin, false},
		{"admin", ScopeAdmin, false},
		{"credential-push", ScopeCredentialPush, false},
		{"Admin", "", true},
		{"push", "", true},
		{"root", "", true},
	}
	for _, tt := range tests {
		got, err := ParseScope(tt.in)
		if tt.wantErr {
			if err == nil {
				t.Errorf("ParseScope(%q): want error, got %q", tt.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseScope(%q): unexpected error %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseScope(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestScopeFromOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		options []string
		want    Scope
		wantErr bool
	}{
		{"none is admin", nil, ScopeAdmin, false},
		{"unrelated option is admin", []string{`environment="X=1"`}, ScopeAdmin, false},
		{"explicit admin", []string{`marvel-scope="admin"`}, ScopeAdmin, false},
		{"credential-push", []string{`marvel-scope="credential-push"`}, ScopeCredentialPush, false},
		{"credential-push beside another", []string{`marvel-scope="credential-push"`, `environment="X=1"`}, ScopeCredentialPush, false},
		{"malformed fails closed", []string{`marvel-scope="root"`}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := scopeFromOptions(tt.options)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMethodAllowedForScope(t *testing.T) {
	t.Parallel()
	tests := []struct {
		scope  Scope
		method string
		want   bool
	}{
		{ScopeAdmin, "apply", true},
		{ScopeAdmin, "delete", true},
		{ScopeAdmin, "inject", true},
		{ScopeAdmin, "credential.put", true},
		{ScopeCredentialPush, "credential.put", true},
		{ScopeCredentialPush, "credential.list", true},
		{ScopeCredentialPush, "credential.delete", true},
		{ScopeCredentialPush, "credential.get", false}, // reveal is never a pushing key's reach
		{ScopeCredentialPush, "apply", false},
		{ScopeCredentialPush, "inject", false},
		{ScopeCredentialPush, "logs", false},
		{Scope(""), "credential.put", false}, // unknown scope permits nothing
		{Scope("root"), "logs", false},
	}
	for _, tt := range tests {
		if got := methodAllowedForScope(tt.method, tt.scope); got != tt.want {
			t.Errorf("methodAllowedForScope(%q, %q) = %v, want %v", tt.method, tt.scope, got, tt.want)
		}
	}
}

// testPubKeyLine returns a fresh ed25519 public key in authorized_keys form.
func testPubKeyLine(t *testing.T) []byte {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("wrap key: %v", err)
	}
	return ssh.MarshalAuthorizedKey(sshPub)
}

func TestLoadAuthorizedKeysScope(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	k1 := strings.TrimSpace(string(testPubKeyLine(t))) // unscoped: admin
	k2 := strings.TrimSpace(string(testPubKeyLine(t))) // credential-push
	k3 := strings.TrimSpace(string(testPubKeyLine(t))) // malformed scope: skipped
	content := k1 + "\n" +
		`marvel-scope="credential-push" ` + k2 + "\n" +
		`marvel-scope="root" ` + k3 + "\n"
	if err := os.WriteFile(filepath.Join(dir, "authorized_keys"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	entries, err := loadAuthorizedKeys(paths.WithHome(dir))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2 (the malformed-scope key must be skipped)", len(entries))
	}
	if entries[0].scope != ScopeAdmin {
		t.Errorf("first key scope = %q, want admin (no option)", entries[0].scope)
	}
	if entries[1].scope != ScopeCredentialPush {
		t.Errorf("second key scope = %q, want credential-push", entries[1].scope)
	}
}

func TestAddAndListAuthorizedKeyScope(t *testing.T) {
	// Not parallel: overrides HOME so paths.Default resolves into a temp dir.
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	if err := AddAuthorizedKey(testPubKeyLine(t), "operator", ScopeCredentialPush); err != nil {
		t.Fatalf("add: %v", err)
	}

	authed, err := ListAuthorizedKeys()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(authed) != 1 {
		t.Fatalf("got %d authorized keys, want 1", len(authed))
	}
	if authed[0].Scope != string(ScopeCredentialPush) {
		t.Errorf("listed scope = %q, want credential-push", authed[0].Scope)
	}

	// The on-disk line must carry the scope back through the auth loader too.
	entries, err := loadAuthorizedKeys(paths.WithHome(filepath.Join(dir, ".marvel")))
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(entries) != 1 || entries[0].scope != ScopeCredentialPush {
		t.Fatalf("reloaded entries = %+v, want one credential-push key", entries)
	}
}

func TestDispatchAsScopeEnforcement(t *testing.T) {
	d := newHandlerDaemon(t)

	const refusal = "is not permitted for a"

	// A credential-push key cannot reach an admin method.
	resp := d.dispatchAs(daemonrpc.Request{Method: "logs"}, caller{scope: ScopeCredentialPush, fingerprint: "SHA256:test"})
	if !strings.Contains(resp.Error, refusal) {
		t.Errorf("credential-push on logs: error = %q, want a scope refusal", resp.Error)
	}

	// An admin key (and the local socket) reaches it.
	resp = d.dispatchAs(daemonrpc.Request{Method: "logs"}, localCaller())
	if strings.Contains(resp.Error, refusal) {
		t.Errorf("admin on logs: unexpected scope refusal %q", resp.Error)
	}

	// A credential-push method passes the scope gate and reaches its handler
	// (gdum6 landed the credential.* handlers). With no params it fails as a
	// bad request, never as a scope refusal and no longer as an unknown method.
	resp = d.dispatchAs(daemonrpc.Request{Method: "credential.put"}, caller{scope: ScopeCredentialPush, fingerprint: "SHA256:test"})
	if strings.Contains(resp.Error, refusal) {
		t.Errorf("credential-push on credential.put: unexpected scope refusal %q", resp.Error)
	}
	if strings.Contains(resp.Error, "unknown method") {
		t.Errorf("credential.put reached no handler: %q", resp.Error)
	}
	if resp.Error == "" {
		t.Errorf("credential.put with no params: want a bad-request error, got success")
	}

	// An empty or unrecognized scope permits nothing.
	resp = d.dispatchAs(daemonrpc.Request{Method: "logs"}, caller{scope: Scope(""), fingerprint: "SHA256:test"})
	if !strings.Contains(resp.Error, refusal) {
		t.Errorf("empty scope on logs: error = %q, want a scope refusal", resp.Error)
	}
}

// Every spelling of the scope option either narrows the key to what it says or
// drops the line. None of them reads as admin (A4).
func TestLoadAuthorizedKeysScopeOptionForms(t *testing.T) {
	t.Parallel()
	const skipped = Scope("")
	for name, tc := range map[string]struct {
		options string
		want    Scope
	}{
		"no option":                {"", ScopeAdmin},
		"quoted":                   {`marvel-scope="file" `, ScopeFile},
		"unquoted":                 {`marvel-scope=file `, ScopeFile},
		"beside another option":    {`restrict,marvel-scope="file" `, skipped},
		"name capitalized":         {`Marvel-Scope="file" `, ScopeFile},
		"name upper case":          {`MARVEL-SCOPE="credential-push" `, ScopeCredentialPush},
		"value in another case":    {`marvel-scope="File" `, skipped},
		"empty quoted value":       {`marvel-scope="" `, skipped},
		"empty value":              {`marvel-scope= `, skipped},
		"empty, name capitalized":  {`Marvel-Scope="" `, skipped},
		"bare name":                {`marvel-scope `, skipped},
		"bare name, capitalized":   {`Marvel-Scope `, skipped},
		"repeated, narrow first":   {`marvel-scope="file",marvel-scope="admin" `, skipped},
		"repeated, admin first":    {`marvel-scope="admin",marvel-scope="file" `, skipped},
		"repeated in another case": {`marvel-scope="admin",Marvel-Scope="file" `, skipped},
		"quotes after the name":    {`marvel-scope""="file" `, skipped},
		"quotes before the name":   {`""marvel-scope="file" `, skipped},
		"name in quotes":           {`"marvel-scope"="file" `, skipped},
		"quotes inside the name":   {`marvel""-scope="file" `, skipped},
		"quoted name, other case":  {`Marvel-Scope""="file" `, skipped},
		"quoted bare name":         {`marvel-scope"" `, skipped},
		"quoted repeat":            {`marvel-scope="file",marvel-scope""="admin" `, skipped},
		"whole option quoted":      {`"marvel-scope=file" `, skipped},
		"whole quoted, not first":  {`restrict,"marvel-scope=file" `, skipped},
		"whole quoted with value":  {`"marvel-scope=\"file\"" `, skipped},
		"name in single quotes":    {`'marvel-scope'="file" `, skipped},
		"single quoted option":     {`'marvel-scope=file' `, skipped},
		"single quote after name":  {`marvel-scope'="file" `, skipped},
		"escaped quotes in name":   {`marvel-scope\"\"="file" `, skipped},
		"backslash in name":        {`marvel\-scope="file" `, skipped},
		"colon for equals":         {`marvel-scope:"file" `, skipped},
		"misspelled name":          {`marvl-scope="file" `, skipped},
		"unlisted beside scope":    {`no-such-option,marvel-scope="file" `, skipped},
		"options beside scope":     {`restrict,command="true",marvel-scope="file" `, skipped},
		"every OpenSSH option": {`agent-forwarding,cert-authority,command="echo a,b",environment="A=b",` +
			`expiry-time="20990101",from="10.0.0.0/8",no-agent-forwarding,no-port-forwarding,no-pty,` +
			`no-user-rc,no-X11-forwarding,permitlisten="8080",permitopen="host:80",port-forwarding,` +
			`principals="a",pty,no-touch-required,verify-required,restrict,tunnel="0",user-rc,X11-forwarding `, skipped},
		"restrict alone":    {`restrict `, skipped},
		"from alone":        {`from="10.0.0.1" `, skipped},
		"expiry-time alone": {`expiry-time="20300101" `, skipped},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			line := tc.options + string(testPubKeyLine(t))
			if err := os.WriteFile(filepath.Join(dir, "authorized_keys"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			entries, err := loadAuthorizedKeys(paths.WithHome(dir))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			got := skipped
			if len(entries) == 1 {
				got = entries[0].scope
			}
			if got != tc.want {
				t.Errorf("a line with options %q loads as scope %q, want %q (empty means skipped)", tc.options, got, tc.want)
			}
		})
	}
}

// A refused option is named in the error, so the operator can find it on the
// line. Only the name is given, not the value.
func TestScopeFromOptionsNamesTheRefusedOption(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"restrict", `from="10.0.0.1"`, "marvl-scope"} {
		name, _, _ := strings.Cut(option, "=")
		_, err := scopeFromOptions([]string{option, `marvel-scope="file"`})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
			t.Errorf("scopeFromOptions with option %q: err = %v, want an error naming %q", option, err, name)
		}
		if err != nil && strings.Contains(err.Error(), "10.0.0.1") {
			t.Errorf("scopeFromOptions with option %q: err = %v, want no option value in it", option, err)
		}
	}
}
