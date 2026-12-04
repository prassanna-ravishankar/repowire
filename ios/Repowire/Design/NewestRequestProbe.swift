#if DEBUG
    import SwiftUI

    /// A fixed-layout engine probe, not a replacement conversation or follow policy.
    /// Only reachable with both -fixtures and -newestProbe. No arrivals or timers.
    struct NewestRequestProbe: View {
        @Environment(\.accessibilityReduceMotion) private var reduceMotion
        @State private var scroll = EndScrollPosition()
        @State private var reading = false
        @State private var unseen = 0
        @State private var atEnd = true
        @State private var phase = ScrollPhase.idle
        @State private var requests = 0
        @State private var injected = false
        @State private var events: [String] = []
        @State private var lastPhaseGeometry = "unmeasured"

        private var injectOnDeceleration: Bool { ProcessInfo.processInfo.arguments.contains("-requestOnDeceleration") }

        var body: some View {
            NavigationStack {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: Theme.Space.s) {
                        ForEach(0..<24) { row in
                            Text(row == 23 ? "Newest fixed message" : "Fixed message \(row)")
                                .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget * 3, alignment: .leading)
                                .background(Theme.Palette.surface)
                                .id(row)
                                .accessibilityIdentifier(row == 23 ? "probe.newest" : "probe.row.\(row)")
                        }
                    }
                    .padding(.vertical, Theme.Space.s)
                    .scrollTargetLayout()
                }
                .accessibilityIdentifier("probe.scroll")
                .contentMargins(.horizontal, Theme.Space.l, for: .scrollContent)
                .scrollPosition($scroll.position)
                .defaultScrollAnchor(.bottom, for: .initialOffset)
                .defaultScrollAnchor(reading ? nil : .bottom, for: .sizeChanges)
                .scrollDismissesKeyboard(.interactively)
                // Same product Edge equality: no raw-offset-driven action callback.
                .onScrollGeometryChange(for: EndScrollPosition.Edge.self) { geometry in
                    EndScrollPosition.Edge(geometry, slot: 0)
                } action: { previous, edge in
                    scroll.measurement = edge.measurement
                    guard previous.atEnd != edge.atEnd else { return }
                    atEnd = edge.atEnd
                    if edge.atEnd {
                        unseen = 0
                        reading = false
                    }
                }
                .onScrollPhaseChange { _, next, context in
                    phase = next
                    // This entire geometry record comes from this phase callback.
                    lastPhaseGeometry = geometry(context.geometry)
                    if next == .interacting {
                        reading = true
                    } else if next == .idle, atEnd {
                        reading = false
                        unseen = 0
                    }
                    record("phase \(next) geometry={\(lastPhaseGeometry)}")
                    if next == .decelerating, injectOnDeceleration, !injected {
                        injected = true
                        request("phase-decelerating")
                    }
                }
                // Keep the inset constant even when the chip disappears. This
                // probe deliberately excludes chip-height/keyboard/layout growth.
                .safeAreaInset(edge: .bottom, spacing: 0) {
                    VStack(spacing: Theme.Space.s) {
                        Button("Newest") { request("button") }
                            .accessibilityIdentifier("probe.jump")
                            .opacity(atEnd ? 0 : 1)
                            .disabled(atEnd)
                            .frame(minHeight: Theme.Size.tapTarget)
                        Text("Composer")
                            .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget)
                            .accessibilityIdentifier("probe.composer")
                    }
                    .background(Theme.Palette.page)
                }
                .navigationTitle("Newest request probe")
                .toolbar {
                    ToolbarItem(placement: .topBarTrailing) {
                        // Fixed toolbar footprint; never an overlay in the transcript.
                        Text("State")
                            .accessibilityIdentifier("probe.state")
                            .accessibilityValue(state)
                    }
                }
            }
        }

        private func request(_ source: String) {
            let before = scroll.position
            record("request-before source=\(source) phase=\(phase) \(position) lastPhaseGeometry={\(lastPhaseGeometry)}")
            // The production explicit-jump action, including its transaction and
            // reading/unseen side effects. No pending intent or request rewriting.
            scroll.jumpToLatest(reading: &reading, unseen: &unseen)
            requests += 1
            record("request-after source=\(source) phase=\(phase) sameValue=\(before == scroll.position) \(position)")
        }

        private var position: String {
            "edge=\(String(describing: scroll.position.edge)) point=\(String(describing: scroll.position.point)) user=\(scroll.position.isPositionedByUser)"
        }

        private func geometry(_ value: ScrollGeometry) -> String {
            let edge = EndScrollPosition.Edge(value, slot: 0)
            return
                "offset=\(value.contentOffset) visible=\(value.visibleRect) content=\(value.contentSize) container=\(value.containerSize) insets=\(value.contentInsets) computedEnd=\(edge.atEnd) fits=\(edge.measurement.fits)"
        }

        private func record(_ event: String) {
            let line = "\(events.count) t=\(ProcessInfo.processInfo.systemUptime) \(event)"
            events.append(line)
            print("NEWEST-PROBE \(line)")
        }

        private var state: String {
            let facts: [String: String] = [
                "phase": String(describing: phase), "atEnd": String(atEnd), "reading": String(reading),
                "requests": String(requests), "injected": String(injected), "position": position,
                "measured": String(scroll.measurement != nil), "fits": scroll.measurement.map { String($0.fits) } ?? "unknown",
                "stillMotion": String(Theme.Motion.still), "reduceMotion": String(reduceMotion),
                "uiAnimations": String(UIView.areAnimationsEnabled), "events": events.joined(separator: "\n"),
            ]
            guard let data = try? JSONSerialization.data(withJSONObject: facts, options: [.sortedKeys]) else { return "invalid state" }
            return String(decoding: data, as: UTF8.self)
        }
    }
#endif
