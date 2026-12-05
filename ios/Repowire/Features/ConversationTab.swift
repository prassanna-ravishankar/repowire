import RepowireKit
import SwiftUI

/// The Conversation tab (Prass's v2 design): one conversation per agent, or
/// every agent at once, read at a zoom. What each view holds is the daemon's
/// projection (`GET /conversation`); the app renders it and keeps no copies.
@Observable final class ConversationFeed {
    /// A peer id, or `*` for every agent (the default).
    var peer = ConversationSummary.everyAgent
    var zoom: Zoom = .direct
    /// The `all` zoom's type filters; none selected shows everything.
    var types: Set<ActivityType> = []
    private(set) var window = ConversationWindow()
    var items: [ConversationItem] { window.items }
    var older: String? { window.older }
    var newer: String? { window.newer }
    var loading: Bool { window.active != nil }
    private(set) var error: MeshError?
    private(set) var unsupported = false
    var anchor: String?
    var visible: [String] = []
    var isEveryAgent: Bool { peer == ConversationSummary.everyAgent }

    @MainActor
    func readScope(_ model: AppModel) -> ConversationReadScope {
        ConversationReadScope(connection: model.connectionGeneration, peer: peer, zoom: zoom.rawValue, types: types.map(\.rawValue))
    }

    @MainActor
    func currentItems(_ model: AppModel) -> [ConversationItem] {
        readScope(model) == window.scope ? items : []
    }

    @MainActor
    func currentError(_ model: AppModel) -> MeshError? {
        readScope(model) == window.scope ? error : nil
    }

    @MainActor
    func evidence(_ model: AppModel, itemID: String? = nil) -> AttachmentEvidenceIndex {
        let scope = readScope(model)
        guard scope == window.scope, zoom == .direct else {
            return AttachmentEvidenceIndex(scope: scope.evidenceKey, projection: nil, items: [])
        }
        return AttachmentEvidenceIndex(
            scope: scope.evidenceKey, projection: window.projection,
            items: itemID.map { id in items.filter { $0.id == id } } ?? items)
    }

    @MainActor
    func load(_ model: AppModel, around: String? = nil, fallback: String? = nil) async {
        let scope = readScope(model)
        let selectedZoom = zoom
        let selectedTypes = Array(types)
        guard let request = window.begin(scope: scope, direction: .replace) else { return }
        defer { window.finish(request, current: readScope(model)) }
        error = nil
        unsupported = false
        for id in [around, fallback].compactMap(\.self) {
            guard window.owns(request, current: readScope(model)), !Task.isCancelled else { return }
            if let page = try? await model.conversationPage(peer: scope.peer, zoom: selectedZoom, types: selectedTypes, cursor: .around(id))
            {
                if window.receive(page, for: request, current: readScope(model)) { anchor = id }
                return
            }
        }
        guard window.owns(request, current: readScope(model)), !Task.isCancelled else { return }
        do {
            let page = try await model.conversationPage(peer: scope.peer, zoom: selectedZoom, types: selectedTypes, cursor: .newest)
            if window.receive(page, for: request, current: readScope(model)) { anchor = nil }
        } catch {
            guard window.finish(request, current: readScope(model)), !Task.isCancelled else { return }
            if error is ConversationUnsupported {
                unsupported = true
            } else {
                self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
            }
        }
    }

    @MainActor
    func loadOlder(_ model: AppModel) async { await page(model, older: true) }
    @MainActor
    func loadNewer(_ model: AppModel) async { await page(model, older: false) }

    @MainActor
    private func page(_ model: AppModel, older: Bool) async {
        let scope = readScope(model)
        let selectedZoom = zoom
        let selectedTypes = Array(types)
        guard let cursor = older ? window.older : window.newer,
            let request = window.begin(scope: scope, direction: older ? .older(cursor) : .newer(cursor))
        else { return }
        defer { window.finish(request, current: readScope(model)) }
        do {
            let page = try await model.conversationPage(
                peer: scope.peer, zoom: selectedZoom, types: selectedTypes,
                cursor: older ? .before(cursor) : .after(cursor))
            if window.receive(page, for: request, current: readScope(model)) { error = nil }
        } catch {
            guard window.finish(request, current: readScope(model)), !Task.isCancelled else { return }
            self.error = error as? MeshError ?? .server(status: 0, message: error.localizedDescription)
        }
    }

