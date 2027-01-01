package daemon

import (
	"strings"
	"testing"
)

// describe session is where an operator reads the counts of the kinds that no
// longer reach the event ring.
func TestDescribeShowsUncarriedEventCounts(t *testing.T) {
	d := newHandlerDaemon(t)
	sess := liveSession(t, d)
	d.sessMgr.CountUncarried(sess.Key(), "claude thinking block")
	d.sessMgr.CountUncarried(sess.Key(), "claude thinking block")

	resp := d.handleDescribe(mustMarshal(t, map[string]string{"resource_type": "session", "name": sess.Key()}))
	if resp.Error != "" {
		t.Fatalf("describe: %s", resp.Error)
	}
	if want := `"uncarried_events":{"claude thinking block":2}`; !strings.Contains(string(resp.Result), want) {
		t.Errorf("describe session lacks %s:\n%s", want, resp.Result)
	}
}
