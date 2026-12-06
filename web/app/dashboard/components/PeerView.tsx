import { CommandActivity } from "./CommandActivity";
import { useCommandActivity } from "../lib/useCommandActivity";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { AlertCircle, ArrowLeft, Bell, Check, ChevronDown, Clock, Copy, CornerUpLeft, Info, Link2, Paperclip, Plus, Reply, Play, RefreshCw, RotateCcw, RotateCw, Search, Send, TerminalSquare, Trash2, X } from "lucide-react";
import { cn, shortPath, statusDot, timeAgo } from "../lib/utils";
import { sendConversation, sendState, stateLabel } from "../lib/conversation";
import { registerSnapshotProvider, useFrozenThread, useIsPeerProtected } from "../lib/protection";
import { clearDraft, getDraftFiles, setDraftFiles, setDraftText, useDraftFiles, useDraftText } from "../lib/drafts";
import { attachmentLimitError, MAX_ATTACHMENT_COUNT, uploadAll } from "../lib/uploads";
import { getHistory, pushHistory } from "../lib/history";
import { askTargetKey, resolutionLabel, byTime, framedReplyIds, humanReplyEntries, isApproval, isOpenAsk, peerInboxEntries, shownAsInboxEntry, type InboxReplyEntry, type InboxThreadEntry } from "../lib/peerAsks";
import { inboxTargetKey, replyTargetFromInbox, replyTargetFromTurn, resolveReplyRef, timelineKey, type ReplyableTurn, type ReplyLink, type ReplyTarget } from "../lib/replyLinks";
import type { AttachmentRef, Event, InboxItem, InboxReply, Machine, Peer, RemoteRef } from "../types";
import { answerAsk, type AskAnswer } from "../lib/askAnswers";
import { AskAnswers } from "./AskAnswers";
import { When } from "./When";
import { ForwardButton, ForwardPanel, type ForwardTarget } from "./Forward";
import { peerLabel, peerName } from "../types";
import { CRON_PRESETS, formatFire, PeerSchedules, scheduleBody, ScheduleControls, type ScheduleChoice } from "./ComposerSchedule";
import { PeerDescription } from "./PeerDescription";
import { PeerMessages } from "./PeerMessages";
import { activityLabel, LocalOnly } from "./AgentsView";
import { TerminalView } from "./TerminalView";
import { AttachmentChips } from "./AttachmentChips";
import { formatTime } from "./status";
import { fetchOn, isAgent, noAddressText, sendAddress } from "../lib/machines";
import { useNameOf, type Party } from "../lib/names";
import { useMachineChat } from "../lib/useEventStream";
import { MessageBody } from "./MessageBody";
import { pageToEnd } from "../lib/scroll";
import { plainPreview } from "../lib/plain";

interface TranscriptTurn {
  role: "user" | "assistant";
  text: string;
  timestamp: string;
  session_id: string;
  turn_id: string;
  tool_calls: { name: string; input: string }[];
  /** Who wrote a user turn; absent from an older daemon. */
  provenance?: Provenance;
}

/** Who wrote a user turn (docs/reference/http-api.md, "Who wrote a transcript turn"). */
export interface Provenance {
  sender: { kind: "peer" | "human" | "terminal" | "system" | "unknown"; name?: string; peer_id?: string; surface?: string };
  system_kind?: string;
  verified: boolean;
  message_kind?: string;
  message_id?: string;
  correlation_id?: string;
  /** What the message replies to (#717): an inbox item, an ask or a turn id. */
  in_reply_to?: string;
  delivered_as?: "push" | "nudge";
  body: string;
  attachments?: AttachmentRef[];
}

/** How a user turn is shown: who it is from, what to show, and how. */
export interface UserTurnView {
  label: string;
  body: string;
  /** "human" and "terminal" sit on the user's side; "peer" and "unknown" are messages in. */
  tone: "human" | "terminal" | "peer" | "unknown" | "system";
  unverified: boolean;
  attachments: AttachmentRef[];
}

/**
 * userTurnView reads a user turn's provenance. Without one (an older daemon)
 * the turn is shown as it always was. An unverified sender is the message's
 * own claim and is marked so.
 */
export function userTurnView(turn: { text: string; provenance?: Provenance }): UserTurnView {
  const p = turn.provenance;
  if (!p) return { label: "user", body: turn.text, tone: "human", unverified: false, attachments: [] };
  // The body is used as given, even when empty (an attachment-only message);
  // only a malformed payload without one falls back to the raw text.
  const body = p.body ?? turn.text;
  const attachments = p.attachments ?? [];
  switch (p.sender.kind) {
    case "system":
      return { label: (p.system_kind || "system").replace(/_/g, " "), body, tone: "system", unverified: false, attachments };
    case "terminal":
      return { label: "terminal", body, tone: "terminal", unverified: false, attachments };
    case "human": {
      const via = p.sender.surface ? ` via ${p.sender.surface}` : "";
      return { label: `${p.sender.name || "human"}${via}`, body, tone: "human", unverified: !p.verified, attachments };
    }
    case "peer":
      return { label: p.sender.name || "peer", body, tone: "peer", unverified: !p.verified, attachments };
    default:
      return { label: "unknown sender", body, tone: "unknown", unverified: true, attachments };
  }
}

interface PendingAsk {
  correlation_id: string;
  /** The send's conversation item, to read its state by. */
  item_id?: string;
  to_peer_id: string;
  preview: string;
  sent_at: number;
  /** Where the send stands, in the daemon's words (#767): "open" until it closes. */
  state: string;
  /** Why it closed, when the closer said (a decline's reason). */
  reason?: string;
  reply?: string;
  reply_from?: string;
  attachments?: AttachmentRef[];
}

interface SessionResumeControlResponse {
  ok: boolean;
  repowire_session_id: string;
  session_status: string;
  status: "active_executor" | "resume_available" | "unsupported" | "binding_unavailable";
  capability: "active_executor" | "supported" | "unsupported" | "unavailable";
  message: string;
  backend: string;
  runtime_session_id?: string | null;
  runtime_source_uri?: string | null;
  executor_peer_id?: string | null;
  executor_peer_name?: string | null;
  resume_capability: Record<string, unknown>;
  action?: "inspect" | "spawned";
  spawned_display_name?: string | null;
  tmux_session?: string | null;
  pane_id?: string | null;
}

interface SessionNotifyControlResponse {
  ok: boolean;
  delivery_state: "delivered" | "queued";
  reason: string;
}

interface TimelineSearchResult {
  cursor: string;
  target_id: string;
  item: {
    id: string;
    kind: "turn" | "delta_group";
    source: "history" | "realtime";
    timestamp: string;
    session_id: string;
    turn_id: string;
    role: "user" | "assistant";
    text: string;
    tool_calls: { name: string; input: string }[];
  };
  match: {
    start: number;
    end: number;
    snippet: string;
  };
}

interface TimelineSearchResponse {
  degraded: boolean;
  degradation_message: string;
  repowire_session_id?: string | null;
  results: TimelineSearchResult[];
}

interface TranscriptResponse {
  turns: TranscriptTurn[];
  next_before: string | null;
  repowire_session_id?: string | null;
}

