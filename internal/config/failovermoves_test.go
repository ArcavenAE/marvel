package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestTheHostSwitchForMovesIsOffUnlessSet(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]bool{
		"name: local\n":                        false,
		"name: local\nfailover_moves: false\n": false,
		"name: local\nfailover_moves: true\n":  true,
	} {
		var c Cluster
		if err := yaml.Unmarshal([]byte(src), &c); err != nil {
			t.Fatal(err)
		}
		if got := c.FailoverMovesOn(); got != want {
			t.Errorf("%q reads %v, want %v", src, got, want)
		}
	}
	var nilCluster *Cluster
	if nilCluster.FailoverMovesOn() {
		t.Error("a nil cluster reads on")
	}
}
