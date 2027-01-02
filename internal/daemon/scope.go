package daemon

import (
	"context"
	"fmt"
	"strings"
)

// Scope is the authority a marvel key carries on this daemon. Keys are scoped
// so a key enrolled on another operator's daemon holds only what a task needs.
// A key with no recorded scope is admin, which preserves the behavior from
// before scopes existed: every authorized key was full daemon admin
// (brief 9 S5, aae-orc-rlb8h).
type Scope string

const (
	// ScopeAdmin may call every daemon method. It is also the scope of the
	// local unix socket caller (the daemon owner) and of any authorized key
	// with no marvel-scope option.
	ScopeAdmin Scope = "admin"

	// ScopeCredentialPush may push, list, and delete credentials and nothing
	// else. It cannot read a credential value and cannot reach any other
	// method, so an operator enrolling on a second party's daemon holds only
	// the reach that bus-credential enrollment needs, not logs, inject, or
	// delete of arbitrary resources.
	ScopeCredentialPush Scope = "credential-push"

	// ScopeFile may call file.put and file.get and nothing else, so a key that
	// copies files cannot also run every other method (marvel-cp.md A4). The
	// scope only narrows: the owner's cp policy must allow the call too.
	ScopeFile Scope = "file"
)

// scopeOption is the authorized_keys option marvel writes to record a key's
// scope, for example `marvel-scope="credential-push"`. golang.org/x/crypto/ssh
// parses it into the options list and leaves the key and comment intact.
const scopeOption = "marvel-scope"

// ParseScope validates a scope string. An empty string is admin, since a key
// authorized before scopes existed carries no option.
func ParseScope(s string) (Scope, error) {
	switch Scope(s) {
	case "", ScopeAdmin:
		return ScopeAdmin, nil
	case ScopeCredentialPush:
		return ScopeCredentialPush, nil
	case ScopeFile:
		return ScopeFile, nil
	default:
		return "", fmt.Errorf("unknown scope %q (want admin, credential-push or file)", s)
	}
}

// The sets a credential-push key and a file key may call, and the set only the
// local socket may call, are columns of methodTable (methods.go):
// CredentialPush, FileKey and LocalOnly.

// methodAllowedForScope reports whether a caller with the given scope may call
// method. Admin may call anything; credential-push and file are each confined
// to their set; an unrecognized scope may call nothing.
func methodAllowedForScope(method string, scope Scope) bool {
	switch scope {
	case ScopeAdmin:
		return true
	case ScopeCredentialPush:
		return credentialPushMethods[method]
	case ScopeFile:
		return fileKeyMethods[method]
	default:
		return false
	}
}

// scopeFromOptions extracts the marvel-scope value from parsed authorized_keys
// options. A line with no options means admin, for keys from before scopes.
// marvel-scope is the only option marvel enforces, so any other one, a mistyped
// or quoted marvel-scope included, is an error rather than being ignored.
// Ignoring it would accept a restriction that is never applied, or read a
// narrowed key as admin. The name is matched without regard to case, as sshd
// matches option names. A line that gives marvel-scope no value, or gives it
// twice, is also an error.
func scopeFromOptions(options []string) (Scope, error) {
	scope, seen := ScopeAdmin, false
	for _, o := range options {
		name, v, _ := strings.Cut(o, "=")
		if !strings.EqualFold(name, scopeOption) {
			return "", fmt.Errorf("option %q is not enforced by marvel; only %s is allowed", name, scopeOption)
		}
		if seen {
			return "", fmt.Errorf("%s is given more than once", scopeOption)
		}
		seen = true
		v = strings.Trim(v, `"`)
		if v == "" {
			return "", fmt.Errorf("%s has no value", scopeOption)
		}
		s, err := ParseScope(v)
		if err != nil {
			return "", err
		}
		scope = s
	}
	return scope, nil
}

// caller identifies who is making a request, for authorization and for the
// audit fingerprint later handlers record. The local unix socket has an empty
// fingerprint and admin scope; an SSH caller carries the scope and fingerprint
// of the key that authenticated it.
type caller struct {
	scope       Scope
	fingerprint string
	// local is true only for the daemon's own unix socket. An SSH caller is
	// never local, even one holding an admin key. It gates the reveal path
	// (brief 9 S3): a credential value leaves the daemon only to the operator
	// at the local socket, never back out through the mrvl:// tunnel.
	local bool
	// peerUID and peerKnown are the uid of the process on the other end of the
	// unix socket, when it could be read. A tunnel caller has neither.
	peerUID   uint32
	peerKnown bool
	// peer is the process tree of a local caller, read at accept.
	peer peerTrace
	// seen is the class of the caller, set for a recorded method before its
	// handler runs.
	seen callerClass
	// ctx ends when the caller's connection does. Only a method that holds the
	// connection open (run.sandboxed) reads it; nil means no connection to watch.
	ctx context.Context
}

// localCaller is the implicit admin caller for the local unix socket.
func localCaller() caller { return caller{scope: ScopeAdmin, local: true} }

// localOnlyMethods may be called only from the local unix socket, never
// through the mrvl:// tunnel, whatever scope a tunnelled key carries. Keeping
// the set here, beside credentialPushMethods, keeps the authorization policy
// in one place. credential.reveal returns a secret value, so it is confined to
// the operator at the daemon's own socket (brief 9 S3).

// methodRequiresLocal reports whether method may be called only from the local
// unix socket.
func methodRequiresLocal(method string) bool {
	return localOnlyMethods[method]
}
