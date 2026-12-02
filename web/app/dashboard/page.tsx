"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useEventStream } from "./lib/useEventStream";
import { useInbox } from "./lib/useInbox";
import { activeRuntimeCircles } from "./lib/orchestrators";
import { BroadcastDialog } from "./components/BroadcastDialog";
import { ConversationView, INITIAL_TALK, talkAt, type TalkState } from "./components/ConversationView";
import { SettingsDialog, SpawnDialog } from "./components/DashboardDialogs";
import { AgentsView } from "./components/AgentsView";
import { InboxView } from "./components/InboxView";
import { JobsView } from "./components/JobsView";
import { MobileTabs, type MobileTab } from "./components/MobileTabs";
import { PeerView } from "./components/PeerView";
import { TopBar } from "./components/TopBar";
import type { Event, OrchestratorStatus, Peer } from "./types";
import { isConversationEvent, isInboxEvent, isLifecycleEvent, peerLabel } from "./types";
import { CommandPalette, useCommandShortcut, type Command } from "./components/CommandPalette";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE ?? "";

/** The three places, as in the app; Agents holds Jobs and each agent's thread. */
type MainView = "talk" | "inbox" | "agents";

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
  const [selectedPeerId, setSelectedPeerId] = useState<string | null>(null);
  const [mainView, setMainView] = useState<MainView>("talk");
  // Inside Agents: the list, or Jobs (an agent's thread is selectedPeerId).
  const [agentsPage, setAgentsPage] = useState<"list" | "jobs">("list");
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
    await Promise.all([fetchPeers(), fetchEvents()]);
    setRefreshSignal((value) => value + 1);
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

  // The agents a person talks to: not the bridges, not the human.
  const visiblePeers = useMemo(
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

  const go = useCallback((view: MainView) => {
    setSelectedPeerId(null);
    setAgentsPage("list");
    if (view === "inbox") setInboxNeedsYou(false);
    setMainView(view);
  }, []);

  const openAgent = useCallback((peer: Peer) => {
    setSelectedPeerId(peer.peer_id);
    setMainView("agents");
  }, []);

  const openJobs = useCallback(() => {
    setSelectedPeerId(null);
    setAgentsPage("jobs");
    setMainView("agents");
  }, []);

  // The pill: the Inbox at what needs the human.
  const openNeedsYou = useCallback(() => {
    setSelectedPeerId(null);
    setInboxNeedsYou(true);
    setMainView("inbox");
  }, []);

  // An Inbox item's home: the Every agent view, held at it.
  const openInConversation = useCallback((id: string) => {
    setSelectedPeerId(null);
    setTalk((prev) => talkAt(prev, id));
    setMainView("talk");
  }, []);

  // The palette's commands: the three places, what the Agents header holds,
  // and one per agent.
  const commands = useMemo<Command[]>(() => {
    const list: Command[] = [
      { id: "talk", label: "Go to conversation" },
      { id: "inbox", label: "Go to inbox", hint: inbox.unread ? `${inbox.unread} unread` : undefined },
      { id: "agents", label: "Go to agents" },
      { id: "jobs", label: "Go to jobs" },
      { id: "settings", label: "Settings…" },
      { id: "spawn", label: "Spawn an agent…" },
      { id: "broadcast", label: "Broadcast to the mesh…" },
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
        if (peer) openAgent(peer);
        return;
      }
      switch (id) {
        case "talk":
        case "inbox":
        case "agents":
          go(id);
          break;
        case "jobs":
          openJobs();
          break;
        case "settings":
          setShowSettings(true);
          break;
        case "spawn":
          setShowSpawn(true);
          break;
        case "broadcast":
          setShowBroadcast(true);
          break;
        case "refresh":
          void refreshData();
          break;
        case "describe":
          setDescriptionSignal((n) => n + 1);
          break;
      }
    },
    [visiblePeers, openAgent, go, openJobs, refreshData],
  );

  return (
    <div className="bg-surface text-on-surface font-body mesh-bg md:h-dvh md:overflow-hidden">
      <div className="flex min-h-dvh flex-col md:h-full md:min-h-0">
        <TopBar connection={connection} activeView={mainView} unread={inbox.unread} onChange={(view) => go(view as MainView)} />

        <main className="relative flex min-h-0 flex-1 flex-col bg-surface-dim md:overflow-hidden">
          {mainView === "talk" ? (
            <>
              {missingOrchestrators.length > 0 && (
                <p role="status" className="border-b border-error/30 bg-error-container px-4 py-1.5 font-mono text-[11px] text-on-error-container md:px-6">
                  Orchestrator offline in {missingOrchestrators.map((s) => s.circle).join(", ")}: start one with <code className="font-bold">repowire orchestrator start</code>
                </p>
              )}
              <ConversationView
                apiBase={API_BASE}
                signal={convSignal + refreshSignal}
                talk={talk}
                onTalk={setTalk}
                onNeedsYou={openNeedsYou}
                onMarkRead={inbox.markRead}
              />
            </>
          ) : mainView === "inbox" ? (
            <InboxView
              key={inboxNeedsYou ? "needs-you" : "all"}
              inbox={inbox}
              apiBase={API_BASE}
              needsYou={inboxNeedsYou}
              onOpenConversation={openInConversation}
            />
          ) : selectedPeer ? (
            <PeerView
              peer={selectedPeer}
              events={events}
              apiBase={API_BASE}
              onClose={() => setSelectedPeerId(null)}
              onSent={refreshData}
              editDescriptionSignal={descriptionSignal}
              inboxItems={inbox.items}
              onInboxReply={inbox.reply}
            />
          ) : agentsPage === "jobs" ? (
            <>
              <BackBar label="Agents" onBack={() => setAgentsPage("list")} />
              <JobsView apiBase={API_BASE} refreshSignal={refreshSignal} />
            </>
          ) : (
            <AgentsView
              peers={visiblePeers}
              inboxItems={inbox.items}
              onOpen={openAgent}
              onJobs={openJobs}
              onSettings={() => setShowSettings(true)}
              onSpawn={() => setShowSpawn(true)}
              onBroadcast={() => setShowBroadcast(true)}
            />
          )}
        </main>

        <MobileTabs activeTab={mainView as MobileTab} unread={inbox.unread} onChange={(tab) => go(tab as MainView)} />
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

/** A page inside a stack, with the way back. */
function BackBar({ label, onBack }: { label: string; onBack: () => void }) {
  return (
    <button
      onClick={onBack}
      className="flex items-center gap-1.5 border-b border-border-faint bg-surface-dim px-4 py-2 text-left font-mono text-[11px] uppercase tracking-[0.12em] text-outline hover:text-on-surface md:px-6"
    >
      ← {label}
    </button>
  );
}
