import Foundation
import RepowireKit

/// Live checks of the app's client against a real relay. Each scenario uses
/// RepowireKit exactly as the app does and prints PASS or FAIL with the reason.
/// Usage: repowire-e2e <relay-url> <key> <to-peer-id> [scenario...]
let args = CommandLine.arguments
guard args.count >= 4, let relay = URL(string: args[1]) else {
    print(
        "usage: repowire-e2e <relay-url> <key> <to-peer-id> [image|images|ask|notify|roundtrip|nudge|resync|stream|since|provenance|order|messages|paging|pane|share|reply]"
    )
    exit(2)
}
// Straight at a daemon instead of the relay (a rehearsal daemon on localhost):
// E2E_BEARER carries its auth token, sent as the daemon expects it.
let session: URLSession = {
    guard let token = ProcessInfo.processInfo.environment["E2E_BEARER"] else { return .shared }
    let configuration = URLSessionConfiguration.default
    configuration.httpAdditionalHeaders = ["Authorization": "Bearer \(token)"]
    return URLSession(configuration: configuration)
}()
let api = RelayAPI(baseURL: relay, key: args[2], session: session)
// `standin` on a rehearsal daemon: an agent of the check's own, registered and
// held online for the run, so no human-facing step touches the live mesh.
let standin: OnlineAgent? =
    if args[3] == "standin", let token = ProcessInfo.processInfo.environment["E2E_BEARER"] {
        try await connectAgent(role: "agent", token: token)
    } else { nil }
let target = standin?.peerId ?? args[3]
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

/// Acks as the recipient through the daemon's own route. Only for a target the
/// person running this owns (their own session): it speaks for that peer.
func ackAsTarget(_ cid: String, message: String) async throws {
    var request = URLRequest(url: relay.appending(path: "ack"))
    request.httpMethod = "POST"
    request.setValue(args[2], forHTTPHeaderField: "X-API-Key")
    request.setValue("rw_token=\(args[2])", forHTTPHeaderField: "Cookie")
    request.setValue("application/json", forHTTPHeaderField: "Content-Type")
    request.httpBody = try JSONSerialization.data(withJSONObject: ["correlation_id": cid, "from_peer": target, "message": message])
    let (data, response) = try await session.data(for: request)
    guard (response as? HTTPURLResponse)?.statusCode == 200 else {
        throw Failure("ack answered \((response as? HTTPURLResponse)?.statusCode ?? 0): \(String(decoding: data, as: UTF8.self))")
    }
}

await check("image") {
    // The app's path: resize happens on the phone; here a ~1 MB JPEG stands in.
    let jpeg = try Data(contentsOf: URL(fileURLWithPath: ProcessInfo.processInfo.environment["E2E_IMAGE"] ?? ""))
    let ref = try await api.upload(jpeg, filename: "e2e-\(stamp).jpg", contentType: "image/jpeg")
    guard let path = ref.path else { throw Failure("upload returned no path: \(ref)") }
    let text = "[e2e] image via the app's client, ignore\n[Attachment: \(path)]"
    guard let cid = try await api.send(text, to: target, mode: .ask, attachments: [ref]).correlationId else {
        throw Failure("ask returned no correlation id")
    }
    let trace = try await waitForStage(cid, ["delivered", "thread_input_accepted", "acked", "closed"], seconds: 20)
    return "uploaded \(ref.size ?? 0) bytes as \(ref.id ?? "?"), ask \(cid) reached: \(trace.suffix(3).joined(separator: " → "))"
}

await check("images") {
    // Several photos in one message, the app's way: each uploaded on its own,
    // then one ask carrying every ref and an [Attachment: path] line each.
    guard let path = ProcessInfo.processInfo.environment["E2E_IMAGE"] else { throw Failure("E2E_IMAGE not set") }
    let data = try Data(contentsOf: URL(fileURLWithPath: path))
    var refs: [AttachmentRef] = []
    for index in 1...3 {
        refs.append(try await Blip.ride { try await api.upload(data, filename: "e2e-\(index).jpg", contentType: "image/jpeg") })
    }
    let lines = refs.compactMap(\.path).map { "[Attachment: \($0)]" }
    guard lines.count == 3 else { throw Failure("an upload returned no path") }
    let text = (["[e2e] three photos \(stamp)"] + lines).joined(separator: "\n")
    guard let cid = try await api.send(text, to: target, mode: .ask, attachments: refs).correlationId else {
        throw Failure("no correlation id")
    }
    let trace = try await waitForStage(cid, ["delivered", "thread_input_accepted", "inbox_stored", "routed"], seconds: 20)
    let record = try await api.messages(to: target, limit: 10).first { $0.correlationId == cid }
    var body = ""
    if let record { body = try await api.messageBody(id: record.messageId, peerId: target) }
    let carried = lines.filter { body.contains($0) }.count
    guard carried == 3 else { throw Failure("the daemon's record carries \(carried) of the 3 attachment lines") }
    return
        "3 photos uploaded (\(refs.compactMap(\.size).reduce(0, +)) bytes) and sent as one ask \(cid): \(trace.suffix(2).joined(separator: " → ")); the record carries all 3"
}

