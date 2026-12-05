"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useEventStream } from "./lib/useEventStream";
import { useInbox } from "./lib/useInbox";
import { BroadcastDialog } from "./components/BroadcastDialog";
import { ConversationView, INITIAL_TALK, talkAt, type TalkState } from "./components/ConversationView";
import { SettingsDialog, SpawnDialog } from "./components/DashboardDialogs";
import { AgentsView } from "./components/AgentsView";
import { InboxView } from "./components/InboxView";
import { JobsView } from "./components/JobsView";
import { MachinesView } from "./components/MachinesView";
import { keepUnread, mergePeers, peersEverywhere, peersOn, sendAddress, targetOf, useMachines } from "./lib/machines";
import { LoadedAgents } from "./lib/names";
import { HomeOfflineBanner, UnreadMachinesNotice } from "./components/HomeOfflineBanner";
import { MobileTabs, type MobileTab } from "./components/MobileTabs";
import { PeerView } from "./components/PeerView";
import { TopBar } from "./components/TopBar";
import type { Event, Peer } from "./types";
import { isConversationEvent, isInboxEvent, isLifecycleEvent, labelOf, peerLabel } from "./types";
import { CommandPalette, useCommandShortcut, type Command } from "./components/CommandPalette";
import { useConversations } from "./lib/conversation";
import { peerEventEffect } from "./lib/peerEvents";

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
  const [peersLoaded, setPeersLoaded] = useState(false);
  const [events, setEvents] = useState<Event[]>([]);
  const [selectedPeerId, setSelectedPeerId] = useState<string | null>(null);
  const [mainView, setMainView] = useState<MainView>("talk");
  // Inside Agents: the list, or Jobs (an agent's thread is selectedPeerId).
  const [agentsPage, setAgentsPage] = useState<"list" | "jobs" | "machines">("list");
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
  // The owner's machines: read with each refresh, and again when the page opens.
  const machines = useMachines(API_BASE, refreshSignal);
  const reloadMachines = machines.reload;
  const [showSpawn, setShowSpawn] = useState(false);
  const [showBroadcast, setShowBroadcast] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const [showPalette, setShowPalette] = useState(false);
  const [descriptionSignal, setDescriptionSignal] = useState(0);
  // Not over another dialog: running "spawn" from there would stack two.
  useCommandShortcut(setShowPalette, !showSpawn && !showBroadcast && !showSettings);
  const eventIdsRef = useRef<Set<string>>(new Set());
  const lastSeenIdRef = useRef<string | null>(null);

  // Every machine's agents come with each peers read: home's daemon reads the
  // others (GET /peers?machines=all); nothing polls them (rfcs/machines.md).
  // With home unreachable, the other online machines are read one by one
  // through the tunnel, so their agents stay listed and reachable.
  const othersRef = useRef<string[]>([]);
  // Reads are numbered as they start. One's answer is kept unless a newer
  // one has already landed: a newer read that fails (the relay refuses a
  // burst with 429, or a machine times out) must not throw away an older
  // read's agents and leave the list empty (#865).
  const peersGen = useRef(0);
  const peersApplied = useRef(0);
  // The list as last read: what stays listed while home is unreachable, and
  // where a machine home could not read just now keeps its rows from.
  const lastPeersRef = useRef<Peer[]>([]);
  const [unread, setUnread] = useState<string[]>([]);
  const fetchPeers = useCallback(async () => {
    const mine = ++peersGen.current;
    let read = await peersEverywhere(API_BASE);
    if (mine < peersApplied.current) return;
    if (read === null) {
      // Home unreachable (the banner says why): its agents stay as last read,
      // and each other online machine is read directly.
      const others = othersRef.current;
      if (others.length === 0) return;
      const elsewhere = await Promise.all(others.map((m) => peersOn(API_BASE, m)));
      if (mine < peersApplied.current) return;
      const home = lastPeersRef.current.filter((p) => !p.readOn);
      read = { peers: mergePeers(home, elsewhere.map((rows) => rows ?? [])), partial: others.filter((_, i) => elsewhere[i] === null) };
    }
    peersApplied.current = mine;
    const peers = keepUnread(read, lastPeersRef.current);
    lastPeersRef.current = peers;
    setUnread(read.partial);
    setPeers(peers);
    setPeersLoaded(true);
  }, []);
  // One read of the agents at a time: asked for while one is in flight, it
  // runs once more after it (however many asked), so a burst costs at most
  // two reads. The daemon's tunnel queue is small; reads that pile up are
  // refused (429) and leave the list stale (#865).
  const peersInFlight = useRef<Promise<void> | null>(null);
  const peersAgain = useRef(false);
  const readPeers = useCallback((): Promise<void> => {
    if (peersInFlight.current) {
      peersAgain.current = true;
      return peersInFlight.current;
    }
    const run = (async () => {
      try {
        do {
          peersAgain.current = false;
          await fetchPeers();
        } while (peersAgain.current);
      } finally {
        peersInFlight.current = null;
      }
    })();
    peersInFlight.current = run;
    return run;
  }, [fetchPeers]);
  // A change in who is listed, from an event: read again once the burst
  // settles, as the conversation does (bumpConversation).
  const peersTimerRef = useRef<number | null>(null);
  const requestPeers = useCallback(() => {
    if (peersTimerRef.current !== null) return;
    peersTimerRef.current = window.setTimeout(() => {
      peersTimerRef.current = null;
      void readPeers();
    }, 250);
  }, [readPeers]);
  const othersKey = machines.others.join(",");
  const lastOthersKey = useRef("");
  useEffect(() => {
    // A new set of machines: read again now (the ref first, for every later
    // read), also when the last other machine went, so its rows go with it.
    othersRef.current = othersKey ? othersKey.split(",") : [];
    if (othersKey === lastOthersKey.current) return;
    lastOthersKey.current = othersKey;
    void readPeers();
  }, [othersKey, readPeers]);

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
        // A status event patches its row; a roster event (or a status event
        // for an agent not listed) reads the list again; a notice does neither.
        const effect = peerEventEffect(lastPeersRef.current, event);
        if (effect === "read") {
          requestPeers();
        } else if (effect) {
          lastPeersRef.current = effect.patch;
          setPeers(effect.patch);
          // A read in flight may answer from before this change: read once more after it.
          if (peersInFlight.current) peersAgain.current = true;
        }
        bumpConversation();
      }
      if (isInboxEvent(event)) setInboxSignal((value) => value + 1);
    },
    [requestPeers, bumpConversation],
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
    await Promise.all([readPeers(), fetchEvents()]);
    setRefreshSignal((value) => value + 1);
  }, [fetchEvents, readPeers]);

  useEffect(() => {
    queueMicrotask(() => {
      void Promise.all([readPeers(), fetchEvents()]);
    });
  }, [fetchEvents, readPeers]);

  const selectedPeer = useMemo(
    () => (selectedPeerId ? peers.find((peer) => peer.peer_id === selectedPeerId) ?? null : null),
    [peers, selectedPeerId]
  );

  // The agents a person talks to: not the bridges, not the human.
  const visiblePeers = useMemo(
    () => peers.filter((peer) => peer.role !== "service" && peer.role !== "human"),
    [peers]
  );
  // POST /broadcast reaches the answering daemon's agents only, so the
  // dialog counts those, not the agents read from other machines.
  const localPeers = useMemo(() => peers.filter((peer) => !targetOf(peer)), [peers]);

  // Whether this daemon forwards: until it has said so, no item offers Forward.
  const { rows: conversationRows, canForward } = useConversations(API_BASE, convSignal + refreshSignal);
  // Who an item can be forwarded to: every agent that takes input, when this
  // daemon forwards. No targets, no Forward, in every view.
  const forwardTargets = useMemo(
    // A forward goes to the address the agent's daemon gives, through home's
    // /conversation (#804); an agent on another machine is already named
    // name@machine by its daemon.
    () =>
      !canForward ? [] : visiblePeers
        .filter((peer) => peer.addressable !== false)
        .map((peer) => {
          const far = targetOf(peer);
          return {
            peer_id: peer.peer_id,
            name: peerLabel(peer),
            label: labelOf(peer),
            to: sendAddress(peer.peer_id, { address: peer.address, elsewhere: Boolean(far) }),
          };
        }),
    [visiblePeers, canForward],
  );

  // Every agent sends to an orchestrator: a live one, else a known one (the
  // message waits for it), else none at all (the send is refused). Say so
  // only when none is live.
  const orchestratorNotice = useMemo(() => {
    if (!peersLoaded) return null; // not before the first read
    const known = peers.filter((peer) => peer.role === "orchestrator");
    if (known.some((peer) => peer.status === "online" || peer.status === "busy")) return null;
    return known.length > 0
      ? "The orchestrator is offline: messages to Every agent wait until it is back."
      : "No orchestrator is running: start one with repowire orchestrator start, or pick an agent.";
  }, [peers, peersLoaded]);

  // Each place keeps where it was, as the app's tabs do; choosing Agents
  // again while on it goes back to the list.
  const go = useCallback(
    (view: MainView) => {
      if (view === "agents" && mainView === "agents") {
        setSelectedPeerId(null);
        setAgentsPage("list");
      }
      if (view === "inbox") setInboxNeedsYou(false);
      setMainView(view);
    },
    [mainView],
  );

  const openAgent = useCallback((peer: Peer) => {
    setSelectedPeerId(peer.peer_id);
    setAgentsPage("list");
    setMainView("agents");
  }, []);

  const openJobs = useCallback(() => {
    setSelectedPeerId(null);
    setAgentsPage("jobs");
    setMainView("agents");
  }, []);
  const openMachines = useCallback(() => {
    setSelectedPeerId(null);
    setAgentsPage("machines");
    setMainView("agents");
    reloadMachines();
  }, [reloadMachines]);

  // The pill: the Inbox at what needs the human.
  const openNeedsYou = useCallback(() => {
    setInboxNeedsYou(true);
    setMainView("inbox");
  }, []);

  // An Inbox item's home: the Every agent view, held at it.
  const openInConversation = useCallback((id: string) => {
    setTalk((prev) => talkAt(prev, id));
    setMainView("talk");
  }, []);

  // The palette's commands: the three places, what the Agents header holds,
  // and one per agent.
  const commands = useMemo<Command[]>(() => {
    const list: Command[] = [
      { id: "talk", label: "Go to conversation" },
      { id: "inbox", label: "Go to inbox", hint: inbox.needsYou.length ? `${inbox.needsYou.length} need${inbox.needsYou.length === 1 ? "s" : ""} you` : undefined },
      { id: "agents", label: "Go to agents" },
      { id: "jobs", label: "Go to jobs" },
      ...(machines.available ? [{ id: "machines", label: "Go to machines" }] : []),
      { id: "settings", label: "Settings…" },
      { id: "spawn", label: "Spawn an agent…" },
      { id: "broadcast", label: "Broadcast to the mesh…" },
      { id: "refresh", label: "Refresh" },
    ];
    if (selectedPeer && mainView === "agents") list.unshift({ id: "describe", label: `Set description of @${peerLabel(selectedPeer)}…` });
    for (const peer of visiblePeers) {
      list.push({ id: "peer:" + peer.peer_id, label: `Open @${peerLabel(peer)}`, hint: `${peer.circle || "default"} · ${peer.status}` });
    }
    return list;
  }, [selectedPeer, mainView, visiblePeers, inbox.needsYou.length, machines.available]);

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
        case "machines":
          openMachines();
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
    [visiblePeers, openAgent, go, openJobs, openMachines, refreshData],
  );

  return (
    <LoadedAgents.Provider value={peers}>
    <div className="bg-surface text-on-surface font-body mesh-bg md:h-dvh md:overflow-hidden">
      <div className="flex min-h-dvh flex-col md:h-full md:min-h-0">
        <TopBar connection={connection} activeView={mainView} needsYou={inbox.needsYou.length} onChange={(view) => go(view as MainView)} />
        {machines.homeOffline && <HomeOfflineBanner offline={machines.homeOffline} />}
        {unread.length > 0 && <UnreadMachinesNotice machines={unread} />}

        <main className="relative flex min-h-0 flex-1 flex-col bg-surface-dim md:overflow-hidden">
          {mainView === "talk" ? (
            <ConversationView
                apiBase={API_BASE}
                scopeKey={JSON.stringify([API_BASE, machines.selfId, machines.homeId])}
                signal={convSignal + refreshSignal}
                rows={conversationRows}
                talk={talk}
                onTalk={setTalk}
                onNeedsYou={openNeedsYou}
                onMarkRead={inbox.markRead}
                notice={orchestratorNotice}
                agents={forwardTargets}
              />
          ) : mainView === "inbox" ? (
            <InboxView
              key={inboxNeedsYou ? "needs-you" : "all"}
              inbox={inbox}
              apiBase={API_BASE}
              needsYou={inboxNeedsYou}
              onOpenConversation={openInConversation}
              agents={forwardTargets}
            />
          ) : mainView === "agents" && selectedPeer ? (
            <PeerView
              peer={selectedPeer}
              events={events}
              apiBase={API_BASE}
              onClose={() => setSelectedPeerId(null)}
              onSent={refreshData}
              editDescriptionSignal={descriptionSignal}
              inboxItems={inbox.items}
              onInboxReply={inbox.reply}
              forwardTargets={forwardTargets}
              humanPeerId={inbox.humanPeerId}
              conversationSignal={convSignal}
              machines={machines.machines}
              target={targetOf(selectedPeer)}
            />
          ) : agentsPage === "machines" && machines.available ? (
            <>
              <BackBar label="Agents" onBack={() => setAgentsPage("list")} />
              <MachinesView apiBase={API_BASE} state={machines} />
            </>
          ) : agentsPage === "jobs" ? (
            <>
              <BackBar label="Agents" onBack={() => setAgentsPage("list")} />
              <JobsView apiBase={API_BASE} refreshSignal={refreshSignal} />
            </>
          ) : (
            <AgentsView
              peers={visiblePeers}
              loaded={peersLoaded}
              selfId={machines.selfId}
              inboxItems={inbox.needsYou}
              onOpen={openAgent}
              onJobs={openJobs}
              onMachines={machines.available ? openMachines : undefined}
              onSettings={() => setShowSettings(true)}
              onSpawn={() => setShowSpawn(true)}
              onBroadcast={() => setShowBroadcast(true)}
            />
          )}
        </main>

        <MobileTabs activeTab={mainView as MobileTab} needsYou={inbox.needsYou.length} onChange={(tab) => go(tab as MainView)} />
      </div>

      {showPalette && <CommandPalette commands={commands} onRun={runCommand} onClose={() => setShowPalette(false)} />}
      {showBroadcast && <BroadcastDialog apiBase={API_BASE} peers={localPeers} onClose={() => setShowBroadcast(false)} />}
      {showSpawn && (
        <SpawnDialog
          apiBase={API_BASE}
          machines={machines.machines}
          selfId={machines.selfId}
          onClose={() => setShowSpawn(false)}
          onSpawned={(machine) => {
            void refreshData();
            // Another machine's agents don't stream here: read them again once it has registered.
            if (machine) window.setTimeout(() => void refreshData(), 2000);
          }}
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
    </LoadedAgents.Provider>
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
