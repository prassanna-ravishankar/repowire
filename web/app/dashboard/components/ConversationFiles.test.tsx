import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { ConversationFiles } from "./ConversationFiles";
import { useConversation, type ConvItem } from "../lib/conversation";
const projection = { version: 1, scope: "loaded_direct_items", status: "complete" } as const;
const item = { id: "i", source: "inbox", peer: "p", peer_name: "agent", from: { name: "human" }, created_at: "2026-12-01T00:00:00Z", attachment_evidence: { status: "complete", references: [{ slot: 0, filename: "report.pdf", metadata_limited: false, storage_origin: { state: "unknown" } }] } } as ConvItem;
const response = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });
afterEach(() => vi.unstubAllGlobals());
it("inspects metadata without fetching a file and navigates only to the original source", () => {
  const fetch = vi.fn(); vi.stubGlobal("fetch", fetch); const onSource = vi.fn();
  render(<ConversationFiles scope="account" items={[item]} projection={projection} aggregate hasOlder onSource={onSource} />);
  fireEvent.click(screen.getByText("Files · Every agent"));
  expect(screen.getByText("report.pdf")).toBeTruthy(); expect(screen.getByText(/Shared by human/)).toBeTruthy();
  expect(screen.getByText(/Older messages aren’t indexed/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "View source message" }));
  expect(onSource).toHaveBeenCalledExactlyOnceWith("i"); expect(fetch).not.toHaveBeenCalled();
  expect(screen.queryByRole("link")).toBeNull();
});
it("retains page support and marks an unsupported older page limited with no extra reads", async () => {
  const fetch = vi.fn(async (url: string) => response(url.includes("before=")
    ? { items: [{ ...item, id: "old" }], older: null }
    : { items: [item], older: "cursor", attachment_projection: projection })); vi.stubGlobal("fetch", fetch);
  const { result } = renderHook(() => useConversation("", "p", "direct", [], 0, null, () => {}));
  await waitFor(() => expect(result.current.loading).toBe(false));
  expect(result.current.attachmentProjection?.status).toBe("complete");
  await act(() => result.current.loadOlder());
  expect(result.current.attachmentProjection?.status).toBe("limited");
  expect(result.current.items[0].attachment_evidence).toBeUndefined(); expect(fetch).toHaveBeenCalledTimes(2);
});
it("discards previous account/config scope response before publishing metadata", async () => {
  let finish!: (response: Response) => void;
  const fetch = vi.fn().mockImplementationOnce(() => new Promise<Response>(resolve => { finish = resolve; }))
    .mockResolvedValue(response({ items: [{ ...item, id: "new" }], attachment_projection: projection })); vi.stubGlobal("fetch", fetch);
  const { result, rerender } = renderHook(({ scope }) => useConversation("", "p", "direct", [], 0, null, () => {}, scope), { initialProps: { scope: "account1" } });
  rerender({ scope: "account2" });
  await waitFor(() => expect(result.current.items[0]?.id).toBe("new"));
  await act(async () => finish(response({ items: [item], attachment_projection: projection })));
  expect(result.current.items.map(i => i.id)).toEqual(["new"]); expect(fetch).toHaveBeenCalledTimes(2);
});

it("does not export old-scope bytes after a connection/view change", async () => {
  const id = "5020c0fe-5501-45f0-bc35-f4be899a22ea", store = "6d3c1dca-61d2-4d85-9846-b85a36fd7d41";
  const bound = { ...item, attachment_evidence: { status: "complete", references: [{ slot: 0, attachment_id: id, filename: "report.txt", metadata_limited: false, storage_origin: { state: "unknown" }, local_open_binding: { version: 1, store_id: store, instance_id: id } }] } } as ConvItem;
  let finish!: (response: Response) => void; const fetch = vi.fn(() => new Promise<Response>(resolve => { finish = resolve; })); vi.stubGlobal("fetch", fetch);
  const create = vi.fn(); vi.stubGlobal("URL", class extends URL { static createObjectURL = create; static revokeObjectURL = vi.fn(); });
  const { rerender } = render(<ConversationFiles scope="account1" items={[bound]} projection={projection} aggregate={false} hasOlder={false} onSource={() => {}} />);
  fireEvent.click(screen.getByText("Files")); fireEvent.click(screen.getByRole("button", { name: "Save a copy" }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  rerender(<ConversationFiles scope="account2" items={[bound]} projection={projection} aggregate={false} hasOlder={false} onSource={() => {}} />);
  await act(async () => finish(new Response("abc", { headers: { "X-Repowire-Attachment-Binding-Version": "1", "X-Repowire-Attachment-Store": store, "X-Repowire-Attachment-Instance": id, "X-Repowire-Attachment-Size": "3" } })));
  expect(create).not.toHaveBeenCalled();
});

it("keeps an unchanged source download through unrelated metadata refresh and revokes its URL on close", async () => {
  const id = "5020c0fe-5501-45f0-bc35-f4be899a22ea", store = "6d3c1dca-61d2-4d85-9846-b85a36fd7d41";
  const bound = { ...item, attachment_evidence: { status: "complete", references: [{ slot: 0, attachment_id: id, filename: "report.txt", metadata_limited: false, storage_origin: { state: "unknown" }, local_open_binding: { version: 1, store_id: store, instance_id: id } }] } } as ConvItem;
  let finish!: (response: Response) => void; const fetch = vi.fn(() => new Promise<Response>(resolve => { finish = resolve; })); vi.stubGlobal("fetch", fetch);
  const create = vi.fn().mockReturnValue("blob:fixture"), revoke = vi.fn(); vi.stubGlobal("URL", class extends URL { static createObjectURL = create; static revokeObjectURL = revoke; });
  const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const { rerender, container } = render(<ConversationFiles scope="account1" items={[bound]} projection={projection} aggregate={false} hasOlder={false} onSource={() => {}} />);
  fireEvent.click(screen.getByText("Files")); fireEvent.click(screen.getByRole("button", { name: "Save a copy" }));
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  rerender(<ConversationFiles scope="account1" items={[{ ...bound }, { ...item, id: "unrelated" }]} projection={projection} aggregate={false} hasOlder={false} onSource={() => {}} />);
  await act(async () => finish(new Response("abc", { headers: { "X-Repowire-Attachment-Binding-Version": "1", "X-Repowire-Attachment-Store": store, "X-Repowire-Attachment-Instance": id, "X-Repowire-Attachment-Size": "3" } })));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1)); expect(click).toHaveBeenCalledTimes(1); expect(fetch).toHaveBeenCalledTimes(1);
  const details = container.querySelector("details")!; details.open = false; fireEvent(details, new Event("toggle"));
  expect(revoke).toHaveBeenCalledWith("blob:fixture"); click.mockRestore();
});
