package call

import (
	"context"
	"testing"
	"time"

	"wacalls/internal/voip/core"
	"wacalls/internal/voip/transport"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

type recordingSocket struct {
	core.VoipSocket
	sent chan waBinary.Node
}

func (s *recordingSocket) Query(_ context.Context, node waBinary.Node) (*waBinary.Node, error) {
	s.sent <- node
	return nil, nil
}

type stubRelay struct {
	onLost   func()
	cleanups int
}

func (r *stubRelay) SetSsrc(uint32)                           {}
func (r *stubRelay) SetSubscriptionSsrc(uint32)               {}
func (r *stubRelay) SetOnConnected(func(ip string, port int)) {}
func (r *stubRelay) SetOnReceive(func(data []byte))           {}
func (r *stubRelay) SetOnLost(fn func())                      { r.onLost = fn }
func (r *stubRelay) ResendSubscriptions()                     {}
func (r *stubRelay) ConfigureRelays([]transport.RelayConfig)  {}
func (r *stubRelay) Broadcast([]byte)                         {}
func (r *stubRelay) HasConnection() bool                      { return false }
func (r *stubRelay) ConnectedCount() int                      { return 0 }
func (r *stubRelay) Cleanup()                                 { r.cleanups++ }

func newMediaLossManager(t *testing.T, state core.CallState) (*CallManager, *recordingSocket, chan *CallInfo) {
	t.Helper()
	sock := &recordingSocket{sent: make(chan waBinary.Node, 4)}
	m := NewCallManager(sock, nil)
	relay := &stubRelay{}
	relay.SetOnLost(func() { m.onRelayLost() })
	m.relay = relay

	call := NewOutgoingCall("CID", "peer@lid", "me@lid", core.CallMediaTypeAudio)
	call.StateData.State = state
	m.currentCall = call

	ended := make(chan *CallInfo, 1)
	m.OnEnded = func(c *CallInfo) { ended <- c }
	return m, sock, ended
}

func TestRelayLossTerminatesActiveCall(t *testing.T) {
	m, sock, ended := newMediaLossManager(t, core.CallStateActive)

	m.relay.(*stubRelay).onLost()

	select {
	case node := <-sock.sent:
		inner, ok := node.Content.([]waBinary.Node)
		if node.Tag != "call" || !ok || len(inner) != 1 || inner[0].Tag != "terminate" {
			t.Fatalf("expected <call><terminate/></call>, got %v", node)
		}
		if len(inner[0].GetChildren()) != 0 {
			t.Fatalf("terminate must be bare, got children %v", inner[0].GetChildren())
		}
		if inner[0].Attrs["call-id"] != "CID" {
			t.Fatalf("wrong call-id: %v", inner[0].Attrs)
		}
		if to, _ := node.Attrs["to"].(types.JID); to.String() != "peer@lid" {
			t.Fatalf("terminate sent to %v, want peer@lid", node.Attrs["to"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no <terminate> sent after relay media loss")
	}

	select {
	case c := <-ended:
		if c.StateData.EndReason != core.EndCallReasonFailed {
			t.Fatalf("end reason = %q, want %q", c.StateData.EndReason, core.EndCallReasonFailed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("call was not ended after relay media loss")
	}
}

func TestRelayLossIgnoredBeforeMediaIsUp(t *testing.T) {
	m, sock, _ := newMediaLossManager(t, core.CallStateConnecting)

	m.relay.(*stubRelay).onLost()

	select {
	case node := <-sock.sent:
		t.Fatalf("unexpected stanza while still connecting: %v", node)
	case <-time.After(100 * time.Millisecond):
	}
	if m.CurrentCall().IsEnded() {
		t.Fatal("call must not be ended before media was up")
	}
}