    /// The item the reader is looking at: the middle of what is on screen.
    var readingItem: ConversationItem? {
        guard !visible.isEmpty else { return nil }
        let id = visible[visible.count / 2]
        return items.first { $0.id == id }
    }
}

struct ConversationTab: View {
    @Environment(AppModel.self) private var model
    @Binding var tab: MainView.Tab
    @Binding var inboxFilter: InboxView.Filter
    @State private var feed = ConversationFeed()
    @State private var picking = false
    @State private var showInfo = false
    @State private var showFiles = false
    @State private var fileItemID: String?
    @State private var attachments: [PendingAttachment] = []
    @State private var composing = false
    @State private var position = ScrollPosition()
    @State private var replies = ThreadReplies()

    /// You talk to what you see: the agent in view, or the orchestrator
    /// when viewing every agent.
    private var recipient: Peer? { feed.isEveryAgent ? model.orchestrator : model.peer(id: feed.peer) }

    private var title: String {
        guard !feed.isEveryAgent else { return "Every agent" }
        let row = model.conversations.first { $0.peer == feed.peer }
        return model.name(key: feed.peer, recorded: row?.displayName, label: row?.label)
    }

    private func filesView(itemID: String?) -> FilesEvidenceView {
        let scope = feed.readScope(model)
        return FilesEvidenceView(
            index: feed.evidence(model, itemID: itemID),
            context: feed.isEveryAgent ? "Every agent · loaded Direct messages" : "\(title) · loaded Direct messages",
            readFailed: feed.currentError(model) != nil,
            sourceAvailable: { row in feed.window.containsSource(row, current: feed.readScope(model)) },
            saveKey: { [model, feed] row in
                guard feed.readScope(model) == scope, feed.window.containsSource(row, current: scope),
                    let target = model.saveCopyHomeTarget
                else { return nil }
                let key = target.key(for: row)
                return key.hasCandidateBinding ? key : nil
            },
            readCopy: { [model] key, current in try await model.readSaveCopy(key, currentKey: current) },
            showSource: { row in
                guard feed.readScope(model) == scope, feed.window.containsSource(row, current: scope) else { return }
                showInfo = false
                showFiles = false
                feed.anchor = row.id.item
                position.scrollTo(id: row.id.item, anchor: .center)
            })
    }