const ACK_FRAME_RE = /^\[ack #([^\]\s]+) from @([^\]\s]+)\]\s?([\s\S]*)$/;

// The thread is the agent's one view; "info", the terminal and the advanced
// sub-pages (history, messages, MCP) are reached from its header, as in the app.
type PeerTab = "chat" | "info" | "terminal" | "mcp" | "history" | "messages";

/** Pending-turn group built from chat_turn_delta events. Synthetic client-side
 * shape — not a wire event — carrying a discriminator so the thread renderer
 * can branch without runtime probing. Declared up here (rather than next to
 * the renderer) because session-protection generics need it at component
 * scope. */
interface ChatTurnDeltaGroup {
  type: "chat_turn_delta_group";
  id: string;
  session_id?: string;
  turn_id: string;
  peer_id?: string;
  timestamp: string;
  text: string;
  tool_calls: { name: string; input: string }[];
}

interface HistoryTimelineTurn extends TranscriptTurn {
  type: "history_turn";
  id: string;
}

type ThreadItemEntry = Event | ChatTurnDeltaGroup | HistoryTimelineTurn | InboxThreadEntry | InboxReplyEntry;

type InboxReplyFn = (id: string, body: InboxReply) => Promise<{ action?: string; error?: string }>;

export function PeerView({
  peer,
  events,
  apiBase,
  onClose,
  onSent,
  editDescriptionSignal = 0,
  inboxItems = [],
  onInboxReply,
  forwardTargets = [],
  humanPeerId,
  conversationSignal = 0,
  machines,
  target,
  focusAsk = null,
}: {
  peer: Peer;
  events: Event[];
  apiBase: string;
  onClose: () => void;
  onSent: () => void;
  /** A change opens the description editor (the command palette). */
  editDescriptionSignal?: number;
  /** The human's inbox: the peer's asks, replies and notes sit in its thread. */
  inboxItems?: InboxItem[];
  onInboxReply?: InboxReplyFn;
  /** Who an item can be forwarded to. */
  forwardTargets?: ForwardTarget[];
  /** The human's peer id, to say "by you" when the human closed an item. */
  humanPeerId?: string;
  /** Bumped on every conversation change (the page's convSignal). */
  conversationSignal?: number;
  /** The owner's machines (GET /machines), for the info sheet. */
  machines?: Machine[];
  /**
   * The machine this agent runs on, when it is not the one answering the
   * dashboard: its transcript, search, pane, chat stream and messages are read there,
   * while sends and the inbox stay on home (rfcs/machines.md).
   */
  target?: string;
  /** The banner's jump: show this ask in the thread (seq repeats a jump). */
  focusAsk?: { correlationId: string; seq: number } | null;
}) {
  const bottomRef = useRef<HTMLDivElement>(null);
  // Home's records (inbox, asks, message events) say an agent on another
  // machine in parts (remote, from_remote, to_remote) beside an opaque id;
  // its own machine's chat events, read from that machine's stream, use the
  // bare id.
  const isThisAgent = useCallback(
    (id: string | undefined, ref: RemoteRef | undefined) => isAgent(id, ref, peer.peer_id, target),
    [peer.peer_id, target],
  );
  const machineChat = useMachineChat(apiBase, target, peer.peer_id);
  const threadEvents = useMemo(() => (machineChat.length ? [...events, ...machineChat] : events), [events, machineChat]);
  const [activeTab, setActiveTab] = useState<PeerTab>("chat");
  const metadataSession = typeof peer.metadata?.hook_session_id === "string"
    ? peer.metadata.hook_session_id
    : null;
  const [activeSessionState, setActiveSessionState] = useState<{ peerId: string; sessionId: string | null }>({
    peerId: peer.peer_id,
    sessionId: metadataSession,
  });
  const [activeRepowireSessionId, setActiveRepowireSessionId] = useState<string | null>(null);
  const activeSessionId = activeSessionState.peerId === peer.peer_id
    ? activeSessionState.sessionId
    : metadataSession;
  const activeSessionRef = useRef(activeSessionState);
  const [timelineTurns, setTimelineTurns] = useState<TranscriptTurn[]>([]);
  const [timelineNextBefore, setTimelineNextBefore] = useState<string | null>(null);
  const [timelineLoading, setTimelineLoading] = useState(false);
  const [timelineError, setTimelineError] = useState<string | null>(null);
  const [timelineInitialized, setTimelineInitialized] = useState(false);
  // The session whose first page has landed (or failed): a jump waits for it,
  // so turns arriving above its target don't push the target out of view.
  const [timelineLoadedFor, setTimelineLoadedFor] = useState<string | null>(null);
  // The thread's search is not on screen until asked for (Advanced), as the
  // app's thread has none.
  const [showSearch, setShowSearch] = useState(false);
  const [searchQuery, setSearchQuery] = useState("");
  const [searchResults, setSearchResults] = useState<TimelineSearchResult[]>([]);
  const [searchLoading, setSearchLoading] = useState(false);
  const [searchError, setSearchError] = useState<string | null>(null);
  const [searchDegradation, setSearchDegradation] = useState<string | null>(null);
  const [highlightTarget, setHighlightTarget] = useState<string | null>(null);
  const [pinnedSearchTurn, setPinnedSearchTurn] = useState<TranscriptTurn | null>(null);
  const timelineTopSentinelRef = useRef<HTMLDivElement>(null);
  const timelineItemRefs = useRef(new Map<string, HTMLDivElement>());
  const lastMetadataSessionRef = useRef<string | null>(metadataSession);
  const protectedNow = useIsPeerProtected(peer.peer_id);
  // Each jump (search result or banner ask) bumps jumpNonce; the highlight
  // effect scrolls once per jump, as soon as the target is in the thread, so
  // later events do not pull the view back and a repeat jump scrolls again.
  const [jumpNonce, setJumpNonce] = useState(0);
  const scrolledJumpRef = useRef(0);
  useEffect(() => {
    activeSessionRef.current = activeSessionState;
  }, [activeSessionState]);
  const commandActivity = useCommandActivity({ apiBase, machine: target, peerId: peer.peer_id,
    selectedRuntime: activeSessionId, metadataRuntime: metadataSession, events: target ? machineChat : events });
  const realtimeSessionIds = useMemo(() => {
    const ids: string[] = [];
    for (const event of threadEvents) {
      if (
        (event.type === "chat_turn" || event.type === "chat_turn_delta") &&
        event.peer_id === peer.peer_id &&
        event.session_id
      ) {
        ids.push(event.session_id);
      }
    }
    return ids;
  }, [threadEvents, peer.peer_id]);
  // The peer's open asks a typed answer can close, newest first: the composer
  // answers the newest ("Replying to"), as the app does. A choice question
  // (approvals included) needs an option, so it is answered by its chips.
  const replyAsks = useMemo(
    () =>
      inboxItems
        .filter((item) => isThisAgent(item.from_peer_id, item.from_remote) && isOpenAsk(item) && item.question?.kind !== "choice")
        .sort((a, b) => byTime({ timestamp: b.created_at }, { timestamp: a.created_at })),
    [inboxItems, isThisAgent],
  );
  const liveThread = useMemo(() => {
    const scopedEvents = threadEvents
      .filter((event) => {
        if (event.type === "chat_turn" || event.type === "chat_turn_delta") {
          if (event.peer_id !== peer.peer_id) return false;
          if (activeSessionId) return event.session_id === activeSessionId;
          return !event.session_id;
        }
        return isThisAgent(event.from_peer_id, event.from_remote) || isThisAgent(event.to_peer_id, event.to_remote);
      })
      .sort((a, b) => a.timestamp.localeCompare(b.timestamp));
    const turns = pinnedSearchTurn ? [...timelineTurns, pinnedSearchTurn] : timelineTurns;
    const merged = mergeTimeline(turns, scopedEvents, activeSessionId);
    const asks = peerInboxEntries(inboxItems, peer.peer_id, target);
    if (asks.length === 0) return merged;
    // An answer the agent's thread already shows as a turn stays there: a
    // transcript turn by its provenance, a live turn by the reply's frame.
    const answeredInTranscript = new Set(
      turns
        .filter((turn) => turn.role === "user" && turn.provenance?.sender.kind === "human" && turn.provenance.correlation_id)
        .map((turn) => turn.provenance?.correlation_id as string),
    );
    for (const event of scopedEvents) {
      if (event.type === "chat_turn" && event.role === "user") {
        for (const cid of framedReplyIds(event.text ?? "")) answeredInTranscript.add(cid);
      }
    }
    const replies = humanReplyEntries(asks, answeredInTranscript);
    // One ordering rule, as in the app: every entry sorts by its own time.
    return [...merged.filter((entry) => !shownAsInboxEntry(entry as Event, asks)), ...asks, ...replies].sort(byTime);
  }, [activeSessionId, threadEvents, isThisAgent, inboxItems, peer.peer_id, target, pinnedSearchTurn, timelineTurns]);

  const runSearch = useCallback(async () => {
    const q = searchQuery.trim();
    if (!q || searchLoading) return;
    setSearchLoading(true);
    setSearchError(null);
    setSearchDegradation(null);
    try {
      const url = new URL(
        `${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/timeline/search`,
        window.location.origin,
      );
      url.searchParams.set("q", q);
      url.searchParams.set("limit", "20");
      const res = await fetchOn(url.toString().replace(window.location.origin, ""), target, {
        credentials: "include",
      });
      if (!res.ok) {
        setSearchError(`Error ${res.status}`);
        return;
      }
      const data = (await res.json()) as TimelineSearchResponse;
      setSearchResults(data.results);
      setSearchDegradation(data.degraded ? data.degradation_message : null);
      setActiveRepowireSessionId(data.repowire_session_id || null);
    } catch (e) {
      setSearchError(e instanceof Error ? e.message : "Request failed");
    } finally {
      setSearchLoading(false);
    }
  }, [apiBase, peer.name, searchLoading, searchQuery, target]);

  // A reply's hint: back to the question it answers, ringed, as the banner does.
  const jumpTo = useCallback((key: string) => {
    setHighlightTarget(key);
    setJumpNonce((n) => n + 1);
  }, []);
  const jumpToAsk = useCallback((correlationId: string) => jumpTo(askTargetKey(correlationId)), [jumpTo]);

  // A Reply picked on a message, per peer: the composer answers it until it
  // is sent or dismissed.
  const [replyPicks, setReplyPicks] = useState<Record<string, ReplyTarget>>({});
  const pickReply = useCallback((target: ReplyTarget) => setReplyPicks((picks) => ({ ...picks, [peer.peer_id]: target })), [peer.peer_id]);
  // A send clears the pick it answered; a newer pick made meanwhile stays.
  const clearReplyPick = useCallback((peerId: string, id: string) => {
    setReplyPicks((picks) => {
      if (picks[peerId]?.id !== id) return picks;
      const next = { ...picks };
      delete next[peerId];
      return next;
    });
  }, []);
  // The pick as the inbox stands now: an ask answered elsewhere no longer
  // closes, and an item that is gone drops the pick.
  const replyPick = useMemo(() => {
    const pick = replyPicks[peer.peer_id];
    if (!pick || pick.via !== "inbox") return pick ?? null;
    const item = inboxItems.find((it) => it.id === pick.id);
    return item ? replyTargetFromInbox(item) : null;
  }, [inboxItems, peer.peer_id, replyPicks]);

  const jumpToSearchResult = useCallback((result: TimelineSearchResult) => {
    const targetKey = timelineKey(result.item.session_id, result.item.turn_id);
    if (!targetKey || result.item.kind !== "turn") return;
    setActiveTab("chat");
    setPinnedSearchTurn({
      role: result.item.role,
      text: result.item.text,
      timestamp: result.item.timestamp,
      session_id: result.item.session_id,
      turn_id: result.item.turn_id,
      tool_calls: result.item.tool_calls,
    });
    setHighlightTarget(targetKey);
    setJumpNonce((n) => n + 1);
    if (activeSessionRef.current.sessionId !== result.item.session_id) {
      setActiveSessionState({ peerId: peer.peer_id, sessionId: result.item.session_id });
    }
  }, [peer.peer_id]);

  const fetchTimelinePage = useCallback(
    async (before: string | null, sessionId: string | null) => {
      setTimelineLoading(true);
      setTimelineError(null);
      try {
        const url = new URL(
          `${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/transcript`,
          window.location.origin,
        );
        url.searchParams.set("limit", sessionId ? "50" : "1");
        if (sessionId) url.searchParams.set("session_id", sessionId);
        if (before) url.searchParams.set("before", before);
        const res = await fetchOn(url.toString().replace(window.location.origin, ""), target, {
          credentials: "include",
        });
        if (!res.ok) {
          setTimelineError(await readError(res, target));
          return;
        }
        const data = (await res.json()) as TranscriptResponse;
        if (!sessionId) {
          const currentSelection = activeSessionRef.current;
          if (
            data.turns[0]?.session_id &&
            currentSelection.peerId === peer.peer_id &&
            currentSelection.sessionId === null &&
            !lastMetadataSessionRef.current
          ) {
            setActiveSessionState({ peerId: peer.peer_id, sessionId: data.turns[0].session_id });
            setActiveRepowireSessionId(data.repowire_session_id || null);
          }
          return;
        }
        const currentSelection = activeSessionRef.current;
        if (currentSelection.peerId === peer.peer_id && currentSelection.sessionId === sessionId) {
          setActiveRepowireSessionId(data.repowire_session_id || null);
        }
        setTimelineTurns((prev) => {
          const seen = new Set(prev.map((turn) => `${turn.session_id}:${turn.turn_id}`));
          const next = [...prev];
          for (const turn of data.turns) {
            const key = `${turn.session_id}:${turn.turn_id}`;
            if (!seen.has(key)) {
              seen.add(key);
              next.push(turn);
            }
          }
          return next;
        });
        setTimelineNextBefore(data.next_before);
      } catch (e) {
        setTimelineError(e instanceof Error ? e.message : "Request failed");
      } finally {
        setTimelineLoading(false);
        setTimelineInitialized(true);
        if (sessionId) setTimelineLoadedFor(sessionId);
      }
    },
    [apiBase, peer.name, peer.peer_id, target],
  );

  useEffect(() => {
    lastMetadataSessionRef.current = metadataSession;
    setActiveSessionState({ peerId: peer.peer_id, sessionId: metadataSession });
    setTimelineTurns([]);
    setPinnedSearchTurn(null);
    setTimelineNextBefore(null);
    setTimelineError(null);
    setTimelineInitialized(false);
    setActiveRepowireSessionId(null);
    setSearchQuery("");
    setSearchResults([]);
    setSearchError(null);
    setSearchDegradation(null);
    setHighlightTarget(null);
    // Sticky selection resets only on peer changes; metadata changes are handled below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [peer.peer_id]);

  useEffect(() => {
    if (!metadataSession || metadataSession === lastMetadataSessionRef.current) return;
    lastMetadataSessionRef.current = metadataSession;
    setActiveSessionState({ peerId: peer.peer_id, sessionId: metadataSession });
    setTimelineTurns([]);
    setPinnedSearchTurn(null);
    setTimelineNextBefore(null);
    setTimelineError(null);
    setTimelineInitialized(false);
    setActiveRepowireSessionId(null);
  }, [metadataSession, peer.peer_id]);

  useEffect(() => {
    if (activeSessionId || realtimeSessionIds.length === 0) return;
    setActiveSessionState({
      peerId: peer.peer_id,
      sessionId: realtimeSessionIds[realtimeSessionIds.length - 1],
    });
  }, [activeSessionId, peer.peer_id, realtimeSessionIds]);

  useEffect(() => {
    setTimelineTurns([]);
    setTimelineNextBefore(null);
    setTimelineError(null);
    setTimelineInitialized(false);
    setTimelineLoadedFor(null);
    setActiveRepowireSessionId(null);
    void fetchTimelinePage(null, activeSessionId);
  }, [activeSessionId, fetchTimelinePage]);

  useEffect(() => {
    const el = timelineTopSentinelRef.current;
    if (!el || !activeSessionId || !timelineNextBefore || timelineLoading) return;
    const obs = new IntersectionObserver(
      (entries) => {
        if (entries[0]?.isIntersecting) void fetchTimelinePage(timelineNextBefore, activeSessionId);
      },
      { rootMargin: "100px" },
    );
    obs.observe(el);
    return () => obs.disconnect();
  }, [activeSessionId, fetchTimelinePage, timelineLoading, timelineNextBefore]);

  // While the peer is protected (e.g. unsubmitted compose draft), freeze the
  // rendered thread so new SSE events don't reorder/clobber it mid-compose.
  // The snapshot lives in the protection store keyed by peer_id; markProtected
  // captures it via a provider closure that we register here, so capture
  // happens on the synchronous input/store-update path (setDraftText), never
  // from this component's render. The snapshot survives peer switches and is
  // released by the store when the last protection source for this peer
  // clears.
  const frozenFromStore = useFrozenThread<ThreadItemEntry>(peer.peer_id);
  const liveThreadRef = useRef(liveThread);
  // Layout-effect timing: run before browser paint so that by the time the
  // user can interact (or any post-commit setDraftText fires), the ref and
  // provider already reflect the just-committed thread. A passive useEffect
  // here leaves a window where markProtected could capture a stale thread.
  useLayoutEffect(() => {
    liveThreadRef.current = liveThread;
  }, [liveThread]);
  useLayoutEffect(() => {
    // Register a provider closure (over the ref) so markProtected — called
    // from the synchronous setDraftText path — can capture the latest
    // liveThread without us writing to the store from this component's
    // render. Layout-effect ensures the provider is registered before paint
    // and therefore before any post-commit user input.
    return registerSnapshotProvider<ThreadItemEntry>(peer.peer_id, () => liveThreadRef.current);
  }, [peer.peer_id]);
  const thread = protectedNow && frozenFromStore ? frozenFromStore : liveThread;
  // A message's hint row: what its in_reply_to names, only when this thread
  // shows it (a jump needs something to land on).
  const shown = useMemo(() => {
    const items: InboxItem[] = [];
    const turns: ReplyableTurn[] = [];
    for (const entry of thread) {
      if (entry.type === "inbox_entry") items.push(entry.item);
      else if (entry.type === "history_turn" || entry.type === "chat_turn") turns.push(entry as ReplyableTurn);
    }
    return { items, turns };
  }, [thread]);
  const replyLink = useCallback((ref?: string) => (ref ? resolveReplyRef(ref, shown.items, shown.turns) : null), [shown]);

  // New messages pull the view down to the bottom, except after a jump (inbox
  // banner or search): that parks the view on its target and holds it there
  // until the reader scrolls back down to the newest message.
  const holdJumpRef = useRef(false);
  const bottomSeenRef = useRef<boolean | null>(null);
  const toNewest = () => {
    bottomRef.current?.scrollIntoView({ block: "end" });
    pageToEnd();
  };
  useEffect(() => {
    const el = bottomRef.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    bottomSeenRef.current = null;
    const obs = new IntersectionObserver((entries) => {
      const visible = entries[entries.length - 1]?.isIntersecting ?? false;
      if (visible && bottomSeenRef.current === false) holdJumpRef.current = false;
      bottomSeenRef.current = visible;
    });
    obs.observe(el);
    return () => obs.disconnect();
  }, [activeTab]);
  useEffect(() => {
    holdJumpRef.current = false;
  }, [peer.peer_id]);

  useEffect(() => {
    if (protectedNow || holdJumpRef.current) return;
    toNewest();
  }, [thread.length, protectedNow]);

  // Rows that grow after the first paint (a font swapping in, a resize that
  // rewraps a table) keep a reader at the newest message there, not short of
  // it; one reading further up stays put.
  useEffect(() => {
    // The rows (which grow) and the scroller round them (which a resize changes).
    const content = bottomRef.current?.parentElement;
    const viewport = content?.parentElement;
    if (!content || !viewport || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (protectedNow || holdJumpRef.current || bottomSeenRef.current === false) return;
      toNewest();
    });
    observer.observe(content);
    observer.observe(viewport);
    return () => observer.disconnect();
  }, [activeTab, protectedNow]);

  // The banner's jump: the chat tab, scrolled to the ask and ringed. An effect
  // declared after the peer-change reset above, which clears the highlight.
  useEffect(() => {
    if (!focusAsk) return;
    // eslint-disable-next-line react-hooks/set-state-in-effect -- runs once per jump, after the reset
    setActiveTab("chat");
    setHighlightTarget(askTargetKey(focusAsk.correlationId));
    setJumpNonce((n) => n + 1);
  }, [focusAsk]);

  const threadSettled = activeSessionId ? timelineLoadedFor === activeSessionId : !timelineLoading;
  useEffect(() => {
    if (!highlightTarget || scrolledJumpRef.current === jumpNonce || !threadSettled) return;
    const timeout = window.setTimeout(() => {
      const el = timelineItemRefs.current.get(highlightTarget);
      if (!el) return;
      el.scrollIntoView({ block: "center" });
      scrolledJumpRef.current = jumpNonce;
      holdJumpRef.current = true;
      bottomSeenRef.current = null; // only a scroll after the jump can release it
    }, 0);
    return () => window.clearTimeout(timeout);
  }, [highlightTarget, jumpNonce, thread, threadSettled]);

  // Reset to chat when switching peers so the tab choice doesn't leak across selections.
  useEffect(() => {
    setActiveTab("chat");
    setShowSearch(false);
    setDescribing(false);
  }, [peer.peer_id]);
  // The palette's "Set description" opens the info view with the editor
  // showing, for that visit only.
  // Each run remounts the info view (describeSeq keys it) and is shown once.
  const [seenDescribe, setSeenDescribe] = useState(editDescriptionSignal);
  const [describeSeq, setDescribeSeq] = useState(0);
  const [describing, setDescribing] = useState(false);
  if (editDescriptionSignal !== seenDescribe) {
    setSeenDescribe(editDescriptionSignal);
    setDescribeSeq((n) => n + 1);
    setDescribing(true);
    setActiveTab("info");
  }



  return (
    <>
      {activeTab === "chat" && (
      <div className="sticky top-[var(--topbar-offset)] z-10 flex items-center gap-3 border-b border-border-faint bg-surface-dim px-4 py-3 md:static md:px-6">
        <button
          onClick={onClose}
          aria-label="Back to agents"
          className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-outline transition-colors hover:bg-surface-container-high hover:text-on-surface"
        >
          <ArrowLeft className="h-4 w-4" />
        </button>
        <div className="min-w-0 flex-1">
          <h1 className="truncate font-headline text-lg font-semibold text-on-surface">{peerName(peer)}</h1>
          <p className="truncate font-mono text-[11px] text-outline">
            <span className={cn("mr-1.5 inline-block h-2 w-2 rounded-full align-middle", statusDot(peer.status))} />
            {peer.status === "offline" && peer.last_seen ? `Last seen ${timeAgo(peer.last_seen)}` : activityLabel(peer)}
          </p>
        </div>
        <button
          onClick={() => setActiveTab("terminal")}
          aria-label="Terminal"
          title="Terminal"
          className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full border border-border text-outline transition-colors hover:bg-surface-container-high hover:text-on-surface"
        >
          <TerminalSquare className="h-4 w-4" />
        </button>
        <button
          onClick={() => {
            setDescribing(false);
            setActiveTab("info");
          }}
          aria-label="Agent info"
          title="Agent info"
          className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full border border-border text-outline transition-colors hover:bg-surface-container-high hover:text-on-surface"
        >
          <Info className="h-4 w-4" />
        </button>
      </div>
      )}

      {activeTab === "chat" ? (
        <>
          <div className="min-h-0 flex-1 px-4 py-4 md:overflow-y-auto md:px-6">
            {activeSessionId && timelineNextBefore && (
              <div ref={timelineTopSentinelRef} className="py-2 text-center font-mono text-[10px] text-outline">
                {timelineLoading ? "loading older…" : "scroll up for older"}
              </div>
            )}
            {timelineError && (
              <div className="mb-2 flex items-center gap-2 font-mono text-xs text-error">
                <AlertCircle className="h-3.5 w-3.5" />
                <span>{timelineError}</span>
              </div>
            )}
            {showSearch && (
            <TimelineSearch
              query={searchQuery}
              results={searchResults}
              loading={searchLoading}
              error={searchError}
              degradation={searchDegradation}
              onQueryChange={setSearchQuery}
              onSearch={runSearch}
              onJump={jumpToSearchResult}
            />
            )}
            <div data-testid="thread-content">
            {thread.length === 0 && commandActivity.rows.length === 0 ? (
              <div className="py-10 font-mono text-xs leading-6 text-outline">
                {timelineLoading && !timelineInitialized ? (
                  <>&gt; loading…</>
                ) : (
                  <>
                    &gt; no messages with {peerName(peer)}.<br />
                    <span>send one to begin a query.</span>
                  </>
                )}
              </div>
            ) : (
              thread.map((event) => {
                const targetKey = entryTargetKey(event);
                const isHighlighted = targetKey !== null && targetKey === highlightTarget;
                return (
                  <div
                    key={event.id}
                    ref={(node) => {
                      if (!targetKey) return;
                      if (node) timelineItemRefs.current.set(targetKey, node);
                      else timelineItemRefs.current.delete(targetKey);
                    }}
                    data-testid={targetKey ? `timeline-${targetKey}` : undefined}
                    className={cn(
                      "rounded-sm transition-shadow",
                      isHighlighted && "ring-2 ring-primary/70 ring-offset-2 ring-offset-surface-dim",
                    )}
                  >
                    {event.type === "inbox_entry" ? (
                      <InboxThreadItem item={event.item} peer={peer} apiBase={apiBase} onReply={onInboxReply} onPickReply={onInboxReply ? pickReply : undefined} agents={forwardTargets} humanPeerId={humanPeerId} />
                    ) : event.type === "inbox_reply" ? (
                      <HumanReplyItem item={event.item} onJump={jumpToAsk} />
                    ) : event.type === "chat_turn_delta_group" ? (
                      <StreamingTurnItem group={event} peer={peer} />
                    ) : event.type === "history_turn" ? (
                      <HistoryTurn turn={event} peer={peer} apiBase={apiBase} replyLink={replyLink(event.provenance?.in_reply_to)} onJump={jumpTo} onPickReply={pickReply} />
                    ) : (
                      <ThreadItem
                        event={event as Event}
                        peer={peer}
                        apiBase={apiBase}
                        onPickReply={pickReply}
                      />
                    )}
                  </div>
                );
              })
            )}
            {commandActivity.rows.length > 0 && <div data-testid="command-activity" className="min-w-0">
              <p className="text-xs text-outline">Observed activity · {commandActivity.note}</p>
              {commandActivity.clipped && <p className="text-xs text-outline">Observation window clipped; coverage remains partial.</p>}
              <p className="text-xs text-outline">Legacy tool summaries remain separate; they may describe the same work.</p>
              {commandActivity.rows.map((row) => <CommandActivity key={`${commandActivity.scopeKey}:${row.id}`} row={row} />)}
            </div>}
            {commandActivity.rows.length === 0 && commandActivity.note && <p className="text-xs text-outline">{commandActivity.note}</p>}
            <div ref={bottomRef} />
            </div>
          </div>

          {/* Session controls act on the agent's own machine: home can't. */}
          {!target && (
            <SessionCommandPanel
              peer={peer}
              apiBase={apiBase}
              repowireSessionId={activeRepowireSessionId}
              onSent={onSent}
            />
          )}
          <ComposeBar
            peer={peer}
            target={target}
            apiBase={apiBase}
            events={events}
            onSent={onSent}
            replyAsks={replyAsks}
            onInboxReply={onInboxReply}
            replyPick={replyPick}
            onClearReplyPick={clearReplyPick}
            conversationSignal={conversationSignal}
          />
        </>
      ) : activeTab === "terminal" ? (
        <TerminalView peer={peer} apiBase={apiBase} machine={target} onBack={() => setActiveTab("chat")} />
      ) : activeTab === "info" ? (
        <AgentInfo
          key={`${peer.peer_id}:${describeSeq}`}
          peer={peer}
          apiBase={apiBase}
          machine={machines?.find((m) => (target ? m.id === target : m.self))}
          remote={Boolean(target)}
          onMachine={target ?? machines?.find((m) => m.self)?.id}
          onBack={() => {
            setDescribing(false);
            setActiveTab("chat");
          }}
          onOpen={setActiveTab}
          onSearch={() => {
            setShowSearch(true);
            setActiveTab("chat");
          }}
          onChanged={onSent}
          onUnregistered={onClose}
          describing={describing}
          onDescribeShown={() => setDescribing(false)}
        />
      ) : (
        <SubPage title={activeTab === "history" ? "History" : activeTab === "messages" ? "Messages" : "MCP servers"} onBack={() => setActiveTab("info")}>
          {activeTab === "history" ? (
            <HistoryPane peer={peer} apiBase={apiBase} target={target} />
          ) : activeTab === "messages" ? (
            <PeerMessages key={peer.peer_id} peer={peer} apiBase={apiBase} target={target} />
          ) : (
            <McpPanel peer={peer} apiBase={apiBase} />
          )}
        </SubPage>
      )}
    </>
  );
}

/** A page reached from the info view, with a way back to it. */
function SubPage({ title, onBack, children }: { title: string; onBack: () => void; children: React.ReactNode }) {
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex items-center gap-3 border-b border-border-faint bg-surface-dim px-4 py-3 md:px-6">
        <button onClick={onBack} aria-label="Back to agent info" className="flex h-8 w-8 items-center justify-center rounded-full text-outline hover:bg-surface-container-high hover:text-on-surface">
          <ArrowLeft className="h-4 w-4" />
        </button>
        <h2 className="text-sm font-semibold text-on-surface">{title}</h2>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto">{children}</div>
    </div>
  );
}

/**
 * A failed read in words. Another machine that went away answers 404
 * machine_offline: say which machine is offline, as the app does.
 */
async function readError(res: Response, machine?: string): Promise<string> {
  const body = (await res.json().catch(() => null)) as { error?: string } | null;
  if (body?.error === "machine_offline") return `${machine ?? "That machine"} is offline`;
  // A daemon reached directly (not through the relay) refuses a read aimed at another machine.
  if (body?.error === "machine_mismatch") return `This dashboard talks to one machine directly; open it through the relay to read ${machine ?? "that machine"}`;
  return `Error ${res.status}`;
}

function InfoRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex gap-4 border-b border-border-faint py-2 text-sm">
      <dt className="w-24 shrink-0 text-outline">{label}</dt>
      <dd className="min-w-0 flex-1 select-text break-words text-on-surface [overflow-wrap:anywhere]">{children || <span className="text-outline">-</span>}</dd>
    </div>
  );
}

