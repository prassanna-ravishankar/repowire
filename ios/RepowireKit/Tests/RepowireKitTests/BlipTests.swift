import Foundation
import Testing

@testable import RepowireKit

@Suite struct BlipTests {
    private actor Counter {
        var count = 0
        func next() -> Int {
            count += 1
            return count
        }
    }

    @Test func `a request that never reached the daemon is tried again`() async throws {
        let tries = Counter()
        let value = try await Blip.ride(delays: [.zero, .zero, .zero]) {
            if await tries.next() < 3 { throw MeshError.noDaemon }
            return "sent"
        }
        #expect(value == "sent")
        #expect(await tries.count == 3)
    }

    @Test func `a request the daemon may have acted on is not repeated`() async {
        let tries = Counter()
        await #expect(throws: URLError.self) {
            try await Blip.ride(delays: [.zero, .zero]) {
                _ = await tries.next()
                throw URLError(.timedOut)
            }
        }
        #expect(await tries.count == 1)
    }

    @Test func `it gives up after its last try`() async {
        let tries = Counter()
        await #expect(throws: MeshError.self) {
            try await Blip.ride(delays: [.zero, .zero]) {
                _ = await tries.next()
                throw MeshError.server(status: 503, message: "")
            }
        }
        #expect(await tries.count == 3)
    }

    @Test func `what counts as never arrived`() {
        #expect(Blip.neverArrived(MeshError.noDaemon))
        #expect(Blip.neverArrived(MeshError.server(status: 502, message: "")))
        #expect(!Blip.neverArrived(MeshError.server(status: 502, message: "larger than the relay carries")))
        #expect(!Blip.neverArrived(MeshError.server(status: 504, message: "")))
        #expect(Blip.neverArrived(URLError(.cannotConnectToHost)))
        #expect(!Blip.neverArrived(URLError(.networkConnectionLost)))
    }
}
