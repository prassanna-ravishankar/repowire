import Foundation
import MetricKit
import os

/// Crash reports from MetricKit, so a crash on a phone reaches the Mac without
/// anyone sharing a log (Prass, build 18). iOS hands over the last crash's
/// diagnostics on the next launch; each report waits on disk until it has
/// gone to the orchestrator, as a notify with Apple's JSON attached.
final class CrashReports: NSObject, MXMetricManagerSubscriber {
    static let shared = CrashReports()

    /// Called on the main actor when a new report is on disk.
    var arrived: (() -> Void)?

    private static let log = Logger(subsystem: "io.repowire.app", category: "crash")

    nonisolated static var folder: URL {
        URL.applicationSupportDirectory.appending(path: "crash-reports", directoryHint: .isDirectory)
    }

    func start() {
        MXMetricManager.shared.add(self)
        // Delivered before this launch subscribed, or while it was not running.
        save(Self.crashes(in: MXMetricManager.shared.pastDiagnosticPayloads))
    }

    nonisolated func didReceive(_ payloads: [MXDiagnosticPayload]) {
        let reports = Self.crashes(in: payloads)
        Task { @MainActor in self.save(reports) }
    }

    /// Payloads that hold a crash, as a file name and Apple's JSON.
    private nonisolated static func crashes(in payloads: [MXDiagnosticPayload]) -> [(name: String, json: Data)] {
        payloads.filter { !($0.crashDiagnostics ?? []).isEmpty }.map {
            ("crash-\(Int($0.timeStampEnd.timeIntervalSince1970)).json", $0.jsonRepresentation())
        }
    }

    private func save(_ reports: [(name: String, json: Data)]) {
        var saved = false
        for (name, json) in reports {
            let url = Self.folder.appending(path: name)
            guard !FileManager.default.fileExists(atPath: url.path()) else { continue }
            do {
                try FileManager.default.createDirectory(at: Self.folder, withIntermediateDirectories: true)
                try json.write(to: url, options: .atomic)
                saved = true
            } catch {
                Self.log.error("crash report not saved: \(error.localizedDescription, privacy: .public)")
            }
        }
        if saved { arrived?() }
    }

    /// Reports not yet sent, oldest first.
    nonisolated static func pending() -> [URL] {
        let files = (try? FileManager.default.contentsOfDirectory(at: folder, includingPropertiesForKeys: nil)) ?? []
        return files.filter { $0.pathExtension == "json" }.sorted { $0.lastPathComponent < $1.lastPathComponent }
    }

    /// One line on what crashed, from the report itself: the build, the
    /// exception and signal, and Apple's termination reason when it has one.
    nonisolated static func summary(of report: Data) -> String {
        let json = (try? JSONSerialization.jsonObject(with: report)) as? [String: Any]
        let crash = (json?["crashDiagnostics"] as? [[String: Any]])?.first
        let meta = crash?["diagnosticMetaData"] as? [String: Any]
        let parts: [String?] = [
            (meta?["appBuildVersion"] as? String).map { "build \($0)" },
            (meta?["osVersion"] as? String),
            (meta?["exceptionType"] as? NSNumber).map { "exception \($0)" },
            (meta?["signal"] as? NSNumber).map { "signal \($0)" },
            (meta?["terminationReason"] as? String),
        ]
        return parts.compactMap(\.self).joined(separator: ", ")
    }
}
