package bus

import (
	"context"
	"fmt"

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
	nc, err := nats.Connect(url,
		nats.UserInfo(user, password),
		nats.Name("marvel watcher"),
		nats.Timeout(provisionRPC),
		nats.MaxReconnects(-1),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to %s as %s: %w", url, user, err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("jetstream context: %w", err)
	}
	return js, nc.Close, nil
}
