package daemon

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/loginexpiry"
	"github.com/arcavenae/marvel/internal/register"
	"github.com/arcavenae/marvel/internal/tmux"
)

// registerPass is what one read of the register asks for once and shares
// among its rows: the tmux server's pane listing, and the login watch's rows.
type registerPass struct {
	d *Daemon
	// listed is set once the server has been asked; panes is nil when the
	// answer could not be used, and at is when it was asked.
	listed bool
	panes  map[string]tmux.PaneStatus
	at     time.Time
	logins map[api.AccountKey]loginexpiry.Row
}

func (d *Daemon) newRegisterPass() *registerPass {
	p := &registerPass{d: d, logins: map[api.AccountKey]loginexpiry.Row{}}
	if d.logins != nil && d.logins.enabled {
		for _, r := range d.logins.tracker.Rows() {
			p.logins[r.Key] = r
		}
	}
	return p
}

// pane is the listing's answer for the seat's pane, or nil for a seat with no
// pane. The listing is of the whole server, so a pane moved to another tmux
// session is still found.
func (p *registerPass) pane(s api.Session) *register.PaneInput {
	if s.PaneID == "" {
		return nil
	}
	if !p.listed {
		p.list()
	}
	if p.panes == nil {
		return &register.PaneInput{Code: register.ReasonTmuxUnread}
	}
	_, ok := p.panes[s.PaneID]
	return &register.PaneInput{Listed: ok, At: p.at}
}

// list asks tmux for every pane on the server. A listing that cannot be
// trusted is dropped whole, so no seat reads as "not listed" from it.
func (p *registerPass) list() {
	p.listed = true
	p.at = p.d.watcherClock()
	panes, err := p.d.driver.PaneStatuses()
	if err == nil {
		err = usableListing(panes)
	}
	if err != nil {
		if !p.d.paneListBad.Swap(true) {
			log.Printf("register: tmux pane listing unusable: %v", err)
		}
		return
	}
	if p.d.paneListBad.Swap(false) {
		log.Print("register: tmux pane listing usable again")
	}
	p.panes = panes
}

// usableListing refuses a listing with no panes, which an absent server and an
// empty answer both give, and one with a key that is not a pane id.
func usableListing(panes map[string]tmux.PaneStatus) error {
	if len(panes) == 0 {
		return errors.New("no panes listed")
	}
	for id := range panes {
		n, ok := strings.CutPrefix(id, "%")
		if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
			return fmt.Errorf("%q is not a pane id", id)
		}
	}
	return nil
}

// login is the login watch's row for a claude seat's account, or why there is
// none, or nil for a seat the watch does not cover.
func (p *registerPass) login(s api.Session) *register.LoginInput {
	if s.Runtime.Name != "claude" || !s.State.CountsAsAlive() {
		return nil
	}
	if p.d.logins == nil || !p.d.logins.enabled {
		return &register.LoginInput{Code: register.ReasonLoginWatchOff}
	}
	r, ok := p.logins[api.AccountKeyOf(s)]
	switch {
	case !ok:
		return &register.LoginInput{Code: register.ReasonLoginUnread}
	case r.State == loginexpiry.StateUnreadable:
		return &register.LoginInput{Code: register.ReasonLoginUnreadable}
	}
	// The register prints no verdict word, so the watch's ok reads as what
	// was observed.
	state := string(r.State)
	if r.State == loginexpiry.StateOK {
		state = "logged-in"
	}
	return &register.LoginInput{
		State: state, ReadAt: r.ReadAt, ExpiresAt: r.ExpiresAt, FailingSince: r.FailingSince,
	}
}
