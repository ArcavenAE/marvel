package daemon

import "github.com/arcavenae/marvel/internal/devchan"

// The development-channels answer lives in internal/devchan, which holds no
// driver and is handed a sender that takes a pane and no key. This file builds
// that sender, and it is the one place in the daemon that fixes the key.

// devChannelsSender returns the sender the answer is handed: Enter, once, on the
// selected row. The prompt opens with option 1 selected, and devchan sends only
// after it has read the cursor on that row. Never a digit, an arrow or Escape.
func devChannelsSender(drv keySender) func(paneID string) error {
	return func(paneID string) error {
		return drv.SendKeys(paneID, "", true, true)
	}
}

// newDevChannelsAnswer wires the answer to the daemon's driver and event ring.
func (d *Daemon) newDevChannelsAnswer() *devchan.Answerer {
	return devchan.New(devchan.Deps{
		Events:  d.events,
		Send:    devChannelsSender(d.driver),
		Capture: d.driver.CapturePaneJoined,
	})
}