/**
 * The agent's details, as the app's "i" sheet: who and where it is, and a
 * read-only share link. What only the web can do (edit the description,
 * restart, fork, unregister, the editor, MCP servers, history) sits under
 * Advanced, collapsed.
 */
function AgentInfo({
  peer,
  apiBase,
  onBack,
  onOpen,
  onSearch,
  onChanged,
  onUnregistered,
  describing,
  onDescribeShown,
  machine,
  remote = false,
  onMachine,
}: {
  peer: Peer;
  apiBase: string;
  /** The machine it runs on, by id: the one it was read from, else the one
   *  answering. Absent without /machines: then no machine is named. */
  onMachine?: string;
  /** The agent runs on another machine: what acts on its machine isn't offered from here. */
  remote?: boolean;
  /** The agent's machine as GET /machines describes it, when known. */
  machine?: Machine;
  onBack: () => void;
  onOpen: (tab: PeerTab) => void;
  onSearch: () => void;
  onChanged: () => void;
  onUnregistered: () => void;
  /** Opened by the palette's "Set description": Advanced open, editing. */
  describing: boolean;
  onDescribeShown: () => void;
}) {
  const [share, setShare] = useState<{ id: string; url: string } | null>(null);
  const [shareError, setShareError] = useState<string | null>(null);
  const [sharing, setSharing] = useState(false);
  const [copied, setCopied] = useState(false);
  const [unregistering, setUnregistering] = useState(false);
  const [unregisterError, setUnregisterError] = useState<string | null>(null);
  const { folder, parent } = peer.path ? shortPath(peer.path) : { folder: "", parent: "" };
  const label = peerLabel(peer);
  // Read once: the palette's run opens Advanced for this mount only, and it
  // stays open after the flag is cleared.
  const [openOnMount] = useState(describing);
  // Shown once, by the mount the palette asked for (see describeSeq).
  useEffect(() => {
    if (describing) onDescribeShown();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // A link made earlier (from here, the app or the CLI) is shown, so it can
  // be stopped: the relay lists every live link.
  useEffect(() => {
    let live = true;
    void fetch(`${apiBase}/shares`)
      .then(async (res) => (res.ok ? res.json() : []))
      .then((links: Record<string, unknown>[]) => {
        if (!live || !Array.isArray(links)) return;
        // A link names its peer by id; only one from a daemon too old to
        // record the id is matched by name (#652).
        const mine = links.find(
          (l) =>
            typeof l.url === "string" &&
            (l.permissions === undefined || l.permissions === "ro") &&
            (l.peer_id ? l.peer_id === peer.peer_id : l.peer_name === peer.peer_id || l.peer_name === label),
        );
        if (mine) setShare((cur) => cur ?? { id: String(mine.share_id ?? ""), url: String(mine.url) });
      })
      .catch(() => undefined);
    return () => {
      live = false;
    };
  }, [apiBase, peer.peer_id, label]);

  const createShare = async () => {
    setSharing(true);
    setShareError(null);
    try {
      const res = await fetch(`${apiBase}/shares`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ peer_name: peer.peer_id, permissions: "ro" }),
      });
      const body = await res.json().catch(() => ({}));
      if (!res.ok || typeof body.url !== "string") throw new Error(typeof body.detail === "string" ? body.detail : `Error ${res.status}`);
      setShare({ id: String(body.share_id ?? ""), url: body.url });
    } catch (error) {
      setShareError(error instanceof Error ? error.message : "Could not create a link");
    } finally {
      setSharing(false);
    }
  };
  const stopSharing = async () => {
    if (!share) return;
    setShareError(null);
    try {
      if (!share.id) throw new Error("this link has no id to stop it by; revoke it with repowire share list / revoke");
      const res = await fetch(`${apiBase}/shares/${encodeURIComponent(share.id)}`, { method: "DELETE" });
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        throw new Error(typeof body.detail === "string" ? body.detail : `Error ${res.status}`);
      }
      setShare(null);
    } catch (error) {
      // The link is still live: say so, and keep offering to stop it.
      setShareError(`Not stopped: ${error instanceof Error ? error.message : "the daemon did not answer"}`);
    }
  };
  const copyShare = async () => {
    if (!share) return;
    try {
      await navigator.clipboard.writeText(share.url);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch {
      // the link stays selectable
    }
  };

  const unregister = async () => {
    if (!window.confirm(`Unregister @${peerLabel(peer)}? This retires the current peer identity, even if its agent process is still running.`)) return;
    setUnregistering(true);
    setUnregisterError(null);
    try {
      const res = await fetch(`${apiBase}/peers/${encodeURIComponent(peer.peer_id)}`, { method: "DELETE", credentials: "include" });
      if (!res.ok) throw new Error((await res.text()) || `Error ${res.status}`);
      onChanged();
      onUnregistered();
    } catch (error) {
      setUnregisterError(error instanceof Error ? error.message : "Failed to unregister agent");
    } finally {
      setUnregistering(false);
    }
  };


  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="agent-info">
      <div className="sticky top-[var(--topbar-offset)] z-10 flex items-center gap-3 border-b border-border-faint bg-surface-dim px-4 py-3 md:static md:px-6">
        <button onClick={onBack} aria-label="Back to the thread" className="flex h-8 w-8 items-center justify-center rounded-full text-outline hover:bg-surface-container-high hover:text-on-surface">
          <ArrowLeft className="h-4 w-4" />
        </button>
        <h2 className="text-sm font-semibold text-on-surface">{peerName(peer)}</h2>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-3 md:px-6">
        <dl>
          <InfoRow label="Status">{activityLabel(peer)}</InfoRow>
          <InfoRow label="Focus">{peer.description}</InfoRow>
          <InfoRow label="Machine">
            {onMachine}
            {machine && (
              <span className="ml-2 text-xs text-outline" data-testid="info-machine">
                {[machine.kind || "daemon", machine.version, machine.home ? "home" : null].filter(Boolean).join(" · ")}
              </span>
            )}
          </InfoRow>
          <InfoRow label="Folder">{peer.path}</InfoRow>
          <InfoRow label="Circle">
            {peer.circle}
            {peer.circle_shared === false && (
              <span className="ml-2 inline-block align-middle">
                <LocalOnly />
              </span>
            )}
          </InfoRow>
          {/* Where a send goes, as its daemon gives it (none: by name here). */}
          <InfoRow label="Address">{peer.address ?? `@${peerLabel(peer)}`}</InfoRow>
          <InfoRow label="Runtime">{peer.backend}</InfoRow>
          <InfoRow label="Model">{peer.model}</InfoRow>
          <InfoRow label="Peer ID">{peer.peer_id}</InfoRow>
        </dl>

        {remote && (
          <p className="mt-4 text-xs text-outline" data-testid="remote-note">
            {peerName(peer)} runs on {onMachine}. You can read and message it from here; to share, restart, fork or
            change it, use the dashboard on {onMachine}.
          </p>
        )}
        <div className={cn("mt-4 space-y-2", remote && "hidden")}>
          {share ? (
            <div className="rounded-md border border-border-faint bg-surface-container-low p-2 text-xs">
              <p className="mb-1 text-outline">Read-only link to this conversation:</p>
              <p className="select-all break-all font-mono text-on-surface">{share.url}</p>
              <div className="mt-2 flex gap-3">
                <button onClick={() => void copyShare()} className="inline-flex items-center gap-1 text-primary hover:underline">
                  <Copy className="h-3 w-3" /> {copied ? "copied" : "copy"}
                </button>
                <button onClick={() => void stopSharing()} className="text-outline hover:text-error">stop sharing</button>
              </div>
            </div>
          ) : (
            <button onClick={() => void createShare()} disabled={sharing} className="inline-flex items-center gap-2 text-sm text-primary hover:underline disabled:opacity-50">
              <Link2 className="h-4 w-4" /> {sharing ? "Creating a link…" : "Share a link to this conversation"}
            </button>
          )}
          {shareError && <p role="alert" className="text-xs text-error">{shareError}</p>}
        </div>

        <details open={openOnMount || undefined} className="group mt-6 rounded-md border border-border-faint">
          <summary className="flex cursor-pointer list-none items-center gap-2 px-3 py-2 text-sm text-outline hover:text-on-surface">
            <ChevronDown className="h-4 w-4 transition-transform group-open:rotate-180" /> Advanced
          </summary>
          <div className="space-y-3 border-t border-border-faint px-3 py-3">
            {!remote && <PeerDescription key={peer.peer_id} peer={peer} apiBase={apiBase} onSaved={onChanged} startEditing={openOnMount} />}
            <div className="flex flex-wrap items-center gap-2 font-mono text-[11px] text-outline">
              {peer.path ? <PathCopyButton path={peer.path} parent={parent} folder={folder} /> : null}
              <GitStatusBadge status={peer.metadata?.git_status} />
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <CopyPeerName peer={peer} />
              {!remote && (
                <>
                  {peer.path ? <OpenInEditorButton path={peer.path} /> : null}
                  <ForkBackendControl peer={peer} apiBase={apiBase} onForked={onChanged} />
                  <RestartPeerControl peer={peer} apiBase={apiBase} onRestarted={onChanged} />
                </>
              )}
              <button
                hidden={remote}
                onClick={() => void unregister()}
                disabled={unregistering}
                aria-label="Unregister agent"
                title="Unregister agent"
                className="flex h-8 w-8 items-center justify-center rounded border border-border text-outline transition-colors hover:border-error/50 hover:bg-error/10 hover:text-error disabled:cursor-wait disabled:opacity-50"
              >
                {unregistering ? <RefreshCw className="h-4 w-4 animate-spin" /> : <Trash2 className="h-4 w-4" />}
              </button>
            </div>
            {unregisterError && <p role="alert" className="font-mono text-xs text-error">{unregisterError}</p>}
            <nav className="flex flex-col divide-y divide-border-faint rounded border border-border-faint text-sm">
              <button onClick={onSearch} className="px-3 py-2 text-left text-on-surface hover:bg-surface-container-high">Search the thread</button>
              <button onClick={() => onOpen("history")} className="px-3 py-2 text-left text-on-surface hover:bg-surface-container-high">History</button>
              <button onClick={() => onOpen("messages")} className="px-3 py-2 text-left text-on-surface hover:bg-surface-container-high">Messages</button>
              {!remote && (
                <button onClick={() => onOpen("mcp")} className="px-3 py-2 text-left text-on-surface hover:bg-surface-container-high">MCP servers</button>
              )}
            </nav>
          </div>
        </details>
      </div>
    </div>
  );
}

