import PhotosUI
import RepowireKit
import SwiftUI
import UniformTypeIdentifiers

/// A file picked for the next message, held on the phone until it is sent.
nonisolated struct PendingAttachment: Equatable, Identifiable {
    var id = UUID()
    var data: Data
    var filename: String
    var contentType: String
    var preview: UIImage?

    /// Photos leave the library as JPEG at most 2048 points on the long side:
    /// what an agent needs to see, a fraction of a camera original. Decoding and
    /// resizing run off the main thread.
    @concurrent
    nonisolated static func photo(_ data: Data) async -> PendingAttachment? {
        guard let image = UIImage(data: data) else { return nil }
        let longSide = max(image.size.width, image.size.height)
        let scale = min(1, 2048 / longSide)
        let size = CGSize(width: image.size.width * scale, height: image.size.height * scale)
        let resized = UIGraphicsImageRenderer(size: size).image { _ in image.draw(in: CGRect(origin: .zero, size: size)) }
        guard let jpeg = resized.jpegData(compressionQuality: 0.8) else { return nil }
        let stamp = Date.now.formatted(.iso8601.year().month().day().time(includingFractionalSeconds: false)).replacingOccurrences(
            of: ":", with: "")
        return PendingAttachment(
            data: jpeg, filename: "photo-\(stamp)-\(UUID().uuidString.prefix(4)).jpg", contentType: "image/jpeg", preview: resized)
    }

    /// A pasted or dropped item: photos are resized like the library's, other
    /// files go as they are.
    @concurrent
    nonisolated static func dropped(_ data: Data, name: String, type: UTType) async -> PendingAttachment {
        if type.conforms(to: .image), let photo = await photo(data) { return photo }
        return PendingAttachment(data: data, filename: name, contentType: type.preferredMIMEType ?? "application/octet-stream")
    }

    /// One dragged item, as data: an image, or any file.
    nonisolated static func load(_ provider: NSItemProvider) async -> PendingAttachment? {
        let type = provider.registeredContentTypes.first { $0.conforms(to: .image) } ?? provider.registeredContentTypes.first ?? .data
        let name = provider.suggestedName.map { $0 + (type.preferredFilenameExtension.map { ".\($0)" } ?? "") } ?? "dropped"
        let data: Data? = await withCheckedContinuation { continuation in
            _ = provider.loadDataRepresentation(for: type) { data, _ in continuation.resume(returning: data) }
        }
        guard let data else { return nil }
        return await dropped(data, name: name, type: type)
    }

    /// Up to this many in one message.
    static let maxCount = 10

    /// Checks the size before reading, so a large video is refused rather than
    /// loaded; reads off the main thread.
    @concurrent
    nonisolated static func file(at url: URL) async throws -> PendingAttachment {
        let scoped = url.startAccessingSecurityScopedResource()
        defer { if scoped { url.stopAccessingSecurityScopedResource() } }
        let size = try url.resourceValues(forKeys: [.fileSizeKey]).fileSize ?? 0
        guard size <= AttachmentRef.maxBytes else { throw MeshError.attachmentTooLarge(bytes: size) }
        let data = try Data(contentsOf: url)
        let type = UTType(filenameExtension: url.pathExtension)
        return PendingAttachment(
            data: data, filename: url.lastPathComponent, contentType: type?.preferredMIMEType ?? "application/octet-stream",
            preview: type?.conforms(to: .image) == true ? UIImage(data: data) : nil)
    }
}

/// The bar under a conversation, modelled on Messages: attach on the left, a
/// growing field with send inside it, floating on glass. Ask expects a reply,
/// notify does not; the field says which, and the send button's menu switches.
struct Composer: View {
    @Environment(AppModel.self) private var model
    let peer: Peer
    @Binding var focused: Bool
    @Binding var attachments: [PendingAttachment]
    /// The agent's newest open ask: what you type answers it, until dismissed.
    var replyTo: AppModel.NeedsYou?
    /// A message quoted at the top of what you send (the reply sheet), and
    /// its id for the daemon's in_reply_to.
    var quote: String?
    var quoteId: String?
    var dismissReply: () -> Void = {}
    let didSend: () -> Void
    @State private var draft: Draft?
    @State private var error: String?
    @State private var sent = 0
    @State private var failed = 0
    @State private var pickingPhoto = false
    @State private var pickingFile = false
    @State private var photos: [PhotosPickerItem] = []
    @State private var recipientInfo: ReadText?
    #if DEBUG
        @State private var compactFileSeeded = false
    #endif

    private struct Draft {
        let peerId: String
        let text: String
    }

    private var text: String {
        get { draftText(for: peer.peerId) }
        nonmutating set { saveDraft(newValue, for: peer.peerId) }
    }