    var body: some View {
        NavigationStack {
            thread
                .safeAreaBar(edge: .top) { header }
                .safeAreaBar(edge: .bottom) {
                    if let recipient, feed.zoom != .all {
                        Composer(peer: recipient, focused: $composing, attachments: $attachments) {
                            Task { await feed.load(model) }
                        }
                    }
                }
                .toolbarVisibility(.hidden, for: .navigationBar)
                .navigationDestination(for: ConversationLink.self) { ConversationView(peerId: $0.peerId) }
                .sheet(isPresented: $showInfo) {
                    if let peer = model.peer(id: feed.peer) {
                        AgentInfo(peer: peer, files: feed.zoom == .direct ? { filesView(itemID: nil) } : nil)
                    }
                }
                .sheet(isPresented: $showFiles) { NavigationStack { filesView(itemID: fileItemID) } }
                .sheet(item: $replies.sheetText) { ReadTextSheet(item: $0) }
                .forwardSheet($replies)
                .sheet(item: $replies.replyTarget) { target in
                    if let peer = replyPeer(target) { ReplySheet(peer: peer, target: target) }
                }
        }
        .environment(replies)
        .task(id: "\(model.connectionGeneration)|\(feed.peer)|\(feed.zoom)|\(feed.types.map(\.rawValue).sorted())") {
            let reading = feed.readScope(model) == feed.window.scope ? feed.readingItem : nil
            await feed.load(model, around: reading?.id, fallback: reading?.directAnchor)
            if let anchor = feed.anchor { position.scrollTo(id: anchor, anchor: .center) }
        }
        // What a reply's hint quotes: each item by id, and the human's message
        // by its correlation id, for an answer that links only by that.
        .onChange(of: feed.currentItems(model), initial: true) {
            var linked: [String: String] = [:]
            for item in feed.currentItems(model) {
                linked[item.id] = item.excerpt
                if item.isFromHuman, let cid = item.correlationId { linked[cid] = item.excerpt }
            }
            replies.linked = linked
        }
        // At All, the journal's own events (an agent online, a turn) are items:
        // any new one refreshes the page.
        .onChange(of: model.events.last?.id) {
            guard feed.zoom == .all else { return }
            Task { await feed.load(model, around: feed.anchor) }
        }
        // New items, answers and reads arrive as inbox and conversation events.
        .onChange(of: model.conversations) { Task { await feed.load(model, around: feed.anchor) } }
        // An Inbox tap or a notification: this item's home conversation, centred.
        .task(id: model.focusRequest) {
            guard let request = model.focusRequest else { return }
            model.focusRequest = nil
            feed.zoom = .direct
            if let peer = request.peer {
                feed.peer = peer
            } else if let id = request.itemId,
                let page = try? await model.conversationPage(peer: ConversationSummary.everyAgent, zoom: .direct, cursor: .around(id))
            {
                // The daemon names the item's one home conversation.
                feed.peer = page.items.first { $0.id == id }?.peer ?? ConversationSummary.everyAgent
            }
            await feed.load(model, around: request.itemId)
            if let id = request.itemId { withAnimation(Theme.Motion.standard) { position.scrollTo(id: id, anchor: .center) } }
        }
    }

    /// The agent a reply goes to: the item's own peer, in any view.
    private func replyPeer(_ target: ReplyTarget) -> Peer? {
        let item = feed.currentItems(model).first { $0.id == target.messageId }
        return model.peer(id: item?.peer ?? feed.peer) ?? recipient
    }

    // MARK: Header

