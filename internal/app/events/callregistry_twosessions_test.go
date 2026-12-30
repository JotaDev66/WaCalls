package events

import (
	"log/slog"
	"testing"
)

func TestSameCallIDKeepsOneRecordPerSession(t *testing.T) {
	b := NewBroker(nil, slog.Default())
	b.UpsertCall(CallRecord{SessionID: "caller", CallID: "c9", Status: StatusRinging})
	b.UpsertCall(CallRecord{SessionID: "callee", CallID: "c9", Status: StatusRinging})

	for _, sid := range []string{"caller", "callee"} {
		if got := len(b.SessionCalls(sid)); got != 1 {
			t.Fatalf("session %s has %d calls, want 1", sid, got)
		}
	}
}
