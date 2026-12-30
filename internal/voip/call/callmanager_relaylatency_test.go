package call

import (
	"context"
	"log/slog"
	"testing"

	"wacalls/internal/voip/core"
	"wacalls/internal/voip/wanode"
)

func TestRemoteAcceptSendsOneProbePerRelay(t *testing.T) {
	sock := &elsewhereSock{}
	m := outgoingRingingManager(t, sock)
	rtt := 12
	m.mu.Lock()
	m.currentCall.RelayData = &core.RelayData{Endpoints: []core.RelayEndpoint{
		{RelayName: "gru1", C2RRtt: &rtt, AddressBytes: []byte{1, 2, 3, 4, 5, 6}},
		{RelayName: "gru1", C2RRtt: &rtt},
		{RelayName: "for2"},
		{},
	}}
	m.mu.Unlock()
	companion := lidDevice("111", 33)

	m.HandleCallAccept(context.Background(), acceptNode("CALL1", companion), companion)
	// The same device retransmits its accept: no second round of probes.
	m.HandleCallAccept(context.Background(), acceptNode("CALL1", companion), companion)

	latency := map[string]string{}
	probes := 0
	sock.mu.Lock()
	defer sock.mu.Unlock()
	for i := range sock.sent {
		node := &sock.sent[i]
		rl := wanode.FindChildByTag(node, "relaylatency")
		if rl == nil {
			continue
		}
		probes++
		if to := wanode.AttrString(node.Attrs, "to"); to != companion.String() {
			t.Fatalf("probe to = %q, want the answering device %q", to, companion.String())
		}
		for _, te := range wanode.NodeChildren(rl) {
			latency[wanode.AttrString(te.Attrs, "relay_name")] = wanode.AttrString(te.Attrs, "latency")
		}
	}
	if probes != 2 {
		t.Fatalf("probes = %d, want one per named relay (2)", probes)
	}
	// 0x2000000 plus the latency in ms: the measured c2r_rtt, or the placeholder.
	if latency["gru1"] != "33554444" || latency["for2"] != "33554462" {
		t.Fatalf("latencies = %v", latency)
	}
}

func TestRelayLatencyEchoGoesToSendingDevice(t *testing.T) {
	sock := &recordSock{}
	m := NewCallManager(sock, slog.Default())
	m.relay = &fakeRelay{}
	caller := lidDevice("111", 2)
	m.currentCall = NewIncomingCall("c1", caller.String(), "111@lid", "", core.CallMediaTypeAudio)

	m.HandleCallRelayLatency(context.Background(),
		latencyCallNode("c1", teProbe("33554477", "gru1", []byte{1, 2, 3, 4, 5, 6})), caller)

	sock.mu.Lock()
	defer sock.mu.Unlock()
	if len(sock.sent) != 1 {
		t.Fatalf("sent %d stanzas, want 1 echo", len(sock.sent))
	}
	if to := wanode.AttrString(sock.sent[0].Attrs, "to"); to != caller.String() {
		t.Fatalf("echo to = %q, want %q", to, caller.String())
	}
}
