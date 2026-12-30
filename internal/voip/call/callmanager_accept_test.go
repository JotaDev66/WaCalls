package call

import (
	"context"
	"log/slog"
	"testing"

	"wacalls/internal/voip/core"
	"wacalls/internal/voip/wanode"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// encSock produces the encrypted participant node the offer path asks for, so
// the test exercises whatever accept the manager decides to send.
type encSock struct{ recordSock }

func (s *encSock) CreateParticipantNodes(context.Context, []types.JID, []byte, waBinary.Attrs) ([]waBinary.Node, bool, error) {
	return []waBinary.Node{{Tag: "to", Content: []waBinary.Node{{Tag: "enc"}}}}, false, nil
}

func TestAcceptCallSendsAcceptToOfferingDevice(t *testing.T) {
	sock := &encSock{}
	m := NewCallManager(sock, slog.Default())
	m.relay = &fakeRelay{}
	caller := lidDevice("111", 2)
	m.currentCall = NewIncomingCall("CALL1", caller.String(), "111@lid", "", core.CallMediaTypeAudio)
	m.currentCall.EncryptionKey = make([]byte, 32)
	_ = m.currentCall.ApplyTransition(Transition{Type: TransitionOfferReceived})

	if err := m.AcceptCall(context.Background(), "CALL1"); err != nil {
		t.Fatalf("accept: %v", err)
	}

	sock.mu.Lock()
	defer sock.mu.Unlock()
	for i := range sock.sent {
		node := &sock.sent[i]
		accept := wanode.FindChildByTag(node, "accept")
		if accept == nil {
			continue
		}
		if to := wanode.AttrString(node.Attrs, "to"); to != caller.String() {
			t.Fatalf("accept to = %q, want %q", to, caller.String())
		}
		if wanode.FindChildByTag(accept, "enc") != nil {
			t.Fatal("accept must not carry <enc>")
		}
		return
	}
	t.Fatal("no accept stanza sent")
}
