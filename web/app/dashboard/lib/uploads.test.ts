import { afterEach, describe, expect, it, vi } from "vitest";
import { uploadAll } from "./uploads";

const file = (name: string) => new File(["x"], name, { type: "image/png" });
const ok = (id: string) => new Response(JSON.stringify({ id, path: `/up/${id}` }), { status: 200 });

describe("uploadAll: one at a time, each file uploaded once, as iOS (#896)", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("a retry uploads only what did not land, and names which one failed and why", async () => {
    const a = file("a.png");
    const b = file("b.png");
    let n = 0;
    const fetchMock = vi.fn(async () => (++n === 2 ? new Response(JSON.stringify({ detail: "too large" }), { status: 413 }) : ok(`att-${n}`)));
    vi.stubGlobal("fetch", fetchMock);
    const steps: string[] = [];
    const first = await uploadAll("", [a, b], (i, count) => steps.push(`${i}/${count}`));
    expect(first).toEqual({ error: "Attachment 2 of 2 didn't upload (too large)" });
    expect(steps).toEqual(["1/2", "2/2"]);

    steps.length = 0;
    const retry = await uploadAll("", [a, b], (i, count) => steps.push(`${i}/${count}`));
    expect(retry).toEqual({ refs: [{ id: "att-1", path: "/up/att-1" }, { id: "att-3", path: "/up/att-3" }] });
    expect(steps).toEqual(["2/2"]);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it("says timed out, a network error, or the status when the daemon says nothing", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new DOMException("t", "TimeoutError"); }));
    expect(await uploadAll("", [file("t.png")], () => {})).toEqual({ error: "Attachment 1 of 1 didn't upload (timed out)" });
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("Failed to fetch"); }));
    expect(await uploadAll("", [file("n.png")], () => {})).toEqual({ error: "Attachment 1 of 1 didn't upload (network error)" });
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 502 })));
    expect(await uploadAll("", [file("s.png")], () => {})).toEqual({ error: "Attachment 1 of 1 didn't upload (error 502)" });
  });

  it("gives up on an upload after the timeout", async () => {
    vi.stubGlobal("fetch", vi.fn((_url: string, init: RequestInit) => new Promise((_, reject) => {
      init.signal!.addEventListener("abort", () => reject(init.signal!.reason));
    })));
    expect(await uploadAll("", [file("slow.png")], () => {}, 20)).toEqual({ error: "Attachment 1 of 1 didn't upload (timed out)" });
  });
});

describe("message limits and upload destination ownership", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("rejects count and a later oversized file before uploading anything", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    expect(await uploadAll("", Array.from({ length: 11 }, (_, i) => file(`${i}.txt`)), () => {}))
      .toEqual({ error: "Up to 10 attachments in one message." });
    const large = new File([new Uint8Array(10 * 1024 * 1024 + 1)], "large.bin");
    expect(await uploadAll("", [file("valid.txt"), large], () => {}))
      .toEqual({ error: "That file is 10,485,761 bytes. Attachments can be up to 10 MB." });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("allows exactly 10 MiB and reuses the same object after removal/re-add only on its upload base", async () => {
    const fetchMock = vi.fn(async (url: string) => ok(url));
    vi.stubGlobal("fetch", fetchMock);
    const picked = new File([new Uint8Array(10 * 1024 * 1024)], "boundary.bin");
    const first = await uploadAll("/home", [picked], () => {});
    expect(await uploadAll("/home", [], () => {})).toEqual({ refs: [] });
    expect(await uploadAll("/home", [picked], () => {})).toEqual(first);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await uploadAll("/other", [picked], () => {});
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.calls.map((call) => call[0])).toEqual(["/home/attachments", "/other/attachments"]);
  });
});
