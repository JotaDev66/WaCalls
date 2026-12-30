package app

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"wacalls/internal/app/events"
	"wacalls/internal/app/session"

	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waevents "go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// ringingSecondSession returns a server whose session "s2" is ringing with call
// "C9", while operator "op-A" holds the leg of liveID in session "s1".
func ringingSecondSession(t *testing.T, liveID string) *Server {
	t.Helper()
	b := events.NewBroker(nil, slog.Default())
	mgr := session.NewManager(session.Deps{Broker: b, Log: slog.Default()})
	noop := &store.NoopStore{}
	client := whatsmeow.NewClient(&store.Device{Contacts: noop, LIDs: noop, PrivacyTokens: noop}, waLog.Noop)
	sess := mgr.NewSession("s2", "", client)

	caller := types.NewJID("111", types.DefaultUserServer)
	client.DangerousInternals().DispatchEvent(&waevents.CallOffer{
		BasicCallMeta: types.BasicCallMeta{From: caller, CallID: "C9", Timestamp: time.Now()},
		Data:          &waBinary.Node{Tag: "offer", Attrs: waBinary.Attrs{"call-id": "C9", "call-creator": caller}},
	})
	if !sess.HasCall("C9") {
		t.Fatal("offer did not create the call")
	}
	t.Cleanup(func() { _ = sess.EndCall(context.Background(), "C9") })

	b.UpsertCall(events.CallRecord{
		SessionID: "s1", CallID: liveID, Owner: events.OwnerRef("op-A"),
		Direction: "outbound", Status: events.StatusRinging,
	})
	return &Server{authorize: bearerAuthorizer(""), broker: b, sessions: mgr}
}

func acceptAsOpA(s *Server) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/sessions/s2/calls/C9/accept", nil)
	req.Header.Set("X-Client-Id", "op-A")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

func TestOperatorAcceptsOwnCallInAnotherSession(t *testing.T) {
	s := ringingSecondSession(t, "C9")
	if rec := acceptAsOpA(s); rec.Code != 200 {
		t.Fatalf("accept of the other leg: want 200, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestOperatorOnAnotherCallCannotAccept(t *testing.T) {
	s := ringingSecondSession(t, "OTHER")
	if rec := acceptAsOpA(s); rec.Code != 409 {
		t.Fatalf("operator already on a call: want 409, got %d %s", rec.Code, rec.Body.String())
	}
}