await check("notify") {
    _ = try await api.send("[e2e] notify via the app's client, ignore", to: target, mode: .notify, attachments: [])
    return "accepted"
}

await check("ask") {
    guard let cid = try await api.send("[e2e] ask via the app's client; please ack", to: target, mode: .ask, attachments: []).correlationId
    else {
        throw Failure("no correlation id")
    }
    let trace = try await waitForStage(
        cid, ["acked", "closed"], seconds: Int(ProcessInfo.processInfo.environment["E2E_ACK_WAIT"] ?? "90") ?? 90)
    return "ask \(cid) closed by the recipient: \(trace.suffix(2).joined(separator: " → "))"
}

await check("roundtrip") {
    // The app's whole loop: its ask, the recipient's ack, the daemon's record
    // that clears "Waiting for a reply", and the message in the recipient's thread.
    let text = "[e2e] round trip \(stamp)"
    guard let cid = try await api.send(text, to: target, mode: .ask, attachments: []).correlationId else {
        throw Failure("no correlation id")
    }
    _ = try await waitForStage(cid, ["delivered", "thread_input_accepted", "routed"], seconds: 20)
    // An echo peer acks by itself; E2E_SELF_ACK=1 acks on the target's behalf
    // when the target is the operator's own session.
    if ProcessInfo.processInfo.environment["E2E_SELF_ACK"] == "1" { try await ackAsTarget(cid, message: "[e2e] ack") }
    let trace = try await waitForStage(cid, ["acked", "closed"], seconds: 90)
    var seen = false
    for _ in 0..<10 where !seen {
        let turns = try await api.transcript(peerId: target, limit: 40, before: nil).turns
        seen = turns.compactMap(\.envelope).contains { $0.isFromHuman && $0.body.contains(text) }
        if !seen { try await Task.sleep(for: .seconds(2)) }
    }
    // A message that reaches an agent mid-turn never becomes a transcript turn;
    // the app shows it from its own record of what it sent, so this is a note.
    let thread =
        seen
        ? "in the recipient's transcript as the human's own text"
        : "not in the transcript (arrived mid-turn); the app shows it from its own record"
    let closed = try await api.thread(correlationId: cid)
    guard !closed.open else { throw Failure("the wire view still shows \(cid) open after its ack") }
    return "ask \(cid) delivered, acked, closed (\(trace.suffix(2).joined(separator: " → "))); wire view closed; \(thread)"
}

await check("nudge") {
    // What the app shows under an open ask, and its Nudge. The text has no
    // "[e2e]" mark, so an echo peer leaves it open; the peer is thrown away after.
    guard
        let cid = try await api.send("e2e hold: nudge check \(stamp), no reply needed", to: target, mode: .ask, attachments: [])
            .correlationId
    else {
        throw Failure("no correlation id")
    }
    _ = try await waitForStage(cid, ["delivered", "thread_input_accepted", "inbox_stored", "routed"], seconds: 20)
    let open = try await api.thread(correlationId: cid)
    guard open.open else { throw Failure("the wire view shows \(cid) closed before any reply") }
    try await api.nudge(correlationId: cid)
    var again = "a second nudge was accepted (expected refused)"
    do {
        try await api.nudge(correlationId: cid)
    } catch MeshError.server(429, _) {
        again = "a second nudge refused (429): \(MeshError.server(status: 429, message: "").errorDescription ?? "")"
    }
    return "ask \(cid) state \(open.state), open, holder turns \(open.holderTurns ?? -1); nudged; \(again)"
}

await check("resync") {
    // A relay blip mid-thread: the live stream is cut, a message goes out
    // while it is down, and on the way back the app recovers the gap from
    // `/events?since=` and merges the thread by turn id, as AppModel does.
    let before = try await api.events(since: nil)
    guard let last = before.last?.id else { throw Failure("no events to resume from") }
    let first = try await api.transcript(peerId: target, limit: 40, before: nil).turns
    let stream = Task { for try await _ in api.eventStream(since: nil) {} }
    try await Task.sleep(for: .seconds(1))
    stream.cancel()
    let text = "[e2e] sent while the stream was down \(stamp)"
    _ = try await Blip.ride { try await api.send(text, to: target, mode: .notify, attachments: []) }
    var gap: [MeshEvent] = []
    for _ in 0..<10 {
        gap = try await api.events(since: last)
        if gap.contains(where: { $0.toPeerId == target || ($0.text ?? "").contains(stamp) }) { break }
        try await Task.sleep(for: .seconds(1))
    }
    guard gap.contains(where: { $0.toPeerId == target || ($0.text ?? "").contains(stamp) }) else {
        throw Failure("the gap since \(last) has \(gap.count) events, none for the message sent while down")
    }
    let page = try await api.transcript(peerId: target, limit: 40, before: nil).turns
    let newest = Set(page.map(\.id))
    let oldestNew = page.first?.date ?? .distantPast
    let merged = first.filter { !newest.contains($0.id) && ($0.date ?? .distantPast) < oldestNew } + page
    guard Set(merged.map(\.id)).count == merged.count else { throw Failure("the merged thread repeats a turn") }
    // Transcript order is the daemon's (a turn's timestamp can run behind a
    // message that arrived during it): the merge must keep it.
    guard merged.suffix(page.count).map(\.id) == page.map(\.id) else {
        throw Failure("the merged thread does not end with the fresh page in its own order")
    }
    return
        "stream cut; \(gap.count) events recovered since the last seen id, including the message sent while down; thread of \(merged.count) turns merged with no repeats, in transcript order"
}

