import Testing

@testable import RepowireKit

struct ThreadReadingTests {
    @Test func `a choice is kept by row and part, and is nil until made`() {
        var reading = ThreadReading()
        #expect(reading[row: "t1", part: "prompt"] == nil)
        reading[row: "t1", part: "prompt"] = true
        reading[row: "t1", part: "open/c1"] = false
        #expect(reading[row: "t1", part: "prompt"] == true)
        #expect(reading[row: "t1", part: "open/c1"] == false)
        #expect(reading[row: "t2", part: "prompt"] == nil)
    }

    @Test func `rows that leave the loaded thread are forgotten, the rest kept`() {
        var reading = ThreadReading()
        reading[row: "t1", part: "prompt"] = true
        reading[row: "t2", part: "all/"] = true
        reading[row: "t3", part: "open/c9"] = true
        reading.keep(rows: ["t2", "t3", "t4"])
        #expect(reading[row: "t1", part: "prompt"] == nil)
        #expect(reading[row: "t2", part: "all/"] == true)
        #expect(reading[row: "t3", part: "open/c9"] == true)
        var empty = ThreadReading()
        empty.keep(rows: [String]())
        #expect(empty == ThreadReading())
    }
}
