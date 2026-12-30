"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useEventStream } from "./lib/useEventStream";
import { BroadcastDialog } from "./components/BroadcastDialog";
import { ChatView, chatAgents, defaultAgent, totals } from "./components/ChatView";
import { SettingsDialog, SpawnDialog } from "./components/DashboardDialogs";
import { AgentsView } from "./components/AgentsView";
import { OutboxProvider } from "./components/Outbox";
import { AgentView } from "./components/AgentView";
import { MachinesView } from "./components/MachinesView";
import { keepUnread, mergePeers, peersEverywhere, peersOn, targetOf, useMachines } from "./lib/machines";
import { changesEverywhere, type ChangesByPeer } from "./lib/changes";
import { LoadedAgents } from "./lib/names";
import { HomeOfflineBanner, UnreadMachinesNotice } from "./components/HomeOfflineBanner";
import { MobileTabs } from "./components/MobileTabs";
import { TopBar, type Place } from "./components/TopBar";
import type { Event, Peer } from "./types";
import { isConversationEvent, isInboxEvent, isLifecycleEvent, peerLabel } from "./types";
import { CommandPalette, isMac, useCommandShortcut, type Command } from "./components/CommandPalette";
import { markRead, useConversations } from "./lib/conversation";
import { peerEventEffect } from "./lib/peerEvents";
import { useSignInGate } from "./lib/signIn";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE ?? "";

/** The two places: Chat (one agent at a time) and Agents (each agent's work). */
type MainView = Place;

/** Is the key for the page, not for a field being typed in? */
function pageKey(e: KeyboardEvent): boolean {
  const el = e.target as HTMLElement | null;
  const typing = el && (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT" || el.isContentEditable);
  return !typing && !e.metaKey && !e.ctrlKey && !e.altKey && !e.isComposing;
}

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
  return <OutboxProvider><DashboardInner /></OutboxProvider>;
}

