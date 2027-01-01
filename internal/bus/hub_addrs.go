package bus

import "time"

// hubAddrsName is the file in the bus state directory that holds the hub
// addresses this daemon has proven.
const hubAddrsName = "hub-addrs.json"

// hubAddr is one address of the hub, as an IP literal.
type hubAddr struct {
	Host       string    `json:"host"`
	LastProven time.Time `json:"last_proven"`
}

// hubBook is the file: every proven address, and those given to the broker.
type hubBook struct {
	Addrs []hubAddr `json:"addrs"`
	Given []string  `json:"given"`
}
