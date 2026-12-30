package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"wacalls/internal/voip/core"
)

func ownerPtr(s string) *string { return &s }

func TestOwnerActiveCall(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	b.UpsertCall(CallRecord{SessionID: "s1", CallID: "c1", Owner: ownerPtr("op-A"), Status: StatusConnected})
	b.UpsertCall(CallRecord{SessionID: "s1", CallID: "c2", Owner: ownerPtr("op-B"), Status: StatusRinging})

	if got := b.OwnerActiveCall("op-A"); got != "c1" {
		t.Fatalf("op-A should own c1, got %q", got)
	}
	if got := b.OwnerActiveCall("op-C"); got != "" {
		t.Fatalf("op-C owns nothing, got %q", got)
	}
	if got := b.OwnerActiveCall(""); got != "" {
		t.Fatalf("empty owner must return empty, got %q", got)
	}

	b.EndCall("s1", "c1", "done")
	if got := b.OwnerActiveCall("op-A"); got != "" {
		t.Fatalf("op-A's call ended, expected empty, got %q", got)
	}
}

func TestSetOwnerEmptyIsNoClaim(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	b.UpsertCall(CallRecord{SessionID: "s1", CallID: "c1", Status: StatusRinging})
	if !b.SetOwner("s1", "c1", "") {
		t.Fatal("empty owner accept must proceed")
	}
	c, _ := b.GetCall("s1", "c1")
	if c.Owner != nil {
		t.Fatalf("empty owner must not claim, got %q", *c.Owner)
	}
	if !b.SetOwner("s1", "c1", "op-A") {
		t.Fatal("real claim after anonymous accept must succeed")
	}
	if got := b.OwnerActiveCall("op-A"); got != "c1" {
		t.Fatalf("op-A should own c1, got %q", got)
	}
}

func TestOwnerRefEmptyIsNil(t *testing.T) {
	if OwnerRef("") != nil {
		t.Fatal(`OwnerRef("") must be nil`)
	}
	p := OwnerRef("op-A")
	if p == nil || *p != "op-A" {
		t.Fatalf("got %v", p)
	}
	data, err := json.Marshal(CallRecord{Owner: OwnerRef("")})
	if err != nil || strings.Contains(string(data), `"owner":""`) {
		t.Fatalf("owner must never serialize as empty string: %s err %v", data, err)
	}
}

type fakeRecordStore struct {
	mu   sync.Mutex
	recs []core.CallRecord
}

func (f *fakeRecordStore) Insert(ctx context.Context, r core.CallRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs = append(f.recs, r)
	return nil
}

