// The hosted dashboard is a static page that nginx hands to any browser
// holding the sign-in cookie, without checking it (the key never passes
// through nginx). The page asks the relay itself: GET /auth/check answers
// 204 for a cookie the relay accepts and 401 otherwise. A daemon-served
// dashboard has no such route (404): it is signed in by being local.

import { useEffect } from "react";

/** False when the server says this browser is not signed in. */
export async function signedIn(apiBase: string): Promise<boolean> {
  try {
    const res = await fetch(`${apiBase}/auth/check`, { redirect: "manual", cache: "no-store", credentials: "include" });
    return !(res.type === "opaqueredirect" || res.status === 401);
  } catch {
    // Unreachable is not an answer about sign-in; the page reports it.
    return true;
  }
}

/** Sends a browser the server refuses to sign in, once, as the page opens. */
export function useSignInGate(apiBase: string): void {
  useEffect(() => {
    let live = true;
    void signedIn(apiBase).then((ok) => {
      if (live && !ok) window.location.replace("/");
    });
    return () => {
      live = false;
    };
  }, [apiBase]);
}
