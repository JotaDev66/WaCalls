package signaling

import (
	"testing"

	"wacalls/internal/voip/wanode"

	"go.mau.fi/whatsmeow/types"
)

func TestBuildAcceptStanzaShape(t *testing.T) {
	peer := types.NewJID("111", types.HiddenUserServer)
	peer.Device = 2
	creator := types.NewJID("111", types.HiddenUserServer)

	node := BuildAcceptStanza("CALL1", peer, creator)

	if to := wanode.AttrString(node.Attrs, "to"); to != peer.String() {
		t.Fatalf("to = %q, want the device that sent the offer %q", to, peer.String())
	}
	accept := wanode.FindChildByTag(&node, "accept")
	if accept == nil {
		t.Fatal("no <accept> child")
	}
	var tags []string
	for _, c := range wanode.NodeChildren(accept) {
		tags = append(tags, c.Tag)
	}
	want := []string{"audio", "net", "encopt", "metadata"}
	if len(tags) != len(want) {
		t.Fatalf("accept children = %v, want %v", tags, want)
	}
	for i := range want {
		if tags[i] != want[i] {
			t.Fatalf("accept children = %v, want %v", tags, want)
		}
	}
	if medium := wanode.AttrString(wanode.FindChildByTag(accept, "net").Attrs, "medium"); medium != "2" {
		t.Fatalf("net medium = %q, want 2", medium)
	}
}
