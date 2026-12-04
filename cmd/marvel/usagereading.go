package main

import (
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// sourceControlRequest is the AccountWindow.Source of a window read from a
// get_usage control request (finding-marvel-s8ej, method b).
const sourceControlRequest = "control-request"

// usageProof is what one `claude auth status --json` run says about the login
// a reading was taken under: the exact config-home string the harness ran
// with, whether it was logged in, and a digest of the output.
type usageProof struct {
	Home     string
	LoggedIn bool
	Digest   string
}

// readingAnomaly is the account.reading-anomaly a refused reading raises: the
// reason and the two proofs. Slice 1 returns the value; emitting the event is
// a later slice.
type readingAnomaly struct {
	Reason       string
	ExpectedHome string
	Before       usageProof
	After        usageProof
}

func windowsFromUsage(raw []byte) ([]api.AccountWindow, error) { return nil, nil }

func checkUsageReading(raw []byte, expectedHome string, before, after usageProof) ([]api.AccountWindow, *readingAnomaly, error) {
	return nil, nil, nil
}

func resetsAgree(a, b time.Time) bool { return false }
