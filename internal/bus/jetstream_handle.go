package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// JetStream is the broker's JetStream handle. The daemon passes it on to the
// mail adapter without naming a NATS type, so this package stays the only one
// outside internal/mail/jetstream that imports NATS.
type JetStream = jetstream.JetStream

// OpenJetStream dials the managed broker at url as user and returns a
// JetStream handle and a close function. The connection is long-lived and uses
// nats.go's own reconnect, unlike connectAdmin's single-shot dial. It passes
// the same dial guard, so a test binary never reaches a live broker.
func OpenJetStream(ctx context.Context, url, user, password string) (JetStream, func(), error) {
	if url == "" {
		return nil, nil, errNoAddress
	}
	if dialGuard != nil {
		if err := dialGuard(url); err != nil {
			return nil, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	// nats.Connect does not take a context, so the dial is bounded twice: its own
	// timeout is the shorter of the usual one and the time the context has left,
	// and it runs in a goroutine the context can abandon. A broker that accepts
	// a connection and never answers cannot hold the caller past its deadline.
	timeout := provisionRPC
	if dl, ok := ctx.Deadline(); ok {
		if left := time.Until(dl); left < timeout {
			timeout = max(left, time.Millisecond)
		}
	}
	type dialed struct {
		nc  *nats.Conn
		err error
	}
	ch := make(chan dialed, 1)
	go func() {
		nc, err := nats.Connect(url,
			nats.UserInfo(user, password),
			nats.Name("marvel watcher"),
			nats.Timeout(timeout),
			nats.MaxReconnects(-1),
		)
		ch <- dialed{nc, err}
	}()
	var nc *nats.Conn
	select {
	case <-ctx.Done():
		// A connection that arrives after the context gave up is closed, not kept.
		go func() {
			if d := <-ch; d.nc != nil {
				d.nc.Close()
			}
		}()
		return nil, nil, fmt.Errorf("connect to %s as %s: %w", url, user, ctx.Err())
	case d := <-ch:
		if d.err != nil {
			return nil, nil, fmt.Errorf("connect to %s as %s: %w", url, user, d.err)
		}
		nc = d.nc
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("jetstream context: %w", err)
	}
	return js, nc.Close, nil
}
