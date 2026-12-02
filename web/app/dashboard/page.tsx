"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { cn } from "./lib/utils";
import { useEventStream } from "./lib/useEventStream";
import { useInbox } from "./lib/useInbox";
import { activeRuntimeCircles } from "./lib/orchestrators";
import { BroadcastDialog } from "./components/BroadcastDialog";
import { ConversationView, INITIAL_TALK, talkAt, type TalkState } from "./components/ConversationView";
import { SettingsDialog, SpawnDialog } from "./components/DashboardDialogs";
import { InboxView } from "./components/InboxView";
import { JobsView } from "./components/JobsView";
import { MeshFeed } from "./components/MeshFeed";
import { MobileTabs, type MobileTab } from "./components/MobileTabs";
import { PeerRoster } from "./components/PeerRoster";
import { PeerView } from "./components/PeerView";
import { PendingQuestions, type PendingQuestion } from "./components/PendingQuestions";
import { TopBar } from "./components/TopBar";
import { WireTrace } from "./components/WireTrace";
import type { Event, OrchestratorStatus, Peer } from "./types";
import { isConversationEvent, isInboxEvent, isLifecycleEvent, peerLabel } from "./types";
import { CommandPalette, useCommandShortcut, type Command } from "./components/CommandPalette";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE ?? "";

type MainView = "talk" | "mesh" | "inbox" | "jobs";

const RELAY_DASHBOARD_URL = "https://relay.repowire.io/dashboard";

export default function Dashboard() {
  const [redirecting] = useState(
    () => typeof window !== "undefined" && window.location.hostname === "repowire.io",
  );

  useEffect(() => {
    if (redirecting) {
      window.location.replace(RELAY_DASHBOARD_URL);
    }
  }, [redirecting]);

  if (redirecting) return null;
  return <DashboardInner />;
}

