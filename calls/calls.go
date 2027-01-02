// Package calls is the public API of the WaCalls engine: WhatsApp 1:1 voice calls on a whatsmeow
// client that the importing program owns. Everything else in this module is internal.
//
// Create one Engine per logged-in client, pass every whatsmeow event to HandleEvent, and read or
// write 16 kHz mono float32 PCM:
//
//	var eng *calls.Engine
//	eng = calls.New(client, calls.Options{Handler: calls.Handler{
//		OnIncoming:  func(c calls.Call) { go eng.Accept(ctx, c.ID) },
//		OnPeerAudio: func(id string, pcm []float32) { ... },
//	}})
//	client.AddEventHandler(func(evt any) { eng.HandleEvent(evt) })
package calls

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"wacalls/internal/browser"
	"wacalls/internal/voip/call"
	"wacalls/internal/voip/codec/mlow"
	"wacalls/internal/voip/codec/nativemlow"
	"wacalls/internal/voip/codec/opus"
	"wacalls/internal/voip/core"
	"wacalls/internal/voip/engine"
	"wacalls/internal/voip/extension/audio"
	"wacalls/internal/wa"

	"github.com/pion/webrtc/v4"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// SampleRate of all PCM crossing this API, in Hz.
const SampleRate = 16000

var (
	ErrNoCall       = errors.New("no such call")
	ErrTooManyCalls = errors.New("max concurrent calls reached")
)

type State string

const (
	StateStarting     State = "starting"
	StateRinging      State = "ringing"
	StateActive       State = "active"
	StateReconnecting State = "reconnecting"
	StateEnded        State = "ended"
)

// Call is a snapshot of one call.
type Call struct {
	ID        string
	Peer      types.JID
	Incoming  bool
	State     State
	CreatedAt time.Time
	// ActiveAt is zero until audio flows.
	ActiveAt time.Time
	// EndReason is set once State is StateEnded.
	EndReason string
}

type Quality struct {
	RttMs, JitterMs, LossFraction float64
	HasRtt                        bool
}

// Handler receives engine callbacks. Any field may be nil. OnIncoming and OnState run on the
// signaling path while the engine holds internal locks, so they must not block or call back into
// the Engine synchronously: start a goroutine instead.
type Handler struct {
	OnIncoming func(Call)
	// OnState fires on every state change, and exactly once with StateEnded.
	OnState     func(Call)
	OnPeerAudio func(callID string, pcm []float32)
	OnPeerMute  func(callID string, muted bool)
	OnQuality   func(callID string, q Quality)
}

type Options struct {
	Handler Handler
	Log     *slog.Logger
	// MaxCalls limits concurrent calls. 0 means no limit.
	MaxCalls int
	// Browser is the WebRTC API used by AttachBrowser; nil uses the pion defaults.
	Browser *webrtc.API
	// BrowserGrace is how long a call survives after its browser leg drops. Default 30 s.
	BrowserGrace time.Duration
}

type Engine struct {
	log   *slog.Logger
	h     Handler
	max   int
	api   *webrtc.API
	grace time.Duration
	calls *call.Client

	mu       sync.Mutex
	ended    map[string]time.Time
	bridges  map[string]*browser.Bridge
	timers   map[string]*time.Timer
	replayTo time.Time
}

const (
	replayWindow   = 30 * time.Second
	staleOffer     = 30 * time.Second
	endedRetention = 10 * time.Minute
)

// NewBrowserAPI builds a WebRTC API whose browser legs share one UDP port. externalIPs replaces
// the host candidates behind NAT. udpPort 0 returns the pion defaults.
func NewBrowserAPI(udpPort int, externalIPs []string) (*webrtc.API, error) {
	return browser.NewAPI(udpPort, externalIPs)
}

func New(client *whatsmeow.Client, opts Options) *Engine {
	e := &Engine{
		log: opts.Log, h: opts.Handler, max: opts.MaxCalls, api: opts.Browser, grace: opts.BrowserGrace,
		ended: map[string]time.Time{}, bridges: map[string]*browser.Bridge{}, timers: map[string]*time.Timer{},
	}
	if e.log == nil {
		e.log = slog.Default()
	}
	if e.api == nil {
		e.api = webrtc.NewAPI()
	}
	if e.grace <= 0 {
		e.grace = 30 * time.Second
	}
	e.calls = call.NewClient(wa.NewSocket(client), e.log, e.extensions, opts.MaxCalls, e.wire, nil)
	return e
}

