import { afterEach, describe, expect, it, vi } from "vitest";
import { signedIn } from "./signIn";

afterEach(() => vi.unstubAllGlobals());

function answer(init: { type?: ResponseType; status?: number } | Error) {
  const fetchMock = vi.fn(async () => {
    if (init instanceof Error) throw init;
    return { type: init.type ?? "basic", status: init.status ?? 200 } as Response;
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

describe("signedIn", () => {
  it("is false when the relay redirects to sign in", async () => {
    const fetchMock = answer({ type: "opaqueredirect", status: 0 });
    expect(await signedIn("")).toBe(false);
    expect(fetchMock).toHaveBeenCalledWith("/auth/check", expect.objectContaining({ redirect: "manual" }));
  });

  it("is false when the relay refuses the cookie (401)", async () => {
    answer({ status: 401 });
    expect(await signedIn("")).toBe(false);
  });

  it("is true for an answer that is not about sign-in", async () => {
    for (const status of [204, 404, 503]) {
      answer({ status });
      expect(await signedIn("")).toBe(true);
    }
  });

  it("is true when the server cannot be reached", async () => {
    answer(new TypeError("network"));
    expect(await signedIn("")).toBe(true);
  });
});
