package signaling

import (
	"context"
	"fmt"
	"strconv"
	"wacalls/internal/voip/wanode"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

var (
	capabilityOffer     = []byte{0x01, 0x05, 0xf7, 0x09, 0xe4, 0xbb, 0x13}
	capabilityPreaccept = []byte{0x01, 0x05, 0xf7, 0x09, 0xe4, 0xbb, 0x07}
)

func BuildOfferStanza(ctx context.Context, sock Socket, callID string, callKey []byte, peerJid types.JID) (waBinary.Node, []types.JID, error) {
	creator := sock.OwnLID()
	if creator.IsEmpty() {
		creator = sock.OwnPN()
	}

	rawDevices, err := sock.GetUSyncDevices(ctx, []types.JID{peerJid})
	if err != nil {
		return waBinary.Node{}, nil, fmt.Errorf("usync devices: %w", err)
	}
	if err := sock.AssertSessions(ctx, rawDevices, false); err != nil {
		return waBinary.Node{}, nil, fmt.Errorf("assert sessions: %w", err)
	}

	destinations, includeDeviceIdentity, err := sock.CreateParticipantNodes(ctx, rawDevices, callKey, waBinary.Attrs{"count": "0"})
	if err != nil {
		return waBinary.Node{}, nil, fmt.Errorf("participant nodes: %w", err)
	}

	var offerContent []waBinary.Node

	if token, err := sock.GetTCToken(ctx, wanode.MustJID(wanode.CleanJID(peerJid.String()))); err == nil && len(token) > 0 {
		offerContent = append(offerContent, waBinary.Node{Tag: "privacy", Content: token})
	}

	offerContent = append(offerContent,
		waBinary.Node{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "8000"}},
		waBinary.Node{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
	)
	offerContent = append(offerContent,
		waBinary.Node{Tag: "net", Attrs: waBinary.Attrs{"medium": "3"}},
		waBinary.Node{Tag: "capability", Attrs: waBinary.Attrs{"ver": "1"}, Content: capabilityOffer},
		waBinary.Node{Tag: "destination", Content: destinations},
		waBinary.Node{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
	)
	if includeDeviceIdentity {
		if di, ok := sock.AccountDeviceIdentityNode(); ok {
			offerContent = append(offerContent, di)
		}
	}

	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerJid, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag:     "offer",
			Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": creator},
			Content: offerContent,
		}},
	}, rawDevices, nil
}

// BuildAcceptStanza uses the shape meowcaller sends: no <enc>,
// net medium 2 and a metadata node, addressed to the exact device that sent the
// offer.
func BuildAcceptStanza(callID string, peerJid, callCreator types.JID) waBinary.Node {
	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerJid, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag:   "accept",
			Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
			Content: []waBinary.Node{
				{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
				{Tag: "net", Attrs: waBinary.Attrs{"medium": "2"}},
				{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
				// A/B bucket list copied from meowcaller.
				{Tag: "metadata", Attrs: waBinary.Attrs{"peer_abtest_bucket_id_list": "125208,94276"}},
			},
		}},
	}
}

func BuildTerminateStanza(peerJid types.JID, callID string, callCreator types.JID) waBinary.Node {
	return callWrap(peerJid, waBinary.Node{
		Tag:   "terminate",
		Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
	})
}

// BuildTerminateElsewhereStanza tells the callee devices that did NOT answer to
// stop ringing. The callee's primary only silences its own companions when it is
// the one answering; when a companion answers, the caller must fan this out or
// the primary keeps ringing until its timeout (and its late reject would arrive
// mid-call).
func BuildTerminateElsewhereStanza(peerJid types.JID, callID string, callCreator types.JID, devices []types.JID) waBinary.Node {
	tos := make([]waBinary.Node, len(devices))
	for i, jid := range devices {
		tos[i] = waBinary.Node{Tag: "to", Attrs: waBinary.Attrs{"jid": jid}}
	}
	return callWrap(peerJid, waBinary.Node{
		Tag:     "terminate",
		Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": callCreator, "reason": "accepted_elsewhere"},
		Content: []waBinary.Node{{Tag: "destination", Content: tos}},
	})
}