function DashboardInner() {
  useSignInGate(API_BASE);
  const [peers, setPeers] = useState<Peer[]>([]);
  const [peersLoaded, setPeersLoaded] = useState(false);
  const [selectedPeerId, setSelectedPeerId] = useState<string | null>(null);
  const [mainView, setMainView] = useState<MainView>("chat");
  // Inside Agents: the list, or Machines (an agent's work is selectedPeerId).
  const [agentsPage, setAgentsPage] = useState<"list" | "machines">("list");
  // The agent Chat talks to: picked, else the default (an orchestrator).
  const [chatPeer, setChatPeer] = useState<string | null>(null);
  const [switcherSignal, setSwitcherSignal] = useState(0);
  // The shown agent's chat events, counted: its work is read again on each.
  const [agentSignal, setAgentSignal] = useState(0);
  const selectedRef = useRef<string | null>(null);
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
  const [refreshSignal, setRefreshSignal] = useState(0);
  // The owner's machines: read with each refresh, and again when the page opens.
  const machines = useMachines(API_BASE, refreshSignal);
  const reloadMachines = machines.reload;
  const [showSpawn, setShowSpawn] = useState(false);
  const [showBroadcast, setShowBroadcast] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const [showPalette, setShowPalette] = useState(false);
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
  // Each live agent's lines changed this session, read after each peers read
  // that lands, as the app does; what a machine can't say now stays as it said last.
  const [changes, setChanges] = useState<ChangesByPeer>({});
  const changesRef = useRef<ChangesByPeer>({});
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
    const next = await changesEverywhere(API_BASE, othersRef.current, peers, changesRef.current);
    if (mine < peersApplied.current) return;
    changesRef.current = next;
    setChanges(next);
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
      // The shown agent's turns: its work is read again (throttled in useTimeline).
      if ((event.type === "chat_turn" || event.type === "chat_turn_delta") && selectedRef.current && (event.peer_id === selectedRef.current || event.peer === selectedRef.current)) {
        setAgentSignal((value) => value + 1);
      }
      // Conversation signals (#740) say an item changed: the conversation
      // view rereads.
      if (isConversationEvent(event)) {
        bumpConversation();
        return;
      }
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
      // Reads and answers change the counts: the conversations are read again.
      if (isInboxEvent(event)) bumpConversation();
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
      setConvSignal((value) => value + 1);
      setAgentSignal((value) => value + 1);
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

  const { rows: conversationRows, loaded: conversationsLoaded } = useConversations(API_BASE, convSignal + refreshSignal);
  const agents = useMemo(() => chatAgents(conversationRows, visiblePeers), [conversationRows, visiblePeers]);
  // The default agent is chosen once, when the agents and conversations are
  // both read, and kept: counts that move never swap the agent (and its
  // draft and place) under the reader.
  const fallback = peersLoaded && conversationsLoaded ? defaultAgent(agents) : null;
  if (chatPeer === null && fallback !== null) setChatPeer(fallback);
  const talkingTo = chatPeer ?? fallback;
  // Who self and home are scopes what is read; unknown until /machines answers.
  const scopeKey = machines.settled ? JSON.stringify([API_BASE, machines.selfId, machines.homeId]) : null;
  const needsYou = totals(conversationRows).asks;
  const onMarkRead = useCallback((id: string) => markRead(API_BASE, id), []);
  useEffect(() => {
    selectedRef.current = mainView === "agents" ? selectedPeerId : null;
  }, [mainView, selectedPeerId]);

  // Chat opens on the orchestrator. Say so when none is live: a message to an
  // offline one waits for it.
  const orchestratorNotice = useMemo(() => {
    if (!peersLoaded) return null; // not before the first read
    const known = peers.filter((peer) => peer.role === "orchestrator");
    if (known.some((peer) => peer.status === "online" || peer.status === "busy")) return null;
    if (talkingTo && !known.some((peer) => peer.peer_id === talkingTo)) return null;
    return known.length > 0
      ? "The orchestrator is offline: messages wait until it is back."
      : "No orchestrator is running: start one with repowire orchestrator start, or pick an agent.";
  }, [peers, peersLoaded, talkingTo]);

  // Each place keeps where it was; choosing Agents again while on it goes
  // back to the list.
  const go = useCallback(
    (view: MainView) => {
      if (view === "agents" && mainView === "agents") {
        setSelectedPeerId(null);
        setAgentsPage("list");
      }
      setMainView(view);
    },
    [mainView],
  );

  // The turn an agent's work opens at, when opened from a summary line in Chat.
  const [agentAnchor, setAgentAnchor] = useState<{ session_id: string; turn_id: string } | undefined>(undefined);
  const openAgent = useCallback((peer: Peer | string, at?: { session_id: string; turn_id: string }) => {
    setAgentAnchor(at);
    setSelectedPeerId(typeof peer === "string" ? peer : peer.peer_id);
    setAgentsPage("list");
    setMainView("agents");
  }, []);
  const talkTo = useCallback((peerId: string) => {
    setChatPeer(peerId);
    setMainView("chat");
  }, []);
  const openMachines = useCallback(() => {
    setSelectedPeerId(null);
    setAgentsPage("machines");
    setMainView("agents");
    reloadMachines();
  }, [reloadMachines]);

  // Keys, outside a field: c Chat, a Agents, t switch agent, / write.
  // Anywhere, the composer included: Cmd-. (Ctrl-.) switch agent.
  const anyDialog = showSpawn || showBroadcast || showSettings || showPalette;
  useEffect(() => {
    if (anyDialog) return;
    const switchAgent = () => {
      setMainView("chat");
      setSwitcherSignal((n) => n + 1);
    };
    const onKey = (e: KeyboardEvent) => {
      // Cmd-. on a Mac, Ctrl-. elsewhere: no browser binds it (Cmd/Ctrl-J opens downloads).
      if ((isMac() ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey) && !e.altKey && !e.shiftKey && !e.repeat && e.key === ".") {
        e.preventDefault();
        switchAgent();
        return;
      }
      if (!pageKey(e)) return;
      if (e.key === "c") go("chat");
      else if (e.key === "a" && mainView !== "agents") go("agents");
      else if (e.key === "t") switchAgent();
      else if (e.key === "/") {
        // Chat's composer, or the one under an agent's work.
        const composer = document.querySelector<HTMLTextAreaElement>("[data-testid=composer]");
        if (!composer) return;
        composer.focus();
      } else return;
      e.preventDefault();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [anyDialog, go, mainView]);

  // The palette's commands: the two places, what the Agents header holds, and
  // two per agent (talk to it, open its work).
  const commands = useMemo<Command[]>(() => {
    const list: Command[] = [
      { id: "chat", label: "Go to chat", hint: needsYou ? `${needsYou} need${needsYou === 1 ? "s" : ""} you` : "C" },
      { id: "agents", label: "Go to agents", hint: "A" },
      { id: "switch", label: "Switch agent…", hint: `T · ${isMac() ? "⌘." : "Ctrl+."}` },
      ...(machines.available ? [{ id: "machines", label: "Go to machines" }] : []),
      { id: "settings", label: "Settings…" },
      { id: "spawn", label: "Spawn an agent…" },
      { id: "broadcast", label: "Broadcast to the mesh…" },
      { id: "refresh", label: "Refresh" },
    ];
    for (const peer of visiblePeers) {
      list.push({ id: "talk:" + peer.peer_id, label: `Talk to @${peerLabel(peer)}`, hint: peer.status });
      list.push({ id: "peer:" + peer.peer_id, label: `Open @${peerLabel(peer)}'s work`, hint: `${peer.circle || "default"} · ${peer.status}` });
    }
    return list;
  }, [visiblePeers, needsYou, machines.available]);

  const runCommand = useCallback(
    (id: string) => {
      if (id.startsWith("peer:")) {
        openAgent(id.slice("peer:".length));
        return;
      }
      if (id.startsWith("talk:")) {
        talkTo(id.slice("talk:".length));
        return;
      }
      switch (id) {
        case "chat":
        case "agents":
          go(id);
          break;
        case "switch":
          setMainView("chat");
          setSwitcherSignal((n) => n + 1);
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
      }
    },
    [openAgent, talkTo, go, openMachines, refreshData],
  );

  return (
    <LoadedAgents.Provider value={peers}>
    <div className="h-dvh overflow-hidden bg-page font-body text-fg">
      <div className="flex h-full min-h-0 flex-col">
        <TopBar connection={connection} activeView={mainView} needsYou={needsYou} onChange={go} />
        {machines.homeOffline && <HomeOfflineBanner offline={machines.homeOffline} />}
        {unread.length > 0 && <UnreadMachinesNotice machines={unread} />}

        <main className="relative flex min-h-0 flex-1 flex-col bg-page">
          {mainView === "chat" ? (
            <ChatView
              apiBase={API_BASE}
              scopeKey={scopeKey}
              signal={convSignal + refreshSignal}
              agents={agents}
              rows={conversationRows}
              peer={talkingTo}
              onPeer={setChatPeer}
              onMarkRead={onMarkRead}
              onOpenAgent={openAgent}
              notice={orchestratorNotice}
              switcherSignal={switcherSignal}
            />
          ) : selectedPeer ? (
            <AgentView
              peer={selectedPeer}
              apiBase={API_BASE}
              target={targetOf(selectedPeer)}
              signal={agentSignal + refreshSignal}
              conversationSignal={convSignal + refreshSignal}
              anchor={agentAnchor}
              scopeKey={scopeKey ?? undefined}
              keys={!anyDialog}
              onBack={() => setSelectedPeerId(null)}
              onMessage={() => talkTo(selectedPeer.peer_id)}
              onChanged={() => {
                setSelectedPeerId(null);
                void refreshData();
              }}
            />
          ) : agentsPage === "machines" && machines.available ? (
            <>
              <BackBar label="Agents" onBack={() => setAgentsPage("list")} />
              <MachinesView apiBase={API_BASE} state={machines} />
            </>
          ) : (
            <AgentsView
              peers={visiblePeers}
              loaded={peersLoaded}
              selfId={machines.selfId}
              rows={conversationRows}
              changes={changes}
              onOpen={openAgent}
              onMachines={machines.available ? openMachines : undefined}
              onSettings={() => setShowSettings(true)}
              onSpawn={() => setShowSpawn(true)}
              onBroadcast={() => setShowBroadcast(true)}
            />
          )}
        </main>

        <MobileTabs activeTab={mainView} needsYou={needsYou} onChange={go} />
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