    private var header: some View {
        VStack(spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                NeedPill(count: model.needsYou.count) {
                    inboxFilter = .needsYou
                    tab = .inbox
                }
                Spacer(minLength: Theme.Space.xs)
                TalkingToButton(title: title, isEveryAgent: feed.isEveryAgent, unread: totalUnread, open: picking) { picking = true }
                    .popover(isPresented: $picking) {
                        TalkingToPicker(rows: model.conversations, selected: feed.peer) { peer in
                            picking = false
                            feed.peer = peer
                        }
                        .presentationCompactAdaptation(.popover)
                    }
                Spacer(minLength: Theme.Space.xs)
                // About one agent; every agent has nothing to show, and its
                // title needs the room.
                if !feed.isEveryAgent {
                    Button("About \(title)", systemImage: "info") { showInfo = true }
                        .labelStyle(.iconOnly)
                        .fontWeight(.light)
                        .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                        .glassEffect(.regular.interactive(), in: .circle)
                        .accessibilityIdentifier("conversation.info")
                }
            }
            Picker("Zoom", selection: $feed.zoom) {
                Text("Direct").tag(Zoom.direct)
                Text("Chatter").tag(Zoom.chatter)
                Text("All").tag(Zoom.all)
            }
            .pickerStyle(.segmented)
            .accessibilityIdentifier("conversation.zoom")
            if feed.zoom == .all { TypeFilters(selected: $feed.types) }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.bottom, Theme.Space.s)
    }

    private var totalUnread: Int { model.conversations.first(where: \.isEveryAgent)?.unreadCount ?? 0 }

    // MARK: Thread

    private var thread: some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Theme.Space.s) {
                if feed.older != nil {
                    ProgressView()
                        .frame(maxWidth: .infinity)
                        .onAppear { Task { await feed.loadOlder(model) } }
                }
                if feed.unsupported {
                    // Like the terminal on an older daemon: what to do, not an error.
                    ContentUnavailableView {
                        Label("Needs a laptop update", systemImage: "arrow.down.circle")
                    } description: {
                        Text(
                            "Update Repowire on your computer to see conversations here. Your agents are in the Agents tab, and their questions in the Inbox."
                        )
                    }
                    .accessibilityIdentifier("conversation.needsUpdate")
                } else if let error = feed.currentError(model), feed.currentItems(model).isEmpty {
                    ErrorNote(error: error) { Task { await feed.load(model) } }
                } else if feed.currentItems(model).isEmpty && !feed.loading {
                    ContentUnavailableView("Nothing here yet", systemImage: "bubble.left.and.bubble.right")
                }
                ForEach(feed.currentItems(model)) { item in
                    ItemRow(item: item, labelled: feed.isEveryAgent || item.peer != item.from.peerId && !item.isFromHuman, zoom: feed.zoom)
                        .padding(
                            .leading, feed.zoom == .chatter && item.directAnchor != nil && item.directAnchor != item.id ? Theme.Space.xl : 0
                        )
                    if feed.zoom == .direct, !feed.evidence(model, itemID: item.id).rows.isEmpty {
                        Button("Files in this message", systemImage: "paperclip") {
                            fileItemID = item.id
                            showFiles = true
                        }.font(.caption)
                    }
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.s)
            .scrollTargetLayout()
            // Reaching the end of a page that is not the newest pages on.
            if feed.newer != nil {
                ProgressView()
                    .frame(maxWidth: .infinity)
                    .onAppear { Task { await feed.loadNewer(model) } }
            }
        }
        .scrollPosition($position)
        .defaultScrollAnchor(.bottom, for: .initialOffset)
        .onScrollTargetVisibilityChange(idType: String.self) { feed.visible = $0 }
        .scrollDismissesKeyboard(.interactively)
        .scrollEdgeEffectStyle(.hard, for: [.top, .bottom])
        .background(Theme.Palette.page)
        // Pinch steps the zoom: apart for more of the mesh, together for less.
        .simultaneousGesture(
            MagnifyGesture().onEnded { value in
                let all = Zoom.allCases
                guard let index = all.firstIndex(of: feed.zoom) else { return }
                if value.magnification > 1.2, index + 1 < all.count {
                    feed.zoom = all[index + 1]
                } else if value.magnification < 0.8, index > 0 {
                    feed.zoom = all[index - 1]
                }
            }
        )
        .sensoryFeedback(.selection, trigger: feed.zoom)
    }
}

// MARK: Pieces

/// "N need you": every open question, all conversations. Opens the Inbox.
struct NeedPill: View {
    let count: Int
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Label(count == 0 ? "All clear" : "\(count) need you", systemImage: count == 0 ? "checkmark" : "questionmark.bubble")
                .font(.footnote.weight(.semibold))
                .foregroundStyle(count == 0 ? Theme.Palette.muted : Theme.Palette.onAccent)
                .padding(.horizontal, Theme.Space.m)
                .frame(minHeight: Theme.Size.roundButton)
                .background(count == 0 ? AnyShapeStyle(.clear) : AnyShapeStyle(Theme.Palette.accentFill), in: .capsule)
                .glassEffect(.regular.interactive(), in: .capsule)
                .frame(minHeight: Theme.Size.tapTarget)
                .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .accessibilityHint("Opens the Inbox")
        .accessibilityIdentifier("conversation.needPill")
    }
}

/// "Talking to: <agent> ▾", with the total unread on its corner.
struct TalkingToButton: View {
    let title: String
    let isEveryAgent: Bool
    let unread: Int
    let open: Bool
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            VStack(spacing: 0) {
                Text("Talking to").font(.caption).foregroundStyle(Theme.Palette.muted)
                HStack(spacing: Theme.Space.xs) {
                    Image(systemName: isEveryAgent ? "person.3" : "circle.fill")
                        .font(isEveryAgent ? .footnote : .system(size: Theme.Size.dotCompact))
                        .foregroundStyle(isEveryAgent ? Theme.Palette.foreground : Theme.Palette.success)
                    Text(title).font(.headline).lineLimit(1)
                    Image(systemName: open ? "chevron.up" : "chevron.down").font(.caption.weight(.semibold))
                        .foregroundStyle(Theme.Palette.muted)
                }
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.xs)
            .glassEffect(.regular.interactive(), in: .capsule)
            .overlay(alignment: .topTrailing) {
                if unread > 0 { CountBadge(count: unread, filled: true).offset(x: Theme.Space.xs, y: -Theme.Space.xs) }
            }
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Talking to \(title)")
        .accessibilityValue(unread > 0 ? "\(unread) unread" : "")
        .accessibilityIdentifier("conversation.talkingTo")
    }
}