func BuildRejectStanza(peerJid types.JID, callID string, callCreator types.JID) waBinary.Node {
	return callWrap(peerJid, waBinary.Node{
		Tag:   "reject",
		Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
	})
}

func BuildPreacceptStanza(peerJid types.JID, callID string, callCreator types.JID) waBinary.Node {
	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerJid, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag:   "preaccept",
			Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
			Content: []waBinary.Node{
				{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
				{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
				{Tag: "capability", Attrs: waBinary.Attrs{"ver": "1"}, Content: capabilityPreaccept},
			},
		}},
	}
}

func CreateCallAck(nodeID string, peerJid types.JID, typ string) waBinary.Node {
	return waBinary.Node{
		Tag:   "ack",
		Attrs: waBinary.Attrs{"id": nodeID, "to": peerJid, "class": "call", "type": typ},
	}
}

type RelayLatencyEntry struct {
	RelayName    string
	Latency      int
	AddressBytes []byte
}

func DecodeLatency(enc string) int {
	v, err := strconv.ParseUint(enc, 10, 32)
	if err != nil || v < 0x2000000 {
		return 0
	}
	return int(v - 0x2000000)
}

func BuildRelayLatencyStanza(peerJid types.JID, callID string, callCreator types.JID, relays []RelayLatencyEntry, destinationJids []types.JID) waBinary.Node {
	seen := map[string]bool{}
	var teNodes []waBinary.Node
	for _, r := range relays {
		if r.RelayName == "" || seen[r.RelayName] {
			continue
		}
		seen[r.RelayName] = true
		encodedLatency := 0x2000000 + r.Latency
		te := waBinary.Node{
			Tag:   "te",
			Attrs: waBinary.Attrs{"latency": fmt.Sprintf("%d", encodedLatency), "relay_name": r.RelayName},
		}
		if len(r.AddressBytes) > 0 {
			te.Content = r.AddressBytes
		}
		teNodes = append(teNodes, te)
	}

	content := append([]waBinary.Node(nil), teNodes...)
	if len(destinationJids) > 0 {
		var dst []waBinary.Node
		for _, jid := range destinationJids {
			dst = append(dst, waBinary.Node{Tag: "to", Attrs: waBinary.Attrs{"jid": jid}})
		}
		content = append(content, waBinary.Node{Tag: "destination", Content: dst})
	}

	return callWrap(wanode.MustJID(wanode.CleanJID(peerJid.String())), waBinary.Node{
		Tag:     "relaylatency",
		Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
		Content: content,
	})
}

func BuildTransportStanza(peerJid types.JID, callID string, callCreator types.JID) waBinary.Node {
	return callWrap(wanode.MustJID(wanode.CleanJID(peerJid.String())), waBinary.Node{
		Tag: "transport",
		Attrs: waBinary.Attrs{
			"call-id": callID, "call-creator": callCreator,
			"transport-message-type": "0", "p2p-cand-round": "0",
		},
		Content: []waBinary.Node{{Tag: "net", Attrs: waBinary.Attrs{"medium": "2", "protocol": "0"}}},
	})
}

func BuildMuteV2Stanza(peerDeviceJid types.JID, callID string, callCreator types.JID, muteState int) waBinary.Node {
	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerDeviceJid, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag: "mute_v2",
			Attrs: waBinary.Attrs{
				"call-id": callID, "call-creator": callCreator,
				"mute-state": fmt.Sprintf("%d", muteState),
			},
		}},
	}
}

func BuildAcceptReceiptStanza(peerDeviceJid types.JID, acceptMsgID, callID string, callCreator, ourJid types.JID) waBinary.Node {
	return waBinary.Node{
		Tag:   "receipt",
		Attrs: waBinary.Attrs{"to": peerDeviceJid, "id": acceptMsgID, "from": ourJid},
		Content: []waBinary.Node{{
			Tag:   "accept",
			Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
		}},
	}
}

func callWrap(to types.JID, inner waBinary.Node) waBinary.Node {
	return waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"to": to, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{inner},
	}
}
