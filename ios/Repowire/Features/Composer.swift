import PhotosUI
import RepowireKit
import SwiftUI
import UniformTypeIdentifiers

/// A file picked for the next message, held on the phone until it is sent.
struct PendingAttachment: Equatable {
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
        return PendingAttachment(data: jpeg, filename: "photo-\(stamp).jpg", contentType: "image/jpeg", preview: resized)
    }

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
    let didSend: () -> Void
    @State private var text = ""
    @State private var mode: SendMode = .ask
    @State private var attachment: PendingAttachment?
    @State private var sending = false
    @State private var error: String?
    @State private var sent = 0
    @State private var failed = 0
    @State private var pickingPhoto = false
    @State private var pickingFile = false
    @State private var photo: PhotosPickerItem?

    private var draftKey: String { "draft.\(peer.peerId)" }
    private var hasContent: Bool { !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || attachment != nil }
    private var canSend: Bool { hasContent && !sending && peer.status != .offline }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let error {
                Label(error, systemImage: "exclamationmark.circle")
                    .font(.footnote)
                    .foregroundStyle(Theme.Palette.danger)
                    .padding(.horizontal, Theme.Space.s)
                    .accessibilityIdentifier("composer.error")
            }
            // One card, as ChatGPT and Happy draw it: what you are sending on
            // top, the controls in a row beneath.
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                if let attachment { AttachmentChip(attachment: attachment) { self.attachment = nil } }
                MessageField(text: $text, focused: $focused, placeholder: placeholder) { data, name, type in
                    Task { await attachDropped(data, name: name, type: type) }
                }
                HStack(spacing: Theme.Space.s) {
                    Menu {
                        Button("Photo library", systemImage: "photo.on.rectangle") { pickingPhoto = true }
                        Button("Files", systemImage: "folder") { pickingFile = true }
                    } label: {
                        Image(systemName: "plus")
                            .font(.body.weight(.medium))
                            .frame(width: Theme.Size.roundButton, height: Theme.Size.roundButton)
                            .contentShape(.circle)
                    }
                    .accessibilityLabel("Attach")
                    .accessibilityIdentifier("composer.attach")

                    Menu {
                        Picker("Send as", selection: $mode) {
                            Label("Ask, expect a reply", systemImage: "arrow.up").tag(SendMode.ask)
                            Label("Notify, no reply needed", systemImage: "bell").tag(SendMode.notify)
                        }
                    } label: {
                        Label(mode == .ask ? "Ask" : "Notify", systemImage: mode == .ask ? "arrow.up.message" : "bell")
                            .font(.footnote.weight(.medium))
                            .foregroundStyle(Theme.Palette.foreground)
                            .padding(.horizontal, Theme.Space.m)
                            .frame(minHeight: Theme.Size.roundButton)
                            .background(.quaternary, in: .capsule)
                    }
                    .accessibilityLabel("Send as")
                    .accessibilityValue(mode == .ask ? "Ask, expect a reply" : "Notify, no reply needed")
                    .accessibilityIdentifier("composer.mode")

                    Spacer(minLength: 0)
                    sendButton
                }
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.top, Theme.Space.xs)
            .padding(.bottom, Theme.Space.s)
            .glassEffect(.regular.interactive(), in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .onAppear { text = UserDefaults.standard.string(forKey: draftKey) ?? "" }
        .onChange(of: text) { _, value in
            UserDefaults.standard.set(value, forKey: draftKey)
            error = nil
        }
        .photosPicker(isPresented: $pickingPhoto, selection: $photo, matching: .images)
        .onChange(of: photo) { _, item in Task { await load(item) } }
        .fileImporter(isPresented: $pickingFile, allowedContentTypes: [.item]) { result in
            Task {
                do {
                    attach(try await PendingAttachment.file(at: result.get()))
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
    }

    /// Accent when there is something to send, quiet grey when not; a spinner while sending.
    private var sendButton: some View {
        Button(action: send) {
            Group {
                if sending {
                    ProgressView().tint(Theme.Palette.onBubble)
                } else {
                    Image(systemName: mode == .ask ? "arrow.up" : "bell.fill")
                        .font(.body.weight(.bold))
                        .contentTransition(.symbolEffect(.replace))
                }
            }
            .foregroundStyle(canSend || sending ? Theme.Palette.onBubble : Theme.Palette.muted)
            .frame(width: Theme.Size.roundButton, height: Theme.Size.roundButton)
            .background(canSend || sending ? Theme.Palette.bubble : Theme.Palette.sunken, in: .circle)
            .animation(Theme.Motion.quick, value: canSend)
        }
        .buttonStyle(.plain)
        .disabled(!canSend)
        .accessibilityLabel(mode == .ask ? "Send ask" : "Send notification")
        .accessibilityIdentifier("composer.send")
    }

    private var placeholder: String {
        if peer.status == .offline { return "\(peer.label) is offline" }
        return mode == .ask ? "Ask \(peer.label)" : "Notify \(peer.label)"
    }

    private func load(_ item: PhotosPickerItem?) async {
        guard let item else { return }
        defer { photo = nil }
        guard let data = try? await item.loadTransferable(type: Data.self), let picked = await PendingAttachment.photo(data) else {
            error = "Couldn't read that photo."
            failed += 1
            return
        }
        attach(picked)
    }

    /// A pasted or dropped item: photos are resized like the library's, other
    /// files go as they are, within the daemon's limit.
    private func attachDropped(_ data: Data, name: String, type: UTType) async {
        if type.conforms(to: .image), let photo = await PendingAttachment.photo(data) {
            attach(photo)
        } else {
            attach(PendingAttachment(data: data, filename: name, contentType: type.preferredMIMEType ?? "application/octet-stream"))
        }
    }

    private func attach(_ picked: PendingAttachment) {
        guard picked.data.count <= AttachmentRef.maxBytes else {
            error = MeshError.attachmentTooLarge(bytes: picked.data.count).errorDescription
            failed += 1
            return
        }
        error = nil
        attachment = picked
    }

    private func send() {
        let message = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard canSend else { return }
        sending = true
        error = nil
        Task {
            defer { sending = false }
            do {
                try await model.send(message, to: peer, mode: mode, attachment: attachment)
                text = ""
                attachment = nil
                sent += 1
                didSend()
            } catch {
                // The draft and the attachment stay; nothing is retried automatically.
                self.error = error.localizedDescription
                failed += 1
            }
        }
    }
}

/// The picked file above the field, with a way to take it back out.
private struct AttachmentChip: View {
    let attachment: PendingAttachment
    let remove: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            if let preview = attachment.preview {
                Image(uiImage: preview)
                    .resizable()
                    .scaledToFill()
                    .frame(width: Theme.Size.thumbnail, height: Theme.Size.thumbnail)
                    .clipShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
            } else {
                Image(systemName: "doc")
                    .font(.title2)
                    .foregroundStyle(Theme.Palette.muted)
                    .frame(width: Theme.Size.thumbnail, height: Theme.Size.thumbnail)
                    .background(Theme.Palette.sunken, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(attachment.filename).font(.footnote.weight(.medium)).lineLimit(1).truncationMode(.middle)
                Text(Int64(attachment.data.count), format: .byteCount(style: .file)).font(.caption2).foregroundStyle(Theme.Palette.muted)
            }
            Spacer(minLength: 0)
            Button("Remove attachment", systemImage: "xmark.circle.fill", action: remove)
                .labelStyle(.iconOnly)
                .foregroundStyle(Theme.Palette.muted)
                .frame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
        }
        .padding(.top, Theme.Space.s)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("composer.attachment")
    }
}