/// A count capsule: filled accent for open questions, outlined for unread.
struct CountBadge: View {
    let count: Int
    var filled = false
    var question = false

    var body: some View {
        HStack(spacing: Theme.Space.xxs) {
            if question { Image(systemName: "questionmark").font(.caption2.weight(.bold)) }
            Text("\(count)").font(.caption.weight(.bold)).monospacedDigit()
        }
        .foregroundStyle(filled ? Theme.Palette.onAccent : Theme.Palette.muted)
        .padding(.horizontal, Theme.Space.s)
        .frame(minWidth: Theme.Size.avatarSmall - Theme.Space.xs, minHeight: Theme.Size.avatarSmall - Theme.Space.xs)
        .background {
            if filled {
                Capsule().fill(Theme.Palette.accentFill)
            } else {
                Capsule().strokeBorder(Theme.Palette.border, lineWidth: Theme.Stroke.focus)
            }
        }
    }
}

/// The Talking to picker: Every agent first; each row with its open
/// questions and its unread, told apart at a glance. Only a view filter.
struct TalkingToPicker: View {
    @Environment(AppModel.self) private var model
    let rows: [ConversationSummary]
    let selected: String
    let pick: (String) -> Void

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(rows) { row in
                    Button {
                        pick(row.peer)
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            Image(systemName: "checkmark").font(.footnote.weight(.semibold))
                                .opacity(row.peer == selected ? 1 : 0)
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(rowName(row))
                                    .font(.body.weight(row.unreadCount > 0 ? .semibold : .regular))
                                Text(line(row)).font(.footnote).foregroundStyle(Theme.Palette.muted).lineLimit(2)
                            }
                            Spacer(minLength: Theme.Space.s)
                            if row.openAsksCount > 0 { CountBadge(count: row.openAsksCount, filled: true, question: true) }
                            if row.unreadCount > 0 { CountBadge(count: row.unreadCount) }
                        }
                        .padding(.horizontal, Theme.Space.l)
                        .padding(.vertical, Theme.Space.s)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    // Keyed by the agent's own name, not how it is shown.
                    .accessibilityIdentifier("picker.\(row.isEveryAgent ? "all" : model.peer(id: row.peer)?.name ?? row.displayName)")
                    Divider()
                }
                HStack(spacing: Theme.Space.l) {
                    Label {
                        Text("questions for you")
                    } icon: {
                        CountBadge(count: 1, filled: true, question: true)
                    }
                    Label {
                        Text("unread")
                    } icon: {
                        CountBadge(count: 1)
                    }
                }
                .font(.caption)
                .foregroundStyle(Theme.Palette.muted)
                .padding(Theme.Space.l)
                .accessibilityHidden(true)
            }
        }
        .frame(minWidth: Theme.Size.relayMark + Theme.Space.xxl * 3)
    }

    private func rowName(_ row: ConversationSummary) -> String {
        row.isEveryAgent ? "Every agent" : model.name(key: row.peer, recorded: row.displayName, label: row.label)
    }

    private func line(_ row: ConversationSummary) -> String {
        if row.isEveryAgent { return "Everything to and from you, all agents" }
        guard let peer = model.peer(id: row.peer) else { return row.online == true ? "Online" : "Offline" }
        return [peer.activityLabel, peer.description].compactMap(\.self).joined(separator: " · ")
    }
}

/// The `all` zoom's filters: toggles; none selected shows everything.
struct TypeFilters: View {
    @Binding var selected: Set<ActivityType>

