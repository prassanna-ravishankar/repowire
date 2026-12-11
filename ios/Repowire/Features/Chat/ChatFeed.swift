import Foundation
import Observation
import RepowireKit

/// One agent's Direct conversation, read from the daemon's projection
/// (`GET /conversation?peer=…&zoom=direct`) and nothing else: the newest
/// page on every change signal, older pages as the reader scrolls up.
@MainActor @Observable final class ChatFeed {
    private(set) var key: String?
    private(set) var items: [ConversationItem] = []
    /// The cursor for the page before the oldest loaded item.
    private(set) var older: String?
    private(set) var loading = false
    private(set) var loadingOlder = false
    private(set) var error: MeshError?
    private(set) var unsupported = false
    /// This agent's open asks older than the loaded pages, read one by one:
    /// the counts include them, so they pin above the composer.
    private(set) var pinned: [ConversationItem] = []
    /// Every ask waiting on the human, from the newest read.
    private var openAsks: [OpenAsk] = []
    /// Full texts pulled for items the daemon cut, by item id.
    private(set) var bodies: [String: String] = [:]
    /// Bumps per read, so an older answer never replaces a newer one.
    private var generation = 0

    /// A different conversation: start empty.
    func open(_ key: String?) {
        guard key != self.key else { return }
        self.key = key
        items = []
        older = nil
        error = nil
        unsupported = false
        bodies = [:]
        pinned = []
        openAsks = []
        generation += 1
    }

    /// Reads the newest page and lays it over what is loaded: items already
    /// shown keep their place, older pages stay.
    func reload(_ model: AppModel) async {
        guard let key else { return }
        generation += 1
        let read = generation
        loading = true
        defer { if read == generation { loading = false } }
        do {
            let page = try await model.conversationPage(key, cursor: .newest)
            guard read == generation, key == self.key else { return }
            error = nil
            unsupported = false
            if let first = page.items.first, let joint = items.firstIndex(where: { $0.id == first.id }) {
                items = Array(items[..<joint]) + page.items
            } else {
                // Nothing in common (first read, or more arrived than a page): start from this page.
                items = page.items
                older = page.older
            }
            openAsks = page.openAsks
            model.settle(shown: Set(items.map(\.id)))
            await pin(model, key: key, read: read)
        } catch is ConversationUnsupported {
            guard read == generation else { return }
            unsupported = true
        } catch {
            guard read == generation, !Task.isCancelled else { return }
            self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
            // The stream may still be up: nothing else would read again.
            model.readFailed()
        }
    }

    /// The page before the oldest loaded item.
    /// `landing` puts the page in: the thread keeps the reader's row in
    /// place around it.
    func loadOlder(_ model: AppModel, landing: (() -> Void) -> Void = { $0() }) async {
        guard let key, let cursor = older, !loadingOlder else { return }
        loadingOlder = true
        defer { loadingOlder = false }
        do {
            let page = try await model.conversationPage(key, cursor: .before(cursor))
            guard key == self.key, older == cursor else { return }
            let known = Set(items.map(\.id))
            landing {
                items = page.items.filter { !known.contains($0.id) } + items
                older = page.older
            }
            let loaded = Set(items.map(\.id))
            pinned.removeAll { loaded.contains($0.id) }
        } catch {
            self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
        }
    }

    /// Reads each unloaded open ask by its id (`around`), keeping those read before.
    private func pin(_ model: AppModel, key: String, read: Int) async {
        let missing = OpenAsk.unloaded(openAsks, peer: key, loaded: Set(items.map(\.id)))
        var next: [ConversationItem] = []
        for ask in missing {
            if let known = pinned.first(where: { $0.id == ask.id }) {
                next.append(known)
            } else if let page = try? await model.conversationPage(key, cursor: .around(ask.id)),
                var item = page.items.first(where: { $0.id == ask.id })
            {
                item.state = item.state ?? "open"
                next.append(item)
            }
        }
        guard read == generation, key == self.key else { return }
        // Still open by the newest read: an ask answered meanwhile leaves.
        let open = Set(openAsks.map(\.id))
        pinned = next.filter { open.contains($0.id) && $0.isOpenAsk }
    }

    /// Every open ask, loaded or pinned, oldest first: what Expanded shows
    /// above its composer, each answered by its own chips or Reply.
    var needsYou: [ConversationItem] {
        (pinned + items.filter { item in !pinned.contains { $0.id == item.id } }).filter(\.isOpenAsk)
    }

    /// What a bubble shows: the full text once pulled, else the body the
    /// daemon sent, else its excerpt (an older daemon).
    func body(of item: ConversationItem) -> String { bodies[item.id] ?? item.text ?? item.excerpt }

    /// More than the bubble holds, pullable by id.
    func isCut(_ item: ConversationItem) -> Bool {
        guard bodies[item.id] == nil, item.id.hasPrefix("inb-") || item.id.hasPrefix("msg-") else { return false }
        return item.textCut == true || (item.text == nil && item.excerpt.hasSuffix("…"))
    }

    func expand(_ item: ConversationItem, _ model: AppModel) async throws {
        if let text = try await model.itemBody(item.id), !text.isEmpty { bodies[item.id] = text }
    }
}
