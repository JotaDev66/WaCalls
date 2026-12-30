package call

import (
	"context"
	"log/slog"
	"testing"

	"wacalls/internal/voip/core"
)

func incomingRingingManager(sock *recordSock) *CallManager {
	m := NewCallManager(sock, slog.Default())
	m.relay = &fakeRelay{}
	m.currentCall = NewIncomingCall("CALL1", "111@lid", "111@lid", "", core.CallMediaTypeAudio)
	m.currentCall.EncryptionKey = make([]byte, 32)
	_ = m.currentCall.ApplyTransition(Transition{Type: TransitionOfferReceived})
	return m
}

func TestIncomingCallAnsweredElsewhereEndsWithoutJoiningMedia(t *testing.T) {
	sock := &recordSock{}
	m := incomingRingingManager(sock)
	ended := 0
	m.OnEnded = func(*CallInfo) { ended++ }
	call := m.currentCall

	m.HandleCallAccept(context.Background(), acceptNode("CALL1", lidDevice("999", 0)), lidDevice("999", 0))

	if ended != 1 || !call.IsEnded() {
		t.Fatalf("ringing session must end once: ended=%d state=%s", ended, call.StateData.State)
	}
	if tags := sock.sentInnerTags(); len(tags) != 0 {
		t.Fatalf("session that only rang must not signal, sent %v", tags)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srtp != nil {
		t.Fatal("session that only rang must not arm media")
	}
}

func TestAcceptFromAnotherDeviceKeepsOurAnsweredCall(t *testing.T) {
	sock := &recordSock{}
	m := incomingRingingManager(sock)
	_ = m.currentCall.ApplyTransition(Transition{Type: TransitionLocalAccepted})

	m.HandleCallAccept(context.Background(), acceptNode("CALL1", lidDevice("999", 0)), lidDevice("999", 0))

	if m.currentCall.IsEnded() {
		t.Fatal("a call already accepted here must not end")
	}
}