    var body: some View {
        ScrollView(.horizontal) {
            HStack(spacing: Theme.Space.xs) {
                ForEach(ActivityType.allCases, id: \.self) { type in
                    let on = selected.contains(type)
                    Button(Self.title(type)) {
                        if on { selected.remove(type) } else { selected.insert(type) }
                    }
                    .font(.footnote.weight(.semibold))
                    .foregroundStyle(on ? Theme.Palette.onAccent : Theme.Palette.foreground)
                    .padding(.horizontal, Theme.Space.m)
                    .frame(minHeight: Theme.Size.roundButton)
                    .background(on ? AnyShapeStyle(Theme.Palette.foreground) : AnyShapeStyle(Theme.Palette.surface), in: .capsule)
                    .accessibilityAddTraits(on ? .isSelected : [])
                }
            }
        }
        .scrollIndicators(.hidden)
    }

    static func title(_ type: ActivityType) -> String {
        switch type {
        case .message: "Messages"
        case .askFlow: "Asks"
        case .delivery: "Delivery"
        case .peer: "Peers"
        case .system: "System"
        case .turn: "Turns"
        }
    }
}

/// One item of a conversation, drawn by its kind.
struct ItemRow: View {
    @Environment(AppModel.self) private var model
    let item: ConversationItem
    /// Every agent's stream, or an item from another agent in this one.
    let labelled: Bool
    let zoom: Zoom

    var body: some View {
        switch item.kind {
        case .ask: ask
        case .message: message
        case .notice:
            Label(MarkdownBlocks.plainLine(item.excerpt), systemImage: "megaphone")
                .font(.footnote)
                .foregroundStyle(Theme.Palette.muted)
                .frame(maxWidth: .infinity)
        case .activity: ActivityRow(item: item)
        }
    }

    private var sender: String { model.name(id: item.from.peerId, fallback: item.from.name, label: item.from.label) }

    @ViewBuilder private var message: some View {
        if item.isFromHuman {
            VStack(alignment: .trailing, spacing: Theme.Space.xxs) {
                Bubble(
                    text: model.body(of: item), style: .mine, sender: "You", caption: humanCaption, date: item.date,
                    inReplyTo: item.inReplyTo, messageId: item.id)
                ShowAll(item: item)
            }
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                if labelled { AgentLabel(name: sender, seed: item.from.peerId ?? item.from.name) }
                Bubble(
                    text: model.body(of: item), style: .agent, sender: sender, tag: resolvedTag, date: item.date, inReplyTo: replyLink,
                    messageId: item.id)
                ShowAll(item: item)
            }
        }
    }

    /// What an agent's message answers: its link, or the ask it shares a
    /// correlation id with (an answer to your ask).
    private var replyLink: String? { item.inReplyTo ?? item.correlationId }

    /// Where your message went, in the every agent view; how it fared.
    private var humanCaption: String? {
        let to = labelled ? item.to.map { "to \(model.name(id: $0.peerId, fallback: $0.name, label: $0.label))" } : nil
        let state: String? =
            switch item.state {
            case "failed": "Not delivered"
            case "queued": "Queued"
            // Where your own send stands (daemon #767, outbound state).
            case "open": "Waiting for a reply"
            case "answered": "Answered"
            case "declined": "Declined"
            case "withdrawn": "Withdrawn"
            case "expired": "Expired"
            case "lost": "Lost"
            case "closed": "Closed"
            default: nil
            }
        return [to, state].compactMap(\.self).joined(separator: " · ").nilIfEmpty
    }

    @ViewBuilder private var ask: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            if labelled { AgentLabel(name: sender, seed: item.from.peerId ?? item.from.name) }
            // An open question is answered through the inbox store, the one
            // every screen reads (chips, reply, approval).
            if item.isOpenAsk, let open = model.needsYou.first(where: { $0.correlationId == item.correlationId }) {
                AskBubble(item: open, sender: sender)
            } else {
                Bubble(text: model.body(of: item), style: .agent, sender: sender, tag: resolvedTag, date: item.date, messageId: item.id)
                ShowAll(item: item)
                if let answer = item.answer?.text {
                    Bubble(
                        text: answer, style: .mine, sender: "You", caption: answer.isEmpty ? nil : "Your answer", date: nil,
                        inReplyTo: item.id)
                }
            }
        }
    }

    /// The one word every screen uses for a settled item.
    private var resolvedTag: Bubble.Tag? {
        let who = { (id: String?, name: String?) -> String in
            guard let id, id != "daemon" else { return "the daemon" }
            return id == "operator" ? "the operator" : model.name(id: id, fallback: name ?? id)
        }
        if let resolution = item.resolution {
            let text: String =
                switch resolution.state {
                case "withdrawn": "Withdrawn by \(who(resolution.by, resolution.byName))"
                case "resolved": "Resolved by \(who(resolution.by, resolution.byName))"
                case "expired": "Expired"
                case "lost": "Lost"
                default: "Closed"
                }
            return .settled(resolution.state, text)
        }
        switch item.state {
        case "answered": return .settled("answered", "Answered")
        case "expired": return .settled("expired", "Expired")
        case "lost": return .settled("lost", "Lost")
        case "closed": return .settled("closed", "Closed")
        default: return nil
        }
    }
}