func (e *Engine) extensions() []engine.Extension {
	codec, err := mlow.NewMLowCodec(mlow.DefaultCodecOptions)
	if err != nil {
		e.log.Warn("MLow codec unavailable; call runs without audio", "err", err)
		return nil
	}
	wrapped, _ := nativemlow.WrapEncoder(codec)
	return []engine.Extension{audio.New(opus.WithFallback(wrapped))}
}

func snapshot(c *call.CallInfo) Call {
	peer, _ := types.ParseJID(c.PeerJid)
	out := Call{
		ID: c.CallID, Peer: peer, Incoming: c.Direction == core.CallDirectionIncoming,
		CreatedAt: c.CreatedAt, EndReason: string(c.StateData.EndReason),
	}
	if c.StateData.ConnectedAt != nil {
		out.ActiveAt = *c.StateData.ConnectedAt
	}
	switch c.StateData.State {
	case core.CallStateActive:
		out.State = StateActive
	case core.CallStateReconnecting:
		out.State = StateReconnecting
	case core.CallStateEnded:
		out.State = StateEnded
	case core.CallStateInitiating:
		out.State = StateStarting
	default:
		out.State = StateRinging
	}
	return out
}

func (e *Engine) wire(callID string, cm *call.CallManager) {
	cm.OnIncoming = func(c *call.CallInfo) {
		if e.h.OnIncoming != nil {
			e.h.OnIncoming(snapshot(c))
		}
	}
	cm.OnStateChange = func(c *call.CallInfo) {
		if c.IsEnded() {
			e.finish(snapshot(c))
			return
		}
		if e.h.OnState != nil {
			e.h.OnState(snapshot(c))
		}
	}
	cm.OnEnded = func(c *call.CallInfo) { e.finish(snapshot(c)) }
	cm.OnPeerAudio = func(pcm []float32) {
		e.mu.Lock()
		b := e.bridges[callID]
		e.mu.Unlock()
		if b != nil {
			_ = b.WritePCM(pcm)
		}
		if e.h.OnPeerAudio != nil {
			e.h.OnPeerAudio(callID, pcm)
		}
	}
	cm.OnPeerMute = func(id string, muted bool) {
		if e.h.OnPeerMute != nil {
			e.h.OnPeerMute(id, muted)
		}
	}
	cm.OnQuality = func(id string, q core.CallQuality) {
		if e.h.OnQuality != nil {
			e.h.OnQuality(id, Quality{RttMs: q.RttMs, JitterMs: q.JitterMs, LossFraction: q.LossFraction, HasRtt: q.HasRtt})
		}
	}
}

// finish releases a call and reports its end once, whichever of the two engine paths gets here first.
func (e *Engine) finish(c Call) {
	now := time.Now()
	e.mu.Lock()
	if _, done := e.ended[c.ID]; done {
		e.mu.Unlock()
		return
	}
	for id, at := range e.ended {
		if now.Sub(at) > endedRetention {
			delete(e.ended, id)
		}
	}
	e.ended[c.ID] = now
	b := e.bridges[c.ID]
	delete(e.bridges, c.ID)
	e.stopTimerLocked(c.ID)
	e.mu.Unlock()
	if b != nil {
		go b.Close()
	}
	e.calls.Remove(c.ID)
	c.State = StateEnded
	if e.h.OnState != nil {
		e.h.OnState(c)
	}
}

// HandleEvent processes a whatsmeow event and reports whether it was a call event.
func (e *Engine) HandleEvent(raw any) bool {
	ctx := context.Background()
	switch evt := raw.(type) {
	case *events.OfflineSyncPreview:
		e.mu.Lock()
		e.replayTo = time.Now().Add(replayWindow)
		e.mu.Unlock()
		return false
	case *events.OfflineSyncCompleted:
		e.mu.Lock()
		e.replayTo = time.Time{}
		e.mu.Unlock()
		return false
	case *events.CallOffer:
		// WhatsApp replays offers buffered while we were offline; those callers have hung up.
		e.mu.Lock()
		replaying := time.Now().Before(e.replayTo)
		e.mu.Unlock()
		if replaying || (!evt.Timestamp.IsZero() && time.Since(evt.Timestamp) > staleOffer) {
			e.log.Info("dropping stale call offer", "call_id", evt.CallID)
			return true
		}
		e.calls.HandleOffer(ctx, wrap(evt.From, evt.Data), evt.From)
	case *events.CallAccept:
		e.calls.HandleAccept(ctx, wrap(evt.From, evt.Data), evt.From)
	case *events.CallTransport:
		e.calls.HandleTransport(ctx, wrap(evt.From, evt.Data), evt.From)
	case *events.CallRelayLatency:
		e.calls.HandleRelayLatency(ctx, wrap(evt.From, evt.Data), evt.From)
	case *events.CallTerminate:
		e.calls.HandleTerminate(wrap(evt.From, evt.Data))
	case *events.CallReject:
		e.calls.HandleTerminate(wrap(evt.From, evt.Data))
	case *events.UnknownCallEvent:
		if _, ok := evt.Node.GetOptionalChildByTag("mute_v2"); ok {
			e.calls.HandleMute(evt.Node)
		}
	default:
		return false
	}
	return true
}