await check("stream") {
    // How long the app's live stream survives through the relay, and whether
    // a reopened one works. A proxy in front of the relay may cut it on a
    // timer (Google's load balancer defaults to 30 s); the app reopens quietly.
    let hold = Double(ProcessInfo.processInfo.environment["E2E_STREAM_HOLD"] ?? "70") ?? 70
    let clock = ContinuousClock()
    let start = clock.now
    var received = 0
    var ending = "still open"
    let watcher = Task {
        do {
            for try await _ in api.eventStream(since: nil) { received += 1 }
            return "ended cleanly"
        } catch {
            return "ended with \(error.localizedDescription)"
        }
    }
    // The hold ends the watch by cancelling it; a cut ends it on its own.
    let timer = Task {
        try? await Task.sleep(for: .seconds(hold))
        watcher.cancel()
    }
    let result = await watcher.value
    let cut = !timer.isCancelled && clock.now - start < .seconds(hold) - .seconds(1)
    timer.cancel()
    let outcome: String? = cut ? result : nil
    let lifetime = clock.now - start
    if let outcome { ending = outcome }
    let seconds = Int(lifetime.components.seconds)
    guard seconds >= 20 || outcome == nil else { throw Failure("the stream \(ending) after \(seconds)s") }
    // Reopen, as the app does after a cut: it must start delivering again.
    let reopened = Task { () -> Bool in
        for try await _ in api.eventStream(since: nil) { return true }
        return false
    }
    try? await Task.sleep(for: .seconds(2))
    _ = try await api.send("[e2e] stream reopen check \(stamp)", to: target, mode: .notify, attachments: [])
    let deadline = Task {
        try? await Task.sleep(for: .seconds(15))
        reopened.cancel()
    }
    let live = (try? await reopened.value) ?? false
    deadline.cancel()
    reopened.cancel()
    guard live else { throw Failure("a reopened stream delivered nothing within 15s") }
    let held =
        outcome == nil
        ? "held \(seconds)s without a cut" : "\(ending) after \(seconds)s (a timed cut in front of the relay; the app reopens quietly)"
    return "\(held); \(received) events on the first stream; a reopened stream delivers"
}

await check("since") {
    // A reopened stream resumes from the last event id: a current daemon
    // replays only what followed it, not its whole window.
    let window = try await api.events(since: nil)
    guard window.count > 5 else { throw Failure("too few events to test") }
    let resume = window[window.count - 5].id
    var replayed = 0
    let stream = Task {
        for try await _ in api.eventStream(since: resume) { replayed += 1 }
    }
    try await Task.sleep(for: .seconds(3))
    stream.cancel()
    // From the 5th-newest, 4 events follow it (more if some arrive meanwhile);
    // a daemon that ignores ?since replays the whole window.
    guard replayed < window.count else {
        throw Failure("resuming from the 5th-newest event replayed \(replayed) of \(window.count): ?since is not live on this daemon")
    }
    return "resuming from the 5th-newest event replayed \(replayed) (the full window is \(window.count))"
}

await check("provenance") {
    // A current daemon says who wrote each user turn; the app parses text
    // only when the field is absent.
    let turns = try await api.transcript(peerId: target, limit: 50, before: nil).turns.filter { $0.role == "user" }
    guard !turns.isEmpty else { throw Failure("no user turns to read") }
    let with = turns.filter { $0.provenance != nil }
    guard with.count == turns.count else {
        throw Failure("\(turns.count - with.count) of \(turns.count) user turns have no provenance: is #691 live?")
    }
    let kinds = Dictionary(grouping: with, by: { $0.provenance?.sender.kind ?? "?" }).mapValues(\.count)
    let verified = with.filter { $0.provenance?.verified == true }.count
    let summary = kinds.sorted { $0.key < $1.key }.map { "\($0.value) \($0.key)" }.joined(separator: ", ")
    return "all \(turns.count) user turns carry provenance (\(summary)); \(verified) verified"
}

