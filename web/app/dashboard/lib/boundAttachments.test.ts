import { afterEach, describe, expect, it, vi } from "vitest";
import { attachmentProofSize, localAttachmentBinding, readBoundAttachment } from "./boundAttachments";
const id = "5020c0fe-5501-45f0-bc35-f4be899a22ea";
const binding = { version: 1, store_id: "6d3c1dca-61d2-4d85-9846-b85a36fd7d41", instance_id: id } as const;
const headers = (size = "3") => ({ "X-Repowire-Attachment-Binding-Version": "1", "X-Repowire-Attachment-Store": binding.store_id, "X-Repowire-Attachment-Instance": id, "X-Repowire-Attachment-Size": size, "Content-Disposition": 'attachment; filename="report.txt"' });
afterEach(() => vi.unstubAllGlobals());
describe("bound file download", () => {
  it("requires exact identity and canonical size without repairing IDs", () => {
    expect(localAttachmentBinding(binding, id)).toEqual(binding);
    expect(localAttachmentBinding(binding, "different")).toBeUndefined();
    expect(localAttachmentBinding({ ...binding, version: 2 }, id)).toBeUndefined();
    for (const size of [null, "", "01", "-1", "3.0", "3,3", " 3", "3 ", "10485761", "9999999999999999999999999"]) expect(attachmentProofSize(size)).toBeUndefined();
    expect(attachmentProofSize("0")).toBe(0); expect(attachmentProofSize("10485760")).toBe(10485760);
  });
  it("checks positive proof before accepting bytes and supports zero", async () => {
    for (const body of ["abc", ""]) {
      const fetch = vi.fn().mockResolvedValue(new Response(body, { headers: headers(String(body.length)) })); vi.stubGlobal("fetch", fetch);
      const file = await readBoundAttachment("", id, binding, new AbortController().signal);
      expect(file.blob.size).toBe(body.length); expect(file.filename).toBe("report.txt");
      expect(fetch).toHaveBeenCalledTimes(1); expect(fetch.mock.calls[0][1]).toMatchObject({ redirect: "error", cache: "no-store", credentials: "include" });
      expect(fetch.mock.calls[0][1].headers["X-Repowire-Attachment-Instance"]).toBe(id);
    }
  });
  it("refuses legacy200, bad identity/size and truncated/extra data without fallback", async () => {
    const cases = [new Response("old"), new Response("abc", { headers: { ...headers(), "X-Repowire-Attachment-Store": "wrong" } }), new Response("abc", { headers: headers("3,3") }), new Response("ab", { headers: headers() }), new Response("abcd", { headers: headers() }), new Response("abc", { headers: { ...headers(), "Content-Length": "4" } })];
    for (const response of cases) {
      const fetch = vi.fn().mockResolvedValue(response); vi.stubGlobal("fetch", fetch);
      await expect(readBoundAttachment("", id, binding, new AbortController().signal)).rejects.toThrow();
      expect(fetch).toHaveBeenCalledTimes(1);
    }
  });
  it("never requests foreign origins and aborts a waiting body", async () => {
    const fetch = vi.fn(); vi.stubGlobal("fetch", fetch);
    await expect(readBoundAttachment("https://foreign.invalid", id, binding, new AbortController().signal)).rejects.toThrow(/origin/); expect(fetch).not.toHaveBeenCalled();
    let cancelled = false; const stream = new ReadableStream<Uint8Array>({ cancel() { cancelled = true; } });
    fetch.mockResolvedValue(new Response(stream, { headers: headers() }));
    const controller = new AbortController(); const operation = readBoundAttachment("", id, binding, controller.signal); controller.abort();
    await expect(operation).rejects.toThrow(); expect(cancelled).toBe(true);
  });
});

it("refuses redirected responses even if a faulty fetch adapter returns matching proof", async () => {
  const response = new Response("abc", { headers: headers() }); Object.defineProperty(response, "redirected", { value: true });
  const fetch = vi.fn().mockResolvedValue(response); vi.stubGlobal("fetch", fetch);
  await expect(readBoundAttachment("", id, binding, new AbortController().signal)).rejects.toThrow(/confirm/); expect(fetch).toHaveBeenCalledTimes(1);
});
