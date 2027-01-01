package daemon

// failoverProposals are the policies whose last evaluation stands at
// "propose: failover", for the executor. A stub.
func (d *Daemon) failoverProposals() []failoverProposal { return nil }
