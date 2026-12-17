package bus

import (
	"context"
	"net"
	"testing"
	"time"
)

// A broker that accepts a connection and never answers must not hold the dial
// past the context's deadline. The listener is a scratch socket on a random
// loopback port: it accepts and then says nothing, as a hung broker would.
func TestADialToABrokerThatNeverAnswersEndsAtTheContextDeadline(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	markStarted(l.Addr().String()) // a listener this test started, for the dial guard
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	js, closeFn, err := OpenJetStream(ctx, "nats://"+l.Addr().String(), "u", "p")
	took := time.Since(start)
	if err == nil {
		closeFn()
		t.Fatalf("a broker that never answered gave a handle %v", js)
	}
	if took > 2*time.Second {
		t.Errorf("the dial held the caller for %v, past its 300 ms deadline (the connect timeout alone is %v)", took, provisionRPC)
	}
}