await check("dump") {
    // Diagnostic: the target's recent user turns and the human's messages to
    // it, with the clocks each carries, as the app merges them.
    let page = try await api.transcript(peerId: target, limit: 60, before: nil)
    print("TRANSCRIPT (newest last), nextBefore=\(page.nextBefore ?? "nil")")
    for turn in page.turns.suffix(40) where turn.role == "user" {
        let p = turn.provenance
        let body = (p?.body ?? turn.text).replacingOccurrences(of: "\n", with: " ").prefix(60)
        print(
            "  \(turn.timestamp)  \(p?.sender.kind ?? "-")/\(p?.sender.name ?? "-") v=\(p?.verified.map(String.init) ?? "-") mid=\(p?.messageId ?? "-") id=\(turn.id.suffix(12))  \(body)"
        )
    }
    let messages = try await api.messages(to: target, limit: 30)
    print("MESSAGES (as listed)")
    for m in messages where m.isFromHuman {
        let body = (try? await api.messageBody(id: m.messageId, peerId: target)) ?? ""
        print(
            "  \(m.createdAt ?? "-")  \(m.from ?? "-") \(m.kind ?? "-") mid=\(m.messageId)  \(body.replacingOccurrences(of: "\n", with: " ").prefix(60))"
        )
    }
    return "dumped"
}

await check("order") {
    // The thread reads in send order and keeps the newest messages, also after
    // a reopen (build 12 put the oldest turn last and hid the recent ones).
    let texts = (1...3).map { "[e2e] order \($0) of 3, \(stamp)" }
    for text in texts {
        _ = try await api.send(text, to: target, mode: .notify, attachments: [])
        try await Task.sleep(for: .milliseconds(700))
    }
    try await Task.sleep(for: .seconds(4))
    let first = try await api.transcript(peerId: target, limit: 40, before: nil).turns
    let dates = first.compactMap(\.date)
    guard zip(dates, dates.dropFirst()).allSatisfy({ $0 <= $1 }) else { throw Failure("a transcript page does not read oldest first") }
    // The human's record has all three, newest first.
    let listed = try await api.messages(to: target, limit: 20).filter(\.isFromHuman)
    var bodies: [String] = []
    for message in listed.prefix(6) { bodies.append((try? await api.messageBody(id: message.messageId, peerId: target)) ?? "") }
    let order = texts.map { text in bodies.firstIndex { $0.contains(text) } }
    guard order.allSatisfy({ $0 != nil }) else { throw Failure("the human's record is missing one of the three messages") }
    guard order.compactMap(\.self) == order.compactMap(\.self).sorted(by: >) else {
        throw Failure("the record lists them out of send order")
    }
    // In the transcript, those that became turns are in send order and at the end.
    let positions = texts.compactMap { text in first.lastIndex { ($0.envelope?.body ?? "").contains(text) } }
    guard positions == positions.sorted() else { throw Failure("the transcript has them out of send order: \(positions)") }
    // A reopen merges with no turn lost or repeated, newest still last.
    let again = try await api.transcript(peerId: target, limit: 40, before: nil).turns
    let newest = Set(again.map(\.id))
    let oldestNew = again.first?.date ?? .distantPast
    let merged = first.filter { !newest.contains($0.id) && ($0.date ?? .distantPast) < oldestNew } + again
    guard Set(merged.map(\.id)).count == merged.count else { throw Failure("the reopened thread repeats a turn") }
    guard Set(first.map(\.id)).isSubset(of: Set(merged.map(\.id))) else { throw Failure("the reopened thread lost a turn") }
    guard merged.last?.id == again.last?.id else { throw Failure("the newest turn is not last after a reopen") }
    return
        "three messages in send order (\(positions.count) in the transcript, all in the record); pages read oldest first; a reopen loses and repeats nothing"
}