    /// Capture the owner when the field receives its binding, rather than
    /// attributing a later text-change observer to whatever peer is now shown.
    private var textBinding: Binding<String> {
        let owner = peer.peerId
        return Binding(get: { draftText(for: owner) }, set: { saveDraft($0, for: owner) })
    }

    private func draftText(for owner: String) -> String {
        if let draft, draft.peerId == owner { return draft.text }
        return UserDefaults.standard.string(forKey: "draft.\(owner)") ?? ""
    }

    private func saveDraft(_ value: String, for owner: String) {
        let changed = draftText(for: owner) != value
        draft = Draft(peerId: owner, text: value)
        UserDefaults.standard.set(value, forKey: "draft.\(owner)")
        if changed { error = nil }
    }

    private var hasContent: Bool { !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !attachments.isEmpty }
    /// An offline agent gets the message when it is back: the daemon holds
    /// every human send (re-audit N1), so there is nothing to refuse here.
    private var canSend: Bool { hasContent }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let error {
                Label(error, systemImage: "exclamationmark.circle")
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.danger)
                    .padding(.horizontal, Theme.Space.s)
                    .accessibilityIdentifier("composer.error")
            }
            recipientCue
            // One pill, as ChatGPT draws it: + on the left, what you write, send on the right.
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                if !attachments.isEmpty {
                    AttachmentStrip(attachments: attachments) { removed in
                        attachments.removeAll { $0.id == removed.id }
                    }
                }
                HStack(alignment: .bottom, spacing: Theme.Space.s) {
                    Menu {
                        Button("Photo library", systemImage: "photo.on.rectangle") { pickingPhoto = true }
                        Button("Files", systemImage: "folder") { pickingFile = true }
                    } label: {
                        Image(systemName: "plus")
                            .font(.title3.weight(.regular))
                            .foregroundStyle(Theme.Palette.foreground)
                            .frame(width: Theme.Size.roundButton, height: Theme.Size.roundButton)
                            .contentShape(.circle)
                    }
                    .accessibilityLabel("Attach")
                    .accessibilityIdentifier("composer.attach")

                    MessageField(text: textBinding, focused: $focused, placeholder: placeholder) { data, name, type in
                        Task { await attachDropped(data, name: name, type: type) }
                    }
                    sendButton
                }
            }
            .padding(.horizontal, Theme.Space.xs)
            .padding(.vertical, Theme.Space.xxs)
            .glassEffect(.regular.interactive(), in: .rect(cornerRadius: Theme.Radius.pill, style: .continuous))
            if peer.status == .offline {
                Text("Waits until \(model.name(peer)) is back")
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.muted)
                    .padding(.horizontal, Theme.Space.m)
                    .accessibilityIdentifier("composer.waits")
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        #if DEBUG
            .onAppear {
                let arguments = ProcessInfo.processInfo.arguments
                if arguments.contains("-fixtures"), CompactRecipientEntry.requested == .conversation,
                    arguments.contains("-compactRecipientSampleFile"), peer.peerId == "p-gpu", !compactFileSeeded
                {
                    compactFileSeeded = true
                    attachments = [
                        PendingAttachment(
                            data: Data("compact recipient fixture".utf8), filename: "compact-recipient.txt", contentType: "text/plain")
                    ]
                }
            }
        #endif
        .sheet(item: $recipientInfo) { ReadTextSheet(item: $0) }
        .photosPicker(
            isPresented: $pickingPhoto, selection: $photos, maxSelectionCount: max(1, PendingAttachment.maxCount - attachments.count),
            selectionBehavior: .ordered, matching: .images
        )
        .onChange(of: photos) { _, items in Task { await load(items) } }
        .fileImporter(isPresented: $pickingFile, allowedContentTypes: [.item], allowsMultipleSelection: true) { result in
            Task {
                do {
                    for url in try result.get() { attach(try await PendingAttachment.file(at: url)) }
                } catch let error as MeshError {
                    self.error = error.errorDescription
                    failed += 1
                } catch {
                    self.error = "Couldn't open that file."
                    failed += 1
                }
            }
        }
        // Haptics only for your own acts (Happy's rule): a light tap on send.
        .sensoryFeedback(.impact(weight: .light), trigger: sent)
        .sensoryFeedback(.error, trigger: failed)
        .sensoryFeedback(.error, trigger: model.failedSends)
    }

    /// Accent when there is something to send, quiet grey when not.
    private var sendButton: some View {
        Button(action: send) {
            Image(systemName: "arrow.up")
                .font(.body.weight(.bold))
                .contentTransition(.symbolEffect(.replace))
                .foregroundStyle(canSend ? Theme.Palette.onBubble : Theme.Palette.muted)
                .frame(width: Theme.Size.roundButton, height: Theme.Size.roundButton)
                .background(canSend ? Theme.Palette.bubble : Theme.Palette.sunken, in: .circle)
                .animation(Theme.Motion.quick, value: canSend)
        }
        .buttonStyle(.plain)
        .disabled(!canSend)
        .accessibilityLabel(replying ? "Send reply" : "Send")
        .accessibilityIdentifier("composer.send")
    }

    /// A written answer to the open ask; attachments go as a message of their own.
    private var replying: Bool { replyTo != nil && quote == nil && attachments.isEmpty }

    /// Read-only presentation of the exact branch used by send().
    private var recipient: Peer? {
        if replying, let replyTo { return replyTo.fromPeerId.flatMap(model.peer(id:)) }
        return peer
    }

    private var recipientName: String {
        if replying, let replyTo { return model.name(id: replyTo.fromPeerId, fallback: replyTo.from) }
        return model.name(peer)
    }

    private var recipientMachine: String? { recipient.flatMap(model.machineName) }
    private var recipientAction: String { replying ? "Reply to" : "To" }
    private var recipientLabel: String {
        "\(recipientAction) \(recipientName). Machine: \(recipientMachine ?? "Unknown")"
    }

    /// A display-only snapshot at opening, never a destination selection or lock.
    private var recipientDetails: String {
        let address = recipient.flatMap(model.address) ?? "Unknown"
        let id = recipient?.peerId ?? "Unknown"
        let reference = replying ? replyTo?.fromPeerId : nil
        let source = reference.flatMap { $0 == id ? nil : "\nSource reference ID: \($0)" } ?? ""
        return """
            Destination at opening

            Name: \(recipientName)
            Machine: \(recipientMachine ?? "Unknown")
            Address: \(address)
            Peer ID: \(id)\(source)
            """
    }

    private var recipientCue: some View {
        HStack(spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.xs) {
                Text(recipientAction)
                    .foregroundStyle(Theme.Palette.muted)
                    .fixedSize()
                Text(recipientName)
                    .fontWeight(.semibold)
                    .lineLimit(1)
                    .truncationMode(.middle)
                Text("·")
                    .foregroundStyle(Theme.Palette.muted)
                Text(recipientMachine ?? "Machine unknown")
                    .foregroundStyle(Theme.Palette.muted)
                    .lineLimit(1)
                    .truncationMode(.middle)
            }
            .font(.footnote)
            // A single noninteractive cue leaf; never mark the composer's ancestor.
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(recipientLabel)
            .accessibilityIdentifier("composer.destination")
            Spacer(minLength: 0)
            Button("Recipient details", systemImage: "info.circle") {
                recipientInfo = ReadText(title: "Recipient at opening", text: recipientDetails)
            }
            .labelStyle(.iconOnly)
            .font(.footnote)
            .foregroundStyle(Theme.Palette.muted)
            .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
            .contentShape(.rect)
            .accessibilityValue(recipientLabel)
            .accessibilityIdentifier("composer.recipient.info")
            if replyTo != nil, quote == nil {
                Button("Send a new message instead", systemImage: "xmark", action: dismissReply)
                    .labelStyle(.iconOnly)
                    .font(.footnote.weight(.semibold))
                    .foregroundStyle(Theme.Palette.muted)
                    .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect)
                    .accessibilityIdentifier("composer.reply.dismiss")
            }
        }
        .padding(.leading, Theme.Space.m)
        .accessibilityElement(children: .contain)
    }

    /// The quote as markdown at the top of the message, cut to a few lines.
    static func quoting(_ quote: String, _ message: String) -> String {
        let cut = quote.count > 280 ? quote.prefix(280) + "…" : Substring(quote)
        let lines = cut.split(separator: "\n", omittingEmptySubsequences: false).map { "> \($0)" }
        return lines.joined(separator: "\n") + "\n\n" + message
    }

    private var placeholder: String {
        if replying { return "Reply to \(model.name(peer))" }
        if quote != nil { return "Reply" }
        return "Message \(model.name(peer))"
    }

    /// The picked photos, in the order they were picked.
    private func load(_ items: [PhotosPickerItem]) async {
        guard !items.isEmpty else { return }
        defer { photos = [] }
        var unreadable = 0
        for item in items {
            if let data = try? await item.loadTransferable(type: Data.self), let picked = await PendingAttachment.photo(data) {
                attach(picked)
            } else {
                unreadable += 1
            }
        }
        if unreadable > 0 {
            error = unreadable == 1 ? "Couldn't read one of those photos." : "Couldn't read \(unreadable) of those photos."
            failed += 1
        }
    }

    private func attachDropped(_ data: Data, name: String, type: UTType) async {
        attach(await PendingAttachment.dropped(data, name: name, type: type))
    }

    private func attach(_ picked: PendingAttachment) {
        guard picked.data.count <= AttachmentRef.maxBytes else {
            error = MeshError.attachmentTooLarge(bytes: picked.data.count).errorDescription
            failed += 1
            return
        }
        guard attachments.count < PendingAttachment.maxCount else {
            error = "Up to \(PendingAttachment.maxCount) attachments in one message."
            failed += 1
            return
        }
        error = nil
        attachments.append(picked)
    }

    /// The message goes into the thread at once and the field clears; the
    /// model delivers it, retrying through a relay blip.
    private func send() {
        let message = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard canSend else { return }
        if replying, let replyTo {
            Task { await model.answer(replyTo, text: message) }
        } else {
            // A reply linked by id (in_reply_to) carries just your words: the
            // daemon records them as the answer when it answers an ask (#734),
            // so a quoted prefix would land in the answer. The quote is only
            // spelled out when there is no id to link by.
            // Only an item the daemon knows (inb- or msg-) links; a transcript
            // turn's own id names nothing there, so its text is quoted instead.
            let link = quoteId.flatMap { $0.hasPrefix("inb-") || $0.hasPrefix("msg-") ? $0 : nil }
            let words = link == nil ? quote.map { Self.quoting($0, message) } ?? message : message
            model.send(words, to: peer, attachments: attachments, inReplyTo: link)
        }
        text = ""
        attachments = []
        error = nil
        sent += 1
        didSend()
    }
}