function TimelineSearch({
  query,
  results,
  loading,
  error,
  degradation,
  onQueryChange,
  onSearch,
  onJump,
}: {
  query: string;
  results: TimelineSearchResult[];
  loading: boolean;
  error: string | null;
  degradation: string | null;
  onQueryChange: (value: string) => void;
  onSearch: () => void;
  onJump: (result: TimelineSearchResult) => void;
}) {
  return (
    <div className="mb-4 border border-border-faint bg-surface-container-lowest p-2.5">
      <form
        className="flex items-center gap-2"
        onSubmit={(event) => {
          event.preventDefault();
          onSearch();
        }}
      >
        <Search className="h-4 w-4 shrink-0 text-outline" aria-hidden="true" />
        <input
          value={query}
          onChange={(event) => onQueryChange(event.target.value)}
          placeholder="Search conversation…"
          aria-label="Search conversation"
          className="min-w-0 flex-1 bg-transparent font-mono text-xs text-on-surface outline-none placeholder:text-outline"
        />
        <button
          type="submit"
          disabled={!query.trim() || loading}
          className="flex h-7 shrink-0 items-center rounded border border-border-faint px-2 font-mono text-[10px] uppercase tracking-[0.14em] text-outline hover:bg-surface-container-high hover:text-on-surface disabled:opacity-40"
        >
          {loading ? "searching" : "search"}
        </button>
      </form>
      {(error || degradation) && (
        <div className={cn("mt-2 flex items-start gap-2 font-mono text-[11px]", error ? "text-error" : "text-outline")}>
          <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>{error || degradation}</span>
        </div>
      )}
      {results.length > 0 && (
        <div className="mt-2 max-h-44 overflow-y-auto border-t border-border-faint pt-2">
          {results.map((result) => (
            <button
              key={`${result.cursor}-${result.item.source}-${result.item.id}`}
              type="button"
              onClick={() => onJump(result)}
              className="mb-1 block w-full rounded border border-transparent px-2 py-1.5 text-left font-mono text-xs hover:border-border-faint hover:bg-surface-container-high"
            >
              <span className="block text-[10px] uppercase tracking-[0.14em] text-outline">
                {result.item.session_id} / {result.item.role} / {formatTime(result.item.timestamp)}
              </span>
              <span className="mt-0.5 line-clamp-2 block text-on-surface-variant">
                {result.match.snippet}
              </span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

/** A tag over an agent's message: what it needs from you, or what it was. */
function inboxTag(item: InboxItem, humanPeerId: string | undefined, name: (party: Party) => string): { text: string; tone: string } {
  const resolved = resolutionLabel(item, humanPeerId, name);
  if (resolved) return { text: resolved, tone: "text-outline" };
  // What needs you is amber on every view.
  if (isOpenAsk(item)) return { text: "Needs you", tone: "text-warning" };
  if (item.kind === "ask") return { text: "Answered", tone: "text-outline" };
  if (item.kind === "answer") return { text: "Reply", tone: "text-primary" };
  return { text: "Message", tone: "text-primary" };
}

/** The first words of a message, for a reply's hint row. */
function excerpt(text: string, max = 60): string {
  return plainPreview(text, max);
}

/** Reply on one message: the composer then answers that message. */
function ReplyButton({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={`Reply to ${label}`}
      title="Reply to this message"
      className="flex items-center gap-1 rounded px-1 normal-case tracking-normal text-outline hover:bg-surface-container-high hover:text-on-surface focus-visible:opacity-100 [@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-hover:opacity-100"
    >
      <Reply className="h-3 w-3" aria-hidden="true" />
      <span>Reply</span>
    </button>
  );
}

/**
 * A reply's hint row: the first words of what it answers, which jump back to
 * it. When the thread does not show the original, it only says it is a reply.
 */
function ReplyHint({ link, onJump }: { link: ReplyLink | null; onJump: (key: string) => void }) {
  if (!link) {
    return (
      <div className="mb-1.5 flex items-center gap-1.5 border-l-2 border-outline/50 pl-2 text-[11px] leading-5 text-outline" data-testid="reply-hint">
        <CornerUpLeft className="h-3 w-3 shrink-0" aria-hidden="true" />
        <span>reply to an earlier message</span>
      </div>
    );
  }
  return (
    <button
      type="button"
      data-testid="reply-hint"
      onClick={() => onJump(link.key)}
      className="mb-1.5 flex w-full items-center gap-1.5 border-l-2 border-outline/50 pl-2 text-left text-[11px] leading-5 text-outline hover:text-on-surface"
      aria-label={`Show the message this replies to: ${excerpt(link.text)}`}
    >
      <CornerUpLeft className="h-3 w-3 shrink-0" aria-hidden="true" />
      <span className="truncate">{excerpt(link.text)}</span>
    </button>
  );
}

/**
 * The human's answer to an ask, on their side of the thread at the time they
 * answered, under a hint naming the question; the hint jumps back to it.
 */
function HumanReplyItem({ item, onJump }: { item: InboxItem; onJump: (correlationId: string) => void }) {
  const via = item.reply_surface && item.reply_surface !== "dashboard" && item.reply_surface !== "api" ? ` via ${item.reply_surface}` : "";
  return (
    <div className="mb-4 flex flex-col items-end" data-inbox-reply={item.id}>
      <div className="mb-1 font-mono text-[10px] font-medium uppercase tracking-[0.14em] text-outline">
        you{via} · <When at={item.replied_at ?? item.created_at} />
      </div>
      <div className="max-w-[82%] min-w-0 rounded border-r-2 border-primary/40 bg-primary/5 p-3 font-mono text-[13px] leading-6 text-on-surface [overflow-wrap:anywhere]">
        {item.correlation_id ? (
          <button
            type="button"
            onClick={() => onJump(item.correlation_id as string)}
            className="mb-1.5 flex w-full items-center gap-1.5 border-l-2 border-outline/50 pl-2 text-left text-[11px] leading-5 text-outline hover:text-on-surface"
            aria-label={`Show the question: ${excerpt(item.text)}`}
          >
            <CornerUpLeft className="h-3 w-3 shrink-0" aria-hidden="true" />
            <span className="truncate">{excerpt(item.text)}</span>
          </button>
        ) : null}
        <MessageBody text={item.reply_text ?? ""} />
      </div>
    </div>
  );
}

/**
 * What the peer sent the human, in its thread at the time it was sent (the
 * app's rule). An open ask carries its quick answers as chips under it; a
 * written answer goes through the Inbox. An answered ask stays where it was.
 */
function InboxThreadItem({
  item,
  peer,
  apiBase,
  onReply,
  onPickReply,
  agents = [],
  humanPeerId,
}: {
  item: InboxItem;
  peer: Peer;
  apiBase: string;
  onReply?: InboxReplyFn;
  onPickReply?: (target: ReplyTarget) => void;
  agents?: ForwardTarget[];
  humanPeerId?: string;
}) {
  const name = useNameOf();
  const [pending, setPending] = useState(false);
  const [forwarding, setForwarding] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Answered here: the item may sit in a frozen thread (a draft is unsent) and
  // not update, so the chips go as soon as an answer lands.
  const [answered, setAnswered] = useState(false);
  const open = isOpenAsk(item) && !answered;
  const tag = answered ? { text: "Answered", tone: "text-outline" } : inboxTag(item, humanPeerId, name);
  const options = item.question?.options ?? [];

  const run = async (act: () => Promise<{ error?: string }>) => {
    setPending(true);
    setError(null);
    try {
      const result = await act();
      if (result.error) setError(result.error);
      else setAnswered(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Reply failed");
    } finally {
      setPending(false);
    }
  };
  // A chip that names an option or a text goes through the Inbox's reply (it
  // reloads the Inbox); Deny names no option and answers with its outcome.
  const answer = (a: AskAnswer) =>
    run(() =>
      a.outcome || !onReply
        ? answerAsk(apiBase, item, a)
        : onReply(item.id, a.option_id ? { option_id: a.option_id } : { text: a.text ?? "" }),
    );

  return (
    <div className="group mb-4 flex flex-col items-start" data-inbox-item={item.id}>
      <div className="mb-1 flex items-center gap-2 font-mono text-[10px] font-medium uppercase tracking-[0.14em] text-outline">
        <span className={cn("font-semibold", tag.tone)}>{tag.text}</span>
        <span>
          {peerName(peer)} · <When at={item.created_at} />
        </span>
        {/* An open choice (an approval included) is answered by its chips; text can't answer it. */}
        {onPickReply && !(open && item.question?.kind === "choice") && (
          <ReplyButton label={`${peerName(peer)}: ${excerpt(item.text)}`} onClick={() => onPickReply(replyTargetFromInbox(item))} />
        )}
        {agents.length > 0 && !forwarding && <ForwardButton excerpt={item.text} onClick={() => setForwarding(true)} />}
      </div>
      <div
        className={cn(
          "max-w-[82%] min-w-0 rounded border-l-2 bg-surface-container-high p-3 font-mono text-[13px] leading-6 text-on-surface [overflow-wrap:anywhere]",
          open ? "border-warning" : "border-primary/40",
        )}
      >
        <MessageBody text={item.text} />
        <AttachmentChips attachments={item.attachments} apiBase={apiBase} />
      </div>
      {open && onReply && (
        <AskAnswers className="mt-2 max-w-[82%]" ask={{ approval: isApproval(item), options }} pending={pending} onAnswer={(a) => void answer(a)} />
      )}
      {forwarding && (
        <div className="w-full max-w-[82%]">
          <ForwardPanel itemId={item.id} fromPeer={peer.peer_id} apiBase={apiBase} agents={agents} onDone={() => setForwarding(false)} />
        </div>
      )}
      {error && (
        <p role="status" className="mt-1 font-mono text-xs text-error">
          ✗ {error}
        </p>
      )}
    </div>
  );
}

function ThreadItem({
  event,
  peer,
  apiBase,
  onPickReply,
}: {
  event: Event;
  peer: Peer;
  apiBase: string;
  onPickReply?: (target: ReplyTarget) => void;
}) {
  const name = useNameOf();
  if (event.type === "chat_turn") {
    const isUser = event.role === "user";
    const turnId = event.turn_id;
    return (
      <div className={cn("group mb-4 flex flex-col", isUser ? "items-end" : "items-start")}>
        <div className="mb-1 flex items-center gap-2 font-mono text-[10px] font-medium uppercase tracking-[0.14em] text-outline">
          <span>
            {isUser ? "user" : peerName(peer)} · <When at={event.timestamp} />
          </span>
          {!isUser && turnId && onPickReply && (
            <ReplyButton
              label={`${peerName(peer)}: ${excerpt(event.text ?? "")}`}
              onClick={() => onPickReply(replyTargetFromTurn({ turn_id: turnId, text: event.text ?? "", timestamp: event.timestamp }))}
            />
          )}
        </div>
        <div
          className={cn(
            "max-w-[82%] min-w-0 rounded p-3 font-mono text-[13px] leading-6 text-on-surface [overflow-wrap:anywhere]",
            isUser
              ? "border-r-2 border-primary bg-primary/10"
              : "border-l-2 border-primary/70 bg-surface-container-high"
          )}
      >
        <MessageBody text={event.text ?? ""} />
          <AttachmentChips attachments={event.attachments} apiBase={apiBase} />
        </div>
        {!isUser && event.tool_calls && event.tool_calls.length > 0 && (
          <ToolCallBlock toolCalls={event.tool_calls} />
        )}
      </div>
    );
  }

  // The item kinds as the Inbox names them, and names as @name.
  const from = name({ name: event.from, remote: event.from_remote, peer_id: event.from_peer_id });
  const to = name({ name: event.to, remote: event.to_remote, peer_id: event.to_peer_id });
  const label =
    event.type === "query"
      ? `query ${from} → ${to}`
      : event.type === "ask"
      ? `ask ${from} → ${to}`
      : event.type === "response"
      ? `reply ${from} → ${to}`
      : event.type === "notification"
      ? `message ${from} → ${to}`
      : `broadcast from ${from}`;

  return (
    <div className="mb-2 flex items-start gap-2 font-mono text-xs text-outline">
      <span className="shrink-0 tabular-nums"><When at={event.timestamp} /></span>
      <span className="text-on-surface-variant">{label}</span>
      <span className="truncate">{event.text}</span>
      <AttachmentChips attachments={event.attachments} apiBase={apiBase} compact />
    </div>
  );
}

function ToolCallBlock({ toolCalls }: { toolCalls: { name: string; input: string }[] }) {
  const [expanded, setExpanded] = useState(false);
  return (
    <div className="mt-2 w-full max-w-[82%]">
      <button
        onClick={() => setExpanded((value) => !value)}
        className="border border-border-faint bg-surface-container-low px-2.5 py-1 font-mono text-[10px] font-semibold uppercase tracking-[0.14em] text-primary"
      >
        {toolCalls.length} tool call{toolCalls.length === 1 ? "" : "s"}
      </button>
      {expanded && (
        <div className="mt-1 space-y-2 border border-border-faint bg-surface-dim p-3 font-mono text-xs">
          {toolCalls.map((toolCall, index) => (
            <div key={`${toolCall.name}-${index}`}>
              <div><span className="text-secondary">invoke</span> <span className="text-primary-fixed">{toolCall.name}</span></div>
              <div className="truncate text-outline">{toolCall.input}</div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

function HistoryPane({ peer, apiBase, target }: { peer: Peer; apiBase: string; target?: string }) {
  const [turns, setTurns] = useState<TranscriptTurn[]>([]);
  const [nextBefore, setNextBefore] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [initialized, setInitialized] = useState(false);
  const topSentinelRef = useRef<HTMLDivElement>(null);

  const fetchPage = async (before: string | null) => {
    setLoading(true);
    setError(null);
    try {
      const url = new URL(`${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/transcript`, window.location.origin);
      url.searchParams.set("limit", "50");
      if (before) url.searchParams.set("before", before);
      const res = await fetchOn(url.toString().replace(window.location.origin, ""), target, {
        credentials: "include",
      });
      if (!res.ok) {
        setError(await readError(res, target));
        return;
      }
      const data = (await res.json()) as { turns: TranscriptTurn[]; next_before: string | null };
      setTurns((prev) => [...prev, ...data.turns]);
      setNextBefore(data.next_before);
    } catch (e) {
      setError(e instanceof Error ? e.message : "Request failed");
    } finally {
      setLoading(false);
      setInitialized(true);
    }
  };

  useEffect(() => {
    setTurns([]);
    setNextBefore(null);
    setInitialized(false);
    fetchPage(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [peer.peer_id, target]);

  useEffect(() => {
    const el = topSentinelRef.current;
    if (!el || !nextBefore || loading) return;
    const obs = new IntersectionObserver(
      (entries) => {
        if (entries[0]?.isIntersecting) fetchPage(nextBefore);
      },
      { rootMargin: "100px" }
    );
    obs.observe(el);
    return () => obs.disconnect();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [nextBefore, loading]);

  return (
    <div className="min-h-0 flex-1 px-4 py-4 md:overflow-y-auto md:px-6">
      {nextBefore && (
        <div ref={topSentinelRef} className="py-2 text-center font-mono text-[10px] text-outline">
          {loading ? "loading older…" : "scroll up for older"}
        </div>
      )}
      {turns.length === 0 && initialized && !loading && (
        <div className="py-10 font-mono text-xs leading-6 text-outline">
          &gt; no transcript history for {peerName(peer)}.<br />
          <span>{peer.backend === "claude-code" ? "this agent has no on-disk sessions yet." : "history is claude-code only in v1."}</span>
        </div>
      )}
      {turns.length === 0 && !initialized && loading && (
        <div className="py-10 font-mono text-xs leading-6 text-outline">&gt; loading…</div>
      )}
      {error && (
        <div className="mb-2 flex items-center gap-2 font-mono text-xs text-error">
          <AlertCircle className="h-3.5 w-3.5" />
          <span>{error}</span>
        </div>
      )}
      {[...turns].reverse().map((turn, idx) => (
        <HistoryTurn key={`${turn.session_id}-${turn.timestamp}-${idx}`} turn={turn} peer={peer} apiBase={apiBase} />
      ))}
    </div>
  );
}

function HistoryTurn({
  turn,
  peer,
  apiBase,
  replyLink,
  onJump,
  onPickReply,
}: {
  turn: TranscriptTurn;
  peer: Peer;
  apiBase: string;
  /** What the turn's in_reply_to names in the thread, if it has one. */
  replyLink?: ReplyLink | null;
  onJump?: (key: string) => void;
  onPickReply?: (target: ReplyTarget) => void;
}) {
  const isUser = turn.role === "user";
  const view = isUser ? userTurnView(turn) : null;
  const when = <When at={turn.timestamp} />;
  if (view?.tone === "system") {
    return (
      <div className="mb-3 flex items-center gap-2 font-mono text-[10px] uppercase tracking-[0.14em] text-outline" data-testid="system-turn">
        <span className="h-px flex-1 bg-border" />
        <span>{view.label} · {when}</span>
        <span className="h-px flex-1 bg-border" />
      </div>
    );
  }
  const inbound = view?.tone === "peer" || view?.tone === "unknown";
  const repliesTo = isUser ? turn.provenance?.in_reply_to : undefined;
  return (
    <div className={cn("group mb-4 flex flex-col", isUser && !inbound ? "items-end" : "items-start")}>
      <div className="mb-1 flex items-center gap-2 font-mono text-[10px] font-medium uppercase tracking-[0.14em] text-outline">
        <span>
          {view ? view.label : peerName(peer)}
          {view?.unverified ? <span className="text-error"> · unverified</span> : null} · {when}
        </span>
        {!isUser && turn.turn_id && onPickReply && (
          <ReplyButton label={`${peerName(peer)}: ${excerpt(turn.text)}`} onClick={() => onPickReply(replyTargetFromTurn(turn))} />
        )}
      </div>
      {/* A turn that only ran tools (no final text) shows just its calls. */}
      {view || turn.text ? (
      <div
        data-testid="turn-bubble"
        className={cn(
          "max-w-[82%] min-w-0 rounded p-3 font-mono text-[13px] leading-6 text-on-surface [overflow-wrap:anywhere]",
          isUser && !inbound
            ? "border-r-2 border-primary/40 bg-primary/5"
            : inbound
            ? "border-l-2 border-outline/60 bg-surface-container"
            : "border-l-2 border-primary/40 bg-surface-container-high"
        )}
      >
        {view ? (
          <>
            {repliesTo && onJump ? <ReplyHint link={replyLink ?? null} onJump={onJump} /> : null}
            {view.body ? <MessageBody text={view.body} /> : null}
            <AttachmentChips attachments={view.attachments} apiBase={apiBase} />
          </>
        ) : (
          <MessageBody text={turn.text} />
        )}
      </div>
      ) : null}
      {!isUser && turn.tool_calls.length > 0 && <ToolCallBlock toolCalls={turn.tool_calls} />}
    </div>
  );
}

function SessionCommandPanel({
  peer,
  apiBase,
  repowireSessionId,
  onSent,
}: {
  peer: Peer;
  apiBase: string;
  repowireSessionId: string | null;
  onSent?: () => void;
}) {
  const [resumeState, setResumeState] = useState<SessionResumeControlResponse | null>(null);
  const [loadingCapability, setLoadingCapability] = useState(false);
  const [capabilityError, setCapabilityError] = useState<string | null>(null);
  const [notifyText, setNotifyText] = useState("");
  const [notifyPending, setNotifyPending] = useState(false);
  const [notifyStatus, setNotifyStatus] = useState<string | null>(null);
  const [notifyError, setNotifyError] = useState<string | null>(null);
  const [resumePending, setResumePending] = useState(false);
  const [resumeStatus, setResumeStatus] = useState<string | null>(null);
  const [resumeError, setResumeError] = useState<string | null>(null);

  const loadCapability = useCallback(async () => {
    if (!repowireSessionId) {
      setResumeState(null);
      setCapabilityError(null);
      setLoadingCapability(false);
      return;
    }
    setLoadingCapability(true);
    setCapabilityError(null);
    try {
      const res = await fetch(
        `${apiBase}/sessions/${encodeURIComponent(repowireSessionId)}/controls/resume`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          credentials: "include",
          body: JSON.stringify({ from_peer: "dashboard", dry_run: true }),
        },
      );
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        const detail = data?.detail;
        setResumeState(null);
        setCapabilityError(
          typeof detail === "string"
            ? detail
            : detail?.message || detail?.error || `Error ${res.status}`,
        );
        return;
      }
      setResumeState(data as SessionResumeControlResponse);
    } catch (e) {
      setResumeState(null);
      setCapabilityError(e instanceof Error ? e.message : "Request failed");
    } finally {
      setLoadingCapability(false);
    }
  }, [repowireSessionId, apiBase]);

  useEffect(() => {
    setNotifyText("");
    setNotifyStatus(null);
    setNotifyError(null);
    setResumeStatus(null);
    setResumeError(null);
    void loadCapability();
  }, [loadCapability]);

  if (!repowireSessionId) return null;

  const controlSessionId = resumeState?.repowire_session_id || repowireSessionId;
  const canNotifySession = Boolean(controlSessionId && resumeState?.capability === "active_executor");
  const canResumeSession = Boolean(controlSessionId && resumeState?.capability === "supported");
  const resumeLabel = loadingCapability
    ? "checking session…"
    : resumeState?.capability === "active_executor"
    ? "running agent"
    : resumeState?.capability === "supported"
    ? "resume available"
    : resumeState?.capability === "unavailable"
    ? "legacy session"
    : resumeState
    ? "not resumable"
    : "session unavailable";
  const controlMessage = resumeState?.capability === "active_executor"
    ? "This captured session has a running agent attached, so nudges can be sent now."
    : resumeState?.capability === "supported"
    ? "This captured session has resume metadata and can start a new backend-native resume."
    : resumeState?.capability === "unavailable"
    ? resumeState.message
    : resumeState?.capability === "unsupported"
    ? resumeState.message || "This session is not a resumable local agent session."
    : capabilityError === "Not Found" || capabilityError === "Error 404"
    ? "No session binding was found for the selected message."
    : capabilityError || "Checking whether this session has a running agent.";
  const templates = [
    { label: "Status update", text: "Please send a quick status update." },
    { label: "Checkpoint", text: "Checkpoint your current diff and next step." },
    { label: "Continue", text: "Continue with the active task and report blockers." },
  ];

  async function submitNotify() {
    const text = notifyText.trim();
    if (!controlSessionId || !text || notifyPending || !canNotifySession) return;
    setNotifyPending(true);
    setNotifyStatus(null);
    setNotifyError(null);
    try {
      const res = await fetch(
        `${apiBase}/sessions/${encodeURIComponent(controlSessionId)}/controls/notify`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          credentials: "include",
          body: JSON.stringify({
            from_peer: "dashboard",
            text,
            attachments: [],
            bypass_circle: true,
          }),
        },
      );
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        const detail = data?.detail;
        setNotifyError(
          typeof detail === "string"
            ? detail
            : detail?.message || detail?.error || `Error ${res.status}`,
        );
        return;
      }
      const body = data as SessionNotifyControlResponse;
      setNotifyText("");
      setNotifyStatus(body.delivery_state === "queued" ? "queued for active session" : "delivered to active session");
      onSent?.();
    } catch (e) {
      setNotifyError(e instanceof Error ? e.message : "Request failed");
    } finally {
      setNotifyPending(false);
    }
  }

  async function submitResume() {
    if (!controlSessionId || !canResumeSession || resumePending) return;
    setResumePending(true);
    setResumeStatus(null);
    setResumeError(null);
    try {
      const res = await fetch(
        `${apiBase}/sessions/${encodeURIComponent(controlSessionId)}/controls/resume`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          credentials: "include",
          body: JSON.stringify({ from_peer: "dashboard", dry_run: false }),
        },
      );
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        const detail = data?.detail;
        setResumeError(
          typeof detail === "string"
            ? detail
            : detail?.message || detail?.error || `Error ${res.status}`,
        );
        return;
      }
      const body = data as SessionResumeControlResponse;
      setResumeState(body);
      setResumeStatus(body.spawned_display_name ? `resume spawned: ${body.spawned_display_name}` : "resume spawned");
      onSent?.();
    } catch (e) {
      setResumeError(e instanceof Error ? e.message : "Request failed");
    } finally {
      setResumePending(false);
    }
  }

  return (
    <div className="border-t border-border-faint bg-surface px-3 py-2 md:px-4">
      <div className="rounded border border-border-faint bg-surface-container-low p-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono text-[10px] uppercase tracking-[0.14em] text-outline">
            session actions
          </span>
          <span
            className={cn(
              "inline-flex items-center rounded border px-2 py-0.5 font-mono text-[10px] uppercase tracking-[0.12em]",
              canNotifySession
                ? "border-primary/40 bg-primary/10 text-primary"
                : "border-border-faint text-outline",
            )}
          >
            {resumeLabel}
          </span>
          <button
            type="button"
            onClick={loadCapability}
            disabled={loadingCapability}
            title="Refresh session capability"
            aria-label="Refresh session capability"
            className="ml-auto flex h-7 w-7 items-center justify-center rounded text-outline hover:bg-surface-container-high hover:text-on-surface disabled:opacity-40"
          >
            <RotateCcw className={cn("h-3.5 w-3.5", loadingCapability && "animate-spin")} />
          </button>
        </div>
        <div className="mt-1.5 line-clamp-2 font-mono text-[11px] leading-4 text-outline">
          {controlMessage}
        </div>

        <div className="mt-2 flex flex-wrap gap-1.5">
          <button
            type="button"
            onClick={submitResume}
            disabled={!canResumeSession || resumePending}
            className={cn(
              "inline-flex items-center gap-1.5 rounded border px-2 py-1 font-mono text-[10px] uppercase tracking-[0.12em] transition-colors disabled:opacity-40",
              canResumeSession
                ? "border-primary/50 bg-primary/10 text-primary hover:border-primary"
                : "border-border-faint text-outline",
            )}
          >
            {resumePending ? <RefreshCw className="h-3.5 w-3.5 animate-spin" /> : <Play className="h-3.5 w-3.5" />}
            Resume session
          </button>
        </div>

        <div className="mt-2 flex flex-wrap gap-1.5">
          {templates.map((template) => (
            <button
              key={template.label}
              type="button"
              onClick={() => setNotifyText(template.text)}
              disabled={!canNotifySession}
              className="rounded border border-border-faint px-2 py-1 font-mono text-[10px] uppercase tracking-[0.12em] text-outline hover:bg-surface-container-high hover:text-on-surface disabled:opacity-40"
            >
              {template.label}
            </button>
          ))}
        </div>

        <div className="mt-2 flex items-end gap-2">
          <textarea
            value={notifyText}
            onChange={(event) => setNotifyText(event.target.value)}
            disabled={!canNotifySession || notifyPending}
            rows={1}
            placeholder={canNotifySession ? `Nudge ${peerName(peer)}'s running agent…` : "Nudges need a running agent"}
            className="max-h-20 min-h-8 flex-1 resize-none rounded border border-border-faint bg-surface-container-lowest px-2.5 py-1.5 font-mono text-xs text-on-surface outline-none placeholder:text-outline focus:border-primary focus:ring-1 focus:ring-primary disabled:opacity-50"
          />
          <button
            type="button"
            onClick={submitNotify}
            disabled={!canNotifySession || !notifyText.trim() || notifyPending}
            aria-label="Send session nudge"
            className={cn(
              "flex h-8 w-8 shrink-0 items-center justify-center rounded transition-[filter,transform] active:scale-[0.98]",
              canNotifySession && notifyText.trim()
                ? "bg-primary text-on-primary hover:brightness-110"
                : "bg-surface-container-high text-outline",
            )}
          >
            {notifyPending ? <RefreshCw className="h-4 w-4 animate-spin" /> : <Bell className="h-4 w-4" />}
          </button>
        </div>
        {(notifyStatus || notifyError || resumeStatus || resumeError) && (
          <div
            className={cn(
              "mt-2 flex items-center gap-2 font-mono text-xs",
              notifyError || resumeError ? "text-error" : "text-primary",
            )}
          >
            {notifyError || resumeError ? <AlertCircle className="h-3.5 w-3.5" /> : <Check className="h-3.5 w-3.5" />}
            <span>{notifyError || resumeError || notifyStatus || resumeStatus}</span>
          </div>
        )}
      </div>
    </div>
  );
}

function ComposeBar({
  peer,
  apiBase,
  events,
  onSent,
  replyAsks = [],
  onInboxReply,
  replyPick = null,
  onClearReplyPick,
  conversationSignal = 0,
  target,
}: {
  peer: Peer;
  apiBase: string;
  events: Event[];
  /** The agent's machine, when not the one answering: sends go through home to name@machine. */
  target?: string;
  /** Bumped on every conversation change: open sends reread their state then. */
  conversationSignal?: number;
  onSent?: () => void;
  /** The peer's open asks a typed answer can close, newest first. */
  replyAsks?: InboxItem[];
  onInboxReply?: InboxReplyFn;
  /** A message picked with Reply: it wins over the newest open ask. */
  replyPick?: ReplyTarget | null;
  onClearReplyPick?: (peerId: string, id: string) => void;
}) {
  // Draft text / file live in a per-peer external store, not local state, so
  // they survive peer switches without leaking across peers via shared
  // ComposeBar state. The store also flips protection SYNCHRONOUSLY when the
  // dirty bit changes — closing the "passive effect race" where an SSE event
  // could arrive after onChange but before a dirty-effect ran.
  const text = useDraftText(peer.peer_id);
  const files = useDraftFiles(peer.peer_id);
  const inFlightPeer = useRef<string | null>(null);
  const isDirty = text.trim().length > 0 || files.length > 0;
  // Every way a draft starts (typing, a template, history, a file) goes through
  // these, so the reply target is fixed at that moment (see replyPins).
  const setText = (next: string) => {
    if (inFlightPeer.current === peer.peer_id) return;
    if (!isDirty && next.trim()) pinReply();
    setDraftText(peer.peer_id, next);
  };
  const setFiles = (next: File[]) => {
    if (inFlightPeer.current === peer.peer_id) return;
    if (!isDirty && next.length) pinReply();
    setSelectionError(null);
    setDraftFiles(peer.peer_id, next);
  };
  const appendFiles = (incoming: File[]) => {
    if (!incoming.length || inFlightPeer.current === peer.peer_id) return;
    const next = [...getDraftFiles(peer.peer_id), ...incoming];
    const invalid = attachmentLimitError(next);
    if (invalid) {
      setError(null);
      setSelectionError({ peerId: peer.peer_id, text: invalid });
      return;
    }
    setError(null);
    setFiles(next);
  };

  const [pendingPeerId, setPendingPeerId] = useState<string | null>(null);
  const isPending = pendingPeerId !== null;
  const attachmentsLocked = pendingPeerId === peer.peer_id;

  // While a send is pending, the step it is on ("Uploading 1 of 1…").
  const [step, setStep] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [selectionError, setSelectionError] = useState<{ peerId: string; text: string } | null>(null);
  const [pendingAsks, setPendingAsks] = useState<PendingAsk[]>([]);
  // "Replying to", per peer (drafts are per peer and this composer outlives a
  // peer switch):
  // - Dismissing hides the chip for that ask and every older one; only a
  //   newer ask shows it again.
  // - The target is fixed when a draft starts ("none" if no chip showed): an
  //   ask arriving mid-draft must not take an answer written for another, nor
  //   turn a new message into a reply. A pinned ask that closes meanwhile
  //   drops the chip, and the draft goes out as a new message.
  const [dismissedThrough, setDismissedThrough] = useState<Record<string, string>>({});
  const [replyPins, setReplyPins] = useState<Record<string, string>>({});
  const replyPin = replyPins[peer.peer_id];
  if (!isDirty && replyPin !== undefined) {
    setReplyPins((pins) => {
      const next = { ...pins };
      delete next[peer.peer_id];
      return next;
    });
  }
  const dismissedAt = dismissedThrough[peer.peer_id];
  const candidates = onInboxReply
    ? replyAsks.filter((item) => !dismissedAt || byTime({ timestamp: item.created_at }, { timestamp: dismissedAt }) > 0)
    : [];
  const liveReply = candidates[0] ?? null;
  const askReplying =
    isDirty && replyPin !== undefined
      ? replyPin === "none" ? null : candidates.find((item) => item.id === replyPin) ?? null
      : liveReply;
  const replying: ReplyTarget | null = replyPick ?? (askReplying ? replyTargetFromInbox(askReplying) : null);
  function pinReply() {
    const pin = liveReply?.id ?? "none";
    setReplyPins((pins) => ({ ...pins, [peer.peer_id]: pin }));
  }
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const fileRef = useRef<HTMLInputElement>(null);
  // Reply on a message puts the cursor where the answer goes.
  const pickedId = replyPick?.id;
  useEffect(() => {
    if (pickedId) textareaRef.current?.focus();
  }, [pickedId]);
  // History navigation cursor: null = not navigating; otherwise an index into
  // getHistory(peer_id) (0 = oldest). Reset whenever the composer is edited or
  // sent so a fresh ArrowUp starts from the newest entry.
  const historyIdx = useRef<number | null>(null);
  // Bumped on send/clear so the "clear history" affordance re-evaluates (the
  // history store is a plain module, not a reactive source).
  const [historyTick, setHistoryTick] = useState(0);
  const [showSchedule, setShowSchedule] = useState(false);
  // A human send is always tracked, as an ask (Prass, ask-69a8c432: Send,
  // Reply and Forward, no ask/notify choice where a human types).
  const mode = "ask" as const;
  const [notifyStatus, setNotifyStatus] = useState<{ ok: boolean; text: string } | null>(null);
  // Reset to the safe default on peer switch — the component may not remount on
  // a peer prop change, and a sticky "notify" would be a surprise-send footgun.
  // When the send goes out (#433): now, later, or on a repeat. Reset with the
  // mode on a peer switch, for the same reason: a sticky "later" would
  // silently schedule what the user meant to send now.
  const [schedule, setSchedule] = useState<ScheduleChoice>({ when: "now", at: "", cron: CRON_PRESETS[0].cron });
  // Replying hides the schedule controls and a reply goes now, so a "later"
  // chosen before cannot linger out of sight.
  if (replying && schedule.when !== "now") setSchedule({ ...schedule, when: "now" });
  const [scheduleRefresh, setScheduleRefresh] = useState(0);
  const composerPeer = useRef(peer.peer_id); // the peer this composer shows now
  useEffect(() => {
    composerPeer.current = peer.peer_id;
    setNotifyStatus(null);
    setSchedule((c) => ({ ...c, when: "now" }));
  }, [peer.peer_id]);

  // Insert a template into the draft: into an empty composer as-is, else
  // appended (never silently clobber unsent text).

  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 120)}px`;
  }, [text]);

  // A reply's text arrives as an [ack #cid from @peer] frame; a bare ack sends
  // none, so where a send stands is read from the daemon, never guessed. The
  // two are kept apart: a frame may land after the daemon already says
  // answered, and its text is still the reply.
  const openCids = useMemo(
    () => pendingAsks.filter((a) => a.state === "open").map((a) => a.correlation_id),
    [pendingAsks]
  );
  const awaitingText = useMemo(
    () => pendingAsks.filter((a) => (a.state === "open" || a.state === "answered") && a.reply === undefined).map((a) => a.correlation_id),
    [pendingAsks]
  );
  useEffect(() => {
    if (awaitingText.length === 0) return;
    for (const ev of events) {
      if (ev.type !== "notification" || !ev.text) continue;
      const m = ev.text.match(ACK_FRAME_RE);
      if (!m) continue;
      const [, cid, from, body] = m;
      if (!awaitingText.includes(cid)) continue;
      setPendingAsks((prev) =>
        prev.map((a) =>
          a.correlation_id === cid && a.reply === undefined && (a.state === "open" || a.state === "answered")
            ? { ...a, state: "answered", reply: body, reply_from: from }
            : a
        )
      );
    }
  }, [events, awaitingText]);

  // Each conversation change rereads where the open sends stand (#791).
  const openKey = openCids.join(",");
  useEffect(() => {
    if (!openKey) return;
    let live = true;
    const open = pendingAsks.filter((a) => a.state === "open" && a.to_peer_id === peer.peer_id);
    for (const a of open) {
      // Another machine's agent is keyed on home by an opaque id the web
      // never builds: its send is found among every agent's (peer=*), by
      // its own id or correlation id.
      void sendState(apiBase, target ? "*" : peer.peer_id, { id: a.item_id, correlation_id: a.correlation_id }).then((item) => {
        if (!live || !item) return;
        setPendingAsks((prev) =>
          prev.map((p) => {
            if (p.correlation_id !== a.correlation_id || p.state !== "open") return p;
            // Found once by correlation id, it is read by its own id from then on.
            const known = { ...p, item_id: p.item_id ?? item.id };
            return item.state && item.state !== "open" ? { ...known, state: item.state, reason: item.resolution?.reason ?? undefined } : known;
          })
        );
      });
    }
    return () => {
      live = false;
    };
    // pendingAsks is read through openKey: a new read only when the open set changes or the conversation does.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [apiBase, peer.peer_id, target, openKey, conversationSignal]);

  const dismissAsk = (cid: string) =>
    setPendingAsks((prev) => prev.filter((a) => a.correlation_id !== cid));

  const submit = async () => {
    if ((!text.trim() && files.length === 0) || isPending) return;
    const sentTo = peer.peer_id;
    const sendingFiles = [...files];
    inFlightPeer.current = sentTo;
    setError(null);
    setPendingPeerId(sentTo);
    const sentPick = replyPick?.id;

    try {
      if (replying?.via === "inbox" && onInboxReply) {
        // An inbox reply carries text only; it closes the ask on every surface.
        if (sendingFiles.length > 0) {
          setError("A reply can't carry a file: dismiss Replying to, or remove the file");
          return;
        }
        const sentTo = peer.peer_id;
        const result = await onInboxReply(replying.id, { text: text.trim() });
        if (result.error) {
          if (composerPeer.current === sentTo) setError(result.error);
          return;
        }
        pushHistory(sentTo, text);
        clearDraft(sentTo);
        if (sentPick) onClearReplyPick?.(sentTo, sentPick);
        if (composerPeer.current === sentTo) {
          setNotifyStatus({ ok: true, text: result.action === "asked" ? `sent to @${peerLabel(peer)}` : "answered" });
          historyIdx.current = null;
          setHistoryTick((t) => t + 1);
        }
        onSent?.();
        return;
      }
      let msg = text.trim();
      let attachments: AttachmentRef[] = [];

      // A reply to a turn is an ordinary send that names what it answers.
      const inReplyTo = replying?.via === "turn" ? replying.id : undefined;
      if (schedule.when !== "now") {
        const sentTo = peer.peer_id;
        if (inReplyTo) {
          setError("A reply can't be scheduled: send it now, or dismiss Replying to");
          return;
        }
        // A scheduled send goes through /schedules, which carries text only.
        if (sendingFiles.length > 0) {
          setError("Attachments can't be scheduled: send now, or remove the file");
          return;
        }
        const built = scheduleBody(schedule, { to_peer: peer.peer_id, text: msg, kind: mode });
        if ("error" in built) {
          setError(built.error);
          return;
        }
        const res = await fetch(`${apiBase}/schedules`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          credentials: "include",
          body: JSON.stringify(built.body),
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok || data.error) {
          setError(data.error || data.detail || `Error ${res.status}`);
          return;
        }
        pushHistory(sentTo, text);
        clearDraft(sentTo);
        // The reply can land after a switch to another peer: only the
        // composer that sent it is reset, so a "later" chosen for the new
        // peer is never turned back into "now".
        if (composerPeer.current === sentTo) {
          setNotifyStatus({ ok: true, text: `scheduled · ${formatFire(data.fire_at)}` });
          historyIdx.current = null;
          setHistoryTick((t) => t + 1);
          setScheduleRefresh((n) => n + 1);
          setSchedule((c) => ({ ...c, when: "now" }));
        }
        onSent?.();
        return;
      }
      // Where it goes is the address the agent's daemon gives; an agent on
      // another machine without one can't be sent to (the web never builds one).
      const to = sendAddress(peer.peer_id, { address: peer.address, elsewhere: Boolean(target) });
      if (to === null) {
        setError(noAddressText(`@${peerLabel(peer)}`));
        return;
      }
      if (sendingFiles.length > 0) {
        // Uploaded once: a retry after a failed send reuses what landed.
        const uploaded = await uploadAll(apiBase, sendingFiles, (n, count) => setStep(`Uploading ${n} of ${count}…`));
        if ("error" in uploaded) {
          setError(uploaded.error);
          return;
        }
        attachments = uploaded.refs;
        setStep("Sending…");
        for (const attachment of attachments) {
          if (attachment.path) {
            msg = msg ? `${msg}\n[Attachment: ${attachment.path}]` : `[Attachment: ${attachment.path}]`;
          }
        }
      }

      // The human's front door, as every surface sends: tracked like an ask,
      // waiting for an agent that is offline, and answering the peer's open
      // ask when it replies to it (#734).
      const data = await sendConversation(apiBase, {
        text: msg,
        // Home carries a send to another machine's agent there.
        to,
        in_reply_to: inReplyTo,
        attachments: attachments as unknown as Record<string, unknown>[],
      });
      if (!data.ok) {
        setError(data.error ?? "send failed");
      } else {
        if (data.answered) {
          // The reply answered the peer's open ask instead of opening one.
          setNotifyStatus({ ok: true, text: "answered" });
        } else if (data.correlation_id) {
          const preview = plainPreview(msg, 60);
          const cid = data.correlation_id;
          const itemId = data.id || undefined;
          setPendingAsks((prev) => [
            ...prev,
            { correlation_id: cid, item_id: itemId, to_peer_id: peer.peer_id, preview, sent_at: Date.now(), state: "open", attachments },
          ]);
        }
        pushHistory(peer.peer_id, text);
        historyIdx.current = null;
        setHistoryTick((t) => t + 1);
        clearDraft(sentTo);
        if (sentPick) onClearReplyPick?.(peer.peer_id, sentPick);
        onSent?.();
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : "Request failed");
    } finally {
      inFlightPeer.current = null;
      setPendingPeerId(null);
      setStep(null);
    }
  };

  // Whether ArrowUp/Down should drive command-history recall right now. True
  // when the composer is empty (start a fresh recall) or we're already
  // navigating and the value still exactly matches the recalled entry (the user
  // hasn't started editing it). A textarea with unrelated multi-line text keeps
  // native arrow behavior.
  const navigatingHistory = (): boolean => {
    if (historyIdx.current === null) return text.length === 0;
    const entries = getHistory(peer.peer_id);
    return text === entries[historyIdx.current];
  };

  const recallHistory = (direction: "older" | "newer") => {
    const entries = getHistory(peer.peer_id);
    if (entries.length === 0) return;
    let idx = historyIdx.current;
    if (idx === null) {
      // Begin at the newest entry on the first ArrowUp.
      idx = direction === "older" ? entries.length - 1 : entries.length - 1;
    } else if (direction === "older") {
      idx = Math.max(0, idx - 1);
    } else {
      idx = idx + 1;
    }
    if (idx >= entries.length) {
      // Walked past the newest entry → return to an empty composer.
      historyIdx.current = null;
      setText("");
      return;
    }
    historyIdx.current = idx;
    setText(entries[idx]);
  };

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    // Chat convention: Enter sends, Shift+Enter inserts a newline. Do not
    // submit while an IME is still composing text. Cmd/Ctrl+Enter continues
    // to send because it is also an unshifted Enter.
    if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault();
      submit();
      return;
    }
    if (event.key === "Escape" && historyIdx.current !== null) {
      event.preventDefault();
      historyIdx.current = null;
      setText("");
      return;
    }
    if ((event.key === "ArrowUp" || event.key === "ArrowDown") && navigatingHistory()) {
      event.preventDefault();
      recallHistory(event.key === "ArrowUp" ? "older" : "newer");
    }
  };

  const visibleAsks = pendingAsks.filter((a) => a.to_peer_id === peer.peer_id);
  // historyTick is read so a send/clear re-evaluates this (history is a plain module).
  void historyTick;

  return (
    <div
      data-testid="compose-dropzone"
      onPaste={(event) => {
        const picked = Array.from(event.clipboardData.files);
        if (!picked.length) return;
        event.preventDefault();
        appendFiles(picked);
      }}
      onDragOver={(event) => {
        if (Array.from(event.dataTransfer.types).includes("Files")) event.preventDefault();
      }}
      onDrop={(event) => {
        const picked = Array.from(event.dataTransfer.files);
        if (!picked.length) return;
        event.preventDefault();
        appendFiles(picked);
      }}
      className="sticky bottom-0 z-10 border-t border-border-faint bg-surface-dim p-3 pb-[max(env(safe-area-inset-bottom),0.75rem)] md:static md:p-4"
    >
      <div className="mb-2 flex items-center gap-2 empty:hidden">
        {isPending && step && (
          <span data-testid="send-step" role="status" className="font-mono text-[9px] uppercase tracking-[0.14em] text-outline">
            {step}
          </span>
        )}
        {notifyStatus && (
          <span
            data-testid="notify-status"
            className={cn(
              "font-mono text-[9px] uppercase tracking-[0.14em]",
              notifyStatus.ok ? "text-secondary" : "text-error",
            )}
          >
            {notifyStatus.text}
          </span>
        )}
        {isDirty && (
          <span
            data-testid="compose-draft-pill"
            title="Inbound updates paused while draft is unsaved"
            className="inline-flex items-center gap-1 border border-primary/40 bg-primary/10 px-1.5 py-0.5 font-mono text-[9px] uppercase tracking-[0.14em] text-primary"
          >
            <span className="h-1.5 w-1.5 rounded-full bg-primary" aria-hidden="true" />
            draft
          </span>
        )}
      </div>

      {replying ? (
        <div data-testid="replying-to" className="mb-2 flex min-w-0 items-center gap-2 rounded-full border border-primary/40 bg-primary/10 py-1 pl-3 pr-1 font-mono text-[11px] text-on-surface">
          <span className="shrink-0 font-semibold text-primary">Replying to {peerName(peer)}</span>
          <span className="min-w-0 flex-1 truncate text-on-surface-variant">{replying.text.replace(/\s+/g, " ").trim()}</span>
          <button
            type="button"
            onClick={() => {
              if (replyPick) {
                onClearReplyPick?.(peer.peer_id, replyPick.id);
                return;
              }
              const through = replyAsks[0]?.created_at ?? replying.created_at;
              setDismissedThrough((d) => ({ ...d, [peer.peer_id]: through }));
            }}
            aria-label={replyPick ? "Drop this reply target" : "Stop replying; send a new message instead"}
            title={replyPick ? "Drop this reply target" : "Send a new message instead"}
            className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full text-outline hover:bg-surface-container-high hover:text-on-surface"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      ) : showSchedule ? (
        <ScheduleControls choice={schedule} onChange={setSchedule} mode={mode} peer={peer} />
      ) : null}

      {files.map((file, index) => (
        <div key={index} className="mb-2 flex items-center gap-2 border border-border-faint bg-surface-container-lowest px-2 py-1.5 font-mono text-xs text-on-surface-variant">
          <Paperclip className="h-3.5 w-3.5 shrink-0" />
          <span className="min-w-0 flex-1 truncate">{file.name}</span>
          <span className="shrink-0 text-outline">{(file.size / 1024).toFixed(0)} KiB</span>
          <button disabled={attachmentsLocked} onClick={() => setFiles(files.filter((_, i) => i !== index))} aria-label={`Remove ${file.name} (${index + 1})`} className="text-outline hover:text-on-surface disabled:opacity-50">
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      ))}
      {files.length > 0 && <p className="mb-2 font-mono text-xs text-outline">{files.length} of {MAX_ATTACHMENT_COUNT} attachments</p>}

      <div className="flex items-end gap-3">
        <ComposerPlus
          onAttach={() => { if (!attachmentsLocked && files.length < MAX_ATTACHMENT_COUNT) fileRef.current?.click(); }}
          attachDisabled={attachmentsLocked || files.length >= MAX_ATTACHMENT_COUNT}
          scheduling={showSchedule}
          onSchedule={
            // A schedule runs on home for a local agent: none for another machine's yet.
            replying || target
              ? undefined
              : () => {
                  // Closing it sends now again.
                  if (showSchedule) setSchedule((c) => ({ ...c, when: "now" }));
                  setShowSchedule(!showSchedule);
                }
          }
        />
        <input
          ref={fileRef}
          type="file"
          multiple
          disabled={attachmentsLocked || files.length >= MAX_ATTACHMENT_COUNT}
          className="hidden"
          onChange={(event) => {
            appendFiles(Array.from(event.target.files ?? []));
            event.target.value = "";
          }}
        />
        <textarea
          ref={textareaRef}
          data-testid="compose-textarea"
          disabled={attachmentsLocked}
          data-dirty={isDirty ? "true" : "false"}
          value={text}
          onChange={(event) => {
            // A user edit exits history navigation: once the value diverges
            // from the recalled entry it's an owned draft, so Esc must not
            // clear it and arrows return to native behavior.
            if (historyIdx.current !== null) {
              const entries = getHistory(peer.peer_id);
              if (event.target.value !== entries[historyIdx.current]) {
                historyIdx.current = null;
              }
            }
            if (notifyStatus) setNotifyStatus(null); // transient: clear on next edit
            setText(event.target.value);
          }}
          onKeyDown={onKeyDown}
          placeholder={
            replying
              ? replying.closesAsk ? `Reply to ${peerName(peer)}` : "Reply"
              : `Message ${peerName(peer)}`
          }
          rows={1}
          className={cn(
            "max-h-32 min-h-10 flex-1 resize-none rounded border bg-surface-container-lowest px-3 py-2.5 font-mono text-base text-on-surface outline-none placeholder:text-outline focus:border-primary focus:ring-1 focus:ring-primary md:text-sm",
            isDirty ? "border-primary/40" : "border-border-faint"
          )}
        />
        <button
          onClick={submit}
          disabled={(!text.trim() && files.length === 0) || isPending}
          aria-label={schedule.when !== "now" ? "Schedule send" : "Send"}
          aria-busy={isPending}
          className={cn(
            "flex h-10 w-10 shrink-0 items-center justify-center rounded transition-[filter,transform] active:scale-[0.98]",
            text.trim() || files.length > 0 ? "bg-primary text-on-primary hover:brightness-110" : "bg-surface-container-high text-outline"
          )}
        >
          {isPending ? <RefreshCw className="h-4 w-4 animate-spin" /> : <Send className="h-4 w-4" />}
        </button>
      </div>

      {selectionError?.peerId === peer.peer_id && (
        <p role="alert" className="mt-2 px-1 font-mono text-xs text-error">{selectionError.text}</p>
      )}

      {error && (
        <div className="mt-2 flex items-center gap-2 px-1 font-mono text-xs text-error">
          <AlertCircle className="h-3.5 w-3.5 shrink-0" />
          <span className="flex-1">{error}</span>
          <button onClick={submit} className="border border-error/30 px-2 py-0.5 text-[10px] uppercase">Retry</button>
        </div>
      )}

      <PeerSchedules key={peer.peer_id} peer={peer} apiBase={apiBase} refresh={scheduleRefresh} />

      {visibleAsks.length > 0 && (
        <div className="mt-2 flex flex-col gap-1.5">
          {visibleAsks.map((a) => (
            <div
              key={a.correlation_id}
              className={cn(
                "border bg-surface-container-lowest px-3 py-2 font-mono text-xs",
                a.state === "answered" ? "border-primary/40" : a.state === "open" ? "border-border-faint" : "border-border-faint text-outline"
              )}
            >
              <div className="flex items-center gap-2">
                {a.state === "answered" ? (
                  <Check className="h-3 w-3 shrink-0 text-primary" aria-hidden="true" />
                ) : a.state === "open" ? (
                  <Clock className="h-3 w-3 shrink-0 animate-pulse text-outline" aria-hidden="true" />
                ) : (
                  <Check className="h-3 w-3 shrink-0 text-outline" aria-hidden="true" />
                )}
                <span className="shrink-0 text-[10px] uppercase tracking-[0.14em] text-outline">
                  #{a.correlation_id.slice(0, 8)}
                </span>
                <span className="hidden flex-1 truncate text-on-surface-variant md:inline">{a.preview}</span>
                <span className="ml-auto shrink-0 text-[10px] text-outline md:ml-0" data-testid="send-state">
                  {/* Conversation's words for your sends, from the daemon's state. */}
                  {a.state === "answered" && a.reply_from && a.reply_from !== peer.display_name && a.reply_from !== peer.name
                    ? `answered by @${a.reply_from}`
                    : stateLabel(a.state, true)}
                  {a.reason ? `: ${a.reason}` : ""}
                </span>
                <button
                  onClick={() => dismissAsk(a.correlation_id)}
                  aria-label="Dismiss"
                  className="shrink-0 p-0.5 text-outline hover:text-on-surface"
                >
                  <X className="h-3 w-3" aria-hidden="true" />
                </button>
              </div>
              <div className="mt-1 pl-5 text-on-surface-variant [overflow-wrap:anywhere] md:hidden">
                {a.preview}
              </div>
              {a.state === "answered" && a.reply && (
                <div className="mt-1.5 max-h-24 overflow-y-auto pl-5 text-on-surface-variant" data-testid="ask-reply">
                  <MessageBody text={a.reply} />
                </div>
              )}
              <div className="pl-5">
                <AttachmentChips attachments={a.attachments} apiBase={apiBase} compact />
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

/**
 * The composer's "+": attach a file or photo, and, on the web only, schedule
 * the send. A human send is always tracked (an ask); there is no choice.
 */
function ComposerPlus({
  onAttach,
  attachDisabled,
  scheduling,
  onSchedule,
}: {
  onAttach: () => void;
  attachDisabled?: boolean;
  scheduling: boolean;
  onSchedule?: () => void;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    const escape = (e: globalThis.KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", close);
    document.addEventListener("keydown", escape);
    return () => {
      document.removeEventListener("mousedown", close);
      document.removeEventListener("keydown", escape);
    };
  }, [open]);
  const run = (f: () => void) => () => {
    setOpen(false);
    f();
  };
  return (
    <div ref={ref} className="relative shrink-0">
      <button
        onClick={() => setOpen((v) => !v)}
        aria-label="More options"
        aria-haspopup="menu"
        aria-expanded={open}
        className={cn(
          "flex h-10 w-10 items-center justify-center rounded text-outline transition-colors hover:bg-surface-container-high hover:text-on-surface",
          scheduling && "text-primary",
        )}
      >
        <Plus className="h-4 w-4" />
      </button>
      {open && (
        <div role="menu" aria-label="More options" className="absolute bottom-12 left-0 z-20 w-64 overflow-hidden rounded-lg border border-border bg-surface py-1 shadow-lg">
          <button role="menuitem" disabled={attachDisabled} onClick={run(onAttach)} className="flex w-full items-center gap-2 px-3 py-2 text-left text-sm text-on-surface hover:bg-surface-container-high">
            <Paperclip className="h-4 w-4 text-outline" /> Attach a file or photo
          </button>
          {onSchedule && (
            <button role="menuitemcheckbox" aria-checked={scheduling} onClick={run(onSchedule)} className="flex w-full items-center gap-2 border-t border-border-faint px-3 py-2 text-left text-sm text-on-surface hover:bg-surface-container-high">
              <Clock className="h-4 w-4 text-outline" /> {scheduling ? "Send now instead" : "Schedule…"}
            </button>
          )}
        </div>
      )}
    </div>
  );
}

function GitStatusBadge({ status }: { status?: { ahead: number; behind: number; dirty: number; staged: number } }) {
  if (!status) return null;
  const { ahead, behind, dirty, staged } = status;
  const hasLocal = dirty > 0 || staged > 0;
  const hasRemote = ahead > 0 || behind > 0;
  const color = hasLocal && hasRemote
    ? "bg-error"
    : hasRemote
    ? "bg-tertiary"
    : hasLocal
    ? "bg-info"
    : "bg-secondary";
  const tooltip = `git: ${ahead} ahead, ${behind} behind, ${staged} staged, ${dirty} dirty`;
  return (
    <span
      title={tooltip}
      aria-label={tooltip}
      className={cn("inline-block h-2 w-2 shrink-0 rounded-full", color)}
    />
  );
}

interface McpServerEntry {
  name: string;
  scope: string;
  type: string;
  command: string | null;
  args: string[];
  url: string | null;
  env_keys: string[];
}

interface McpConfigScope {
  backend: string;
  owner: string;
  effective_scope: string;
  label: string;
  description: string;
  supported_scopes: string[];
  default_scope: string;
  is_global: boolean;
  peer_id: string;
  peer_name: string;
  project_path: string | null;
  peer_machine: string | null;
  self_machine: string;
  same_host: boolean;
}

function fallbackMcpScope(peer: Peer): McpConfigScope {
  const backend = peer.backend || "unknown";
  const isGlobal = backend === "codex";
  return {
    backend,
    owner: isGlobal ? "backend" : "peer/project",
    effective_scope: isGlobal ? "backend_global" : "peer_project",
    label: isGlobal ? `${backend} global backend config` : `${backend} peer/project config`,
    description: isGlobal
      ? `${backend} MCP edits target the user-level backend config shared by sessions on this host.`
      : `${backend} MCP edits target this peer and may support project/worktree scope.`,
    supported_scopes: backend === "claude-code" ? ["user", "project"] : ["user"],
    default_scope: "user",
    is_global: isGlobal,
    peer_id: peer.peer_id,
    peer_name: peer.display_name || peer.name,
    project_path: peer.path || null,
    peer_machine: peer.machine || null,
    self_machine: "",
    same_host: true,
  };
}

function McpScopeBanner({ scope }: { scope: McpConfigScope }) {
  return (
    <div className="mb-3 rounded border border-border-faint bg-surface-container-low px-3 py-2 font-mono text-xs text-outline">
      <div className="font-semibold text-on-surface-variant">{scope.label}</div>
      <div className="mt-1">{scope.description}</div>
      <div className="mt-1 text-[10px] uppercase tracking-wider">
        owner: {scope.owner} · scope: {scope.effective_scope}
        {scope.project_path ? ` · worktree: ${scope.project_path}` : ""}
      </div>
    </div>
  );
}

function McpPanel({ peer, apiBase }: { peer: Peer; apiBase: string }) {
  const [servers, setServers] = useState<McpServerEntry[] | null>(null);
  const [configScope, setConfigScope] = useState<McpConfigScope | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [crossHost, setCrossHost] = useState(false);
  const [unsupported, setUnsupported] = useState(false);
  const [showAdd, setShowAdd] = useState(false);
  const [refreshTick, setRefreshTick] = useState(0);
  const peerScopeFallback = useMemo(() => fallbackMcpScope(peer), [peer]);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      await Promise.resolve();
      if (cancelled) return;
      setServers(null);
      setConfigScope(null);
      setError(null);
      setCrossHost(false);
      setUnsupported(false);
      try {
        const r = await fetch(`${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/mcp`);
        if (r.status === 409) {
          const body = await r.json().catch(() => ({}));
          if ((body?.error ?? body?.detail?.error) === "cross_host") { // flat since #871; nested from an older daemon
            if (!cancelled) {
              setConfigScope(body.detail.config_scope || peerScopeFallback);
              setCrossHost(true);
            }
            return;
          }
        }
        if (r.status === 501) {
          if (!cancelled) {
            setConfigScope(peerScopeFallback);
            setUnsupported(true);
          }
          return;
        }
        if (!r.ok) {
          const text = await r.text();
          if (!cancelled) setError(text || `HTTP ${r.status}`);
          return;
        }
        const data = await r.json();
        if (!cancelled) {
          setConfigScope(data.config_scope || peerScopeFallback);
          setServers(data.servers || []);
        }
      } catch (e) {
        if (!cancelled) setError(String(e));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [peer.name, apiBase, refreshTick, peerScopeFallback]);

  async function handleRemove(name: string) {
    if (!confirm(`Remove MCP server "${name}"?`)) return;
    const r = await fetch(
      `${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/mcp/${encodeURIComponent(name)}`,
      { method: "DELETE" }
    );
    if (!r.ok) {
      const text = await r.text();
      setError(text || `HTTP ${r.status}`);
      return;
    }
    setRefreshTick((n) => n + 1);
  }

  if (crossHost) {
    return (
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-6 md:px-6">
        {configScope && <McpScopeBanner scope={configScope} />}
        <div className="rounded border border-border-faint bg-surface-container-low p-4 font-mono text-xs text-outline">
          <div className="mb-1 font-semibold text-on-surface-variant">remote host</div>
          Per-peer MCP config is same-host only in v1. This peer runs on another host; ACP transport is required to reach it.
        </div>
      </div>
    );
  }

  if (unsupported) {
    return (
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-6 md:px-6">
        {configScope && <McpScopeBanner scope={configScope} />}
        <div className="rounded border border-border-faint bg-surface-container-low p-4 font-mono text-xs text-outline">
          Backend <span className="text-on-surface">{peer.backend}</span> does not support MCP config in v1.
        </div>
      </div>
    );
  }

  return (
    <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4 md:px-6">
      {configScope && <McpScopeBanner scope={configScope} />}

      {error && (
        <div className="mb-3 rounded border border-error/30 bg-error/10 px-3 py-2 font-mono text-xs text-on-surface">
          {error}
          <button
            onClick={() => { setError(null); setRefreshTick((n) => n + 1); }}
            className="ml-2 underline"
          >
            retry
          </button>
        </div>
      )}

      {servers === null ? (
        <div className="font-mono text-xs text-outline">loading…</div>
      ) : servers.length === 0 ? (
        <div className="py-6 font-mono text-xs text-outline">
          no MCP servers configured.
        </div>
      ) : (
        <ul className="space-y-2">
          {servers.map((s) => (
            <li
              key={s.name}
              className="flex items-start justify-between gap-3 rounded border border-border-faint bg-surface-container-low px-3 py-2 font-mono text-xs"
            >
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2">
                  <span className="font-semibold text-on-surface">{s.name}</span>
                  <span className="text-[10px] uppercase tracking-wider text-outline">
                    {s.type}
                  </span>
                  {s.scope && s.scope !== "user" && (
                    <span className="text-[10px] uppercase tracking-wider text-outline">
                      {s.scope}
                    </span>
                  )}
                </div>
                <div className="mt-0.5 truncate text-outline">
                  {s.url || [s.command, ...s.args].filter(Boolean).join(" ")}
                </div>
                {s.env_keys.length > 0 && (
                  <div className="mt-0.5 text-[10px] text-outline">
                    env: {s.env_keys.join(", ")}
                  </div>
                )}
              </div>
              <button
                onClick={() => handleRemove(s.name)}
                className="shrink-0 border border-border-faint px-2 py-1 text-[10px] uppercase text-outline hover:bg-surface-container-high hover:text-on-surface"
              >
                remove
              </button>
            </li>
          ))}
        </ul>
      )}

      <div className="mt-4">
        {showAdd ? (
          <AddMcpForm
            peer={peer}
            apiBase={apiBase}
            configScope={configScope || peerScopeFallback}
            onCancel={() => setShowAdd(false)}
            onAdded={() => {
              setShowAdd(false);
              setRefreshTick((n) => n + 1);
            }}
            onError={(msg) => setError(msg)}
          />
        ) : (
          <button
            onClick={() => setShowAdd(true)}
            className="border border-border-faint px-3 py-1.5 font-mono text-[11px] uppercase tracking-[0.14em] text-on-surface hover:bg-surface-container-high"
          >
            + add server
          </button>
        )}
      </div>
    </div>
  );
}

function AddMcpForm({
  peer,
  apiBase,
  configScope,
  onCancel,
  onAdded,
  onError,
}: {
  peer: Peer;
  apiBase: string;
  configScope: McpConfigScope;
  onCancel: () => void;
  onAdded: () => void;
  onError: (msg: string) => void;
}) {
  const [name, setName] = useState("");
  const [type, setType] = useState<"stdio" | "http" | "sse">("stdio");
  const [command, setCommand] = useState("");
  const [argsText, setArgsText] = useState("");
  const [url, setUrl] = useState("");
  const [envText, setEnvText] = useState("");
  const [scope, setScope] = useState<"user" | "project">("user");
  const [submitting, setSubmitting] = useState(false);

  async function submit() {
    if (!name.trim()) {
      onError("server name is required");
      return;
    }
    if (configScope.is_global && !confirm(`Add "${name.trim()}" to ${configScope.label}? This backend config is shared beyond this peer.`)) {
      return;
    }
    const env: Record<string, string> = {};
    for (const line of envText.split("\n")) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      const eq = trimmed.indexOf("=");
      if (eq <= 0) continue;
      env[trimmed.slice(0, eq).trim()] = trimmed.slice(eq + 1);
    }
    setSubmitting(true);
    try {
      const r = await fetch(
        `${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/mcp?scope=${scope}`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            name: name.trim(),
            type,
            command: type === "stdio" ? command.trim() : null,
            args: type === "stdio"
              ? argsText.split(/\s+/).filter(Boolean)
              : [],
            url: type !== "stdio" ? url.trim() : null,
            env,
          }),
        }
      );
      if (!r.ok) {
        const text = await r.text();
        onError(text || `HTTP ${r.status}`);
        return;
      }
      onAdded();
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div className="space-y-2 rounded border border-border-faint bg-surface-container-low p-3 font-mono text-xs">
      <div className="rounded border border-border-faint bg-surface px-2 py-1 text-[10px] uppercase tracking-wider text-outline">
        editing {configScope.label}
      </div>
      <input
        placeholder="Name"
        value={name}
        onChange={(e) => setName(e.target.value)}
        className="w-full border border-border-faint bg-surface px-2 py-1 text-on-surface"
      />
      <div className="flex gap-2">
        <select
          value={type}
          onChange={(e) => setType(e.target.value as typeof type)}
          className="border border-border-faint bg-surface px-2 py-1 text-on-surface"
        >
          <option value="stdio">stdio</option>
          <option value="http">http</option>
          <option value="sse">sse</option>
        </select>
        {configScope.supported_scopes.length > 1 ? (
          <select
            value={scope}
            onChange={(e) => setScope(e.target.value as typeof scope)}
            className="border border-border-faint bg-surface px-2 py-1 text-on-surface"
          >
            <option value="user">user scope</option>
            <option value="project">project scope</option>
          </select>
        ) : (
          <div className="border border-border-faint bg-surface px-2 py-1 text-outline">
            scope: {configScope.default_scope}
          </div>
        )}
      </div>
      {type === "stdio" ? (
        <>
          <input
            placeholder="Command"
            value={command}
            onChange={(e) => setCommand(e.target.value)}
            className="w-full border border-border-faint bg-surface px-2 py-1 text-on-surface"
          />
          <input
            placeholder="Args (space separated)"
            value={argsText}
            onChange={(e) => setArgsText(e.target.value)}
            className="w-full border border-border-faint bg-surface px-2 py-1 text-on-surface"
          />
        </>
      ) : (
        <input
          placeholder="URL"
          value={url}
          onChange={(e) => setUrl(e.target.value)}
          className="w-full border border-border-faint bg-surface px-2 py-1 text-on-surface"
        />
      )}
      <textarea
        placeholder="Env (one KEY=value per line)"
        value={envText}
        onChange={(e) => setEnvText(e.target.value)}
        rows={3}
        className="w-full border border-border-faint bg-surface px-2 py-1 text-on-surface"
      />
      <div className="flex gap-2">
        <button
          onClick={submit}
          disabled={submitting}
          className="border border-primary/40 bg-primary/10 px-3 py-1 uppercase tracking-[0.14em] text-on-surface hover:bg-primary/20 disabled:opacity-50"
        >
          {submitting ? "adding…" : "add"}
        </button>
        <button
          onClick={onCancel}
          className="border border-border-faint px-3 py-1 uppercase tracking-[0.14em] text-outline hover:text-on-surface"
        >
          cancel
        </button>
      </div>
    </div>
  );
}

const EDITOR_SCHEMES: { id: string; label: string; href: (path: string) => string }[] = [
  { id: "vscode", label: "VS Code", href: (p) => `vscode://file/${encodeURI(p)}` },
  { id: "cursor", label: "Cursor", href: (p) => `cursor://file/${encodeURI(p)}` },
  { id: "zed", label: "Zed", href: (p) => `zed://${encodeURI(p)}` },
];

function OpenInEditorButton({ path }: { path: string }) {
  const [open, setOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const onDown = (event: MouseEvent) => {
      if (!containerRef.current?.contains(event.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]);

  return (
    <div ref={containerRef} className="relative hidden sm:inline-flex">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        title={`Open ${path} in editor`}
        aria-label="Open agent cwd in editor"
        aria-haspopup="menu"
        aria-expanded={open}
        data-testid="open-in-editor"
        className="flex h-8 w-8 items-center justify-center rounded border border-border text-outline transition-colors hover:bg-surface-container-high hover:text-on-surface"
      >
        <span aria-hidden="true">↗</span>
      </button>
      {open && (
        <div
          role="menu"
          className="absolute right-0 top-9 z-20 w-32 rounded border border-border bg-surface-container-low py-1 shadow-md"
        >
          {EDITOR_SCHEMES.map((scheme) => (
            <a
              key={scheme.id}
              href={scheme.href(path)}
              role="menuitem"
              onClick={() => setOpen(false)}
              className="block px-3 py-1.5 font-mono text-[11px] text-on-surface transition-colors hover:bg-surface-container-high"
            >
              {scheme.label}
            </a>
          ))}
        </div>
      )}
    </div>
  );
}

interface ForkBackendResponse {
  display_name: string;
  registration_state: string;
}

function ForkBackendControl({
  peer,
  apiBase,
  onForked,
}: {
  peer: Peer;
  apiBase: string;
  onForked: () => void;
}) {
  const [configuredBackends, setConfiguredBackends] = useState<string[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);

  useEffect(() => {
    setError(null);
    setStatus(null);
  }, [peer.peer_id]);

  useEffect(() => {
    let cancelled = false;
    fetch(`${apiBase}/spawn/config`, { credentials: "include" })
      .then((r) => (r.ok ? r.json() : null))
      .then((data) => {
        if (cancelled || !data) return;
        setConfiguredBackends(
          data.commands && typeof data.commands === "object" ? Object.keys(data.commands) : []
        );
      })
      .catch(() => {
        if (!cancelled) setConfiguredBackends([]);
      });
    return () => {
      cancelled = true;
    };
  }, [apiBase]);

  // Map configured runtimes → unique backends, filter out current backend.
  const options = useMemo(() => {
    if (!configuredBackends) return [];
    const seen = new Set<string>();
    const out: string[] = [];
    for (const backend of configuredBackends) {
      if (!backend || backend === peer.backend || seen.has(backend)) continue;
      seen.add(backend);
      out.push(backend);
    }
    return out;
  }, [configuredBackends, peer.backend]);

  if (configuredBackends === null || options.length === 0) return null;

  async function onChange(event: React.ChangeEvent<HTMLSelectElement>) {
    const newBackend = event.target.value;
    event.target.value = "";  // reset placeholder
    if (!newBackend) return;
    setError(null);
    setStatus(null);
    setBusy(true);
    try {
      const r = await fetch(
        `${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/fork-backend`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          credentials: "include",
          body: JSON.stringify({ new_backend: newBackend }),
        }
      );
      if (!r.ok) {
        const body = await r.json().catch(() => ({}));
        const detail = body?.detail;
        const hint = typeof detail === "string"
          ? detail
          : detail?.hint || detail?.error || `HTTP ${r.status}`;
        setError(hint);
        return;
      }
      const body = (await r.json()) as ForkBackendResponse;
      setStatus(`Forked ${body.display_name}; source is still running.`);
      onForked();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Request failed");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="hidden max-w-[260px] flex-col items-end gap-1 sm:flex">
      <select
        aria-label="Fork to backend"
        disabled={busy}
        defaultValue=""
        onChange={onChange}
        title="Start a sibling in the same project and circle. The current agent stays alive; conversation history is not copied."
        className={cn(
          "h-8 max-w-[140px] truncate rounded border bg-surface-container-low px-2 font-mono text-[11px] uppercase tracking-[0.14em] text-on-surface-variant",
          error ? "border-error/60" : "border-border",
          busy && "opacity-50"
        )}
      >
        <option value="" disabled>
          {busy ? "forking…" : "fork to…"}
        </option>
        {options.map((backend) => (
          <option key={backend} value={backend}>
            {backend}
          </option>
        ))}
      </select>
      {error ? <span role="alert" className="font-mono text-[10px] leading-tight text-error">{error}</span> : null}
      {!error && status ? <span role="status" className="font-mono text-[10px] leading-tight text-primary">{status}</span> : null}
    </div>
  );
}

function entryTargetKey(entry: ThreadItemEntry): string | null {
  if (entry.type === "inbox_entry") {
    return inboxTargetKey(entry.item);
  }
  if (entry.type === "history_turn" || entry.type === "chat_turn_delta_group") {
    return timelineKey(entry.session_id, entry.turn_id);
  }
  if (entry.type === "chat_turn") {
    return timelineKey(entry.session_id, entry.turn_id);
  }
  return null;
}

function mergeTimeline(
  historyTurns: TranscriptTurn[],
  sortedEvents: Event[],
  activeSessionId: string | null,
): ThreadItemEntry[] {
  const historyItems: HistoryTimelineTurn[] = historyTurns
    .filter((turn) => !activeSessionId || turn.session_id === activeSessionId)
    .map((turn) => ({
      ...turn,
      type: "history_turn",
      id: `history-${turn.session_id}-${turn.turn_id}`,
    }));
  const historyByKey = new Map<string, HistoryTimelineTurn>();
  const dedupedHistoryItems: HistoryTimelineTurn[] = [];
  for (const turn of historyItems) {
    const key = timelineKey(turn.session_id, turn.turn_id);
    if (!key) {
      dedupedHistoryItems.push(turn);
      continue;
    }
    if (!historyByKey.has(key)) dedupedHistoryItems.push(turn);
    historyByKey.set(key, turn);
  }

  const liveItems = coalesceDeltas(sortedEvents);
  const out: ThreadItemEntry[] = [];
  const replacedHistoryKeys = new Set<string>();

  for (const item of liveItems) {
    if (item.type === "chat_turn") {
      const key = timelineKey(item.session_id, item.turn_id);
      if (key) replacedHistoryKeys.add(key);
      out.push(item);
      continue;
    }
    if (item.type === "chat_turn_delta_group") {
      const key = timelineKey(item.session_id, item.turn_id);
      if (key && historyByKey.has(key)) continue;
      out.push(item);
      continue;
    }
    out.push(item);
  }

  for (const item of dedupedHistoryItems) {
    const key = timelineKey(item.session_id, item.turn_id);
    if (key && replacedHistoryKeys.has(key)) continue;
    out.push(key ? historyByKey.get(key) || item : item);
  }

  out.sort((a, b) => a.timestamp.localeCompare(b.timestamp));
  return out;
}

/** Coalesce chat_turn_delta events into one pending bubble per turn_id, then
 * drop any group whose turn_id has a matching final `chat_turn`.
 *
 * Reconciliation rule: the final `chat_turn` carries the same `turn_id` as
 * its deltas (assistant message uuid). Matching by id is order-independent —
 * a late delta arriving after the final still gets dropped, fixing the
 * "permanent streaming bubble" race that timestamp-based reconcile had.
 * Falls back to the timestamp heuristic only for deltas whose turn_id never
 * gets a matching final (network drop, agent crash mid-turn): a chat_turn
 * for the same peer that came *after* the delta absorbs it. */
function coalesceDeltas(sorted: Event[]): ThreadItemEntry[] {
  const groups = new Map<
    string,
    {
      group: ChatTurnDeltaGroup;
      deltas: Event[];
    }
  >();

  // Final chat_turns carrying turn_id — exact match drops their deltas
  // regardless of arrival order.
  const finalizedTurnIds = new Set<string>();
  // Fallback: per-peer last final-chat_turn timestamp, for turns where the
  // final didn't carry turn_id (legacy or codex transcripts without uuid).
  const peerLastChatTurnTs = new Map<string, string>();
  for (const ev of sorted) {
    if (ev.type !== "chat_turn" || ev.role !== "assistant") continue;
    const key = timelineKey(ev.session_id, ev.turn_id);
    if (key) finalizedTurnIds.add(key);
    if (ev.peer_id) {
      const prev = peerLastChatTurnTs.get(ev.peer_id);
      if (!prev || prev < ev.timestamp) peerLastChatTurnTs.set(ev.peer_id, ev.timestamp);
    }
  }

  for (const ev of sorted) {
    if (ev.type !== "chat_turn_delta" || !ev.turn_id) continue;
    const key = timelineKey(ev.session_id, ev.turn_id);
    if (key && finalizedTurnIds.has(key)) continue;
    const lastFinalTs = ev.peer_id ? peerLastChatTurnTs.get(ev.peer_id) : undefined;
    if (lastFinalTs && ev.timestamp <= lastFinalTs) continue;

    const groupKey = key || `event:${ev.id}`;
    let entry = groups.get(groupKey);
    if (!entry) {
      entry = {
        deltas: [],
        group: {
          type: "chat_turn_delta_group",
          id: `delta-group-${ev.turn_id}`,
          session_id: ev.session_id,
          turn_id: ev.turn_id,
          peer_id: ev.peer_id,
          timestamp: ev.timestamp,
          text: "",
          tool_calls: [],
        },
      };
      groups.set(groupKey, entry);
    }
    entry.deltas.push(ev);
    if (ev.timestamp > entry.group.timestamp) entry.group.timestamp = ev.timestamp;
  }

  const out: ThreadItemEntry[] = [];
  for (const ev of sorted) {
    if (ev.type === "chat_turn_delta") continue;
    out.push(ev);
  }
  for (const { group, deltas } of groups.values()) {
    const ordered = [...deltas].sort((a, b) => {
      const aIndex = typeof a.chunk_index === "number" ? a.chunk_index : Number.MAX_SAFE_INTEGER;
      const bIndex = typeof b.chunk_index === "number" ? b.chunk_index : Number.MAX_SAFE_INTEGER;
      if (aIndex !== bIndex) return aIndex - bIndex;
      return a.timestamp.localeCompare(b.timestamp);
    });
    for (const ev of ordered) {
      if (ev.kind === "tool_use" && ev.tool_call) {
        group.tool_calls.push(ev.tool_call);
      } else if ((ev.kind === "text" || ev.kind === undefined) && ev.text) {
        // Adjacent text blocks within one turn are conceptually paragraphs.
        group.text = group.text ? `${group.text}\n\n${ev.text}` : ev.text;
      }
    }
    if (!group.text && group.tool_calls.length === 0) continue;
    out.push(group);
  }
  out.sort((a, b) => a.timestamp.localeCompare(b.timestamp));
  return out;
}

function StreamingTurnItem({ group, peer }: { group: ChatTurnDeltaGroup; peer: Peer }) {
  return (
    <div className="mb-4 flex flex-col items-start">
      <div className="mb-1 flex items-center gap-2 font-mono text-[10px] font-medium uppercase tracking-[0.14em] text-outline">
        <span>{peerName(peer)} · <When at={group.timestamp} /></span>
        <span className="inline-flex items-center gap-1 rounded border border-primary/40 bg-primary/10 px-1.5 py-px text-[9px] text-primary">
          <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-primary" />
          streaming
        </span>
      </div>
      {group.text && (
        <div className="max-w-[82%] min-w-0 rounded border-l-2 border-primary/70 bg-surface-container-high p-3 font-mono text-[13px] leading-6 text-on-surface [overflow-wrap:anywhere]">
          <MessageBody text={group.text} />
        </div>
      )}
      {group.tool_calls.length > 0 && <ToolCallBlock toolCalls={group.tool_calls} />}
    </div>
  );
}

function PathCopyButton({ path, parent, folder }: { path: string; parent: string; folder: string }) {
  const [copied, setCopied] = useState(false);
  const handleCopy = () => {
    navigator.clipboard.writeText(path);
    setCopied(true);
    setTimeout(() => setCopied(false), 1500);
  };
  return (
    <button
      type="button"
      onClick={handleCopy}
      title={copied ? "Copied" : `Copy ${path}`}
      aria-label={`Copy agent cwd ${path}`}
      data-testid="copy-peer-cwd"
      className="cursor-pointer rounded px-0.5 transition-colors hover:bg-surface-container-high hover:text-on-surface focus:outline focus:outline-1 focus:outline-primary"
    >
      {parent}
      <span className="text-on-surface-variant">{folder}</span>
      {copied ? (
        <span className="ml-1 inline-flex items-center text-secondary" aria-hidden="true">✓</span>
      ) : null}
    </button>
  );
}

function CopyPeerName({ peer }: { peer: Peer }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      onClick={() => {
        navigator.clipboard.writeText(peer.name);
        setCopied(true);
        setTimeout(() => setCopied(false), 1500);
      }}
      title="Copy agent name"
      aria-label="Copy agent name"
      className="hidden h-8 w-8 items-center justify-center rounded border border-border text-outline transition-colors hover:bg-surface-container-high hover:text-on-surface sm:inline-flex"
    >
      {copied ? <Check className="h-3.5 w-3.5 text-secondary" /> : <Copy className="h-3.5 w-3.5" />}
    </button>
  );
}

interface RestartResult {
  outcome: "planned" | "in_progress" | "restarted" | "failed";
  restart_id: string;
  stage: string;
  new_peer_id?: string;
  resume_mode: string;
  resume_reason?: string;
  warnings: string[];
  needs_manual_relaunch: boolean;
  would_run: { manual: string };
  failed?: { stage: string; reason: string; hint?: string };
}

const RESTART_POLL_MS = 1500;
const RESTART_POLL_LIMIT = 120;

// RestartPeerControl stops the peer and relaunches it with resume through the
// daemon. A failed restart shows the stage and the exact command to finish it
// by hand; clicking again is the retry.
function RestartPeerControl({ peer, apiBase, onRestarted }: { peer: Peer; apiBase: string; onRestarted: () => void }) {
  const [result, setResult] = useState<RestartResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const url = `${apiBase}/peers/${encodeURIComponent(peer.peer_id)}/restart`;

  useEffect(() => {
    setResult(null);
    setError(null);
  }, [peer.peer_id]);

  async function readResult(response: Response): Promise<RestartResult> {
    if (!response.ok) {
      const body = await response.json().catch(() => ({}));
      const detail = body?.detail;
      throw new Error(typeof detail === "string" ? detail : detail?.hint || detail?.error || `HTTP ${response.status}`);
    }
    return (await response.json()) as RestartResult;
  }

  async function restart() {
    if (!window.confirm(
      `Restart @${peerLabel(peer)}? Its runtime is stopped and relaunched with resume in a new pane of the same window.`,
    )) return;
    setBusy(true);
    setError(null);
    try {
      let current = await readResult(await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        credentials: "include",
        body: JSON.stringify({ wait: false }),
      }));
      setResult(current);
      for (let i = 0; current.outcome === "in_progress" && i < RESTART_POLL_LIMIT; i++) {
        await new Promise((resolve) => setTimeout(resolve, RESTART_POLL_MS));
        current = await readResult(await fetch(url, { credentials: "include" }));
        setResult(current);
      }
      if (current.outcome === "restarted") onRestarted();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Restart request failed");
    } finally {
      setBusy(false);
    }
  }

  const failed = result?.outcome === "failed" ? result : null;
  return (
    <div className="flex max-w-[320px] flex-col items-end gap-1">
      <button
        onClick={restart}
        disabled={busy}
        aria-label="Restart agent"
        title="Restart agent with resume"
        className="flex h-8 w-8 items-center justify-center rounded border border-border text-outline transition-colors hover:border-primary/50 hover:bg-primary/10 hover:text-primary disabled:cursor-wait disabled:opacity-50"
      >
        <RotateCw className={cn("h-4 w-4", busy && "animate-spin")} />
      </button>
      {busy && result?.outcome === "in_progress" ? (
        <span role="status" className="font-mono text-[10px] leading-tight text-outline">restarting: {result.stage}</span>
      ) : null}
      {!busy && result?.outcome === "restarted" ? (
        <span role="status" className="font-mono text-[10px] leading-tight text-primary">
          restarted ({result.resume_mode}{result.resume_reason ? `: ${result.resume_reason}` : ""})
        </span>
      ) : null}
      {error ? <span role="alert" className="font-mono text-[10px] leading-tight text-error">{error}</span> : null}
      {failed?.failed ? (
        <div role="alert" className="flex flex-col items-end gap-0.5 font-mono text-[10px] leading-tight text-error">
          <span>
            {failed.needs_manual_relaunch ? "needs manual relaunch" : "restart failed"}: {failed.failed.stage} / {failed.failed.reason}
          </span>
          {failed.failed.hint ? <span className="text-outline">{failed.failed.hint}</span> : null}
          <code className="select-all break-all text-on-surface-variant">{failed.would_run.manual}</code>
        </div>
      ) : null}
      {!busy && result && result.warnings.length > 0 ? (
        <span className="font-mono text-[10px] leading-tight text-outline">{result.warnings.join("; ")}</span>
      ) : null}
    </div>
  );
}