await check("messages") {
    // The daemon's record of what the human sent the peer, through the relay:
    // the app's source for messages that never became transcript turns.
    let list = try await api.messages(to: target, limit: 30)
    let human = list.filter(\.isFromHuman)
    var withText = 0
    for message in human.prefix(10) {
        let body = try await api.messageBody(id: message.messageId, peerId: target)
        var copy = message
        copy.body = body
        if !(copy.text ?? "").isEmpty { withText += 1 }
    }
    guard !list.isEmpty else { throw Failure("no messages listed for \(target); is /messages tunneled by this relay?") }
    return
        "\(list.count) messages listed, \(human.count) from the human; \(withText) of the first \(min(10, human.count)) read back with text"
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

await check("pane") {
    do {
        let snapshot = try await api.pane(peerId: target)
        return "snapshot of \(snapshot.cols)x\(snapshot.rows)"
    } catch let error as PaneUnavailable where error.needsUpdate {
        return "this daemon has no pane route (before #701): the app says \"Needs a laptop update\", not gone"
    } catch let error as PaneUnavailable {
        return "unavailable as \(error.code): \(error.hint)"
    }
}

await check("reply") {
    // As the reply sheet sends it: the quoted opening and in_reply_to naming
    // the original; the daemon's record keeps the link (schema 22).
    let list = try await api.messages(to: target, limit: 10)
    guard let original = list.first else { throw Failure("no message to reply to for \(target)") }
    let text = "> [e2e] reply check\n\n[e2e] reply to \(original.messageId), ignore \(stamp)"
    _ = try await api.send(text, to: target, mode: .notify, attachments: [], inReplyTo: original.messageId)
    for _ in 0..<10 {
        let mine = try await api.messages(to: target, limit: 10).first { ($0.preview ?? "").contains("reply check") || $0.inReplyTo != nil }
        if let mine, mine.inReplyTo == original.messageId { return "a reply's record links \(original.messageId.prefix(8))…" }
        try await Task.sleep(for: .seconds(1))
    }
    throw Failure("the reply's record carries no in_reply_to (a daemon before schema 22?)")
}

await check("share") {
    // As the app's Share link does it: a read-only link to the agent's
    // conversation through the daemon's /shares, then revoked.
    guard let peer = try await api.peers().first(where: { $0.peerId == target }) else { throw Failure("no peer \(target)") }
    let link = try await api.share(peerName: peer.name)
    guard link.url.path().hasPrefix("/s/") else { throw Failure("unexpected link \(link.url)") }
    let days = link.expiresAt.map { Int(($0.timeIntervalSinceNow / 86_400).rounded()) }
    try await api.revokeShare(id: link.id)
    return "link /s/\(link.id.prefix(5))… for \(peer.name), expires in \(days.map { "\($0) days" } ?? "never"); revoked"
}

/// The daemon's conversations projection (gateway 2a), read with the app's own
/// client. Rehearsal daemons only (E2E_BEARER): it registers an agent of its
/// own, holds its socket open, and has it ask the human.
func postJSON(_ path: String, _ body: [String: Any]) async throws -> [String: Any] {
    var request = URLRequest(url: relay.appending(path: path))
    request.httpMethod = "POST"
    request.setValue("application/json", forHTTPHeaderField: "Content-Type")
    request.httpBody = try JSONSerialization.data(withJSONObject: body)
    let (data, response) = try await session.data(for: request)
    guard (response as? HTTPURLResponse)?.statusCode == 200 else {
        throw Failure("\(path) answered \((response as? HTTPURLResponse)?.statusCode ?? 0): \(String(decoding: data, as: UTF8.self))")
    }
    return (try? JSONSerialization.jsonObject(with: data) as? [String: Any]) ?? [:]
}

/// A throwaway agent on a rehearsal daemon, registered and online over its
/// socket so the human's messages to it are accepted.
struct OnlineAgent {
    let peerId: String
    let socket: URLSessionWebSocketTask
    let reader: Task<Void, Never>

    func close() {
        reader.cancel()
        socket.cancel(with: .normalClosure, reason: nil)
    }
}

func connectAgent(role: String, token: String) async throws -> OnlineAgent {
    let name = "e2e-\(role)-\(Int(Date.now.timeIntervalSince1970 * 10) % 1_000_000)"
    let registered = try await postJSON(
        "peers", ["name": name, "path": "/tmp/\(name)", "backend": "claude-code", "role": role, "circle": "default"])
    guard let peerId = registered["peer_id"] as? String else { throw Failure("no peer_id from POST /peers: \(registered)") }
    // The daemon names it (name plus backend); the socket must claim that name.
    let displayName = registered["display_name"] as? String ?? name
    var components = URLComponents(url: relay.appending(path: "ws"), resolvingAgainstBaseURL: false)
    components?.scheme = relay.scheme == "https" ? "wss" : "ws"
    guard let wsURL = components?.url else { throw Failure("no ws url") }
    let socket = session.webSocketTask(with: wsURL)
    socket.resume()
    let connect: [String: Any] = [
        "type": "connect", "display_name": displayName, "circle": "default", "backend": "claude-code", "path": "/tmp/\(name)",
        "role": role, "auth_token": token, "peer_id": peerId,
    ]
    try await socket.send(.string(String(decoding: try JSONSerialization.data(withJSONObject: connect), as: UTF8.self)))
    let reader = Task { while !Task.isCancelled { _ = try? await socket.receive() } }
    try await Task.sleep(for: .seconds(1))
    return OnlineAgent(peerId: peerId, socket: socket, reader: reader)
}

/// The front door (gateway step 2), rehearsal daemons only: the 409 with no
/// orchestrator, a send and its retry, a send from every agent, and a reply
/// from every agent that answers an ask.
if wanted.contains("frontdoor") {
    await check("frontdoor") {
        guard let token = ProcessInfo.processInfo.environment["E2E_BEARER"] else { throw Failure("rehearsal only: set E2E_URL") }
        let key = { UUID().uuidString }
        // With no orchestrator, every agent's view has no one to talk to.
        do {
            _ = try await api.postConversation(ConversationPost(text: "[e2e-door] hello", to: nil, inReplyTo: nil, idempotencyKey: key()))
            throw Failure("a send in * with no orchestrator was accepted")
        } catch let error as MeshError {
            guard String(describing: error).contains("409") || error.localizedDescription.contains("orchestrator") else { throw error }
        }
        let agent = try await connectAgent(role: "agent", token: token)
        let orchestrator = try await connectAgent(role: "orchestrator", token: token)
        defer {
            agent.close()
            orchestrator.close()
        }
        // A send to the agent in view, then its retry with the same key.
        let k1 = key()
        let first = try await api.postConversation(
            ConversationPost(text: "[e2e-door] to the agent \(stamp)", to: agent.peerId, inReplyTo: nil, idempotencyKey: k1))
        let again = try await api.postConversation(
            ConversationPost(text: "[e2e-door] to the agent \(stamp)", to: agent.peerId, inReplyTo: nil, idempotencyKey: k1))
        guard first.peer == agent.peerId, first.id?.hasPrefix("inb-") == true else { throw Failure("send landed as \(first)") }
        guard again.duplicate == true, again.id == first.id else { throw Failure("the retry was not a duplicate: \(again)") }
        // Every agent's view talks to the orchestrator.
        let toFront = try await api.postConversation(
            ConversationPost(text: "[e2e-door] from every agent \(stamp)", to: nil, inReplyTo: nil, idempotencyKey: key()))
        guard toFront.peer == orchestrator.peerId else { throw Failure("a send from * went to \(toFront.peer ?? "nil")") }
        // The agent asks; a reply from every agent's view answers it.
        let asked = try await postJSON("ask", ["from_peer": agent.peerId, "to_peer": "human", "text": "[e2e-door] which host?"])
        guard let askCid = asked["correlation_id"] as? String else { throw Failure("agent ask: no correlation id") }
        try await Task.sleep(for: .seconds(1))
        let page = try await api.conversation(peer: agent.peerId, zoom: .direct, types: [], cursor: .newest, limit: 50)
        guard let askItem = page.items.first(where: { $0.correlationId == askCid }) else { throw Failure("the ask is not in the thread") }
        let reply = try await api.postConversation(
            ConversationPost(text: "repowire.io", to: nil, inReplyTo: askItem.id, idempotencyKey: key()))
        guard reply.answered != nil, reply.correlationId == askCid else { throw Failure("the reply did not answer the ask: \(reply)") }
        let after = try await api.conversation(peer: agent.peerId, zoom: .direct, types: [], cursor: .newest, limit: 50)
        let answered = after.items.first { $0.correlationId == askCid }
        guard answered?.state == "answered", answered?.answer?.text == "repowire.io" else {
            throw Failure("after the reply the ask reads \(answered?.state ?? "missing")")
        }
        let mine = after.items.first { $0.id == first.id }
        guard mine?.isFromHuman == true, mine?.surface == "app" else {
            throw Failure("your send reads as \(mine?.from.name ?? "missing"), surface \(mine?.surface ?? "nil")")
        }
        return
            "409 with no orchestrator; send to the agent as \(first.id ?? "?") (surface app), retry a duplicate; * reached the orchestrator; a reply from * answered the ask (\(reply.answered ?? ""))"
    }
}

/// Forward (daemon #753), rehearsal daemons only: an open ask you hold is
/// handed to another agent (delegated, its answer goes to its asker); a
/// message is sent on, quoted. Your send then carries its state (#767).
if wanted.contains("forward") {
    await check("forward") {
        guard let token = ProcessInfo.processInfo.environment["E2E_BEARER"] else { throw Failure("rehearsal only: set E2E_URL") }
        let list = try await api.conversations()
        guard list.canForward else { throw Failure("GET /conversations does not offer forward (capabilities)") }
        let asker = try await connectAgent(role: "agent", token: token)
        let helper = try await connectAgent(role: "agent", token: token)
        defer {
            asker.close()
            helper.close()
        }
        let asked = try await postJSON("ask", ["from_peer": asker.peerId, "to_peer": "human", "text": "[e2e-fwd] can I deploy?"])
        guard let askCid = asked["correlation_id"] as? String else { throw Failure("agent ask: no correlation id") }
        try await Task.sleep(for: .seconds(1))
        let page = try await api.conversation(peer: asker.peerId, zoom: .direct, types: [], cursor: .newest, limit: 50)
        guard let askItem = page.items.first(where: { $0.correlationId == askCid }) else { throw Failure("the ask is not in the thread") }
        let handed = try await api.postConversation(
            ConversationPost(
                text: "[e2e-fwd] can you take this?", to: helper.peerId, forward: askItem.id, idempotencyKey: UUID().uuidString))
        guard handed.forwarded == "delegated", handed.correlationId == askCid else {
            throw Failure("the open ask was not handed on: \(handed)")
        }
        let open = try await api.inbox().filter(\.needsReply).map(\.correlationId)
        guard !open.contains(askCid) else { throw Failure("a handed-on ask still needs you") }
        // A message of your own is sent on, quoted, as a new tracked send.
        let mine = try await api.postConversation(
            ConversationPost(text: "[e2e-fwd] a note \(stamp)", to: asker.peerId, idempotencyKey: UUID().uuidString))
        guard let mineId = mine.id else { throw Failure("your send has no item id: \(mine)") }
        let quoted = try await api.postConversation(
            ConversationPost(text: "", to: helper.peerId, forward: mineId, idempotencyKey: UUID().uuidString))
        guard quoted.forwarded == "sent", quoted.correlationId != nil else { throw Failure("a message was not sent on: \(quoted)") }
        let helperPage = try await api.conversation(peer: helper.peerId, zoom: .direct, types: [], cursor: .newest, limit: 50)
        let sent = helperPage.items.first { $0.id == quoted.id }
        guard sent?.excerpt.contains("Forwarded from") == true else {
            throw Failure("the quoted forward reads \(sent?.excerpt ?? "missing")")
        }
        let state = list.hasOutboundState ? (sent?.state ?? "none") : "not offered"
        return "an open ask handed to the helper (delegated, out of Needs you); your note sent on, quoted (sent); its state: \(state)"
    }
}

/// Machines (rfcs/machines.md), against a rehearsal relay with two daemons
/// only: the registry, each machine's agents through the header, spawn
/// there, an agent's reads on its machine, machine_offline, and home_offline
/// (E2E_STOP_HOME is a command that stops home, E2E_START_HOME restarts it).
if wanted.contains("machines") {
    await check("machines") {
        let machines = try await api.machines()
        guard let home = machines.first, home.isHome else { throw Failure("no home first: \(machines.map(\.id))") }
        guard let other = machines.first(where: { !$0.isHome }) else { throw Failure("one machine only") }
        let theirs = try await api.peers(machine: other.id).filter { $0.backend != "human" }
        guard let agent = theirs.first, agent.machineId == other.id else { throw Failure("no agent on \(other.id)") }
        let mine = try await api.peers().map(\.peerId)
        guard !mine.contains(agent.peerId) else { throw Failure("home lists \(other.id)'s agent") }
        let config = try await api.spawnConfig(machine: other.id)
        guard other.canSpawn, !config.backends.isEmpty else { throw Failure("\(other.id) offers no spawn") }
        let started = try await api.spawn(
            SpawnRequest(
                path: config.allowedPaths?.first ?? "/tmp", backend: config.backends[0], circle: config.defaultCircle?.nilIfBlank ?? "e2e"),
            machine: other.id)
        // A remote agent's pane is read on its machine: a reason, not machine_offline.
        var pane = "read"
        do { _ = try await api.pane(peerId: agent.peerId, machine: other.id) } catch let error as PaneUnavailable { pane = error.code }
        var offline = "accepted"
        do { _ = try await api.peers(machine: "nowhere") } catch MeshError.machineOffline(let machine) {
            offline = "machine_offline \(machine)"
        }
        guard offline == "machine_offline nowhere" else { throw Failure("an offline machine answered \(offline)") }
        var homeOff = "not tried"
        let env = ProcessInfo.processInfo.environment
        if let stop = env["E2E_STOP_HOME"], let start = env["E2E_START_HOME"] {
            func shell(_ command: String) throws {
                let process = Process()
                process.executableURL = URL(fileURLWithPath: "/bin/sh")
                process.arguments = ["-c", command]
                try process.run()
                process.waitUntilExit()
            }
            try shell(stop)
            defer { try? shell(start) }
            try await Task.sleep(for: .seconds(2))
            do {
                _ = try await api.peers()
                homeOff = "home still answered"
            } catch let error as HomeOffline {
                homeOff = "home_offline, online: \(error.machines.map(\.id))"
            }
            guard homeOff.hasPrefix("home_offline") else { throw Failure(homeOff) }
            let still = try await api.peers(machine: other.id)
            guard !still.isEmpty else { throw Failure("\(other.id)'s agents went with home") }
        }
        return
            "home \(home.id), \(other.id) can spawn \(config.backends); its agent \(agent.wireName) (circle \(agent.circle ?? "?"), shared \(agent.circleShared.map(String.init) ?? "nil")) only there; spawned \(started ?? "?") on \(other.id); its pane: \(pane); nowhere: \(offline); \(homeOff)"
    }
}

if wanted.contains("conversation") {
    await check("conversation") {
        guard let token = ProcessInfo.processInfo.environment["E2E_BEARER"] else { throw Failure("rehearsal only: set E2E_URL") }
        let online = try await connectAgent(role: "agent", token: token)
        let agent = online.peerId
        defer { online.close() }

        // The agent asks the human; the human notifies, asks, and answers by reply.
        let asked = try await postJSON("ask", ["from_peer": agent, "to_peer": "human", "text": "[e2e-conv] which relay host?"])
        guard let askCid = asked["correlation_id"] as? String else { throw Failure("agent ask: no correlation id") }
        _ = try await api.send("[e2e-conv] note from the human \(stamp)", to: agent, mode: .notify, attachments: [])
        _ = try await api.send("[e2e-conv] question from the human \(stamp)", to: agent, mode: .ask, attachments: [])
        try await Task.sleep(for: .seconds(1))

        var direct = try await api.conversation(peer: agent, zoom: .direct, types: [], cursor: .newest, limit: 50)
        guard let askItem = direct.items.first(where: { $0.correlationId == askCid }) else {
            throw Failure("the agent's ask is not in its direct conversation: \(direct.items.map(\.id))")
        }
        guard askItem.isOpenAsk, direct.openAsks.contains(where: { $0.correlationId == askCid }) else {
            throw Failure("the open ask is not open in the item and open_asks: state \(askItem.state ?? "nil")")
        }
        // The app sends as "dashboard", which the daemon reads as the human
        // (gateway 1c): its notify and ask are the human's own inb- items.
        let mine = direct.items.filter(\.isFromHuman)
        guard mine.count >= 2, mine.allSatisfy({ $0.id.hasPrefix("inb-") }) else {
            throw Failure("the human's own messages should be inb- items: \(mine.map(\.id))")
        }
        let surfaces = Set(mine.compactMap(\.surface))
        let yours = "yours as inb- (surface \(surfaces.sorted().joined(separator: ",")))"
        // Reply to the ask by its inbox id: the daemon takes it as the answer (#736).
        let reply = try await api.send("repowire.io", to: agent, mode: .ask, attachments: [], inReplyTo: askItem.id)
        guard reply.answered != nil, reply.correlationId == askCid else { throw Failure("the reply did not answer the ask: \(reply)") }
        try await Task.sleep(for: .seconds(1))
        direct = try await api.conversation(peer: agent, zoom: .direct, types: [], cursor: .newest, limit: 50)
        let answered = direct.items.first { $0.correlationId == askCid }
        guard answered?.state == "answered", answered?.answer?.text == "repowire.io" else {
            throw Failure("after the reply the ask reads \(answered?.state ?? "missing"), answer \(answered?.answer?.text ?? "nil")")
        }
        guard !direct.openAsks.contains(where: { $0.correlationId == askCid }) else { throw Failure("answered ask still in open_asks") }

        // Placement is global; chatter and all hang off direct items.
        var zooms: [String] = []
        for zoom in [Zoom.chatter, .all] {
            let page = try await api.conversation(peer: agent, zoom: zoom, types: [], cursor: .newest, limit: 50)
            guard page.items.allSatisfy({ $0.peer == agent }) else { throw Failure("\(zoom) has items placed elsewhere") }
            let unanchored = page.items.filter { $0.kind == .activity && $0.directAnchor == nil }
            guard unanchored.isEmpty else { throw Failure("\(zoom): activity without direct_anchor \(unanchored.map(\.id))") }
            // No msg- copies of the human's own messages at any zoom.
            let copies = page.items.filter { $0.isFromHuman && $0.id.hasPrefix("msg-") }
            guard copies.isEmpty else { throw Failure("\(zoom): msg- copies of your messages \(copies.map(\.id))") }
            zooms.append("\(zoom.rawValue) \(page.items.count) items, \(unanchored.count) activity without direct_anchor")
        }
        let around = try await api.conversation(peer: agent, zoom: .direct, types: [], cursor: .around(askItem.id), limit: 10)
        guard around.items.contains(where: { $0.id == askItem.id }) else { throw Failure("around=\(askItem.id) does not hold it") }
        let everyone = try await api.conversation(peer: "*", zoom: .direct, types: [], cursor: .newest, limit: 50)
        guard everyone.items.contains(where: { $0.id == askItem.id && $0.peer == agent }) else {
            throw Failure("every agent's stream lacks the ask, or places it elsewhere")
        }

        let rows = try await api.conversations().conversations
        guard rows.first?.isEveryAgent == true else { throw Failure("the picker does not start with every agent: \(rows.map(\.peer))") }
        guard let row = rows.first(where: { $0.peer == agent }) else { throw Failure("no picker row for the agent") }
        let needs = try await api.inbox().filter(\.needsReply).compactMap(\.correlationId)
        guard Set(everyone.openAsks.compactMap(\.correlationId)) == Set(needs) else {
            throw Failure("open_asks \(everyone.openAsks.count) differ from the inbox's needs_reply \(needs.count)")
        }
        return
            "direct \(direct.items.count) items (\(yours), the ask answered by reply #736, open_asks agrees with needs_reply); \(zooms.joined(separator: "; ")); around and every agent hold the ask; picker row \(row.displayName) unread \(row.unreadCount) open \(row.openAsksCount)"
    }
}

print(failures == 0 ? "ALL PASSED" : "\(failures) FAILED")
exit(failures == 0 ? 0 : 1)

extension String {
    /// Nil for an empty string: the daemon's "no suggestion".
    var nilIfBlank: String? { isEmpty ? nil : self }
}
