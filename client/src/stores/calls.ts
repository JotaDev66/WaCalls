import { create } from "zustand";
import { eventStream, type BrokerEvent } from "@/lib/event-stream";
import { getClientId } from "@/lib/client-id";
import { queryClient, queryKeys } from "@/lib/query";
import type { OpenCall } from "@/lib/webrtc";
import type {
  CallSummary,
  IncomingPayload,
  QualitySample,
  RelaySample,
  SetupMark,
} from "@/types/call";

type State = {
  calls: CallSummary[];
  ownConnections: Map<string, OpenCall>;
  incoming: IncomingPayload | null;
  quality: Map<string, QualitySample>;
  marks: Map<string, SetupMark[]>;
  relays: Map<string, RelaySample>;
  peerMuted: Map<string, boolean>;
};

export const useCalls = create<State>(() => ({
  calls: [],
  ownConnections: new Map(),
  incoming: null,
  quality: new Map(),
  marks: new Map(),
  relays: new Map(),
  peerMuted: new Map(),
}));

// The same call id shows up in two sessions when both ends of a call are served
// by this instance, so live calls are identified by session id plus call id.
export const callKey = (sessionId: string, callId: string): string =>
  `${sessionId}:${callId}`;

const isCall = (
  c: { sessionId: string; callId: string } | null,
  sessionId: string,
  callId: string,
): boolean => c?.sessionId === sessionId && c.callId === callId;

let wired = false;
export const ensureCallsWired = (): void => {
  if (wired) return;
  wired = true;
  eventStream.on((ev: BrokerEvent) => {
    if (ev.type === "call-list") {
      useCalls.setState((s) => {
        // call-list is the authoritative set of live calls; prune quality samples for calls no
        // longer present (e.g. a call ended while we were disconnected and missed its call-ended).
        const ids = new Set(
          ev.calls.map((c) => callKey(c.sessionId, c.callId)),
        );
        const quality = new Map([...s.quality].filter(([id]) => ids.has(id)));
        const marks = new Map([...s.marks].filter(([id]) => ids.has(id)));
        const relays = new Map([...s.relays].filter(([id]) => ids.has(id)));
        const peerMuted = new Map(
          [...s.peerMuted].filter(([id]) => ids.has(id)),
        );
        return { calls: ev.calls, quality, marks, relays, peerMuted };
      });
    } else if (ev.type === "call-status") {
      useCalls.setState((s) => ({
        calls: s.calls.map((c) =>
          isCall(c, ev.sessionId, ev.id)
            ? {
                ...c,
                status: ev.status,
                peer: ev.peer,
                peerName: ev.peerName ?? c.peerName,
                peerPhotoUrl: ev.peerPhotoUrl ?? c.peerPhotoUrl,
                startedAt: ev.startedAt,
              }
            : c,
        ),
      }));
    } else if (ev.type === "call-quality") {
      useCalls.setState((s) => {
        // Ignore a straggler sample that raced past call-ended: only track quality for a live call,
        // otherwise the entry would never be pruned.
        if (!s.calls.some((c) => isCall(c, ev.sessionId, ev.id))) return s;
        const next = new Map(s.quality);
        next.set(callKey(ev.sessionId, ev.id), {
          rttMs: ev.rttMs,
          jitterMs: ev.jitterMs,
          lossFraction: ev.lossFraction,
          hasRtt: ev.hasRtt,
        });
        return { quality: next };
      });
    } else if (ev.type === "call-mark") {
      useCalls.setState((s) => {
        if (!s.calls.some((c) => isCall(c, ev.sessionId, ev.id))) return s;
        const key = callKey(ev.sessionId, ev.id);
        const existing = s.marks.get(key) ?? [];
        if (existing.some((m) => m.mark === ev.mark)) return s; // keep the first of each phase
        const next = new Map(s.marks);
        next.set(key, [
          ...existing,
          { mark: ev.mark, elapsedMs: ev.elapsedMs },
        ]);
        return { marks: next };
      });
    } else if (ev.type === "call-relay") {
      useCalls.setState((s) => {
        // Same straggler discipline as call-quality: only track a relay for a live call.
        if (!s.calls.some((c) => isCall(c, ev.sessionId, ev.id))) return s;
        const next = new Map(s.relays);
        next.set(callKey(ev.sessionId, ev.id), {
          relayName: ev.relayName,
          rttMs: ev.rttMs,
          hasRtt: ev.hasRtt,
        });
        return { relays: next };
      });
    } else if (ev.type === "call-peer-mute") {
      useCalls.setState((s) => {
        // Same straggler discipline as call-quality: only track a live call's peer state.
        if (!s.calls.some((c) => isCall(c, ev.sessionId, ev.id))) return s;
        const next = new Map(s.peerMuted);
        next.set(callKey(ev.sessionId, ev.id), ev.muted);
        return { peerMuted: next };
      });
    } else if (ev.type === "call-ended") {
      useCalls.setState((s) => {
        const key = callKey(ev.sessionId, ev.id);
        const conn = s.ownConnections.get(key);
        if (conn) conn.close();
        const next = new Map(s.ownConnections);
        next.delete(key);
        const nextQuality = new Map(s.quality);
        nextQuality.delete(key);
        const nextMarks = new Map(s.marks);
        nextMarks.delete(key);
        const nextRelays = new Map(s.relays);
        nextRelays.delete(key);
        const nextPeerMuted = new Map(s.peerMuted);
        nextPeerMuted.delete(key);
        return {
          calls: s.calls.filter((c) => !isCall(c, ev.sessionId, ev.id)),
          ownConnections: next,
          quality: nextQuality,
          marks: nextMarks,
          relays: nextRelays,
          peerMuted: nextPeerMuted,
          incoming: isCall(s.incoming, ev.sessionId, ev.id) ? null : s.incoming,
        };
      });
      void queryClient.invalidateQueries({ queryKey: queryKeys.history });
    } else if (ev.type === "incoming") {
      useCalls.setState({
        incoming: {
          sessionId: ev.sessionId,
          callId: ev.id,
          peer: ev.peer,
          peerName: ev.peerName,
          peerPhotoUrl: ev.peerPhotoUrl,
          offeredAt: ev.offeredAt,
        },
      });
    } else if (ev.type === "incoming-claimed") {
      useCalls.setState((s) =>
        isCall(s.incoming, ev.sessionId, ev.id) ? { incoming: null } : s,
      );
    }
  });
};

export const isMine = (call: CallSummary): boolean =>
  call.owner === getClientId();

export const registerOwnConnection = (
  sessionId: string,
  callId: string,
  conn: OpenCall,
): void => {
  useCalls.setState((s) => {
    const next = new Map(s.ownConnections);
    next.set(callKey(sessionId, callId), conn);
    return { ownConnections: next };
  });
};

export const clearIncoming = (sessionId: string, callId: string): void =>
  useCalls.setState((s) =>
    isCall(s.incoming, sessionId, callId) ? { incoming: null } : s,
  );
