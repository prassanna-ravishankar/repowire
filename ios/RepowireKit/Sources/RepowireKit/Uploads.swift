import Foundation

/// The files of one message, uploaded one at a time (the daemon's limit is
/// per file). A file already uploaded is never uploaded again: a retry sends
/// what it has and uploads only the rest (#896: a retry uploaded both photos
/// again and left the first upload unreferenced on the daemon).
public enum Uploads {
    /// One file did not upload: which, of how many, and why.
    public struct Failed: Error, CustomStringConvertible {
        public var number: Int
        public var count: Int
        public var cause: Error

        public var description: String {
            let why =
                switch cause {
                case let error as URLError where error.code == .timedOut: "timed out"
                case let error as MeshError: error.said ?? error.localizedDescription
                default: cause.localizedDescription
                }
            return "Attachment \(number) of \(count) didn't upload (\(why))"
        }
    }

    /// Each file's ref, in order, keyed by `key`. `done` names a file uploaded before;
    /// `starting` is told which one goes up next; `landed` keeps each ref
    /// the moment it lands, so a later failure loses none of them.
    nonisolated(nonsending) public static func refs<File, Key: Hashable>(
        _ files: [File], key: (File) -> Key, done: (Key) -> AttachmentRef?, starting: (_ number: Int, _ count: Int) -> Void,
        upload: nonisolated(nonsending) (File) async throws -> AttachmentRef, landed: (Key, AttachmentRef) -> Void
    ) async throws -> [AttachmentRef] {
        var refs: [AttachmentRef] = []
        for (index, file) in files.enumerated() {
            if let ref = done(key(file)) {
                refs.append(ref)
                continue
            }
            starting(index + 1, files.count)
            let ref: AttachmentRef
            do {
                ref = try await upload(file)
            } catch {
                throw Failed(number: index + 1, count: files.count, cause: error)
            }
            landed(key(file), ref)
            refs.append(ref)
        }
        return refs
    }
}
