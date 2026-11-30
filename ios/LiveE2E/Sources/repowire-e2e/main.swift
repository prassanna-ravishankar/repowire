import Foundation
import RepowireKit

/// Live checks of the app's client against a real relay. Each scenario uses
/// RepowireKit exactly as the app does and prints PASS or FAIL with the reason.
/// Usage: repowire-e2e <relay-url> <key> <to-peer-id> [scenario...]
let args = CommandLine.arguments
guard args.count >= 4, let relay = URL(string: args[1]) else {
    print("usage: repowire-e2e <relay-url> <key> <to-peer-id> [image|ask|notify|paging|waiting]")
    exit(2)
}
let api = RelayAPI(baseURL: relay, key: args[2])
let target = args[3]
let wanted = Set(args.dropFirst(4))
var failures = 0

@MainActor
func check(_ name: String, _ body: () async throws -> String) async {
    guard wanted.isEmpty || wanted.contains(name) else { return }
    do {
        print("PASS \(name): \(try await body())")
    } catch {
        failures += 1
        print("FAIL \(name): \(error.localizedDescription) [\((error as? MeshError)?.detail ?? String(describing: error))]")
    }
}

struct Failure: LocalizedError {
    let errorDescription: String?
    init(_ text: String) { errorDescription = text }
}

/// Waits until the daemon's trace for an ask contains one of `stages`.
func waitForStage(_ cid: String, _ stages: Set<String>, seconds: Int) async throws -> [String] {
    for _ in 0..<seconds {
        let trace = try await api.trace(correlationId: cid)
        if !stages.isDisjoint(with: trace) { return trace }
        try await Task.sleep(for: .seconds(1))
    }
    throw Failure("trace never reached \(stages.sorted()) within \(seconds)s: \(try await api.trace(correlationId: cid))")
}

let stamp = ISO8601DateFormatter().string(from: .now)

await check("image") {
    // The app's path: resize happens on the phone; here a ~1 MB JPEG stands in.
    let jpeg = try Data(contentsOf: URL(fileURLWithPath: ProcessInfo.processInfo.environment["E2E_IMAGE"] ?? ""))
    let ref = try await api.upload(jpeg, filename: "e2e-\(stamp).jpg", contentType: "image/jpeg")
    guard let path = ref.path else { throw Failure("upload returned no path: \(ref)") }
    let text = "[e2e] image via the app's client, ignore\n[Attachment: \(path)]"
    guard let cid = try await api.send(text, to: target, mode: .ask, attachments: [ref]) else { throw Failure("ask returned no correlation id") }
    let trace = try await waitForStage(cid, ["delivered", "thread_input_accepted", "acked", "closed"], seconds: 20)
    return "uploaded \(ref.size ?? 0) bytes as \(ref.id ?? "?"), ask \(cid) reached: \(trace.suffix(3).joined(separator: " → "))"
}

await check("notify") {
    _ = try await api.send("[e2e] notify via the app's client, ignore", to: target, mode: .notify, attachments: [])
    return "accepted"
}

await check("ask") {
    guard let cid = try await api.send("[e2e] ask via the app's client; please ack", to: target, mode: .ask, attachments: []) else {
        throw Failure("no correlation id")
    }
    let trace = try await waitForStage(cid, ["acked", "closed"], seconds: Int(ProcessInfo.processInfo.environment["E2E_ACK_WAIT"] ?? "90") ?? 90)
    return "ask \(cid) closed by the recipient: \(trace.suffix(2).joined(separator: " → "))"
}

await check("paging") {
    var page = try await api.transcript(peerId: target, limit: 20, before: nil)
    var pages = 1
    var turns = page.turns.count
    while let next = page.nextBefore, pages < 4 {
        let older = try await api.transcript(peerId: target, limit: 20, before: next)
        guard older.turns.last?.date ?? .distantFuture <= page.turns.first?.date ?? .distantPast else {
            throw Failure("page \(pages + 1) is not older than page \(pages)")
        }
        page = older
        pages += 1
        turns += older.turns.count
    }
    let mine = try await api.transcript(peerId: target, limit: 50, before: nil).turns.compactMap(\.envelope).filter(\.isFromHuman).count
    return "\(pages) pages, \(turns) turns, each older than the last; \(mine) of the newest 50 are the human's own messages"
}

print(failures == 0 ? "ALL PASSED" : "\(failures) FAILED")
exit(failures == 0 ? 0 : 1)
