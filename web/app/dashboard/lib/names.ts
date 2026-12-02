"use client";

// One rule for how a sender or party is named on every surface, as the app
// names them: a loaded agent's name, else the name its record carries, else
// "an agent on <machine>" for an agent on another machine. Never an id: home
// names an agent elsewhere by an opaque one, and a daemon with no recorded
// name for it leaves the name empty.

import { createContext, useCallback, useContext } from "react";
import { peerLabel, type Peer, type RemoteRef } from "../types";

/** Whom a record names: its recorded name, its parts on another machine, and its id here. */
export interface Party {
  name?: string;
  remote?: RemoteRef;
  peer_id?: string;
}

/** The agents the dashboard has loaded (home's and each other machine's). */
export const LoadedAgents = createContext<Peer[]>([]);

export function nameOf(party: Party, agents: Peer[] = []): string {
  const { remote } = party;
  const loaded = remote
    ? agents.find((p) => p.readOn === remote.machine && p.peer_id === remote.peer_id)
    : party.peer_id
      ? agents.find((p) => !p.readOn && p.peer_id === party.peer_id)
      : undefined;
  if (loaded) return remote ? `@${peerLabel(loaded)}@${remote.machine}` : `@${peerLabel(loaded)}`;
  if (party.name) return `@${party.name}`;
  return remote ? `an agent on ${remote.machine}` : "an agent";
}

/** nameOf, with the agents the page has loaded. */
export function useNameOf(): (party: Party) => string {
  const agents = useContext(LoadedAgents);
  return useCallback((party: Party) => nameOf(party, agents), [agents]);
}