func (f *fakeRecordStore) List(ctx context.Context, sessionID string, limit int, before core.HistoryCursor) ([]core.CallRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []core.CallRecord{}
	for i := len(f.recs) - 1; i >= 0 && len(out) < limit; i-- {
		r := f.recs[i]
		if sessionID != "" && r.SessionID != sessionID {
			continue
		}
		if before != (core.HistoryCursor{}) && r.EndedAt >= before.EndedAt && (r.EndedAt != before.EndedAt || r.CallID >= before.CallID) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeRecordStore) Prune(ctx context.Context, keep int) error { return nil }

func TestEndCallPersistsRecord(t *testing.T) {
	fake := &fakeRecordStore{}
	b := NewBroker(fake, slog.Default())
	b.UpsertCall(CallRecord{SessionID: "s1", CallID: "c1", Direction: "inbound", Peer: "p", StartedAt: 100, Status: StatusConnected})
	b.EndCall("s1", "c1", "user_ended")

	recs, _ := fake.List(context.Background(), "s1", 10, core.HistoryCursor{})
	if len(recs) != 1 || recs[0].CallID != "c1" || recs[0].EndReason != "user_ended" || recs[0].EndedAt == 0 {
		t.Fatalf("ended call must be persisted, got %+v", recs)
	}

	rows, _, err := b.HistoryRows(context.Background(), "s1", 10, core.HistoryCursor{})
	if err != nil || len(rows) != 1 || rows[0].Status != StatusEnded || rows[0].CallID != "c1" {
		t.Fatalf("history must read from the store, got %+v err %v", rows, err)
	}
}

func TestBroadcastKicksLaggingSubscriber(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	sub := b.subscribe("slow")
	defer b.unsubscribe(sub)

	for i := range 33 {
		b.broadcast(map[string]any{"type": "call-list", "n": i})
	}

	select {
	case <-sub.kick:
	default:
		t.Fatal("lagging subscriber must be kicked after buffer overflow")
	}
}

func TestEmitCallQuality(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	sub := b.subscribe("q")
	defer b.unsubscribe(sub)

	b.EmitCallQuality("s1", "c1", core.CallQuality{RttMs: 97, JitterMs: 12, LossFraction: 0.02, HasRtt: true})

	select {
	case data := <-sub.ch:
		var ev map[string]any
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatal(err)
		}
		if ev["type"] != "call-quality" || ev["sessionId"] != "s1" || ev["id"] != "c1" {
			t.Fatalf("bad envelope: %v", ev)
		}
		if ev["rttMs"].(float64) != 97 || ev["hasRtt"] != true {
			t.Fatalf("bad quality fields: %v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no call-quality event received")
	}
}

func TestEmitCallMark(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	sub := b.subscribe("m")
	defer b.unsubscribe(sub)

	b.EmitCallMark("s1", "c1", "transport.ice", 42)

	select {
	case data := <-sub.ch:
		var ev map[string]any
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatal(err)
		}
		if ev["type"] != "call-mark" || ev["sessionId"] != "s1" || ev["id"] != "c1" {
			t.Fatalf("bad envelope: %v", ev)
		}
		if ev["mark"] != "transport.ice" || ev["elapsedMs"].(float64) != 42 {
			t.Fatalf("bad mark fields: %v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no call-mark event received")
	}
}

func TestEmitCallRelay(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	sub := b.subscribe("r")
	defer b.unsubscribe(sub)

	b.EmitCallRelay("s1", "c1", "gru1", 24, true)

	select {
	case data := <-sub.ch:
		var ev map[string]any
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatal(err)
		}
		if ev["type"] != "call-relay" || ev["sessionId"] != "s1" || ev["id"] != "c1" {
			t.Fatalf("bad envelope: %v", ev)
		}
		if ev["relayName"] != "gru1" || ev["rttMs"].(float64) != 24 || ev["hasRtt"] != true {
			t.Fatalf("bad relay fields: %v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no call-relay event received")
	}
}

func TestEmitCallPeerMute(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	sub := b.subscribe("pm")
	defer b.unsubscribe(sub)

	b.EmitCallPeerMute("s1", "c1", true)

	select {
	case data := <-sub.ch:
		var ev map[string]any
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatal(err)
		}
		if ev["type"] != "call-peer-mute" || ev["sessionId"] != "s1" || ev["id"] != "c1" {
			t.Fatalf("bad envelope: %v", ev)
		}
		if ev["muted"] != true {
			t.Fatalf("bad muted field: %v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no call-peer-mute event received")
	}
}

func TestServeSSESendsSnapshotToNewSubscriber(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	b.SnapshotFn = func() []any {
		return []any{map[string]any{"type": "session-list", "sessions": []SessionInfo{}}}
	}
	b.UpsertCall(CallRecord{SessionID: "s1", CallID: "c1", Status: StatusRinging})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest("GET", "/api/events", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	b.ServeSSE(rec, r, "test-client")

	body := rec.Body.String()
	if !strings.Contains(body, `"session-list"`) {
		t.Fatalf("snapshot must include session-list, got %q", body)
	}
	if !strings.Contains(body, `"call-list"`) || !strings.Contains(body, `"c1"`) {
		t.Fatalf("snapshot must include the live call list, got %q", body)
	}
}

func TestNilRecordStoreIsSafe(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	b.UpsertCall(CallRecord{SessionID: "s1", CallID: "c1", Status: StatusRinging})
	b.EndCall("s1", "c1", "declined")
	rows, _, err := b.HistoryRows(context.Background(), "", 10, core.HistoryCursor{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("nil store must yield empty history without error, got %+v err %v", rows, err)
	}
}

func TestSameCallIDInTwoSessions(t *testing.T) {
	for _, calleeFirst := range []bool{false, true} {
		b := NewBroker(nil, slog.Default())
		caller := CallRecord{SessionID: "caller", CallID: "c9", Owner: ownerPtr("op-A"), Status: StatusRinging}
		callee := CallRecord{SessionID: "callee", CallID: "c9", Status: StatusRinging}
		if calleeFirst {
			b.UpsertCall(callee)
			b.UpsertCall(caller)
		} else {
			b.UpsertCall(caller)
			b.UpsertCall(callee)
		}
		if c, ok := b.GetCall("caller", "c9"); !ok || c.Owner == nil || *c.Owner != "op-A" {
			t.Fatalf("calleeFirst=%v: caller record lost its owner: %+v", calleeFirst, c)
		}
		if id := b.OwnerActiveCall("op-A"); id != "c9" {
			t.Fatalf("calleeFirst=%v: op-A should own c9, got %q", calleeFirst, id)
		}
		if !b.SetOwner("callee", "c9", "op-B") {
			t.Fatalf("calleeFirst=%v: callee could not claim its own record", calleeFirst)
		}
		b.EndCall("callee", "c9", "cancelled")
		if _, ok := b.GetCall("caller", "c9"); !ok {
			t.Fatalf("calleeFirst=%v: ending the callee leg dropped the caller's call", calleeFirst)
		}
		b.EndCall("caller", "c9", "user_ended")
		if _, ok := b.GetCall("caller", "c9"); ok {
			t.Fatalf("calleeFirst=%v: caller leg did not end", calleeFirst)
		}
	}
}
