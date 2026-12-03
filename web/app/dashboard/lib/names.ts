"use client";

// One rule for how a sender or party is named on every surface, as the app
// names them: the name a person reads (the daemon's label: "Orchestrator",
// "Bob on desk"), else the handle (@display_name), of the loaded agent first,
// then of the record; else "an agent on <machine>" for an agent on another
// machine, or "an agent". Never an id: home names an agent elsewhere by an
// opaque one, and a daemon with no recorded name for it leaves the name empty.

import { createContext, useCallback, useContext } from "react";
import { labelOf, peerLabel, type Peer, type RemoteRef } from "../types";

/** Whom a record names: its recorded name, its parts on another machine, and its id here. */
export interface Party {
  name?: string;
  label?: string;
  remote?: RemoteRef;
  peer_id?: string;
}

/** The agents the dashboard has loaded (home's and each other machine's). */
export const LoadedAgents = createContext<Peer[]>([]);

export function nameOf(party: Party, agents: Peer[] = [], labels = true): string {
  const { remote } = party;
  const loaded = remote
    ? agents.find((p) => p.readOn === remote.machine && p.peer_id === remote.peer_id)
    : party.peer_id
      ? agents.find((p) => !p.readOn && p.peer_id === party.peer_id)
      : undefined;
  const loadedLabel = loaded && labelOf(loaded);
  if (labels && loadedLabel) return loadedLabel;
  // A loaded agent on another machine is named as its daemon names it (bob@desk).
  if (loaded) return `@${peerLabel(loaded)}`;
  if (labels && party.label) return party.label;
  if (party.name) return `@${party.name}`;
  return remote ? `an agent on ${remote.machine}` : "an agent";
}

/** A party's handle (@display_name), never its label: for outcomes such as "sent to @x". */
export function handleOf(party: Party, agents: Peer[] = []): string {
  return nameOf(party, agents, false);
}

/** handleOf, with the agents the page has loaded. */
export function useHandleOf(): (party: Party) => string {
  const agents = useContext(LoadedAgents);
  return useCallback((party: Party) => handleOf(party, agents), [agents]);
}

/** nameOf, with the agents the page has loaded. */
export function useNameOf(): (party: Party) => string {
  const agents = useContext(LoadedAgents);
  return useCallback((party: Party) => nameOf(party, agents), [agents]);
}
