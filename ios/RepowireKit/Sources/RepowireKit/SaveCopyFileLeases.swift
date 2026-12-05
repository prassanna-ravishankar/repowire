import Darwin
import Foundation

/// Temporary export bytes only. Authentication, current-reference checks and
/// actual OS dismissal/join permission belong to the SaveCopyLifecycle consumer.
// Immutable kernel capability: only deinit closes it, once. Both the actor and
// every returned lease retain it, so a live OS source survives actor release.
private final class SaveCopyRootLifetime: @unchecked Sendable, Hashable {
    let fd: Int32
    init(_ fd: Int32) { self.fd = fd }
    deinit { _ = Darwin.close(fd) }
    static func == (lhs: SaveCopyRootLifetime, rhs: SaveCopyRootLifetime) -> Bool { lhs === rhs }
    func hash(into hasher: inout Hasher) { hasher.combine(ObjectIdentifier(self)) }
}

public actor SaveCopyFileLeases {
    public struct Lease: Hashable, Sendable {
        public let requestID: UUID
        public let fileURL: URL
        fileprivate let owner: UUID
        fileprivate let token: UUID
        fileprivate let rootLifetime: SaveCopyRootLifetime
    }

    public enum Failure: Error, Equatable, Sendable {
        case unsafeRoot, rootBusy, invalidSize, filesystem, changedObject, foreignLease
        case cleanupRequired(Lease)
    }

    enum Checkpoint: Sendable {
        case createdDirectory, beforeFileProtection, afterFileProtection, beforeWrite, afterWrite, beforeTimestamp, afterTimestamp,
            afterClose, beforeUnlink, afterUnlink
    }
    private struct Identity: Equatable, Sendable {
        let device: dev_t
        let inode: ino_t
        init(_ value: stat) {
            device = value.st_dev
            inode = value.st_ino
        }
    }
    private struct Entry: Sendable {
        let directory: String
        let directoryID: Identity
        let filename: String
        var fileID: Identity?
    }
    private let root: URL
    private let rootLifetime: SaveCopyRootLifetime
    private var rootFD: Int32 { rootLifetime.fd }
    private let rootID: Identity
    private let owner = UUID()
    private let checkpoint: (@Sendable (Checkpoint) throws -> Void)?
    private var live: [UUID: Entry] = [:]

    /// Root must be an app-configured sandbox namespace, never a descriptor path.
    /// This bounded initialization performs filesystem work on its caller;
    /// construct it off MainActor. A second owner of the same root fails closed.
    public init(root: URL) throws {
        let opened = try Self.openRoot(root)
        self.root = root.standardizedFileURL
        rootLifetime = SaveCopyRootLifetime(opened.0)
        rootID = opened.1
        checkpoint = nil
    }

    init(root: URL, checkpoint: @escaping @Sendable (Checkpoint) throws -> Void) throws {
        let opened = try Self.openRoot(root)
        self.root = root.standardizedFileURL
        rootLifetime = SaveCopyRootLifetime(opened.0)
        rootID = opened.1
        self.checkpoint = checkpoint
    }

    /// Actor-isolated, no suspension between directory creation and publication.
    /// A return/throw joins all physical writes and owned failure cleanup.
    public func prepare(_ file: BoundAttachmentFile, requestID: UUID, now: Date = .now) throws -> Lease {
        try Task.checkCancellation()
        guard file.data.count <= AttachmentRef.maxBytes else { throw Failure.invalidSize }
        try checkRoot()
        let directory = UUID().uuidString.lowercased()
        guard mkdirat(rootFD, directory, 0o700) == 0 else { throw Failure.filesystem }
        var directoryStat = stat()
        guard fstatat(rootFD, directory, &directoryStat, AT_SYMLINK_NOFOLLOW) == 0, Self.directory(directoryStat) else {
            throw Failure.filesystem
        }
        let directoryID = Identity(directoryStat)
        let filename = Self.safeFilename(file.filename)
        let token = UUID()
        let url = root.appendingPathComponent(directory, isDirectory: true).appendingPathComponent(filename)
        let lease = Lease(requestID: requestID, fileURL: url, owner: owner, token: token, rootLifetime: rootLifetime)
        live[token] = Entry(directory: directory, directoryID: directoryID, filename: filename, fileID: nil)
        do {
            let dirFD = openat(rootFD, directory, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
            guard dirFD >= 0 else { throw Failure.filesystem }
            defer { _ = Darwin.close(dirFD) }
            var openedDirectory = stat()
            guard fstat(dirFD, &openedDirectory) == 0, Identity(openedDirectory) == directoryID else { throw Failure.changedObject }
            try checkpoint?(.createdDirectory)
            try checkRoot()
            try Self.checkDirectory(parent: rootFD, name: directory, expected: directoryID)
            try Self.protect(root.appendingPathComponent(directory, isDirectory: true))
            try checkRoot()
            try Self.checkDirectory(parent: rootFD, name: directory, expected: directoryID)
            let fileFD = openat(dirFD, filename, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600)
            guard fileFD >= 0 else { throw Failure.filesystem }
            // A descriptor is closed once only: close failure never causes a retry
            // on the integer, which could already refer to another file.
            var descriptorOpen = true
            defer { if descriptorOpen { _ = Darwin.close(fileFD) } }
            var fileStat = stat()
            guard fstat(fileFD, &fileStat) == 0, Self.regular(fileStat) else { throw Failure.filesystem }
            live[token]?.fileID = Identity(fileStat)
            try checkpoint?(.beforeFileProtection)
            try checkRoot()
            try Self.checkDirectory(parent: rootFD, name: directory, expected: directoryID)
            try Self.checkFile(parent: dirFD, name: filename, expected: Identity(fileStat))
            try Self.protect(url)
            try checkpoint?(.afterFileProtection)
            try checkRoot()
            try Self.checkDirectory(parent: rootFD, name: directory, expected: directoryID)
            try Self.checkFile(parent: dirFD, name: filename, expected: Identity(fileStat))
            try checkpoint?(.beforeWrite)
            try file.data.withUnsafeBytes { buffer in
                guard !buffer.isEmpty else { return }
                guard let address = buffer.baseAddress else { throw Failure.filesystem }
                var offset = 0
                while offset < buffer.count {
                    try Task.checkCancellation()
                    let count = Darwin.write(fileFD, address.advanced(by: offset), min(65_536, buffer.count - offset))
                    if count < 0 && errno == EINTR { continue }
                    guard count > 0 else { throw Failure.filesystem }
                    offset += count
                }
            }
            try checkpoint?(.beforeTimestamp)
            try checkRoot()
            try Self.checkDirectory(parent: rootFD, name: directory, expected: directoryID)
            try Self.checkFile(parent: dirFD, name: filename, expected: Identity(fileStat))
            // Public descriptor operations cannot redirect timestamp writes to a
            // substituted URL. Times are cleanup evidence, never authorization.
            try Self.timestamp(fileFD, now: now)
            try Self.timestamp(dirFD, now: now)
            try checkpoint?(.afterTimestamp)
            try checkRoot()
            try Self.checkDirectory(parent: rootFD, name: directory, expected: directoryID)
            try Self.checkFile(parent: dirFD, name: filename, expected: Identity(fileStat))
            guard fsync(fileFD) == 0 else { throw Failure.filesystem }
            descriptorOpen = false
            guard Darwin.close(fileFD) == 0 else { throw Failure.filesystem }
            try checkpoint?(.afterClose)
            try checkpoint?(.afterWrite)
            try Task.checkCancellation()
            try checkRoot()
            try Self.checkDirectory(parent: rootFD, name: directory, expected: directoryID)
            try Self.checkFile(parent: dirFD, name: filename, expected: Identity(fileStat))
            return lease
        } catch {
            do { try release(lease) } catch { throw Failure.cleanupRequired(lease) }
            throw error
        }
    }

    /// Caller may invoke only after its real joined-operation/exporter-dismissal
    /// gate. Cleanup failure leaves the capability live for an explicit retry.
    public func release(_ lease: Lease) throws {
        guard lease.owner == owner else { throw Failure.foreignLease }
        guard let entry = live[lease.token] else { return }
        guard
            lease.fileURL == root.appendingPathComponent(entry.directory).appendingPathComponent(entry.filename)
        else { throw Failure.foreignLease }
        try checkRoot()
        try Self.checkDirectory(parent: rootFD, name: entry.directory, expected: entry.directoryID)
        let dirFD = openat(rootFD, entry.directory, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard dirFD >= 0 else { throw Failure.filesystem }
        defer { _ = Darwin.close(dirFD) }
        let names = try Self.names(dirFD)
        guard names.isEmpty || names == [entry.filename] else { throw Failure.changedObject }
        if !names.isEmpty {
            guard let identity = entry.fileID else { throw Failure.changedObject }
            try checkpoint?(.beforeUnlink)
            try removeFile(dirFD: dirFD, name: entry.filename, expected: identity)
            try checkpoint?(.afterUnlink)
        }
        try removeDirectory(name: entry.directory, expected: entry.directoryID)
        live.removeValue(forKey: lease.token)
    }

    /// Lazy only, never a timer. All process-live leases are excluded regardless
    /// of age, including ready/presenting/withdrawing copies still owned by OS.
    public func removeExpired(now: Date = .now) throws {
        try checkRoot()
        let cutoff = now.addingTimeInterval(-600).timeIntervalSince1970
        let liveDirectories = Set(live.values.map(\.directory))
        for name in try Self.names(rootFD) {
            guard UUID(uuidString: name)?.uuidString.lowercased() == name, !liveDirectories.contains(name) else { continue }
            var value = stat()
            guard fstatat(rootFD, name, &value, AT_SYMLINK_NOFOLLOW) == 0,
                Self.directory(value), Double(value.st_mtimespec.tv_sec) < cutoff
            else { continue }
            let identity = Identity(value)
            let dirFD = openat(rootFD, name, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
            guard dirFD >= 0 else { continue }
            defer { _ = Darwin.close(dirFD) }
            var opened = stat()
            guard fstat(dirFD, &opened) == 0, Identity(opened) == identity else { continue }
            let names = try Self.names(dirFD)
            if names.count == 1 {
                var file = stat()
                guard fstatat(dirFD, names[0], &file, AT_SYMLINK_NOFOLLOW) == 0,
                    Self.regular(file), Double(file.st_mtimespec.tv_sec) < cutoff
                else { continue }
                try removeFile(dirFD: dirFD, name: names[0], expected: Identity(file))
            } else if !names.isEmpty {
                continue
            }
            try removeDirectory(name: name, expected: identity)
        }
    }

    private func checkRoot() throws {
        var current = stat()
        guard lstat(root.path, &current) == 0, Self.directory(current), Identity(current) == rootID else { throw Failure.unsafeRoot }
    }
    private static func openRoot(_ root: URL) throws -> (Int32, Identity) {
        guard root.isFileURL, root.host == nil || root.host == "" || root.host == "localhost", root.query == nil, root.fragment == nil,
            root.path.hasPrefix("/"), root.path != "/"
        else { throw Failure.unsafeRoot }
        let path = root.standardizedFileURL.path
        if mkdir(path, 0o700) != 0 && errno != EEXIST { throw Failure.unsafeRoot }
        var before = stat()
        guard lstat(path, &before) == 0, directory(before) else { throw Failure.unsafeRoot }
        let fd = open(path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard fd >= 0 else { throw Failure.unsafeRoot }
        var after = stat()
        guard fstat(fd, &after) == 0, Identity(before) == Identity(after), flock(fd, LOCK_EX | LOCK_NB) == 0 else {
            _ = Darwin.close(fd)
            throw Failure.rootBusy
        }
        do {
            try protect(root)
            var named = stat()
            guard lstat(path, &named) == 0, directory(named), Identity(named) == Identity(after) else { throw Failure.unsafeRoot }
        } catch {
            _ = Darwin.close(fd)
            throw error
        }
        return (fd, Identity(after))
    }
    private static func directory(_ value: stat) -> Bool {
        value.st_mode & S_IFMT == S_IFDIR && value.st_mode & 0o7777 == 0o700 && value.st_uid == geteuid()
    }
    private static func regular(_ value: stat) -> Bool {
        value.st_mode & S_IFMT == S_IFREG && value.st_mode & 0o7777 == 0o600 && value.st_uid == geteuid() && value.st_nlink == 1
    }
    private static func checkDirectory(parent: Int32, name: String, expected: Identity) throws {
        var value = stat()
        guard fstatat(parent, name, &value, AT_SYMLINK_NOFOLLOW) == 0, directory(value), Identity(value) == expected else {
            throw Failure.changedObject
        }
    }
    private static func checkFile(parent: Int32, name: String, expected: Identity) throws {
        var value = stat()
        guard fstatat(parent, name, &value, AT_SYMLINK_NOFOLLOW) == 0, regular(value), Identity(value) == expected else {
            throw Failure.changedObject
        }
    }
    private func removeFile(dirFD: Int32, name: String, expected: Identity) throws {
        try Self.checkFile(parent: dirFD, name: name, expected: expected)
        guard unlinkat(dirFD, name, 0) == 0 else { throw Failure.filesystem }
    }
    private func removeDirectory(name: String, expected: Identity) throws {
        try Self.checkDirectory(parent: rootFD, name: name, expected: expected)
        guard unlinkat(rootFD, name, AT_REMOVEDIR) == 0 else { throw Failure.filesystem }
    }
    private static func names(_ fd: Int32) throws -> [String] {
        // openat(".") gives an independent directory offset; dup would share it.
        let scanFD = openat(fd, ".", O_RDONLY | O_DIRECTORY | O_CLOEXEC)
        guard scanFD >= 0 else { throw Failure.filesystem }
        guard let stream = fdopendir(scanFD) else {
            _ = Darwin.close(scanFD)
            throw Failure.filesystem
        }
        defer { closedir(stream) }
        var result: [String] = []
        errno = 0
        while let entry = readdir(stream) {
            let name = withUnsafePointer(to: &entry.pointee.d_name) {
                $0.withMemoryRebound(to: CChar.self, capacity: Int(MAXNAMLEN) + 1) { String(cString: $0) }
            }
            if name != "." && name != ".." { result.append(name) }
            errno = 0
        }
        guard errno == 0 else { throw Failure.filesystem }
        return result.sorted()
    }
    private static func safeFilename(_ value: String) -> String {
        let cleaned = value.unicodeScalars.filter { !CharacterSet.controlCharacters.contains($0) && !"/\\:".unicodeScalars.contains($0) }
        var name = String(String.UnicodeScalarView(cleaned))
        while name.utf8.count > 128 { name.removeLast() }
        return name.isEmpty || name.allSatisfy({ $0 == "." || $0.isWhitespace }) ? "attachment.bin" : name
    }
    private static func timestamp(_ fd: Int32, now: Date) throws {
        let seconds = now.timeIntervalSince1970
        guard seconds.isFinite, seconds >= 0, seconds < Double(Int.max) else { throw Failure.filesystem }
        let value = timeval(tv_sec: Int(seconds), tv_usec: 0)
        let result = [value, value].withUnsafeBufferPointer { values in futimes(fd, values.baseAddress) }
        guard result == 0 else { throw Failure.filesystem }
    }

    private static func protect(_ url: URL) throws {
        #if os(iOS)
            try FileManager.default.setAttributes([.protectionKey: FileProtectionType.complete], ofItemAtPath: url.path)
        #endif
        var protected = url
        var values = URLResourceValues()
        values.isExcludedFromBackup = true
        try protected.setResourceValues(values)
    }
}
