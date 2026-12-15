import Foundation

/// A deterministic in-memory mesh for previews, UI tests, and design review.
/// Answering a question or sending a message mutates it like a real daemon would.
public enum JobDetailFixture: String, Sendable {
    case report, latestMissing, historyMissing, reportRetry
}

public enum AgentsHomeFixture: String, Sendable {
    case pages, jobsUnavailable, statusPresentation
}

public enum RecallFixture: String, Sendable {
    case available, degraded, degradedEmpty, unavailable, offline, missing, sessionChanged
}

public enum FilesMetadataFixture: String, Sendable { case complete, limited, unsupported }

public actor FixtureMesh: MeshService {
    private var peerList: [Peer]
    private var log: [MeshEvent]
    private var transcripts: [String: [TranscriptTurn]]
    private var jobList: [Job]
    private var recurringList: [RecurringJob]
    private var recordedRuns: [RecordedJobRun]
    private var inboxItems: [InboxItem]
    /// The human's own sends, as the Direct view projects them.
    private var humanItems: [ConversationItem] = []
    /// `trickle`: the orchestrator posts a few notes on the test's cue
    /// (`cue()`), for checking how the thread follows new messages. On a cue,
    /// not a clock: started on the first read, the notes were all in before a
    /// slow runner had scrolled up to watch them arrive (#1352).
    private let trickle: Bool
    /// The daemon has `mail`: your sends read sent, then read; `-noMail` is one before it.
    private let mail: Bool
    private var trickling = false
    /// `seamWork`: the backend's tool-call turn is the first of the newest
    /// rows a thread draws whole (ThreadStack), and reading its plan call
    /// lands one more turn, pushing it into the lazy rows under the sheet.
    private let seamWork: Bool
    private var seamMoved = false
    /// Each stream and the machine it follows (nil: home).
    private var continuations: [UUID: (machine: String?, continuation: AsyncThrowingStream<MeshEvent, Error>.Continuation)] = [:]
    private var sequence = 0
    /// The second machine's agents (rfcs/machines.md); home's are `peerList`.
    private var remotePeers: [Peer] = [FixtureMesh.remote()]
    /// Each idempotency key's first result, as the daemon keeps them.
    private var posted: [String: ConversationSent] = [:]
    public private(set) var registeredDevices: [String] = []
    /// False: a relay without the machine registry, listing bare daemons with
    /// no home, its rows naming their host in `machine` (rfcs/machines.md).
    private let filesMetadataFixture: FilesMetadataFixture?
    private let recallFixture: RecallFixture?
    private let registry: Bool
    /// True: both machines carry `remote_attachments` (#1134); false: a
    /// version before it, which home refuses files for.
    private let remoteAttachments: Bool
    /// A send to the build box comes back accepted but uncertain (#1431).
    private let uncertainAcross: Bool
    /// True: /conversation as a daemon before v0.22.0, excerpts only.
    private let excerptOnly: Bool
    private let jobDetailFixture: JobDetailFixture?
    private let agentsHomeFixture: AgentsHomeFixture?
    /// Every read answers 401, as a relay does to a rotated key.
    private let keyRejected: Bool
    private var detailTemplateReads = 0
    private var detailStatusReads = 0
    private var detailReportReads = 0

    public init(
        keyRejected: Bool = false, now: Date = .now, registry: Bool = true, nameless: Bool = false, excerptOnly: Bool = false,
        rowSamples: Bool = false,
        compactRecipients: Bool = false, jobDetailFixture: JobDetailFixture? = nil, agentsHomeFixture: AgentsHomeFixture? = nil,
        filesMetadataFixture: FilesMetadataFixture? = nil, recallFixture: RecallFixture? = nil, trickle: Bool = false,
        oldAsk: Bool = false, buriedAsk: Bool = false, longNewest: Bool = false, longWork: Bool = false, seamWork: Bool = false,
        mail: Bool = true, manyAgents: Bool = false, remoteAttachments: Bool = false, uncertainAcross: Bool = false
    ) {
        self.remoteAttachments = remoteAttachments
        self.uncertainAcross = uncertainAcross
        self.keyRejected = keyRejected
        self.seamWork = seamWork
        self.trickle = trickle
        self.mail = mail
        self.filesMetadataFixture = filesMetadataFixture
        self.recallFixture = recallFixture
        self.jobDetailFixture = jobDetailFixture
        self.agentsHomeFixture = agentsHomeFixture
        self.registry = registry
        self.excerptOnly = excerptOnly
        let stamp = { (minutesAgo: Double) in FixtureMesh.iso(now.addingTimeInterval(-minutesAgo * 60)) }
        var orchestrator = FixtureMesh.peer(
            "p-orch", "orchestrator", .busy, "repowire", "Coordinating the iOS redesign and the relay fix rollout", backend: "claude-code",
            model: "opus", turn: "working")
        orchestrator.role = "orchestrator"
        peerList = [
            orchestrator,
            FixtureMesh.peer(
                "p-backend", "backend", .busy, "repowire", "Migrating the session store to SQLite", backend: "claude-code", model: "opus",
                turn: "working"),
            FixtureMesh.peer("p-web", "web", .online, "repowire", "Dashboard empty states", backend: "codex", model: "gpt-5", turn: "idle"),
            FixtureMesh.peer(
                "p-docs", "docs", .online, "repowire", "Relay push setup guide", backend: "claude-code", model: "sonnet",
                turn: "awaiting_input"),
            FixtureMesh.peer(
                "p-infra", "infra", .online, "platform", "Terraform for the relay deploy", backend: "opencode", model: nil, turn: "idle"),
            FixtureMesh.peer("p-review", "reviewer", .offline, "repowire", nil, backend: "claude-code", model: "opus", turn: nil),
        ]
        // A big mesh, for measuring the agent list: 60 more agents over three
        // circles, with long hosts and descriptions.
        if manyAgents {
            let circles = ["repowire", "platform", "research"]
            let states: [(Peer.Status, String?)] = [(.busy, "working"), (.online, "idle"), (.online, "awaiting_input"), (.offline, nil)]
            peerList += (0..<60).map { index in
                let (status, turn) = states[index % states.count]
                var peer = FixtureMesh.peer(
                    "p-many-\(index)", "worker-\(index)", status, circles[index % circles.count],
                    "Internationalization pass \(index) over session_bindings and relay.repowire.io routing",
                    backend: index % 2 == 0 ? "claude-code" : "codex", model: nil, turn: turn)
                peer.machine = "build-host-\(index % 4).internal.example.com"
                return peer
            }
        }
        log = [
            MeshEvent(
                id: "e1", type: "notification", timestamp: stamp(42), from: "infra", to: "dashboard",
                text: "Relay staging is up. Health check passes on all three regions."),
            MeshEvent(
                id: "e2", type: "ask", timestamp: stamp(9), from: "docs", to: "human",
                text: "Which relay host should the push guide use in examples?", correlationId: "ask-docs-1",
                question: AskQuestion(
                    kind: "choice", prompt: "Which relay host should the push guide use in examples?",
                    options: [
                        QuestionOption(id: "hosted", title: "repowire.io"),
                        QuestionOption(id: "self", title: "relay.example.com"),
                    ], blocking: false, scope: "mesh_ask")),
            MeshEvent(
                id: "e3", type: "ask", timestamp: stamp(2), from: "backend", to: "human",
                text: "Run `go test -race ./...` and delete the stale state.db fixtures?", correlationId: "ask-backend-1",
                question: AskQuestion(
                    kind: "choice", prompt: "Bash: go test -race ./... && rm testdata/*.db",
                    options: [
                        QuestionOption(id: "allow", title: "Allow once"),
                        QuestionOption(id: "allow_session", title: "Allow Bash for this session"),
                    ], blocking: true, scope: "tool_permission")),
        ]
        turns = [
            "inb-3": AgentTurn(sessionId: "s-backend", turnId: "t5", startedAt: stamp(3), tools: 1, subagents: 1),
            "inb-4": AgentTurn(
                sessionId: "s-orchestrator", turnId: "t9", startedAt: stamp(4), endedAt: stamp(1), tools: 3, subagents: 1,
                result: AgentTurn.Result(
                    changes: .init(added: 120, removed: 34, files: 5), tests: .init(command: "go test -race ./...", passed: true),
                    pr: "https://github.com/example/repowire/pull/1072")),
        ]
        inboxItems = [
            InboxItem(
                id: "inb-1", kind: "notify", from: "infra", text: "Relay staging is up. Health check passes on all three regions.",
                createdAt: stamp(42), fromPeerId: "p-infra"),
            InboxItem(
                id: "inb-2", kind: "ask", from: "docs", text: "Which relay host should the push guide use in examples?",
                createdAt: stamp(9), correlationId: "ask-docs-1", answerable: true, fromPeerId: "p-docs"),
            // A plain ask: no options, so it takes a typed reply.
            InboxItem(
                id: "inb-6", kind: "ask", from: "infra", text: "Can I tear down the old staging relay tonight?",
                createdAt: stamp(30), correlationId: "ask-infra-1", answerable: true, fromPeerId: "p-infra"),
            InboxItem(
                id: "inb-3", kind: "ask", from: "backend", text: "Run `go test -race ./...` and delete the stale state.db fixtures?",
                createdAt: stamp(2), correlationId: "ask-backend-1", answerable: true, fromPeerId: "p-backend"),
            // Answered from another surface: the daemon keeps the reply text,
            // and the agent's transcript holds the framed ack (build 18 drew both).
            {
                var item = InboxItem(
                    id: "inb-5", kind: "ask", from: "web", text: "Ship the empty state copy as written?",
                    createdAt: stamp(48), correlationId: "ask-web-1", read: true, replied: true, fromPeerId: "p-web")
                item.replyText = "Yes, ship it."
                item.repliedAt = stamp(47)
                return item
            }(),
            InboxItem(
                id: "inb-4", kind: "answer", from: "orchestrator",
                text: "Slice 2 is the conversation view; the iOS agent is building it now. Build 4 follows when it lands.",
                createdAt: stamp(1), correlationId: "ask-dash-1", fromPeerId: "p-orch"),
        ]
        // The structured questions behind the two asks, as the daemon's inbox carries them.
        let questions = log.filter { $0.question != nil }
        for index in inboxItems.indices {
            let cid = inboxItems[index].correlationId
            if let event = questions.first(where: { $0.correlationId == cid }) { inboxItems[index].question = event.question }
        }
        // A working history with the orchestrator, long enough to scroll.
        let history: [(Bool, String)] = [
            (true, "Morning. What's the plan for the relay fix?"),
            (false, "Backend has the migration; I'll stage the relay fix behind it and run the soak overnight."),
            (true, "Keep the soak to one region first."),
            (false, "Done: eu-west only. Health checks are green after 40 minutes."),
            (true, "Good. Roll it to the other two."),
            (false, "Rolling. us-east is green; ap-south is draining connections now."),
            (true, "Any errors on the drain?"),
            (false, "Two reconnect storms, both under 3 s. Within budget; no user-visible drops."),
            (true, "Ship the notes when ap-south settles."),
            (false, "Notes are drafted. Docs is waiting on one question from you before the push guide goes out."),
            (true, "I'll answer it now."),
            (false, "Thanks. Web has the empty states up for review; I'll ping you when it's ready."),
        ]
        for (offset, line) in history.enumerated() {
            let at = stamp(Double(200 - offset * 12))
            if line.0 {
                humanItems.append(
                    Self.humanItem(id: "inb-h-hist-\(offset)", to: "p-orch", name: "orchestrator", text: line.1, at: at, state: "answered"))
            } else {
                inboxItems.append(
                    InboxItem(
                        id: "inb-o-hist-\(offset)", kind: "notify", from: "orchestrator", text: line.1, createdAt: at, read: true,
                        fromPeerId: "p-orch"))
            }
        }
        // Mail to infra, for the tour: one it has read, then one still sent,
        // under its question that closes with Done.
        humanItems += [
            Self.humanItem(
                id: "inb-h-infra-read", to: "p-infra", name: "infra", text: "Keep staging up until the docs ship.", at: stamp(36),
                state: "read"),
            Self.humanItem(
                id: "inb-h-infra-sent", to: "p-infra", name: "infra", text: "Docs ship tomorrow morning.", at: stamp(28), state: "sent"),
        ]
        transcripts = [
            "orchestrator": [
                FixtureMesh.turn(
                    "orchestrator", 1, "user", "@telegram → @orchestrator: Can you get the iPhone app onto TestFlight today?", stamp(70),
                    from: .human("telegram", "Can you get the iPhone app onto TestFlight today?")),
                FixtureMesh.turn(
                    "orchestrator", 2, "assistant",
                    "On it. Signing goes to the iOS agent; I'll keep you posted here and on Telegram.", stamp(69),
                    tools: [.init(name: "ask", input: "ios")]),
                FixtureMesh.turn(
                    "orchestrator", 3, "user",
                    "Another Claude session sent a message:\n@human → @orchestrator: [repowire recall]\n- memory/feedback_versioning.md: patch for fixes, minor for features\n- memory/feedback_wait_for_ci_before_merge.md: never merge before CI is green\n[/repowire recall]",
                    stamp(40), from: .recall),
                FixtureMesh.turn(
                    "orchestrator", 4, "user",
                    "Another Claude session sent a message:\n<peer-message from=\"@ios\" to=\"@orchestrator\" type=\"notify\" message-id=\"msg-7\">\nBuild 3 is processed and live for internal testing.\n</peer-message>",
                    stamp(25), from: .peer("ios", "Build 3 is processed and live for internal testing.", id: "msg-7")),
                FixtureMesh.turn(
                    "orchestrator", 5, "assistant",
                    "Build 3 is live for internal testing. Told Prass; the relay fix ships with the next daemon switch.",
                    stamp(24), tools: [.init(name: "notify_peer", input: "telegram")]),
                FixtureMesh.turn(
                    "orchestrator", 6, "user", "@dashboard → @orchestrator: What's left before the redesign ships?", stamp(3),
                    from: .human("dashboard", "What's left before the redesign ships?")),
            ],
            "backend": [
                FixtureMesh.turn(
                    "backend", 1, "user", "Move session bindings off the JSON file and into the SQLite store. Keep the legacy import.",
                    stamp(30)),
                FixtureMesh.turn(
                    "backend", 2, "assistant",
                    "Plan:\n1. Add a `session_bindings` table behind schema version 15.\n2. Import the JSON file once, then mark it imported.\n3. Route reads through the store.\n\nStarting with the migration in [migrate.go](file:///Users/demo/repowire/daemon-go/state/migrate.go#L40), as [the schema notes](https://repowire.dev/docs/state) say for `state.db`.",
                    stamp(29), tools: [.init(name: "Read", input: "state/migrate.go")]),
                FixtureMesh.turn("backend", 3, "user", "Sounds right. Keep the import idempotent.", stamp(12)),
                FixtureMesh.turn(
                    "backend", 4, "assistant",
                    "Done with the migration and the import. Running the race tests next; I need approval to clear old fixtures.", stamp(2),
                    tools: [
                        // Seven calls: the first folds under "1 earlier call".
                        .init(
                            id: "tc-plan", name: "Read", input: #"{"file_path":"state/schema.sql"}"#, status: .done,
                            startedAt: stamp(11), endedAt: stamp(11)),
                        .init(
                            id: "tc-edit", name: "Edit", input: #"{"file_path":"state/session_bindings.go"}"#, status: .done,
                            startedAt: stamp(10), endedAt: stamp(10)),
                        .init(
                            id: "tc-test", name: "Bash", input: #"{"command":"go test ./state/"}"#, status: .failed,
                            startedAt: stamp(9), endedAt: stamp(8), error: "FAIL state 0.412s: TestImportTwice"),
                        .init(
                            id: "tc-fix", name: "Edit", input: #"{"file_path":"state/import.go"}"#, status: .done, startedAt: stamp(7),
                            endedAt: stamp(7)),
                        // MCP tools, shown as the tool and its server: one as an
                        // older daemon sends it (Claude's name alone), one split
                        // by the daemon.
                        .init(
                            id: "tc-docs", name: "mcp__context7__query-docs", input: #"{"query":"SQLite migration down steps"}"#,
                            status: .done, startedAt: stamp(7), endedAt: stamp(6)),
                        .init(
                            id: "tc-notify", name: "mcp__repowire__notify_peer", server: "repowire", tool: "notify_peer",
                            input: #"{"peer_name":"orchestrator"}"#, status: .done, startedAt: stamp(6), endedAt: stamp(6)),
                        .init(
                            id: "tc-review", name: "Agent", input: #"{"description":"Review the migration"}"#, status: .done,
                            startedAt: stamp(6), endedAt: stamp(3),
                            subagent: .init(
                                id: "sa-review", type: "code-reviewer", description: "Review the migration", status: .done,
                                startedAt: stamp(6), endedAt: stamp(3),
                                text: "The import is idempotent. One nit: the down migration drops the index before the table.",
                                toolCalls: [
                                    .init(
                                        id: "tc-r1", name: "Read", input: #"{"file_path":"state/migrate.go"}"#, status: .done,
                                        startedAt: stamp(6), endedAt: stamp(6)),
                                    .init(
                                        id: "tc-r2", name: "Grep", input: #"{"pattern":"session_bindings"}"#, status: .done,
                                        startedAt: stamp(5), endedAt: stamp(5)),
                                ])),
                    ]),
                // A turn still being written: calls and no words yet.
                FixtureMesh.turn(
                    "backend", 5, "assistant", "", stamp(1),
                    tools: [
                        .init(
                            id: "tc-race", name: "Agent", input: #"{"description":"Run the race tests"}"#, status: .running,
                            startedAt: stamp(1),
                            subagent: .init(
                                id: "sa-race", type: "general-purpose", description: "Run the race tests", status: .running,
                                startedAt: stamp(1), text: "Building the state package with -race.",
                                toolCalls: [
                                    .init(
                                        id: "tc-race-1", name: "Bash", input: #"{"command":"go vet ./state/"}"#, status: .done,
                                        startedAt: stamp(1), endedAt: stamp(1)),
                                    .init(
                                        id: "tc-race-2", name: "Bash", input: #"{"command":"go test -race ./state/"}"#,
                                        status: .running, startedAt: stamp(1)),
                                ]))
                    ]),
            ],
            "web": [
                FixtureMesh.turn("web", 1, "user", "The peer roster looks broken when nothing is connected.", stamp(55)),
                FixtureMesh.turn(
                    "web", 3, "user",
                    "Another Claude session sent a message:\n<peer-message from=\"@human\" to=\"@web\" type=\"notify\" message-id=\"msg-9\">\n[ack #ask-web-1 from @human] Yes, ship it.\n</peer-message>",
                    stamp(47), from: .peer("human", "[ack #ask-web-1 from @human] Yes, ship it.", id: "msg-9")),
                FixtureMesh.turn(
                    "web", 2, "assistant",
                    "Added an empty state with the `repowire up` command and a link to the quickstart. Screenshots are in the PR.",
                    stamp(50)),
            ],
        ]
        jobList = [
            Job(
                jobId: "job-1", title: "Nightly dependency audit", kind: "scheduled", state: "running", phase: "Scanning go.mod",
                assignedPeerId: "p-infra", updatedAt: stamp(4)),
            Job(
                jobId: "job-2", title: "Regenerate API reference", kind: "work", state: "queued", assignedPeerId: "p-docs",
                updatedAt: stamp(15)),
            Job(
                jobId: "job-3", title: "Flaky test triage", kind: "work", state: "completed",
                resultSummary: "Fixed a race in the demotion test.", assignedPeerId: "p-backend", updatedAt: stamp(180)),
        ]
        recurringList = [
            RecurringJob(
                calendarId: "cal-audit", title: "Dependency audit", state: "active", cron: "0 9 * * *",
                nextDueAt: stamp(-60), lastOccurrenceWorkId: "job-1"),
            RecurringJob(
                calendarId: "cal-first", title: "Weekly changelog", state: "active", cron: "0 9 * * 1",
                nextDueAt: stamp(-120)),
        ]
        jobList[0].sourceKind = "calendar"
        jobList[0].sourceId = "cal-audit"
        jobList.append(
            Job(
                jobId: "job-previous", title: "Earlier dependency audit", kind: "scheduled", state: "awaiting_input",
                sourceKind: "calendar", sourceId: "cal-audit", assignedPeerId: "p-infra", updatedAt: stamp(30)))
        recordedRuns = (0..<14).map { index in
            let job = Job(
                workId: "history-audit-\(index)", title: "Dependency audit", kind: "scheduled",
                state: index == 2 ? "failed" : "completed",
                resultSummary: index == 2
                    ? "The dependency registry was unavailable." : "Checked dependencies; no new advisories recorded.",
                sourceKind: "calendar", sourceId: "cal-audit", createdAt: stamp(Double(1440 * (index + 1))),
                updatedAt: stamp(Double(1440 * (index + 1))))
            return RecordedJobRun(
                job: job, scheduledDueAt: index == 13 ? nil : job.createdAt,
                timestampBasis: index == 13 ? "unknown" : "scheduled")
        }
        // A reply longer than the daemon's excerpt: the Conversation tab shows
        // it cut, with Show all (build 24's "a flag …").
        inboxItems.append(
            InboxItem(
                id: "inb-long", kind: "notify", from: "orchestrator",
                text: """
                    Status on the redesign rollout. The relay fix is merged and deployed; staging has been green for an hour. \
                    The iOS build is with internal testers and the web dashboard picked up the same wording. Two things wait on you. \
                    First, the push guide needs a host for its examples; docs asked in your inbox. Second, backend wants approval to \
                    clear old fixtures before the race tests, which is behind a flag in the CI config. Once both are settled I will \
                    tag the release, post the notes, and switch the hosted daemon. Nothing else is blocked.
                    """,
                createdAt: stamp(20), read: true, fromPeerId: "p-orch"))
        if oldAsk {
            // An open ask older than the newest page: sixty notes came after it.
            var ask = InboxItem(
                id: "inb-old-ask", kind: "ask", from: "orchestrator", text: "Can I rotate the relay key tonight?",
                createdAt: stamp(900), correlationId: "ask-orch-old", answerable: true, fromPeerId: "p-orch")
            ask.question = AskQuestion(
                kind: "choice", prompt: "Can I rotate the relay key tonight?",
                options: [QuestionOption(id: "yes", title: "Yes"), QuestionOption(id: "later", title: "Wait a day")], blocking: false,
                scope: "mesh_ask")
            inboxItems.append(ask)
            for index in 1...60 {
                inboxItems.append(
                    InboxItem(
                        id: "inb-old-note-\(index)", kind: "notify", from: "orchestrator", text: "Routine note \(index).",
                        createdAt: stamp(Double(800 - index * 10)), read: true, fromPeerId: "p-orch"))
            }
        }
        if buriedAsk {
            // An open question in the loaded page, scrolled off by a dozen
            // notes after it: the open pill's jump.
            inboxItems.append(
                InboxItem(
                    id: "inb-buried-ask", kind: "ask", from: "orchestrator", text: "Should the release notes name the relay fix?",
                    createdAt: stamp(19), correlationId: "ask-orch-buried", answerable: true, fromPeerId: "p-orch"))
            for index in 1...12 {
                inboxItems.append(
                    InboxItem(
                        id: "inb-buried-note-\(index)", kind: "notify", from: "orchestrator",
                        text: "Release step \(index) of 12 is done, and the next one is under way.",
                        createdAt: stamp(Double(19) - Double(index) / 2), read: true, fromPeerId: "p-orch"))
            }
        }
        if longNewest {
            // The thread's newest message is a long reply: with excerptOnly
            // it is cut, and Show all grows it at the end (#845).
            inboxItems.append(
                InboxItem(
                    id: "inb-long-newest", kind: "notify", from: "orchestrator",
                    text: (1...12).map { "Rollout note \($0): the step passed its checks and the next one has started." }
                        .joined(separator: " ") + " That is the whole rollout.",
                    createdAt: stamp(0.2), read: true, fromPeerId: "p-orch"))
        }
        if nameless {
            // A record home holds no name for (daemon #829): its naming items
            // aged out. Only remote{} says who: an agent on spare-box.
            var item = InboxItem(
                id: "inb-nameless", kind: "notify", from: "", text: "Nightly benchmark finished: no regressions.", createdAt: stamp(30),
                fromPeerId: "remote:spare-box:p-old")
            item.fromRemote = RemoteRef(machine: "spare-box", peerId: "p-old", address: "p-old@spare-box")
            inboxItems.append(item)
        }
        if jobDetailFixture == .report || jobDetailFixture == .reportRetry {
            recurringList[0].lastOccurrenceWorkId = recordedRuns[0].id
            recordedRuns[0].job.resultSummary = """
                **Recorded output:** the fixture verification completed.

                Literal receipt reference: notif-delivery-fixture-0123456789abcdef. Recorded work: history-audit-0.

                This is deliberately longer recorded Markdown, so the preview does not replace or rewrite the full agent report.

                Final fixture paragraph: all recorded detail remains available.
                """
            recurringList[0].execution = JobExecution(
                prompt: JobPrompt(body: "Fixture instructions: inspect recorded output only; do not send messages."))
        }
        if jobDetailFixture == .latestMissing {
            recurringList[0].lastOccurrenceWorkId = "removed-fixture-work"
            jobList.removeAll { $0.calendarId == "cal-audit" }
            recordedRuns.removeAll { $0.job.calendarId == "cal-audit" }
        }
        if agentsHomeFixture == .pages {
            recurringList.append(RecurringJob(calendarId: "cal-cancelled", title: "Earlier cancelled schedule", state: "cancelled"))
            recurringList.append(
                RecurringJob(calendarId: "cal-later", title: "Later page schedule", state: "active", nextDueAt: stamp(-90)))
            jobList.append(
                Job(
                    workId: "cancelled-parent-active", title: "Work still running after schedule cancellation", state: "running",
                    sourceKind: "calendar", sourceId: "cal-cancelled", updatedAt: stamp(1)))
            for index in 0..<3 {
                jobList.append(
                    Job(
                        workId: "failed-fire-\(index)", title: "Earlier failed occurrence", state: "unavailable", sourceKind: "calendar",
                        sourceId: "cal-cancelled", updatedAt: stamp(Double(index + 5))))
            }
        }
        if agentsHomeFixture == .statusPresentation {
            recurringList = [
                RecurringJob(
                    calendarId: "cal-audit", title: "Zebra recent", state: "active", lastOccurrenceWorkId: "job-1",
                    lastMaterializedAt: "2026-12-05T11:00:00Z"),
                RecurringJob(
                    calendarId: "cal-tie-a", title: "Beta offset", state: "active", lastOccurrenceWorkId: "status-old-a",
                    lastMaterializedAt: "2026-12-05T12:00:00+02:00"),
                RecurringJob(
                    calendarId: "cal-tie-z", title: "Alpha UTC", state: "active", lastOccurrenceWorkId: "status-old-z",
                    lastMaterializedAt: "2026-12-05T10:00:00Z"),
                RecurringJob(calendarId: "cal-unknown", title: "Gamma unknown", state: "active"),
            ]
            jobList = [
                Job(
                    workId: "job-1", title: "Zebra recent", state: "running", sourceKind: "calendar", sourceId: "cal-audit",
                    assignedPeerId: "p-orch"),
                Job(workId: "status-unknown", title: "Unknown execution", sourceKind: "calendar", sourceId: "cal-unknown"),
                Job(workId: "status-old-a", title: "Beta offset", state: "completed", sourceKind: "calendar", sourceId: "cal-tie-a"),
                Job(workId: "status-old-z", title: "Alpha UTC", state: "failed", sourceKind: "calendar", sourceId: "cal-tie-z"),
            ]
        }
        if rowSamples {
            // The same identities, ordering and questions with longer friendly
            // labels, for checking real list rows at accessibility text sizes.
            for index in peerList.indices {
                switch peerList[index].name {
                case "orchestrator": peerList[index].label = "Orchestrator release and delivery coordination"
                case "backend": peerList[index].label = "Backend storage migration and recovery"
                case "web":
                    // An offline event can retain the last working turn state.
                    peerList[index].status = .offline
                    peerList[index].turnState = "working"
                    peerList[index].lastSeen = stamp(10)
                case "reviewer":
                    peerList[index].label = "Reviewer compatibility and regression verification"
                    peerList[index].lastSeen = stamp(19)
                default: break
                }
            }
            remotePeers[0].remoteLabel = "GPU performance and compatibility verification on build-box"
        }
        if recallFixture != nil {
            if let index = peerList.firstIndex(where: { $0.peerId == "p-orch" }) { peerList[index].label = "Recall agent" }
            remotePeers[0].remoteLabel = "Recall agent"
        }
        if compactRecipients {
            let label = "Release coordination and compatibility verification"
            if let index = peerList.firstIndex(where: { $0.peerId == "p-orch" }) { peerList[index].label = label }
            remotePeers[0].remoteLabel = label
            var question = InboxItem(
                id: "inb-compact-question", kind: "ask", from: "gpu-runner", text: "Which compatibility report should I read?",
                createdAt: stamp(0), correlationId: "ask-compact-question", answerable: true, fromPeerId: "remote:build-box:p-gpu")
            question.fromRemote = RemoteRef(machine: "build-box", peerId: "p-gpu", address: "p-gpu@build-box")
            var note = InboxItem(
                id: "inb-compact-quote", kind: "notify", from: "gpu-runner", text: "The compatibility report is ready.",
                createdAt: stamp(1), read: true, fromPeerId: "remote:build-box:p-gpu")
            note.fromRemote = question.fromRemote
            inboxItems += [question, note]
        }
        // A long-running agent: 130 earlier turns, more than one timeline page.
        if longWork || seamWork {
            let earlier = (0..<130).map { index in
                FixtureMesh.turn(
                    "backend", 100 + index, index % 2 == 0 ? "user" : "assistant", "Earlier step \(index)", stamp(400 - Double(index)))
            }
            transcripts["backend"] = earlier + (transcripts["backend"] ?? [])
        }
        if seamWork {
            // After it, its newest turn and these: the rest of the drawn rows.
            transcripts["backend", default: []] += (0..<ThreadTail.drawn - 2).map { index in
                FixtureMesh.turn("backend", 300 + index, "assistant", "Later step \(index)", stamp(0.9 - Double(index) / 100))
            }
        }

    }

    public func validate() async throws {}
    public func peers() async throws -> [Peer] {
        if keyRejected { throw MeshError.unauthorized }
        // Without the registry each row still names its host.
        guard !registry else { return peerList }
        return peerList.map { peer in
            var row = peer
            row.machine = "desk.local"
            return row
        }
    }

    public func events(since: String?, machine: String?) async throws -> [MeshEvent] {
        guard machine == nil || machine == "studio" else { return [] }
        return try await events(since: since)
    }

    public func events(since: String?) async throws -> [MeshEvent] {
        if keyRejected { throw MeshError.unauthorized }
        guard let since, let index = log.firstIndex(where: { $0.id == since }) else { return log }
        return Array(log[(index + 1)...])
    }

    public nonisolated func eventStream(since: String?) -> AsyncThrowingStream<MeshEvent, Error> {
        eventStream(since: since, machine: nil)
    }

    /// Home's log, or another machine's live events (its chat), which home's
    /// stream never carries.
    public nonisolated func eventStream(since: String?, machine: String?) -> AsyncThrowingStream<MeshEvent, Error> {
        let machine = machine == "studio" ? nil : machine
        return AsyncThrowingStream { continuation in
            if keyRejected { return continuation.finish(throwing: MeshError.unauthorized) }
            let id = UUID()
            Task { await self.subscribe(id, machine, continuation) }
            continuation.onTermination = { _ in Task { await self.unsubscribe(id) } }
        }
    }

    public func peerTimeline(peerId: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage {
        try recallPage(peerId: peerId, query: nil, sessionId: sessionId, machine: machine)
    }

    public func searchPeerTimeline(peerId: String, query: String, sessionId: String?, machine: RecallMachine) async throws -> PeerRecallPage
    {
        try recallPage(peerId: peerId, query: query, sessionId: sessionId, machine: machine)
    }

    private func recallPage(peerId: String, query: String?, sessionId: String?, machine: RecallMachine) throws -> PeerRecallPage {
        guard let mode = recallFixture else { throw RecallFailure.unavailable }
        if mode == .offline { throw MeshError.machineOffline(machine.header ?? "studio") }
        if mode == .missing { throw MeshError.server(status: 404, message: "Peer not found") }
        let owner = machine.header ?? "studio"
        let runtime = mode == .sessionChanged && query != nil ? "replaced-session" : "recall-session"
        let binding = mode == .sessionChanged && query != nil ? "replaced-binding" : "recall-binding"
        let limited = mode == .degraded || mode == .degradedEmpty || mode == .unavailable
        func item(_ index: Int) -> RecallItem {
            RecallItem(
                id: "history:recall-session:turn-\(index)", kind: "turn", source: "history",
                timestamp: "2026-12-01T12:00:00Z", sessionId: "recall-session", turnId: "turn-\(index)",
                role: index % 2 == 0 ? "assistant" : "user",
                text: "Recall \(index) on \(owner): compatibility café / 修正 & regression. "
                    + (index == 0 ? String(repeating: "Retained full matching context. ", count: 40) : "Neighbor text."),
                toolCalls: nil, eventIds: [], provenance: index % 2 == 0 ? nil : .typed)
        }
        let recent = mode == .unavailable ? [] : (1...100).map(item)
        let candidates = [item(0), item(50)]
        let results =
            mode == .degradedEmpty || mode == .unavailable
            ? []
            : candidates.filter {
                $0.text.localizedCaseInsensitiveContains(query ?? "")
            }.map { RecallMatch(item: $0, match: .init(snippet: String($0.text.prefix(100)))) }
        return PeerRecallPage(
            peerId: peerId, query: query, historyStatus: limited ? "unavailable" : "available", historyBackend: "codex",
            historyMessage: limited ? "Local history is unavailable; only retained live data can be searched." : "History loaded.",
            repowireSessionId: binding, runtimeSessionId: runtime, sessionId: sessionId,
            bindingStatus: "active", degraded: limited, degradationMessage: limited ? "Local history is unavailable." : "",
            items: query == nil ? recent : nil, results: query == nil ? nil : results)
    }

    public func transcript(peerId: String, limit: Int, before: String?) async throws -> TranscriptPage {
        let name = (peerList + remotePeers).first { $0.peerId == peerId }?.name ?? peerId
        return TranscriptPage(turns: Array((transcripts[name] ?? []).suffix(limit)), nextBefore: nil, repowireSessionId: nil)
    }

    public func messages(to peerId: String, limit: Int) async throws -> [PeerMessage] { [] }

    public func messageBody(id: String, peerId: String) async throws -> String { "" }

    public func itemBody(id: String) async throws -> String? { inboxItems.first { $0.id == id }?.text }

    public func trace(correlationId: String) async throws -> [String] {
        log.contains { $0.type == "ack" && $0.correlationId == correlationId } ? ["delivered", "acked", "closed"] : ["delivered"]
    }

    public func thread(correlationId: String) async throws -> AskThread {
        let answered = log.contains { $0.type == "ack" && $0.correlationId == correlationId }
        return AskThread(state: "delivered", open: !answered, holderTurns: answered ? 1 : 0)
    }

    public func nudge(correlationId: String) async throws {}

    public func share(peerName: String) async throws -> MeshShare {
        MeshShare(
            id: "sh_fixture", url: URL(string: "https://repowire.io/s/sh_fixture") ?? URL(filePath: "/"), peerName: peerName,
            expiresAt: Date.now.addingTimeInterval(30 * 24 * 3600))
    }

    public func revokeShare(id: String) async throws {}

    public func upload(_ data: Data, filename: String, contentType: String) async throws -> AttachmentRef {
        guard data.count <= AttachmentRef.maxBytes else { throw MeshError.attachmentTooLarge(bytes: data.count) }
        return AttachmentRef(
            id: nextID(), path: "~/.repowire/attachments/\(filename)", filename: filename, size: data.count, contentType: contentType)
    }

    private func send(
        _ text: String, to peerId: String, mode: SendMode, attachments: [AttachmentRef], inReplyTo: String? = nil
    ) async throws -> SendResult {
        guard let peer = peerList.first(where: { $0.peerId == peerId }) else {
            throw MeshError.server(status: 404, message: "Unknown peer")
        }
        let cid = mode == .ask ? "ask-\(nextID())" : nil
        // A reply to one of its open asks answers it (daemon #734).
        if let inReplyTo, let asked = inboxItems.first(where: { $0.id == inReplyTo && $0.needsReply }),
            let answered = asked.correlationId
        {
            settle(correlationId: answered, text: text)
            return SendResult(correlationId: answered, answered: "answered")
        }
        humanItems.append(
            Self.humanItem(
                id: "inb-h-\(nextID())", to: peer.peerId, name: peer.name, text: text, at: FixtureMesh.iso(.now),
                state: peer.status == .offline ? "queued" : mail ? "sent" : "open", correlationId: cid, inReplyTo: inReplyTo))
        append(MeshEvent(id: nextID(), type: "conversation_item", timestamp: FixtureMesh.iso(.now)))
        var turns = transcripts[peer.name] ?? []
        // The daemon's envelope for a human sender (formatInboundMessage).
        // The daemon's record of who wrote it and what it replies to (#691, #717).
        var from = Provenance.human(RelayAPI.senderName, text, kind: mode.rawValue)
        from.inReplyTo = inReplyTo
        turns.append(
            FixtureMesh.turn(
                peer.name, turns.count + 1, "user", "@\(RelayAPI.senderName) → @\(peer.name): \(text)", FixtureMesh.iso(.now),
                from: from))
        transcripts[peer.name] = turns
        append(
            MeshEvent(
                id: nextID(), type: mode == .ask ? "query" : "notification", timestamp: FixtureMesh.iso(.now), from: RelayAPI.senderName,
                to: peer.name, text: text, correlationId: cid))
        if mail, peer.status != .offline, let sent = humanItems.last?.id {
            Task { await self.readLater(sent) }
        }
        if let cid, peer.status != .offline {
            Task { await self.answerLater(cid, from: peer) }
        }
        return SendResult(correlationId: cid)
    }

    /// The daemon's front door: a send is a tracked ask; a forward hands on
    /// an open ask you hold (`delegated`) or quotes anything else (`sent`).
    public func postConversation(_ post: ConversationPost) async throws -> ConversationSent {
        if var first = posted[post.idempotencyKey] {
            first.duplicate = true
            return first
        }
        let to = post.to ?? peerList.first(where: \.isOrchestrator)?.peerId ?? ""
        // As home does: a remote: id is a record key, never an address.
        if to.hasPrefix("remote:") { throw MeshError.server(status: 404, message: "no peer \(to)") }
        var result: ConversationSent
        if post.forward == nil, let remote = remotePeer(to) {
            // As home refuses files for a version before them, before uploading.
            guard post.attachments.isEmpty || remoteAttachments else {
                throw MeshError.server(status: 422, message: "build-box runs a version that cannot receive attachments")
            }
            result = sendAcross(post.text, to: remote)
        } else if let forward = post.forward {
            let remote = remotePeer(to)
            guard let item = inboxItems.first(where: { $0.id == forward }), remote != nil || peerList.contains(where: { $0.peerId == to })
            else {
                throw MeshError.server(status: 404, message: "no item \(forward) to forward")
            }
            let shownAs = remote.map { "remote:build-box:\($0.peerId)" } ?? to
            if item.needsReply, remote != nil || item.fromRemote != nil {
                // Across machines an open ask is copied, and stays yours.
                result = ConversationSent(peer: shownAs, forwarded: "sent", keptAsk: item.correlationId, correlationId: "ask-\(nextID())")
            } else if item.needsReply {
                markReplied(item.id)
                result = ConversationSent(id: item.id, peer: item.fromPeerId, forwarded: "delegated", correlationId: item.correlationId)
            } else {
                let note = post.text.isEmpty ? "" : "\(post.text)\n\n"
                let quoted = "\(note)Forwarded from @\(item.from):\n> \(item.text)"
                if let remote {
                    result = sendAcross(quoted, to: remote)
                    result.forwarded = "sent"
                } else {
                    let sent = try await send(quoted, to: to, mode: .ask, attachments: [], inReplyTo: nil)
                    result = ConversationSent(peer: to, forwarded: "sent", correlationId: sent.correlationId)
                }
            }
        } else {
            let sent = try await send(post.text, to: to, mode: .ask, attachments: post.attachments, inReplyTo: post.inReplyTo)
            result = ConversationSent(peer: to, answered: sent.answered, correlationId: sent.correlationId)
        }
        posted[post.idempotencyKey] = result
        return result
    }

    /// `peer_id@build-box`, the only way home addresses an agent there.
    private func remotePeer(_ to: String) -> Peer? {
        let parts = to.split(separator: "@", maxSplits: 1).map(String.init)
        guard parts.count == 2, parts[1] == "build-box" else { return nil }
        return remotePeers.first { $0.peerId == parts[0] }
    }

    /// A send to an agent on the build box, as home relays it (daemon #804):
    /// home records it under `remote:build-box:<peer_id>`, and the agent's
    /// chat is on the build box's stream alone. With mail (daemon #1135) it
    /// is a notify that opens nothing: the agent's reply comes to home's
    /// inbox under the same remote id, threaded under the send, which stays
    /// sent (read receipts don't cross). Before mail it was an ask, answered.
    /// Later the agent says more, on its own machine.
    private func sendAcross(_ text: String, to peer: Peer) -> ConversationSent {
        let cid = mail ? nil : "ask-\(nextID())"
        let remoteId = "remote:build-box:\(peer.peerId)"
        let ref = RemoteRef(machine: "build-box", peerId: peer.peerId, address: "\(peer.peerId)@build-box")
        let mode: SendMode = mail ? .notify : .ask
        chat(peer, "user", "@\(RelayAPI.senderName) → @\(peer.name): \(text)", from: .human(RelayAPI.senderName, text, kind: mode.rawValue))
        var query = MeshEvent(
            id: nextID(), type: mail ? "notification" : "query", timestamp: FixtureMesh.iso(.now), from: RelayAPI.senderName, to: peer.name,
            text: text, correlationId: cid)
        query.toPeerId = remoteId
        query.toRemote = ref
        append(query)
        // Home's record of the send, filed under the remote id.
        let itemId = "inb-h-\(nextID())"
        humanItems.append(
            Self.humanItem(
                id: itemId, to: remoteId, name: peer.name, text: text, at: FixtureMesh.iso(.now), state: mail ? "sent" : "open",
                correlationId: cid, inReplyTo: nil))
        append(MeshEvent(id: nextID(), type: "conversation_item", timestamp: FixtureMesh.iso(.now)))
        Task {
            if let cid {
                await self.answerLater(cid, from: peer, as: (remoteId, ref))
            } else {
                await self.replyLater(to: itemId, from: peer, as: (remoteId, ref))
            }
            try? await Task.sleep(for: .milliseconds(1500))
            self.chat(peer, "assistant", "Benchmarks done: relay p50 is 41 ms.")
        }
        // As home words it when the agent's connection ended unconfirmed,
        // on the send's record first, then in the answer (#1435).
        let warning = uncertainAcross ? "delivery to \(peer.name) is uncertain; do not resend" : nil
        if let warning, let index = humanItems.firstIndex(where: { $0.id == itemId }) {
            humanItems[index].delivery = "uncertain"
            humanItems[index].deliveryWarning = warning
        }
        return ConversationSent(id: itemId, peer: remoteId, correlationId: cid, warning: warning)
    }

    /// A turn in a build-box agent's transcript, and its `chat_turn` on that
    /// machine's stream only.
    private func chat(_ peer: Peer, _ role: String, _ text: String, from: Provenance? = nil, index: Int? = nil) {
        var turns = transcripts[peer.name] ?? []
        turns.append(FixtureMesh.turn(peer.name, index ?? turns.count + 1, role, text, FixtureMesh.iso(.now), from: from))
        transcripts[peer.name] = turns
        var event = MeshEvent(id: nextID(), type: "chat_turn", timestamp: FixtureMesh.iso(.now), from: peer.name, text: text)
        event.peerId = peer.peerId
        // On its machine's stream: the second machine's, or home's.
        append(event, on: remotePeers.contains { $0.peerId == peer.peerId } ? "build-box" : nil)
    }

    /// The agent takes your send a moment later: it reads read (mail).
    private func readLater(_ id: String) async {
        try? await Task.sleep(for: .milliseconds(600))
        for index in humanItems.indices where humanItems[index].id == id && humanItems[index].state == "sent" {
            humanItems[index].state = "read"
        }
        append(MeshEvent(id: nextID(), type: "conversation_item", timestamp: FixtureMesh.iso(.now)))
    }

    /// An online peer acks a fixture ask with a reply a moment later, the way a
    /// real agent's `ack(cid, message)` lands in the human's inbox.
    private func answerLater(_ cid: String, from peer: Peer, as remote: (id: String, ref: RemoteRef)? = nil) async {
        try? await Task.sleep(for: .milliseconds(1200))
        var item = InboxItem(
            id: nextID(), kind: "answer", from: peer.name, text: "Got it. Looking now; I'll report back here.",
            createdAt: FixtureMesh.iso(.now), correlationId: cid, fromPeerId: remote?.id ?? peer.peerId)
        item.fromRemote = remote?.ref
        inboxItems.append(item)
        // Mail stays read once its agent has it; before mail, the send waited for this reply.
        for index in humanItems.indices where humanItems[index].correlationId == cid && !mail { humanItems[index].state = "answered" }
        append(MeshEvent(id: nextID(), type: "ack", timestamp: FixtureMesh.iso(.now), from: peer.name, correlationId: cid))
        append(MeshEvent(id: nextID(), type: "inbox_item", timestamp: FixtureMesh.iso(.now)))
    }

    /// An agent on the build box replies to your mail a moment later: a note
    /// home, threaded under your send (daemon #1135).
    private func replyLater(to sent: String, from peer: Peer, as remote: (id: String, ref: RemoteRef)) async {
        try? await Task.sleep(for: .milliseconds(1200))
        var item = InboxItem(
            id: nextID(), kind: "notify", from: peer.name, text: "Got it. Looking now; I'll report back here.",
            createdAt: FixtureMesh.iso(.now), fromPeerId: remote.id)
        item.fromRemote = remote.ref
        item.inReplyTo = sent
        inboxItems.append(item)
        append(MeshEvent(id: nextID(), type: "inbox_item", timestamp: FixtureMesh.iso(.now)))
    }

    public func answer(correlationId: String, optionId: String?, outcome: String?, text: String?) async throws {
        // The daemon keeps the answer's words: the option's title, as chosen.
        let asked = inboxItems.first { $0.correlationId == correlationId }
        // As the daemon does: /answer is for a question with a schema; a plain
        // ask is closed by a reply or an ack.
        if let asked, asked.question == nil {
            throw MeshError.server(status: 422, message: "Ask \(correlationId) is not a structured question; use /ack.")
        }
        // The human's "for this session" leaves a grant, as the daemon does.
        if optionId == "allow_session", let peer = asked?.fromPeerId {
            grants[peer, default: []].append(
                ApprovalGrant(
                    id: "grant-\(nextID())", peerId: peer, sessionId: "s-\(peer)", tool: "Bash", grantedAt: FixtureMesh.iso(.now),
                    grantedVia: "ios"))
        }
        let title = asked?.question?.options.flatMap { $0.first { $0.id == optionId }?.title }
        settle(correlationId: correlationId, text: text ?? title ?? optionId ?? outcome)
    }

    public func inbox() async throws -> [InboxItem] { inboxItems.reversed() }

    /// Session grants by peer id, from the human's "for this session".
    private var grants: [String: [ApprovalGrant]] = [:]

    public func approvalGrants(peerId: String, machine: String?) async throws -> [ApprovalGrant] { grants[peerId] ?? [] }

    public func revokeApprovalGrant(peerId: String, grantId: String, machine: String?) async throws {
        guard grants[peerId]?.contains(where: { $0.id == grantId }) == true else {
            throw MeshError.server(status: 404, message: "no such grant")
        }
        grants[peerId]?.removeAll { $0.id == grantId }
    }

    /// Backend has edited this session; the others haven't, or have no history.
    public func sessionChanges(machine: String?) async throws -> [String: SessionChanges] {
        machine == nil ? ["p-backend": SessionChanges(sessionId: "s-backend", added: 120, removed: 34, files: 5)] : [:]
    }

    /// The contract's shapes (gateway 2a), projected from the fixture inbox:
    /// each item lives in its sender's conversation.
    /// The agent turns the daemon reads from transcripts (#1013), on the
    /// last item an agent sent in each: Backend's approval in a turn still
    /// running (its timeline's t5, one call that started a subagent); the
    /// orchestrator's newest message in a finished one, with no transcript
    /// here, so opening it falls back to the newest work.
    private var turns: [String: AgentTurn] = [:]

    public func conversation(
        peer: String, zoom: Zoom, types: [ActivityType], cursor: ConversationCursor, limit: Int
    ) async throws -> ConversationPage {
        if keyRejected { throw MeshError.unauthorized }
        if let filesMetadataFixture, zoom == .direct {
            return try filesMetadataPage(mode: filesMetadataFixture, peer: peer, zoom: zoom)
        }
        let human = Party(peerId: "p-human", name: "human", role: "human")
        let items: [ConversationItem] = inboxItems.compactMap { item -> ConversationItem? in
            guard let peerId = item.fromPeerId, peer == ConversationSummary.everyAgent || peer == peerId else { return nil }
            let state: String? =
                switch item.askState {
                case .open: "open"
                case .answered: "answered"
                case .withdrawn: "withdrawn"
                case .expired: "expired"
                case .lost: "lost"
                case .closed: "closed"
                case nil: nil
                }
            var from = Party(peerId: peerId, name: item.from, role: "agent")
            from.remote = item.fromRemote
            var projected = ConversationItem(
                id: item.id, source: "inbox", kind: item.kind == "ask" ? .ask : .message, peer: peerId, peerName: item.from,
                from: from, to: human, excerpt: Self.excerpt(item.text), createdAt: item.createdAt,
                unread: !item.read, state: state, correlationId: item.correlationId, threadId: item.correlationId,
                questionKind: item.question.map { $0.kind },
                options: item.question?.options.map { $0.map { ItemOption(id: $0.id, title: $0.title) } },
                answer: item.replyText.map { ItemAnswer(text: $0) })
            projected.questionScope = item.question?.scope
            projected.remote = item.fromRemote
            projected.turn = turns[item.id]
            // The full body up to 8 KB, as the daemon sends it from v0.22.0.
            if !excerptOnly {
                projected.text = String(item.text.prefix(8192))
                projected.textCut = item.text.count > 8192
            }
            return projected
        }
        let mine = humanItems.filter { peer == ConversationSummary.everyAgent || $0.peer == peer }
        let all = (items + mine).sorted { $0.createdAt < $1.createdAt }
        // Pages the way the daemon does: newest `limit`, `older` to go back.
        let end: Int
        switch cursor {
        case .before(let id): end = all.firstIndex { $0.id == id } ?? all.count
        // The page ending at the item (the daemon centres it; either holds it).
        case .around(let id): end = (all.firstIndex { $0.id == id } ?? all.count - 1) + 1
        default: end = all.count
        }
        let start = max(0, end - limit)
        return ConversationPage(
            peer: peer, zoom: zoom, items: Array(all[start..<end]), older: start > 0 ? all[start].id : nil, openAsks: openAsks())
    }

    private func filesMetadataPage(mode: FilesMetadataFixture, peer: String, zoom: Zoom) throws -> ConversationPage {
        let item: [String: Any] = [
            "id": "files-source-original", "source": "inbox", "kind": "message", "type": "message", "peer": "p-orch",
            "peer_name": "orchestrator", "from": ["peer_id": "p-orch", "name": "orchestrator", "role": "agent"],
            "excerpt": "Files fixture original source message.", "text": "Files fixture original source message.",
            "created_at": "2026-12-05T12:00:00Z",
            "attachment_evidence": [
                "status": mode == .limited ? "limited" : "complete", "omitted_count": mode == .limited ? 1 : 0,
                "references": [
                    [
                        "slot": 0, "attachment_id": "files-fixture-reference", "filename": "release-notes.txt",
                        "content_type": "text/plain", "size": 2048, "metadata_limited": false,
                        "storage_origin": ["state": "unknown"],
                    ]
                ],
            ],
        ]
        var wire: [String: Any] = ["peer": peer, "zoom": zoom.rawValue, "items": [item]]
        if mode != .unsupported {
            wire["attachment_projection"] = [
                "version": 1, "scope": "loaded_direct_items", "status": mode == .limited ? "limited" : "complete",
            ]
        }
        return try RelayAPI.decoder.decode(ConversationPageWire.self, from: JSONSerialization.data(withJSONObject: wire)).page
    }

    public func conversations() async throws -> ConversationList {
        if keyRejected { throw MeshError.unauthorized }
        let asks = openAsks()
        let unread = inboxItems.filter { !$0.read }
        var rows = [
            ConversationSummary(
                peer: ConversationSummary.everyAgent, displayName: "Every agent", unreadCount: unread.count, openAsksCount: asks.count)
        ]
        for peer in peerList where peer.status != .offline {
            rows.append(
                ConversationSummary(
                    peer: peer.peerId, displayName: peer.name, role: peer.role, online: true,
                    unreadCount: unread.filter { $0.fromPeerId == peer.peerId }.count,
                    openAsksCount: asks.filter { $0.peer == peer.peerId }.count))
        }
        // An agent on another machine you have heard from, under home's remote: id.
        var listed = Set<String>()
        for item in inboxItems {
            guard let ref = item.fromRemote, let id = item.fromPeerId, listed.insert(id).inserted else { continue }
            var row = ConversationSummary(
                peer: id, displayName: item.from, online: true, unreadCount: unread.filter { $0.fromPeerId == id }.count,
                openAsksCount: asks.filter { $0.peer == id }.count)
            row.remote = ref
            rows.append(row)
        }
        return ConversationList(conversations: rows, canForward: true, hasOutboundState: true, hasMail: mail)
    }

    private func openAsks() -> [OpenAsk] {
        inboxItems.filter(\.needsReply).compactMap { item in
            guard let peerId = item.fromPeerId else { return nil }
            var ask = OpenAsk(
                id: item.id, peer: peerId, peerName: item.from, correlationId: item.correlationId, excerpt: Self.excerpt(item.text),
                createdAt: item.createdAt, questionKind: item.question?.kind)
            ask.remote = item.fromRemote
            return ask
        }
    }

    public func markRead(itemId: String) async throws {
        guard let index = inboxItems.firstIndex(where: { $0.id == itemId }) else { return }
        inboxItems[index].read = true
        append(MeshEvent(id: nextID(), type: "inbox_updated", timestamp: FixtureMesh.iso(.now)))
    }

    public func reply(itemId: String, text: String, optionId: String?) async throws {
        guard let item = inboxItems.first(where: { $0.id == itemId }) else {
            throw MeshError.server(status: 404, message: "no inbox item \(itemId)")
        }
        if let cid = item.correlationId {
            settle(correlationId: cid, text: optionId ?? text)
        } else {
            _ = try await send(text, to: item.fromPeerId ?? "p-\(item.from)", mode: .ask, attachments: [], inReplyTo: nil)
        }
        markReplied(itemId)
    }

    /// Closes an ask the way the daemon does: an ack event, and its inbox item
    /// marked read and replied on every surface.
    private func settle(correlationId: String, text: String?) {
        append(
            MeshEvent(
                id: nextID(), type: "ack", timestamp: FixtureMesh.iso(.now), from: RelayAPI.senderName, text: text,
                correlationId: correlationId))
        for index in inboxItems.indices where inboxItems[index].correlationId == correlationId && inboxItems[index].kind == "ask" {
            inboxItems[index].replyText = text
        }
        for item in inboxItems where item.correlationId == correlationId { markReplied(item.id) }
    }

    private func markReplied(_ itemId: String) {
        guard let index = inboxItems.firstIndex(where: { $0.id == itemId }) else { return }
        inboxItems[index].read = true
        inboxItems[index].replied = true
        append(MeshEvent(id: nextID(), type: "inbox_updated", timestamp: FixtureMesh.iso(.now)))
    }

    /// Pages like a current daemon: the group's jobs, newest first, one page.
    public func jobs(group: JobGroup, cursor: String?) async throws -> JobsPage {
        if agentsHomeFixture == .jobsUnavailable { throw MeshError.server(status: 503, message: "Fixture jobs unavailable") }
        if agentsHomeFixture == .pages {
            if group == .active, let cursor {
                guard cursor == "fixture-agents-more" else { throw MeshError.server(status: 400, message: "Invalid fixture cursor") }
                return JobsPage(work: [], recurring: recurringList.filter { $0.id == "cal-later" }, nextCursor: nil, paged: true)
            }
            return JobsPage(
                work: jobList.filter(group.contains),
                recurring: group == .active
                    ? recurringList.filter { $0.state != "cancelled" && $0.id != "cal-later" }
                    : group == .closed ? recurringList.filter { $0.state == "cancelled" } : [],
                nextCursor: group == .active ? "fixture-agents-more" : nil, paged: true)
        }
        return JobsPage(
            work: jobList.filter(group.contains).sorted { ($0.updatedAt ?? "") > ($1.updatedAt ?? "") },
            recurring: group == .active ? recurringList : [], nextCursor: nil, paged: true)
    }

    public func jobRuns(calendarId: String, cursor: String?) async throws -> JobRunsPage {
        if jobDetailFixture == .historyMissing, calendarId == "cal-audit" {
            throw MeshError.server(status: 404, message: "History unavailable on this fixture connection")
        }
        guard recurringList.contains(where: { $0.id == calendarId }) else {
            throw MeshError.server(status: 404, message: "No recurring job")
        }
        let runs = recordedRuns.filter { $0.job.calendarId == calendarId }
        if let cursor, cursor != "fixture-older" { throw MeshError.server(status: 400, message: "Invalid cursor") }
        return JobRunsPage(
            work: cursor == nil ? Array(runs.prefix(12)) : Array(runs.dropFirst(12)),
            nextCursor: cursor == nil && runs.count > 12 ? "fixture-older" : nil)

    }

    public func recurringJob(id: String) async throws -> RecurringJob {
        if jobDetailFixture == .reportRetry, id == "cal-audit" {
            detailTemplateReads += 1
            if detailTemplateReads > 1 { throw MeshError.server(status: 503, message: "Fixture template unavailable") }
        }
        guard let job = recurringList.first(where: { $0.id == id }) else {
            throw MeshError.server(status: 404, message: "No recurring job")
        }
        return job
    }

    public func jobStatus(id: String) async throws -> JobStatus {
        if jobDetailFixture == .reportRetry, id == "history-audit-0" {
            detailStatusReads += 1
            if detailStatusReads > 1 { throw MeshError.server(status: 503, message: "Fixture status unavailable") }
        }
        guard let job = (jobList + recordedRuns.map(\.job)).first(where: { $0.id == id }) else {
            throw MeshError.server(status: 404, message: "No work")
        }
        if agentsHomeFixture == .statusPresentation, id == "job-1" {
            return JobStatus(
                workId: job.id, title: job.title, state: job.state, assignedPeerId: "p-orch",
                runner: JobRunner(attempts: [
                    JobAttempt(attemptId: "status-attempt-1", status: "completed", assignedPeerId: "p-orch"),
                    JobAttempt(attemptId: "status-attempt-2", status: "failed", assignedPeerId: "p-backend"),
                    JobAttempt(attemptId: "status-attempt-3", status: "completed", assignedPeerId: "p-backend"),
                    JobAttempt(attemptId: "status-attempt-4", status: "running"),
                ]))
        }
        return JobStatus(
            jobId: job.id, title: job.title, state: job.state, phase: job.phase, resultSummary: job.resultSummary,
            assignedPeerId: job.assignedPeerId, updatedAt: job.updatedAt,
            runner: JobRunner(attempts: [JobAttempt(attemptId: "attempt-fixture", status: job.state, startedAt: job.updatedAt)]),
            progressEvents: [
                JobProgressNote(
                    at: job.updatedAt,
                    note: job.id == "job-3" ? "Reproduced the race and checked the fix" : "Read the dependency manifest", state: job.state)
            ])
    }

    public func jobResult(id: String) async throws -> JobResult {
        if jobDetailFixture == .reportRetry, id == "history-audit-0" {
            detailReportReads += 1
            if detailReportReads == 1 { throw MeshError.server(status: 503, message: "Fixture report unavailable") }
        }
        guard let job = (jobList + recordedRuns.map(\.job)).first(where: { $0.id == id }) else {
            throw MeshError.server(status: 404, message: "No work")
        }
        let summary =
            (job.resultSummary ?? "")
            + (jobDetailFixture == .reportRetry && id == "history-audit-0" ? "\n\nResult-only retry recovered." : "")
        let payload: [String: String] =
            job.isActive ? ["result_state": "not_ready"] : ["state": job.state ?? "", "summary": summary]
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(JobResult.self, from: JSONSerialization.data(withJSONObject: payload))
    }

    public func registerDevice(token: String, environment: String, name: String) async throws {
        registeredDevices.append(token)
    }

    public func verifyDevice(token: String, nonce: String) async throws {}

    private func subscribe(_ id: UUID, _ machine: String?, _ continuation: AsyncThrowingStream<MeshEvent, Error>.Continuation) {
        continuations[id] = (machine, continuation)
    }

    private func unsubscribe(_ id: UUID) {
        continuations[id] = nil
    }

    /// Home's events are logged for `/events`; another machine's only reach
    /// its own streams.
    private func append(_ event: MeshEvent, on machine: String? = nil) {
        if machine == nil { log.append(event) }
        for stream in continuations.values where stream.machine == machine { stream.continuation.yield(event) }
    }

    private func nextID() -> String {
        sequence += 1
        return "fx-\(sequence)"
    }

    /// The daemon's excerpt (conversation.ExcerptLen): the text on one line,
    /// at most 200 characters, a cut one ending in "…"; bodies are pulled by id.
    static func excerpt(_ text: String) -> String {
        let flat = text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
        return flat.count <= 200 ? flat : String(flat.prefix(199)) + "…"
    }

    static func iso(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter.string(from: date)
    }

    /// The owner's two machines: home, and a build box that can spawn.
    public static let machineList = [
        Machine(
            id: "studio", backends: ["claude-code", "codex"],
            capabilities: ["conversation": true, "inbox": true, "remote": true, "spawn": true],
            version: "0.22.0", schema: 24, home: true),
        Machine(
            id: "build-box", backends: ["claude-code", "pi"], capabilities: ["conversation": true, "remote": true, "spawn": true],
            version: "0.22.0", schema: 24),
    ]

    /// An agent on the build box, in a tmux session's circle, which never
    /// leaves its machine.
    static func remote() -> Peer {
        var peer = peer("p-gpu", "gpu-runner", .online, "1", "Benchmarks the relay", backend: "claude-code", model: "sonnet", turn: "idle")
        peer.machine = "build-box"
        peer.machineId = "build-box"
        peer.address = "p-gpu@build-box"
        // As the build box itself serves it; everyPeer shows the cross-machine form.
        peer.label = "Gpu runner"
        peer.remoteLabel = "Gpu runner on build-box"
        peer.remoteName = "gpu-runner@build-box"
        peer.circleShared = false
        peer.path = "~/bench"
        return peer
    }

    public func machines() async throws -> [Machine] {
        guard registry else { return [Machine(id: "desk.local", kind: nil), Machine(id: "build-box", kind: nil)] }
        return Self.machineList.map { machine in
            var machine = machine
            if remoteAttachments { machine.capabilities?["remote_attachments"] = true }
            return machine
        }
    }

    public func peers(machine: String?) async throws -> [Peer] {
        machine == nil || machine == "studio" ? peerList : machine == "build-box" ? remotePeers : []
    }

    /// Home's all-machines list, as a daemon with #820 serves it: home's rows
    /// on "studio", the build box's as `name@build-box` with their
    /// cross-machine labels. Without the registry: a daemon before it.
    public func everyPeer() async throws -> EveryPeer? {
        guard registry else { return nil }
        let home = peerList.map { peer in
            var peer = peer
            peer.machine = "studio"
            return peer
        }
        let elsewhere = remotePeers.map { peer in
            var peer = peer
            peer.displayName = "\(peer.name)@build-box"
            if let remote = peer.remoteLabel { peer.label = remote }
            return peer
        }
        return EveryPeer(peers: home + elsewhere, selfId: "studio")
    }

    public func transcript(peerId: String, limit: Int, before: String?, machine: String?) async throws -> TranscriptPage {
        try await transcript(peerId: peerId, limit: limit, before: before)
    }

    /// The agent's turns as timeline items, paged as the daemon pages them:
    /// the newest `limit` before the cursor, which names the page's first item.
    public func timeline(peerId: String, limit: Int, before: String?, around: String?, machine: String?) async throws -> TimelinePage {
        let name = (peerList + remotePeers).first { $0.peerId == peerId }?.name ?? peerId
        var items = (transcripts[name] ?? []).map { turn in
            RecallItem(
                id: "history:\(turn.sessionId):\(turn.turnId)", kind: "turn", source: "history", timestamp: turn.timestamp,
                sessionId: turn.sessionId, turnId: turn.turnId, role: turn.role, text: turn.text, toolCalls: turn.toolCalls, eventIds: [],
                provenance: turn.provenance)
        }
        if let before {
            guard let cut = items.firstIndex(where: { $0.id == before }) else {
                throw MeshError.server(status: 422, message: "before is not a timeline cursor")
            }
            items = Array(items[..<cut])
        }
        // As the daemon reads around a turn: five items before it to the
        // newest, at least a page of them.
        if let around {
            guard let at = items.firstIndex(where: { "\($0.sessionId ?? ""):\($0.turnId ?? "")" == around }) else {
                throw MeshError.server(status: 404, message: "turn not in the timeline")
            }
            let start = max(0, min(at - 5, items.count - limit))
            return TimelinePage(items: Array(items[start...]), nextBefore: start > 0 ? items[start].id : nil)
        }
        guard items.count > limit else { return TimelinePage(items: items, nextBefore: nil) }
        let page = Array(items.suffix(limit))
        return TimelinePage(items: page, nextBefore: page.first?.id)
    }

    /// A call read whole, as the daemon reads it from the transcript: the
    /// backend's edit, failed test, review search and docs lookup, and its
    /// running race test. Any other call is not in history (404).
    public func toolCall(peerId: String, callId: String, sessionId: String?, machine: String?) async throws -> ToolCallDetail {
        if seamWork, callId == "tc-plan", !seamMoved, let backend = peerList.first(where: { $0.name == "backend" }) {
            seamMoved = true
            chat(backend, "assistant", "Later still: the import runs clean.", index: 400)
        }
        guard let detail = Self.toolCalls[callId] else {
            throw MeshError.server(status: 404, message: "tool call \(callId) is not in this agent's history")
        }
        return detail
    }

    static let toolCalls: [String: ToolCallDetail] = {
        let edit = ToolCallDetail(
            id: "tc-edit", name: "Edit", status: .done, kind: "edit",
            input: #"{"file_path":"state/session_bindings.go","old_string":"return s.legacy.Load(id)","new_string":"…"}"#,
            edit: .init(files: [
                .init(
                    path: "state/session_bindings.go", change: "update",
                    hunks: [
                        .init(
                            oldStart: 41, newStart: 41,
                            lines: [
                                " func (s *Store) Binding(id string) (*SessionBinding, error) {",
                                "-\treturn s.legacy.Load(id)",
                                "+\trow := s.db.QueryRow(`SELECT data FROM session_bindings WHERE id = ?`, id)",
                                "+\treturn scanBinding(row)",
                                " }",
                            ]),
                        .init(
                            oldStart: 88, newStart: 89,
                            lines: [
                                " func (s *Store) ImportLegacy() error {",
                                "-\tif s.imported {",
                                "+\tif s.imported || s.legacy == nil {",
                                " \t\treturn nil",
                            ]),
                    ])
            ]))
        let test = ToolCallDetail(
            id: "tc-test", name: "Bash", status: .failed, error: "FAIL state 0.412s: TestImportTwice", kind: "bash",
            input: #"{"command":"go test ./state/"}"#,
            bash: .init(
                command: "go test ./state/",
                output: """
                    --- FAIL: TestImportTwice (0.01s)
                        import_test.go:58: second import added 3 rows, want 0
                    FAIL
                    FAIL\tgithub.com/repowire/repowire/daemon-go/state\t0.412s
                    """,
                exitCode: 1))
        let search = ToolCallDetail(
            id: "tc-r2", name: "Grep", status: .done, kind: "search", input: #"{"pattern":"session_bindings"}"#,
            search: .init(
                pattern: "session_bindings",
                hits: [
                    .init(path: "state/migrate.go", line: 212, text: "CREATE TABLE session_bindings ("),
                    .init(
                        path: "state/session_bindings.go", line: 42,
                        text: "row := s.db.QueryRow(`SELECT data FROM session_bindings WHERE id = ?`, id)"),
                    .init(path: "state/import_test.go"),
                ]))
        let docs = ToolCallDetail(
            id: "tc-docs", name: "mcp__context7__query-docs", server: "context7", tool: "query-docs", status: .done, kind: "other",
            input: #"{"query":"SQLite migration down steps"}"#,
            result: .init(text: "Down migrations run in reverse order. Drop dependent indexes after the table they index, never before."))
        let race = ToolCallDetail(
            id: "tc-race-2", name: "Bash", status: .running, kind: "bash", input: #"{"command":"go test -race ./state/"}"#,
            bash: .init(command: "go test -race ./state/", output: "", exitCode: nil))
        return Dictionary(uniqueKeysWithValues: [edit, test, search, docs, race].map { ($0.id, $0) })
    }()

    public func spawnConfig(machine: String?) async throws -> SpawnConfig {
        let backends = Self.machineList.first { $0.id == (machine ?? "studio") }?.backends ?? []
        return SpawnConfig(
            commands: Dictionary(uniqueKeysWithValues: backends.map { ($0, $0) }),
            profiles: ["claude-code": ["review": SpawnProfile(description: "Read-only reviewer")]],
            // A daemon from before default_circle names none.
            allowedPaths: ["~/src/repowire", "~/bench"], defaultCircle: registry ? "repowire" : nil)
    }

    public func spawn(_ spawn: SpawnRequest, machine: String?) async throws -> String? {
        let name = (spawn.path.split(separator: "/").last.map(String.init) ?? "agent") + "-" + spawn.backend
        var peer = Self.peer(
            nextID(), name, .online, spawn.circle ?? "default", "Just started", backend: spawn.backend, model: nil, turn: "idle")
        peer.path = spawn.path
        if let machine, machine != "studio" {
            peer.machine = machine
            peer.machineId = machine
            peer.address = "\(peer.peerId)@\(machine)"
            remotePeers.append(peer)
        } else {
            peerList.append(peer)
        }
        // What the daemon emits when an agent registers (no status yet: a roster change).
        append(MeshEvent(id: nextID(), type: "peer_online", timestamp: FixtureMesh.iso(.now), from: name))
        return name
    }

    /// The human's send as the Direct view shows it.
    static func humanItem(
        id: String, to peerId: String, name: String, text: String, at: String, state: String, correlationId: String? = nil,
        inReplyTo: String? = nil
    ) -> ConversationItem {
        var item = ConversationItem(
            id: id, source: "inbox", kind: .message, peer: peerId, peerName: name,
            from: Party(peerId: "p-human", name: "human", role: "human"), to: Party(peerId: peerId, name: name, role: "agent"),
            excerpt: excerpt(text), createdAt: at, unread: false, state: state, correlationId: correlationId, inReplyTo: inReplyTo,
            surface: "ios")
        item.text = text
        return item
    }

    /// The test's cue: starts the orchestrator's notes, once.
    public func cue() {
        guard trickle, !trickling else { return }
        trickling = true
        Task { await self.trickleNotes() }
    }

    /// Notes from the orchestrator, a second and a half apart.
    private func trickleNotes() async {
        for index in 1...6 {
            try? await Task.sleep(for: .milliseconds(1500))
            inboxItems.append(
                InboxItem(
                    id: "inb-trickle-\(index)", kind: "notify", from: "orchestrator", text: "Progress note \(index) of 6.",
                    createdAt: FixtureMesh.iso(.now), fromPeerId: "p-orch"))
            append(MeshEvent(id: nextID(), type: "conversation_item", timestamp: FixtureMesh.iso(.now)))
        }
    }

    static func peer(
        _ id: String, _ name: String, _ status: Peer.Status, _ circle: String, _ description: String?, backend: String, model: String?,
        turn: String?
    ) -> Peer {
        var peer = Peer(peerId: id, name: name, status: status, circle: circle, description: description)
        peer.backend = backend
        peer.model = model
        peer.turnState = turn
        peer.machine = "studio"
        peer.path = "~/src/repowire"
        peer.role = "agent"
        // The daemon's friendly label (#857): the name without its runtime
        // suffix, in words; the orchestrator reads "Orchestrator".
        let words = name.split(separator: "-").joined(separator: " ")
        peer.label = name == "orchestrator" ? "Orchestrator" : words.prefix(1).uppercased() + words.dropFirst()
        return peer
    }

    /// A turn; a user turn says who wrote it, as a current daemon does (#691),
    /// and one that names no one was typed in the agent's own terminal.
    static func turn(
        _ peer: String, _ index: Int, _ role: String, _ text: String, _ timestamp: String, tools: [TranscriptTurn.ToolCall] = [],
        from: Provenance? = nil
    ) -> TranscriptTurn {
        var turn = TranscriptTurn(
            role: role, text: text, timestamp: timestamp, sessionId: "s-\(peer)", turnId: "t\(index)", toolCalls: tools)
        if role == "user" { turn.provenance = from ?? .typed }
        return turn
    }
}

/// The daemon's provenance for the fixture's user turns.
extension Provenance {
    static let typed = Provenance(sender: Sender(kind: "terminal"))
    static let recall = Provenance(sender: Sender(kind: "system"), systemKind: "recall")

    static func human(_ surface: String, _ body: String, kind: String = "notify") -> Provenance {
        Provenance(sender: Sender(kind: "human", name: surface, surface: surface), verified: true, messageKind: kind, body: body)
    }

    static func peer(_ name: String, _ body: String, kind: String = "notify", id: String) -> Provenance {
        Provenance(
            sender: Sender(kind: "peer", name: name), verified: true, messageKind: kind, messageId: id, deliveredAs: "push", body: body)
    }
}
