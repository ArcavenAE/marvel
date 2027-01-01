package daemon

import (
	"errors"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/loginexpiry"
	"github.com/arcavenae/marvel/internal/register"
	"github.com/arcavenae/marvel/internal/session"
	"github.com/arcavenae/marvel/internal/tmux"
)

// registerPass is what one read of the register asks for once and shares
// among its rows: each tmux session's pane listing, and the login watch's rows.
type registerPass struct {
	d        *Daemon
	panes    map[string]paneListing
	timedOut bool
	logins   map[api.AccountKey]loginexpiry.Row
}

// paneListing is one tmux session's panes by id, as listed at at.
type paneListing struct {
	ids map[string]bool
	at  time.Time
	err error
}

func (d *Daemon) newRegisterPass() *registerPass {
	p := &registerPass{d: d, panes: map[string]paneListing{}, logins: map[api.AccountKey]loginexpiry.Row{}}
	if d.logins != nil && d.logins.enabled {
		for _, r := range d.logins.tracker.Rows() {
			p.logins[r.Key] = r
		}
	}
	return p
}

// pane is the listing's answer for the seat's pane, or nil for a seat with no
// pane. After one listing times out no other is asked for in the same pass, so
// a hung tmux costs a read one timeout and not one for each workspace.
func (p *registerPass) pane(s api.Session) *register.PaneInput {
	if s.PaneID == "" {
		return nil
	}
	name := session.TmuxSessionName(s.Workspace)
	l, ok := p.panes[name]
	if !ok {
		if p.timedOut {
			return &register.PaneInput{Code: register.ReasonTmuxUnread}
		}
		l = p.list(name)
		p.panes[name] = l
		p.timedOut = errors.Is(l.err, tmux.ErrTmuxTimeout)
	}
	if l.err != nil {
		return &register.PaneInput{Code: register.ReasonTmuxUnread}
	}
	return &register.PaneInput{Listed: l.ids[s.PaneID], At: l.at}
}

func (p *registerPass) list(name string) paneListing {
	list := p.d.listPanes
	if list == nil {
		list = p.d.driver.ListPanes
	}
	at := p.d.watcherClock()
	panes, err := list(name)
	l := paneListing{ids: make(map[string]bool, len(panes)), at: at, err: err}
	for _, pane := range panes {
		l.ids[pane.ID] = true
	}
	return l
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
