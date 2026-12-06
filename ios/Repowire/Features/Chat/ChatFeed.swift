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
            model.settle(shown: Set(items.map(\.id)))
        } catch is ConversationUnsupported {
            guard read == generation else { return }
            unsupported = true
        } catch {
            guard read == generation, !Task.isCancelled else { return }
            self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
        }
    }

    /// The page before the oldest loaded item.
    func loadOlder(_ model: AppModel) async {
        guard let key, let cursor = older, !loadingOlder else { return }
        loadingOlder = true
        defer { loadingOlder = false }
        do {
            let page = try await model.conversationPage(key, cursor: .before(cursor))
            guard key == self.key, older == cursor else { return }
            let known = Set(items.map(\.id))
            items = page.items.filter { !known.contains($0.id) } + items
            older = page.older
        } catch {
            self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
        }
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