/// An agent's small avatar and name over its item, in a mixed stream.
struct AgentLabel: View {
    let name: String
    let seed: String

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            Monogram(name: name, seed: seed, size: Theme.Size.avatarBadge + Theme.Space.xxs) { EmptyView() }
            Text(name).font(.footnote.weight(.semibold)).foregroundStyle(Theme.Palette.muted)
        }
        .accessibilityElement(children: .combine)
    }
}

/// A line of the mesh's activity at `chatter` and `all`: when, what, who.
struct ActivityRow: View {
    @Environment(AppModel.self) private var model
    let item: ConversationItem

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            Image(systemName: Self.symbol(item.type))
                .font(.footnote.weight(.light))
                .foregroundStyle(Theme.Palette.muted)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(route).font(.footnote.weight(.semibold)).foregroundStyle(Theme.Palette.foreground)
                Text(MarkdownBlocks.plainLine(item.excerpt)).font(.footnote).foregroundStyle(Theme.Palette.muted).lineLimit(3)
                if item.type == .turn, let peerId = item.from.peerId {
                    NavigationLink("Open transcript", value: ConversationLink(peerId: peerId))
                        .font(.caption.weight(.semibold))
                }
            }
            Spacer(minLength: 0)
            if let date = item.date { Timestamp(date: date) }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityElement(children: .combine)
    }

    private var route: String {
        let from = model.name(id: item.from.peerId, fallback: item.from.name, label: item.from.label)
        // No recipient (a transcript turn's `to`): the sender alone, never "→ an agent".
        guard let to = item.to, to.isRecipient else { return from }
        return "\(from) → \(model.name(id: to.peerId, fallback: to.name, label: to.label))"
    }

    static func symbol(_ type: ActivityType) -> String {
        switch type {
        case .message: "bubble.left.and.bubble.right"
        case .askFlow: "questionmark.bubble"
        case .delivery: "tray.and.arrow.down"
        case .peer: "person.2"
        case .system: "gearshape"
        case .turn: "text.alignleft"
        }
    }
}

extension String {
    var nilIfEmpty: String? { isEmpty ? nil : self }
}

/// Under a bubble the daemon cut to its excerpt: pulls the full text by id
/// and shows it in place, as the web's "show all" does.
private struct ShowAll: View {
    @Environment(AppModel.self) private var model
    let item: ConversationItem
    @State private var loading = false
    @State private var failed = false

    var body: some View {
        if model.isCut(item) {
            Button(loading ? "Loading…" : failed ? "Couldn't load it. Try again" : "Show all") {
                Task {
                    loading = true
                    defer { loading = false }
                    do {
                        try await model.expand(item)
                        failed = false
                    } catch {
                        failed = true
                    }
                }
            }
            .font(.footnote.weight(.medium))
            .disabled(loading)
            .accessibilityIdentifier("item.showAll")
        }
    }
}