function DashboardInner() {
  const [peers, setPeers] = useState<Peer[]>([]);
  const [events, setEvents] = useState<Event[]>([]);
  const [orchestrators, setOrchestrators] = useState<OrchestratorStatus[]>([]);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [selectedPeerId, setSelectedPeerId] = useState<string | null>(null);
  // Set only by the banner's jump; any other peer selection clears it.
  const [focusAsk, setFocusAsk] = useState<{ correlationId: string; seq: number } | null>(null);
  const [filter, setFilter] = useState("");
  const [mobileTab, setMobileTab] = useState<MobileTab>("talk");
  const [mainView, setMainView] = useState<MainView>("talk");
  // Conversation signals, coalesced: a burst (an answer, its read, its
  // resolution) rereads the conversation once.
  const [convSignal, setConvSignal] = useState(0);
  const convTimerRef = useRef<number | null>(null);
  const bumpConversation = useCallback(() => {
    if (convTimerRef.current !== null) return;
    convTimerRef.current = window.setTimeout(() => {
      convTimerRef.current = null;
      setConvSignal((value) => value + 1);
    }, 250);
  }, []);
  // The Talk view (conversation, zoom, filters, anchor), kept across tabs.
  const [talk, setTalk] = useState<TalkState>(INITIAL_TALK);
  const [inboxNeedsYou, setInboxNeedsYou] = useState(false);
  const [refreshSignal, setRefreshSignal] = useState(0);
  const [inboxSignal, setInboxSignal] = useState(0);
  const inbox = useInbox(API_BASE, inboxSignal + refreshSignal);
  const [showSpawn, setShowSpawn] = useState(false);
  const [showBroadcast, setShowBroadcast] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const [showPalette, setShowPalette] = useState(false);
  const [descriptionSignal, setDescriptionSignal] = useState(0);
  // Not over another dialog: running "spawn" from there would stack two.
  useCommandShortcut(setShowPalette, !showSpawn && !showBroadcast && !showSettings);
  const eventIdsRef = useRef<Set<string>>(new Set());
  const lastSeenIdRef = useRef<string | null>(null);
  const peersRef = useRef<Peer[]>([]);

  const fetchOrchestrators = useCallback(async (nextPeers?: Peer[]) => {
    const sourcePeers = nextPeers ?? peersRef.current;
    const circles = activeRuntimeCircles(sourcePeers);

    if (circles.length === 0) {
      setOrchestrators([]);
      return;
    }

    const statuses = await Promise.all(
      circles.map(async (circle): Promise<OrchestratorStatus> => {
        try {
          const res = await fetch(`${API_BASE}/circles/${encodeURIComponent(circle)}/orchestrator`);
          if (res.ok) {
            const data = await res.json();
            return { circle, ...data };
          }
        } catch (error) {
          console.debug("Falling back to peer-list orchestrator status:", error);
        }

        const peer = sourcePeers.find(
          (candidate) =>
            (candidate.circle || "default") === circle &&
            candidate.role === "orchestrator" &&
            (candidate.status === "online" || candidate.status === "busy")
        );
        return {
          circle,
          present: Boolean(peer),
          peer_id: peer?.peer_id ?? null,
          peer_name: peer?.name ?? null,
          display_name: peer?.display_name ?? null,
          last_seen: peer?.last_seen ?? null,
          stale_after: null,
        };
      })
    );
    setOrchestrators(statuses);
  }, []);

  const fetchPeers = useCallback(async () => {
    try {
      const res = await fetch(`${API_BASE}/peers`);
      if (res.ok) {
        const data = await res.json();
        const nextPeers: Peer[] = data.peers || data;
        peersRef.current = nextPeers;
        setPeers(nextPeers);
        await fetchOrchestrators(nextPeers);
      }
    } catch (error) {
      console.error("Failed to fetch peers:", error);
    }
  }, [fetchOrchestrators]);

  const fetchEvents = useCallback(async () => {
    try {
      const res = await fetch(`${API_BASE}/events`);
      if (res.ok) {
        const data: Event[] = await res.json();
        eventIdsRef.current = new Set(data.map((event) => event.id));
        if (data.length > 0) lastSeenIdRef.current = data[data.length - 1].id;
        // As in ingestEvent: conversation signals stay out of the feed's window.
        setEvents(data.filter((event) => !isConversationEvent(event)));
      }
    } catch (error) {
      console.error("Failed to fetch events:", error);
    }
  }, []);

  const ingestEvent = useCallback(
    (event: Event) => {
      if (eventIdsRef.current.has(event.id)) return;
      eventIdsRef.current.add(event.id);
      lastSeenIdRef.current = event.id;
      // Conversation signals (#740) say an item changed: the conversation
      // view rereads. They must not crowd the feed's window.
      if (isConversationEvent(event)) {
        bumpConversation();
        return;
      }
      setEvents((prev) => {
        const next = [...prev, event];
        return next.length > 500 ? next.slice(-500) : next;
      });
      if (isLifecycleEvent(event)) {
        void fetchPeers();
        bumpConversation();
      }
      if (isInboxEvent(event)) setInboxSignal((value) => value + 1);
    },
    [fetchPeers, bumpConversation],
  );

  const connection = useEventStream({
    apiBase: API_BASE,
    onEvent: ingestEvent,
    // Gap recovery replays only the event window; a read or reply made on
    // another surface during the outage may have fallen out of it, so the
    // inbox is always reread after a reconnect.
    onReconnected: useCallback(() => {
      setInboxSignal((value) => value + 1);
      setConvSignal((value) => value + 1);
    }, []),
    getLastSeenId: useCallback(() => lastSeenIdRef.current, []),
  });

  const refreshData = useCallback(async () => {
    setIsRefreshing(true);
    await Promise.all([fetchPeers(), fetchEvents()]);
    setRefreshSignal((value) => value + 1);
    setIsRefreshing(false);
  }, [fetchEvents, fetchPeers]);

  useEffect(() => {
    queueMicrotask(() => {
      void Promise.all([fetchPeers(), fetchEvents()]);
    });
  }, [fetchEvents, fetchPeers]);

  const selectedPeer = useMemo(
    () => (selectedPeerId ? peers.find((peer) => peer.peer_id === selectedPeerId) ?? null : null),
    [peers, selectedPeerId]
  );

  const visiblePeers = useMemo(
    // The human is who the dashboard speaks for, not an agent in the mesh.
    () => peers.filter((peer) => peer.role !== "service" && peer.role !== "human"),
    [peers]
  );

  useEffect(() => {
    const timer = window.setInterval(() => {
      void fetchOrchestrators();
    }, 30_000);
    return () => window.clearInterval(timer);
  }, [fetchOrchestrators]);

  const missingOrchestrators = useMemo(
    () => orchestrators.filter((status) => !status.present),
    [orchestrators]
  );

  const filteredPeers = useMemo(() => {
    const term = filter.trim().toLowerCase();
    if (!term) return visiblePeers;
    return visiblePeers.filter((peer) => {
      const haystack = [
        peer.name,
        peer.display_name,
        peer.circle,
        peer.backend,
        peer.model ?? "",
        peer.path,
        peer.description,
        String(peer.metadata?.branch ?? ""),
        peer.source ?? "",
        peer.initiator ?? "",
        peer.metadata?.agent_nickname ?? "",
        peer.addressable === false ? "no-input sub-agent" : "",
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();
      return haystack.includes(term);
    });
  }, [filter, visiblePeers]);

  const counts = useMemo(() => {
    const count = { online: 0, busy: 0, offline: 0 };
    for (const peer of visiblePeers) count[peer.status] += 1;
    return count;
  }, [visiblePeers]);

  const selectPeer = useCallback((peer: Peer) => {
    setSelectedPeerId(peer.peer_id);
    setFocusAsk(null);
    setMainView("mesh");
    setMobileTab("mesh");
  }, []);

  // The banner's jump: the asking peer's thread, scrolled to its question.
  const jumpToQuestion = useCallback(
    (question: PendingQuestion) => {
      const asker = peers.find((peer) => (question.from_peer_id ? peer.peer_id === question.from_peer_id : peer.name === question.from));
      if (!asker) return;
      selectPeer(asker);
      setFocusAsk((prev) => ({ correlationId: question.correlation_id, seq: (prev?.seq ?? 0) + 1 }));
    },
    [peers, selectPeer],
  );

  const closePeer = useCallback(() => {
    setSelectedPeerId(null);
    setMainView("mesh");
    setMobileTab("peers");
  }, []);

  const openJobs = useCallback(() => {
    setSelectedPeerId(null);
    setMainView("jobs");
    setMobileTab("jobs");
  }, []);

  const openInbox = useCallback(() => {
    setSelectedPeerId(null);
    setInboxNeedsYou(false);
    setMainView("inbox");
    setMobileTab("inbox");
  }, []);

  // The pill: the Inbox at what needs the human.
  const openNeedsYou = useCallback(() => {
    setSelectedPeerId(null);
    setInboxNeedsYou(true);
    setMainView("inbox");
    setMobileTab("inbox");
  }, []);

  const openTalk = useCallback(() => {
    setSelectedPeerId(null);
    setMainView("talk");
    setMobileTab("talk");
  }, []);

  // An Inbox item's home: the Every agent view, centred on it.
  const openInConversation = useCallback((id: string) => {
    setSelectedPeerId(null);
    setTalk((prev) => talkAt(prev, id));
    setMainView("talk");
    setMobileTab("talk");
  }, []);

  const openMesh = useCallback(() => {
    setSelectedPeerId(null);
    setMainView("mesh");
    setMobileTab("mesh");
  }, []);

  // The palette's commands: the dashboard's own actions, one per visible
  // peer, and, with a peer open, its description. runCommand runs them with
  // the handlers the buttons use.
  const commands = useMemo<Command[]>(() => {
    const list: Command[] = [
      { id: "broadcast", label: "Broadcast to the mesh…" },
      { id: "spawn", label: "Spawn a peer…" },
      { id: "talk", label: "Go to conversations" },
      { id: "inbox", label: "Go to inbox", hint: inbox.unread ? `${inbox.unread} unread` : undefined },
      { id: "jobs", label: "Go to jobs" },
      { id: "mesh", label: "Go to mesh feed" },
      { id: "settings", label: "Settings…" },
      { id: "refresh", label: "Refresh" },
    ];
    if (selectedPeer) list.unshift({ id: "describe", label: `Set description of @${peerLabel(selectedPeer)}…` });
    for (const peer of visiblePeers) {
      list.push({ id: "peer:" + peer.peer_id, label: `Open @${peerLabel(peer)}`, hint: `${peer.circle || "default"} · ${peer.status}` });
    }
    return list;
  }, [selectedPeer, visiblePeers, inbox.unread]);

  const runCommand = useCallback(
    (id: string) => {
      if (id.startsWith("peer:")) {
        const peer = visiblePeers.find((p) => p.peer_id === id.slice("peer:".length));
        if (peer) selectPeer(peer);
        return;
      }
      switch (id) {
        case "broadcast":
          setShowBroadcast(true);
          break;
        case "spawn":
          setShowSpawn(true);
          break;
        case "talk":
          openTalk();
          break;
        case "inbox":
          openInbox();
          break;
        case "jobs":
          openJobs();
          break;
        case "mesh":
          openMesh();
          break;
        case "settings":
          setShowSettings(true);
          break;
        case "refresh":
          void refreshData();
          break;
        case "describe":
          setDescriptionSignal((n) => n + 1);
          break;
      }
    },
    [visiblePeers, selectPeer, openTalk, openInbox, openJobs, openMesh, refreshData],
  );

  const handleMobileTab = useCallback((tab: MobileTab) => {
    setMobileTab(tab);
    if (tab === "talk" || tab === "mesh" || tab === "jobs" || tab === "inbox") {
      setSelectedPeerId(null);
      if (tab === "inbox") setInboxNeedsYou(false);
      setMainView(tab);
    }
  }, []);

  return (
    <div className="bg-surface text-on-surface font-body mesh-bg md:h-dvh md:overflow-hidden">
      <div className="flex min-h-dvh flex-col md:grid md:h-full md:min-h-0 md:grid-cols-[420px_1fr] md:grid-rows-[52px_auto_1fr]">
        <TopBar
          counts={counts}
          connection={connection}
          isRefreshing={isRefreshing}
          activeView={mainView}
          unread={inbox.unread}
          onRefresh={refreshData}
          onTalk={openTalk}
          onMesh={openMesh}
          onInbox={openInbox}
          onJobs={openJobs}
          onSpawn={() => setShowSpawn(true)}
          onBroadcast={() => setShowBroadcast(true)}
          onSettings={() => setShowSettings(true)}
        />

        {/* One banner row, always present (empty when there is no banner), so
            the roster and main pane always land in the 1fr row and fill the
            viewport. */}
        <div className="col-span-full">
          <PendingQuestions events={events} apiBase={API_BASE} onJump={jumpToQuestion} />

          {missingOrchestrators.length > 0 && (
            <div className="col-span-full border-b border-error/30 bg-error-container px-3 py-2 text-on-error-container md:px-5">
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[11px] leading-5">
                <span className="font-bold uppercase tracking-[0.16em]">orchestrator offline</span>
                {missingOrchestrators.map((status) => (
                  <span key={status.circle} className="rounded border border-danger/35 bg-surface px-2 py-0.5 text-danger">
                    circle / {status.circle}
                  </span>
                ))}
                <span>
                  spawn one with <code className="font-bold">repowire orchestrator start</code>
                </span>
              </div>
            </div>
          )}
        </div>

        <div className={cn("min-h-0 flex-1 md:block", selectedPeer || mobileTab !== "peers" ? "hidden" : "block")}>
          <PeerRoster
            peers={filteredPeers}
            allCount={visiblePeers.length}
            selectedPeerId={selectedPeerId}
            filter={filter}
            onFilter={setFilter}
            onSelectPeer={selectPeer}
          />
        </div>

        <main className={cn("relative min-h-0 flex-1 border-l border-border-faint bg-surface-dim md:overflow-hidden", !selectedPeer && mobileTab === "peers" ? "hidden md:flex" : "flex", "flex-col")}>
          <WireTrace active={Boolean(selectedPeer)} />
          {selectedPeer ? (
            <PeerView
              peer={selectedPeer}
              events={events}
              apiBase={API_BASE}
              onClose={closePeer}
              onSent={refreshData}
              editDescriptionSignal={descriptionSignal}
              inboxItems={inbox.items}
              onInboxReply={inbox.reply}
              focusAsk={focusAsk}
            />
          ) : mainView === "talk" ? (
            <ConversationView
              apiBase={API_BASE}
              signal={convSignal + refreshSignal}
              talk={talk}
              onTalk={setTalk}
              onNeedsYou={openNeedsYou}
              onMarkRead={inbox.markRead}
            />
          ) : mainView === "inbox" ? (
            <InboxView
              key={inboxNeedsYou ? "needs-you" : "all"}
              inbox={inbox}
              apiBase={API_BASE}
              needsYou={inboxNeedsYou}
              onOpenConversation={openInConversation}
            />
          ) : mainView === "jobs" ? (
            <JobsView
              apiBase={API_BASE}
              refreshSignal={refreshSignal}
            />
          ) : (
            <MeshFeed
              events={events}
              peers={visiblePeers}
              apiBase={API_BASE}
              onPickPeer={selectPeer}
            />
          )}
        </main>

        {!selectedPeer && (
          <MobileTabs
            activeTab={mobileTab}
            counts={counts}
            eventCount={events.length}
            unread={inbox.unread}
            onChange={handleMobileTab}
          />
        )}
      </div>

      {showPalette && <CommandPalette commands={commands} onRun={runCommand} onClose={() => setShowPalette(false)} />}
      {showBroadcast && <BroadcastDialog apiBase={API_BASE} peers={peers} onClose={() => setShowBroadcast(false)} />}
      {showSpawn && (
        <SpawnDialog
          apiBase={API_BASE}
          onClose={() => setShowSpawn(false)}
          onSpawned={refreshData}
        />
      )}
      {showSettings && (
        <SettingsDialog
          apiBase={API_BASE}
          isConnected={connection.status === "live"}
          peers={peers}
          onClose={() => setShowSettings(false)}
        />
      )}
    </div>
  );
}
