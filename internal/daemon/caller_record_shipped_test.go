package daemon

import (
	"reflect"
	"testing"

	"github.com/arcavenae/marvel/internal/procargs"
)

// shippedMarker is the reader the daemon ships, kept before any test replaces
// it.
var shippedMarker = probe.marker

// No live process shows on every host that the strict reader is the one wired
// in, so the function itself is compared.
func TestShippedMarkerReaderIsTheStrictOne(t *testing.T) {
	if reflect.ValueOf(shippedMarker).Pointer() != reflect.ValueOf(procargs.ReadMarkerStrict).Pointer() {
		t.Error("the daemon ships a marker reader other than ReadMarkerStrict")
	}
}