func wrap(from types.JID, inner *waBinary.Node) *waBinary.Node {
	content := []waBinary.Node{}
	if inner != nil {
		content = append(content, *inner)
	}
	return &waBinary.Node{Tag: "call", Attrs: waBinary.Attrs{"from": from}, Content: content}
}

// Start dials peer and returns the call ID.
func (e *Engine) Start(ctx context.Context, peer types.JID) (string, error) {
	if e.max > 0 && e.calls.Count() >= e.max {
		return "", ErrTooManyCalls
	}
	return e.calls.StartCall(ctx, peer)
}

// Accept answers a ringing incoming call.
func (e *Engine) Accept(ctx context.Context, callID string) error {
	if _, ok := e.calls.Get(callID); !ok {
		return ErrNoCall
	}
	return e.calls.AcceptCall(ctx, callID)
}

// Reject declines a ringing incoming call.
func (e *Engine) Reject(ctx context.Context, callID string) error {
	if _, ok := e.calls.Get(callID); !ok {
		return ErrNoCall
	}
	return e.calls.RejectCall(ctx, callID, core.EndCallReasonDeclined)
}

// End hangs up.
func (e *Engine) End(ctx context.Context, callID string) error {
	if _, ok := e.calls.Get(callID); !ok {
		return ErrNoCall
	}
	return e.calls.EndCall(ctx, callID, core.EndCallReasonUserEnded)
}

func (e *Engine) SetMute(ctx context.Context, callID string, muted bool) error {
	if _, ok := e.calls.Get(callID); !ok {
		return ErrNoCall
	}
	return e.calls.SetMute(ctx, callID, muted)
}

// FeedPCM queues audio to send to the peer. Feed it at real-time pace: the engine buffers only a
// few frames and drops the oldest beyond that.
func (e *Engine) FeedPCM(callID string, pcm []float32) {
	if cm, ok := e.calls.Get(callID); ok {
		cm.FeedCapturedPCM(pcm)
	}
}

// Count returns the number of live calls.
func (e *Engine) Count() int { return e.calls.Count() }

// AttachBrowser connects a web page's microphone and speaker to the call and returns the SDP
// answer. The page must open a data channel labelled "pcm" carrying 16 kHz mono Int16 LE. A second
// attach replaces the first; if the page goes away the call is held for Options.BrowserGrace.
func (e *Engine) AttachBrowser(callID, offerSDP string) (string, error) {
	cm, ok := e.calls.Get(callID)
	if !ok {
		return "", ErrNoCall
	}
	b, answer, err := browser.NewBridge(e.api, offerSDP, e.log)
	if err != nil {
		return "", fmt.Errorf("browser leg: %w", err)
	}
	b.OnBrowserPCM = cm.FeedCapturedPCM
	b.OnTerminalICE = func() { go e.browserGone(callID, b) }
	e.mu.Lock()
	if _, live := e.calls.Get(callID); !live {
		e.mu.Unlock()
		b.Close()
		return "", ErrNoCall
	}
	old := e.bridges[callID]
	e.bridges[callID] = b
	e.stopTimerLocked(callID)
	e.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return answer, nil
}

func (e *Engine) browserGone(callID string, b *browser.Bridge) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bridges[callID] != b {
		return
	}
	e.stopTimerLocked(callID)
	e.timers[callID] = time.AfterFunc(e.grace, func() {
		e.log.Info("call ended: browser did not return", "call_id", callID)
		_ = e.End(context.Background(), callID)
	})
}

func (e *Engine) stopTimerLocked(callID string) {
	if t := e.timers[callID]; t != nil {
		t.Stop()
		delete(e.timers, callID)
	}
}

// Close hangs up every call.
func (e *Engine) Close() {
	for _, cm := range e.calls.Drain() {
		_ = cm.EndCall(context.Background(), core.EndCallReasonUserEnded)
	}
	e.mu.Lock()
	bridges := e.bridges
	e.bridges = map[string]*browser.Bridge{}
	for id := range e.timers {
		e.stopTimerLocked(id)
	}
	e.mu.Unlock()
	for _, b := range bridges {
		b.Close()
	}
}
