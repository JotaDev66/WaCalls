package calls

import (
	"context"
	"errors"
	"testing"
	"time"

	"wacalls/internal/voip/call"
	"wacalls/internal/voip/core"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func newTestEngine(h Handler) *Engine {
	return New(whatsmeow.NewClient(&store.Device{}, nil), Options{Handler: h})
}

func TestEndIsReportedOnce(t *testing.T) {
	var got []Call
	e := newTestEngine(Handler{OnState: func(c Call) { got = append(got, c) }})
	info := call.NewIncomingCall("c1", "5511999999999@s.whatsapp.net", "x@lid", "", core.CallMediaTypeAudio)
	info.StateData.State = core.CallStateEnded
	info.StateData.EndReason = core.EndCallReasonTimeout
	e.finish(snapshot(info))
	e.finish(snapshot(info))
	if len(got) != 1 || got[0].State != StateEnded || got[0].EndReason != "timeout" || !got[0].Incoming {
		t.Fatalf("want one ended report, got %+v", got)
	}
}

func TestUnknownCall(t *testing.T) {
	e := newTestEngine(Handler{})
	ctx := context.Background()
	for name, err := range map[string]error{
		"accept": e.Accept(ctx, "x"), "reject": e.Reject(ctx, "x"), "end": e.End(ctx, "x"), "mute": e.SetMute(ctx, "x", true),
	} {
		if !errors.Is(err, ErrNoCall) {
			t.Errorf("%s: want ErrNoCall, got %v", name, err)
		}
	}
	if _, err := e.AttachBrowser("x", ""); !errors.Is(err, ErrNoCall) {
		t.Errorf("attach: want ErrNoCall, got %v", err)
	}
}

func TestStaleOffersAreDropped(t *testing.T) {
	rang := false
	e := newTestEngine(Handler{OnIncoming: func(Call) { rang = true }})
	old := &events.CallOffer{BasicCallMeta: types.BasicCallMeta{CallID: "old", Timestamp: time.Now().Add(-time.Minute)}}
	if !e.HandleEvent(old) || rang {
		t.Fatal("an old offer must be consumed without ringing")
	}
	e.HandleEvent(&events.OfflineSyncPreview{})
	e.HandleEvent(&events.CallOffer{BasicCallMeta: types.BasicCallMeta{CallID: "replayed", Timestamp: time.Now()}})
	if rang || e.Count() != 0 {
		t.Fatal("an offer replayed during offline sync must not ring")
	}
	if e.HandleEvent(&events.Connected{}) {
		t.Fatal("non-call events must report false")
	}
}
