package bus

// With hub.host_key set the broker is told to keep to the hub addresses listed.
// nats-server refuses a whole reload that changes only that option, so a list a
// broker may already hold is rendered with the option it held it with.

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const listedOnlyOption = "ignore_discovered_servers: true"

// hubRemote is what a conf said of the hub: its list, hashed because an address
// can carry a password, and whether the broker was to keep to it.
type hubRemote struct {
	List string `json:"list"`
	Only bool   `json:"only,omitempty"`
}

func hubListHash(urls []string) string {
	sum := sha256.Sum256([]byte(strings.Join(urls, "\n")))
	return hex.EncodeToString(sum[:])
}

var (
	confURLsRE = regexp.MustCompile(`\{ urls: \[(.*)\], nkey: `)
	quotedRE   = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
)

// baseline records, when nothing is known of what a broker took, what the conf
// on disk says of the hub. A build without the option never wrote it there.
func (h *hubStore) baseline(conf string) {
	body, err := os.ReadFile(conf)
	if err != nil {
		return
	}
	found := confURLsRE.FindStringSubmatch(string(body))
	if found == nil {
		return
	}
	var urls []string
	for _, q := range quotedRE.FindAllString(found[1], -1) {
		if u, err := strconv.Unquote(q); err == nil {
			urls = append(urls, u)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.book.Took == nil {
		h.book.Took = &hubRemote{List: hubListHash(urls), Only: strings.Contains(string(body), listedOnlyOption)}
		h.saveLocked()
	}
}

// optionFor is the option for a list: the one a broker may hold it with, and
// wanted for any other.
func (h *hubStore) optionFor(list string, wanted bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, held := range []*hubRemote{h.book.Sent, h.book.Took} {
		if held != nil && held.List == list {
			return held.Only
		}
	}
	return wanted
}

// sent records a conf the broker was asked to take: as taken when that was read,
// and beside the last one taken when it was not.
func (h *hubStore) sent(r hubRemote, read bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	was := []*hubRemote{h.book.Took, h.book.Sent}
	if read {
		h.book.Took, h.book.Sent = &r, nil
	} else {
		h.book.Sent = &r
	}
	same := func(a, b *hubRemote) bool { return a == b || (a != nil && b != nil && *a == *b) }
	if !slices.EqualFunc(was, []*hubRemote{h.book.Took, h.book.Sent}, same) {
		h.saveLocked()
	}
}

// forget lets go of what a broker took: the next one starts with no hub remote.
func (h *hubStore) forget() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.book.Took != nil || h.book.Sent != nil {
		h.book.Took, h.book.Sent = nil, nil
		h.saveLocked()
	}
}

// listedOnly decides the option for a render of urls. A broker about to start
// holds nothing, so it gets the wanted one. The caller holds m.mu.
func (m *Manager) listedOnly(urls []string) bool {
	wanted := m.bus.HubHostKey != ""
	if m.hubs == nil {
		return wanted
	}
	if !m.baselineRead {
		m.baselineRead = true
		m.hubs.baseline(m.ConfPath())
	}
	list, only := hubListHash(urls), wanted
	if !m.freshRender {
		only = m.hubs.optionFor(list, wanted)
	}
	if only != wanted && !m.heldLogged {
		log.Printf("bus: %s is left as the running broker has it (%v) until the broker starts again or the hub list changes", listedOnlyOption, only)
	}
	m.heldLogged = only != wanted
	m.rendered = hubRemote{List: list, Only: only}
	return only
}

// startsWith records, after a render with no broker running, that the next one
// starts with this conf and so holds nothing from before. The caller holds m.mu.
func (m *Manager) startsWith() {
	switch {
	case m.hubs == nil || !m.freshRender:
	case m.rendered.List == "":
		m.hubs.forget()
	default:
		m.hubs.sent(m.rendered, true)
	}
}

// remoteSent records the hub remote of the last render as sent to the broker.
func (m *Manager) remoteSent(read bool) {
	if m.hubs == nil {
		return
	}
	m.mu.Lock()
	r := m.rendered
	m.mu.Unlock()
	if r.List != "" {
		m.hubs.sent(r, read)
	}
}
