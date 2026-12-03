"use client";

// One rule for how a sender or party is named on every surface, as the app
// names them. Its name, in lists, titles and headers: the daemon's label
// ("Orchestrator", "Bob on desk"), else its display name as given (bob@desk
// for one on another machine), of the loaded agent first, then of the record.
// Its handle, for addresses and outcomes: @ and the display name. With
// neither, "an agent on <machine>" or "an agent". Never an id: home names an
// agent elsewhere by an opaque one, and a daemon with no recorded name for it
// leaves the name empty.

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

/** A party's label and display name: the loaded agent's, else the record's. */
function who(party: Party, agents: Peer[]): { label?: string; display?: string } {
  const { remote } = party;
  const loaded = remote
    ? agents.find((p) => p.readOn === remote.machine && p.peer_id === remote.peer_id)
    : party.peer_id
      ? agents.find((p) => !p.readOn && p.peer_id === party.peer_id)
      : undefined;
  if (loaded) return { label: labelOf(loaded), display: peerLabel(loaded) || undefined };
  return { label: party.label || undefined, display: party.name || undefined };
}

/** Nobody to name: an agent, on its machine when it is elsewhere. */
function unnamed(party: Party): string {
  return party.remote ? `an agent on ${party.remote.machine}` : "an agent";
}

/** A party's name, in lists, titles and headers: its label, else its display name. */
export function nameOf(party: Party, agents: Peer[] = []): string {
  const { label, display } = who(party, agents);
  return label ?? display ?? unnamed(party);
}

/** A party's handle (@display_name), never its label: for outcomes such as "sent to @x". */
export function handleOf(party: Party, agents: Peer[] = []): string {
  const { display } = who(party, agents);
  return display ? `@${display}` : unnamed(party);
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
