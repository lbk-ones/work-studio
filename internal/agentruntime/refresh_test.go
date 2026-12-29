package agentruntime

import (
	"testing"

	p "work-studio/pkg/agentprotocol"
)

func TestRefreshBeforeScheduledHeartbeat(t *testing.T) {
	// The peer times out in 15s, before the first 30s periodic heartbeat.
	peer := connectPeer(t, false, false, nil, 30)
	for range 2 {
		id := p.ID()
		peer.send(t, p.Ping, id, p.PingRequest{RefreshHealth: true})
		msg := peer.read(t, p.Heartbeat)
		health, err := p.Decode[p.Health](msg)
		if err != nil || msg.CorrelationID != id || health.MaxConcurrency != 1 || health.Resources.CPUCount == 0 {
			t.Fatalf("unexpected on-demand response: %+v: %v", msg, err)
		}
	}
	id := p.ID()
	peer.send(t, p.Ping, id, struct{}{})
	if msg := peer.read(t, p.Pong); msg.CorrelationID != id {
		t.Fatalf("ordinary ping response: %+v", msg)
	}
}
