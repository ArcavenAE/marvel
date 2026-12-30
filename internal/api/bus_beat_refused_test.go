package api

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// The final refused beat, one fixture per cause code, as the director shim
// writes it (ArcavenAE/director#837, head 8d95c644d088c7df522f4436f30e4bbc10deef27).
// Like the plain beat's fixture, each file is the whole request line as it
// crosses the socket. It parses strictly into the fields the shim sends and
// marshals back to the same bytes, so a rename, a reorder or a new key on either
// side fails a test. The director repo pins the credential-refused file's bytes
// against what its shim writes; the two copies are byte-equal.
func TestBusBeatRefusedRequestFixtures(t *testing.T) {
	for _, tc := range []struct {
		file  string
		cause string
	}{
		{"testdata/bus_beat_refused_request.json", BusBeatCauseRefused},
		{"testdata/bus_beat_repaired_request.json", BusBeatCauseRepaired},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			raw, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			if n := bytes.Count(raw, []byte("\n")); n != 1 || !bytes.HasSuffix(raw, []byte("}\n")) {
				t.Fatalf("fixture must be one line with one trailing newline, got %d newlines", n)
			}
			var req daemonrpc.Request
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				t.Fatalf("fixture does not parse as a daemon request: %v", err)
			}
			if req.Method != "bus.beat" {
				t.Fatalf("fixture method = %q, want bus.beat", req.Method)
			}
			var r BusBeatRequest
			pdec := json.NewDecoder(bytes.NewReader(req.Params))
			pdec.DisallowUnknownFields()
			if err := pdec.Decode(&r); err != nil {
				t.Fatalf("fixture params do not parse: %v", err)
			}
			want := BusBeatRequest{SessionKey: "fixture-session", SessionToken: "fixture-token", Source: BusBeatSourceDirectorShim, Refused: true, Cause: tc.cause}
			if r != want {
				t.Fatalf("fixture params parsed to %+v, want %+v", r, want)
			}
			if err := checkBusBeatCause(r); err != nil {
				t.Fatalf("the store refuses the fixture's own cause: %v", err)
			}
			params, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			back, err := json.Marshal(daemonrpc.Request{Method: "bus.beat", Params: params})
			if err != nil {
				t.Fatal(err)
			}
			if string(back)+"\n" != string(raw) {
				t.Errorf("fixture is not byte-equal to the marshalled request:\nfile:  %q\nwire:  %q", raw, string(back)+"\n")
			}
		})
	}
}
