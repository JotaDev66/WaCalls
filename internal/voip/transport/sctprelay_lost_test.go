package transport

import "testing"

func newTestRelayManager(t *testing.T) (*SctpRelayManager, *int) {
	t.Helper()
	m := NewSctpRelayManager(nil)
	lost := 0
	m.SetOnLost(func() { lost++ })
	return m, &lost
}

func addTestConn(m *SctpRelayManager, id string, state relayConnState) *relayConnection {
	c := &relayConnection{id: id, state: state, stopCh: make(chan struct{})}
	m.connections[id] = c
	return c
}

func TestRelayLostWhenLastOpenLinkFails(t *testing.T) {
	m, lost := newTestRelayManager(t)
	c := addTestConn(m, "a", relayStateOpen)
	m.failConnection(c)
	if *lost != 1 {
		t.Fatalf("expected onLost once, got %d", *lost)
	}
	m.failConnection(c)
	if *lost != 1 {
		t.Fatalf("repeated failure must not re-fire onLost, got %d", *lost)
	}
}

func TestRelayLostWhenLastOpenLinkCloses(t *testing.T) {
	m, lost := newTestRelayManager(t)
	addTestConn(m, "a", relayStateOpen)
	m.closeConnection("a")
	if *lost != 1 {
		t.Fatalf("expected onLost once, got %d", *lost)
	}
}

func TestRelayNotLostWhileAnotherLinkIsUp(t *testing.T) {
	m, lost := newTestRelayManager(t)
	a := addTestConn(m, "a", relayStateOpen)
	addTestConn(m, "b", relayStateOpen)
	m.failConnection(a)
	if *lost != 0 {
		t.Fatalf("a second open link is still carrying media, got onLost=%d", *lost)
	}
	m.closeConnection("b")
	if *lost != 1 {
		t.Fatalf("expected onLost after the last link closed, got %d", *lost)
	}
}

func TestRelayNotLostWhileAnotherLinkIsConnecting(t *testing.T) {
	m, lost := newTestRelayManager(t)
	a := addTestConn(m, "a", relayStateOpen)
	addTestConn(m, "b", relayStateConnecting)
	m.failConnection(a)
	if *lost != 0 {
		t.Fatalf("a link is still connecting, got onLost=%d", *lost)
	}
}

func TestRelayNotLostWhenNeverOpened(t *testing.T) {
	m, lost := newTestRelayManager(t)
	c := addTestConn(m, "a", relayStateConnecting)
	m.failConnection(c)
	if *lost != 0 {
		t.Fatalf("a link that never opened carried no media, got onLost=%d", *lost)
	}
}

func TestRelayNotLostAfterCleanup(t *testing.T) {
	m, lost := newTestRelayManager(t)
	c := addTestConn(m, "a", relayStateOpen)
	m.Cleanup()
	// pion reports the close/failure of a link we tore down ourselves.
	m.closeConnection("a")
	m.failConnection(c)
	if *lost != 0 {
		t.Fatalf("local cleanup is not media loss, got onLost=%d", *lost)
	}
}
