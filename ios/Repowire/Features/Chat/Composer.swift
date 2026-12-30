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

    /// Photos leave the library as PhotoUpload makes them: JPEG, 2048 pixels on
    /// the long edge at most, upright, without EXIF. Decoding and resizing run
    /// off the main thread.
    @concurrent
    nonisolated static func photo(_ data: Data) async -> PendingAttachment? {
        guard let (jpeg, image) = PhotoUpload.jpeg(data) else { return nil }
        let resized = UIImage(cgImage: image)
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

/// The bar under the thread: attach on the left, a growing field with send
/// inside it, floating on glass. What you send replies to the message chosen
/// (or the agent's open question) until you dismiss it.
struct Composer: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var typeSize
    @Environment(\.verticalSizeClass) private var verticalSize
    /// The conversation the message goes to.
    let key: String
    @Binding var focused: Bool
    @Binding var attachments: [PendingAttachment]
    /// The message this one answers or replies to.
    var replyTo: ConversationItem?
    var dismissReply: () -> Void = {}
    let didSend: () -> Void
    @State private var error: String?
    @State private var sent = 0
    @State private var failed = 0
    @State private var pickingPhoto = false
    @State private var pickingFile = false
    @State private var photos: [PhotosPickerItem] = []
    /// Bumps on every edit, so the field redraws from the stored draft.
    @State private var edits = 0

    /// Each conversation keeps its own draft, across launches.
    private var textBinding: Binding<String> {
        let owner = key
        return Binding(
            get: {
                _ = edits
                return UserDefaults.standard.string(forKey: "draft.\(owner)") ?? ""
            },
            set: { value in
                UserDefaults.standard.set(value, forKey: "draft.\(owner)")
                error = nil
                edits += 1
            })
    }

    /// Send and Attach grow with the text (#936), up to the first
    /// accessibility size on a phone on its side: past it, at about 100 pt,
    /// they'd set the bar's height and push it under the tab bar (#1203).
    /// The field keeps the text size; the size class alone sets the cap.
    private var controlSizes: PartialRangeThrough<DynamicTypeSize> {
        ...(verticalSize == .compact ? DynamicTypeSize.accessibility1 : .accessibility5)
    }

    private var text: String { textBinding.wrappedValue }
    private var canSend: Bool { !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !attachments.isEmpty }
    private var peer: Peer? { model.peer(id: key) }
    /// An agent on a machine that can't take files gets text only: the
    /// daemon would refuse them, so Attach isn't offered.
    private var textOnly: Bool { !model.takesAttachments(key: key) }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let error {
                Label(error, systemImage: "exclamationmark.circle")
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.danger)
                    .padding(.horizontal, Theme.Space.s)
                    .accessibilityIdentifier("composer.error")
            }
            if let replyTo { replyChip(replyTo) }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                if !attachments.isEmpty {
                    AttachmentStrip(attachments: attachments) { removed in
                        attachments.removeAll { $0.id == removed.id }
                    }
                }
                HStack(alignment: .bottom, spacing: Theme.Space.s) {
                    if !textOnly {
                        Menu {
                            Button("Photo library", systemImage: "photo.on.rectangle") { pickingPhoto = true }
                            Button("Files", systemImage: "folder") { pickingFile = true }
                        } label: {
                            RoundGlyph(systemName: "plus", style: .title3, weight: .regular)
                                .foregroundStyle(Theme.Palette.foreground)
                                .contentShape(.circle)
                        }
                        .accessibilityLabel("Attach")
                        .accessibilityIdentifier("composer.attach")
                        .dynamicTypeSize(controlSizes)
                    }

                    MessageField(text: textBinding, focused: $focused, label: label, placeholder: placeholder) { data, name, type in
                        Task { await attachDropped(data, name: name, type: type) }
                    }
                    sendButton
                        .dynamicTypeSize(controlSizes)
                }
            }
            .padding(.horizontal, Theme.Space.xs)
            .padding(.vertical, Theme.Space.xxs)
            .glassEffect(.regular.interactive(), in: .rect(cornerRadius: Theme.Radius.pill, style: .continuous))
            if let peer, peer.status == .offline {
                ExactText("Waits until \(model.name(peer)) is back")
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.muted)
                    .padding(.horizontal, Theme.Space.m)
                    .accessibilityIdentifier("composer.waits")
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.bottom, Theme.Space.s)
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
        // Haptics only for your own acts: a light tap on send.
        .sensoryFeedback(.impact(weight: .light), trigger: sent)
        .sensoryFeedback(.error, trigger: failed)
        .sensoryFeedback(.error, trigger: model.failedSends)
    }

    /// "Replying to …": the message you answer, one tap to send a new one instead.
    private func replyChip(_ item: ConversationItem) -> some View {
        HStack(spacing: Theme.Space.s) {
            Image(systemName: item.isOpenAsk ? "questionmark.bubble" : "arrowshape.turn.up.left")
                .foregroundStyle(Theme.Palette.accent)
            Text(MarkdownBlocks.plainLine(item.text ?? item.excerpt))
                .foregroundStyle(Theme.Palette.muted)
                .lineLimit(1)
            Spacer(minLength: Theme.Space.xs)
            Button("Send a new message instead", systemImage: "xmark", action: dismissReply)
                .labelStyle(.iconOnly)
                .fontWeight(.semibold)
                .foregroundStyle(Theme.Palette.muted)
                .frame(width: Theme.Size.tapTarget, height: Theme.Size.roundButton)
                .contentShape(.rect)
                .accessibilityIdentifier("composer.reply.dismiss")
        }
        .font(.footnote)
        .padding(.leading, Theme.Space.m)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("composer.replyTo")
        #if DEBUG
            .onAppear { SpeechAudit.note("Reply chip shown") }
        #endif
    }

    private var sendButton: some View {
        Button(action: send) {
            RoundGlyph(systemName: "arrow.up", style: .body, weight: .bold)
                .foregroundStyle(canSend ? Theme.Palette.onBubble : Theme.Palette.muted)
                .background(canSend ? Theme.Palette.bubble : Theme.Palette.sunken, in: .circle)
                .animation(Theme.Motion.quick, value: canSend)
        }
        .buttonStyle(.plain)
        .disabled(!canSend)
        .accessibilityLabel(replyTo != nil ? "Send reply" : "Send")
        .accessibilityIdentifier("composer.send")
    }

    private var label: String {
        if replyTo?.isOpenAsk == true { return "Answer \(model.name(key: key))" }
        if replyTo != nil { return "Reply" }
        return "Message \(model.name(key: key))"
    }

    /// The label, shown whole. At accessibility sizes the field holds a few
    /// characters a line, so it drops the agent's name, which the header
    /// already shows: "Message" takes two lines where "Message Orchestrator"
    /// took four (#1180).
    private var placeholder: String {
        guard typeSize.isAccessibilitySize else { return label }
        if replyTo?.isOpenAsk == true { return "Answer" }
        if replyTo != nil { return "Reply" }
        return "Message"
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
        // A pasted or dropped file, where Attach isn't offered.
        guard !textOnly else {
            error = "Messages to another machine carry text only."
            failed += 1
            return
        }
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

    /// The message shows in the thread at once and the field clears; the
    /// model delivers it, riding through a relay blip. A reply links by id:
    /// to an open ask, the daemon records it as the answer (#734).
    private func send() {
        guard canSend else { return }
        let message = text.trimmingCharacters(in: .whitespacesAndNewlines)
        model.send(message, to: key, attachments: attachments, inReplyTo: replyTo?.id)
        textBinding.wrappedValue = ""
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
                            Button("Remove", systemImage: "xmark.circle.fill") { remove(attachment) }
                                .labelStyle(.iconOnly)
                                .accessibilityLabel("Remove \(attachment.filename)")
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
                ExactText(attachment.filename).font(.caption2).lineLimit(1).truncationMode(.middle)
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

/// A composer control's glyph in its round control, the circle growing with
/// the glyph's text style from the 36 pt token: a fixed circle let a scaled
/// glyph outgrow it at the accessibility sizes (#936).
private struct RoundGlyph: View {
    let systemName: String
    let style: Font.TextStyle
    let weight: Font.Weight
    @ScaledMetric private var side: CGFloat

    init(systemName: String, style: Font.TextStyle, weight: Font.Weight) {
        self.systemName = systemName
        self.style = style
        self.weight = weight
        _side = ScaledMetric(wrappedValue: Theme.Size.roundButton, relativeTo: style)
    }

    var body: some View {
        Image(systemName: systemName)
            .font(.system(style, weight: weight))
            .frame(width: side, height: side)
    }
}