/// What goes with the message, above the text: a thumbnail per photo, a tile
/// per file, each with its own remove button, as Messages shows them.
private struct AttachmentStrip: View {
    let attachments: [PendingAttachment]
    let remove: (PendingAttachment) -> Void

    var body: some View {
        ScrollView(.horizontal) {
            HStack(spacing: Theme.Space.s) {
                ForEach(attachments) { attachment in
                    tile(attachment)
                        .overlay(alignment: .topTrailing) {
                            Button("Remove \(attachment.filename)", systemImage: "xmark.circle.fill") { remove(attachment) }
                                .labelStyle(.iconOnly)
                                .font(.body)
                                .symbolRenderingMode(.palette)
                                .foregroundStyle(Theme.Palette.onBubble, Theme.Palette.foreground.opacity(0.7))
                                .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                                .offset(x: Theme.Space.m, y: -Theme.Space.m)
                        }
                        .transition(.scale.combined(with: .opacity))
                }
            }
            .padding(.top, Theme.Space.m)
            .padding(.trailing, Theme.Space.m)
        }
        .scrollIndicators(.hidden)
        .animation(Theme.Motion.quick, value: attachments.map(\.id))
        .accessibilityElement(children: .contain)
        .accessibilityLabel(attachments.count == 1 ? "1 attachment" : "\(attachments.count) attachments")
        .accessibilityIdentifier("composer.attachment")
    }

