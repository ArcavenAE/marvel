package bus

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"
)

// JetStream is the broker's JetStream handle. The daemon passes it on to the
// mail adapter without naming a NATS type, so this package stays the only one
// outside internal/mail/jetstream that imports NATS.
type JetStream = jetstream.JetStream

// OpenJetStream dials the managed broker at url as user and returns a
// JetStream handle and a close function.
func OpenJetStream(ctx context.Context, url, user, password string) (JetStream, func(), error) {
	return nil, nil, errors.New("not built")
}
