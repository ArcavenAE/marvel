package main

import "time"

// vitalsMember is what one answering cluster offers for grouping, as plain
// values, so the rules are tested without a dial.
type vitalsMember struct {
	cluster string
	// evidence is what samedaemon.go merges on: the address, and the socket
	// inode or the verified host key with its remote path.
	evidence []string
	// id is the hashed boot id, empty when none came.
	id      string
	pid     int
	started time.Time
	// sampled is the sample time, zero when there is no sample.
	sampled time.Time
}

// vitalsGroup is one computer. daemons are its members that are proven to be
// one daemon, each set in cluster order. maybe pairs the first members of two
// sets that may be one daemon. figures is the newest sampled member, or -1.
type vitalsGroup struct {
	members []int
	daemons [][]int
	maybe   [][2]int
	figures int
}

func groupVitals(m []vitalsMember) []vitalsGroup {
	var out []vitalsGroup
	for i := range m {
		out = append(out, vitalsGroup{members: []int{i}, figures: -1})
	}
	return out
}