    @ViewBuilder private func tile(_ attachment: PendingAttachment) -> some View {
        if let preview = attachment.preview {
            Image(uiImage: preview)
                .resizable()
                .scaledToFill()
                .frame(width: Theme.Size.thumbnail, height: Theme.Size.thumbnail)
                .clipShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
                .accessibilityLabel(attachment.filename)
        } else {
            VStack(spacing: Theme.Space.xxs) {
                Image(systemName: "doc").font(.title3)
                Text(attachment.filename).font(.caption2).lineLimit(1).truncationMode(.middle)
            }
            .foregroundStyle(Theme.Palette.muted)
            .padding(Theme.Space.xs)
            .frame(width: Theme.Size.thumbnail, height: Theme.Size.thumbnail)
            .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .accessibilityElement(children: .combine)
        }
    }
}

extension View {
    /// Photos and files dropped here join the next message (from Photos or
    /// Files, or another app beside this one on iPad), up to the message's
    /// limit; the area is outlined while something hovers over it.
    func attachmentDrop(into attachments: Binding<[PendingAttachment]>) -> some View {
        modifier(AttachmentDrop(attachments: attachments))
    }
}

private struct AttachmentDrop: ViewModifier {
    @Binding var attachments: [PendingAttachment]
    @State private var targeted = false

    func body(content: Content) -> some View {
        content
            .onDrop(of: [.image, .data], isTargeted: $targeted) { providers in
                Task {
                    for provider in providers.prefix(max(0, PendingAttachment.maxCount - attachments.count)) {
                        if let item = await PendingAttachment.load(provider), item.data.count <= AttachmentRef.maxBytes {
                            attachments.append(item)
                        }
                    }
                }
                return true
            }
            .overlay {
                if targeted {
                    RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous)
                        .strokeBorder(
                            Theme.Palette.accent, style: StrokeStyle(lineWidth: Theme.Stroke.focus, dash: [Theme.Space.s, Theme.Space.xs])
                        )
                        .padding(Theme.Space.s)
                        .allowsHitTesting(false)
                }
            }
    }
}
