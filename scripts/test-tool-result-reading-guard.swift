// swiftc ios/RepowireUITests/ToolResultReadingGuard.swift scripts/test-tool-result-reading-guard.swift -o /tmp/tool-result-reading-guard && /tmp/tool-result-reading-guard
import CoreGraphics
import Foundation

@main
struct ToolResultReadingRegression {
    static func main() {
        func check(_ name: String, expected: Bool, markers: Int = 1, owners: Int = 1, outputs: Int = 1,
                   value: String? = "Expanded", label: String = "Ended · outcome unknown · inconsistent source facts",
                   text: String = ToolResultReadingGuard.outputText, hit: Bool = true,
                   owner: CGRect = CGRect(x: 16, y: -764.7, width: 370, height: 1468.3),
                   output: CGRect = CGRect(x: 16, y: 191.3, width: 350.7, height: 131.3)) {
            let sample = ToolResultReadingGuard(markerCount: markers, ownerCount: owners, outputCount: outputs,
                markerLabel: label, markerValue: value, outputLabel: text, hittable: hit, owner: owner, output: output,
                readable: CGRect(x: 0, y: 116, width: 402, height: 658))
            precondition(sample.permitsReading == expected, name)
        }
        check("offscreen header is not a reading action requirement", expected: true)
        check("missing marker", expected: false, markers: 0)
        check("ambiguous marker", expected: false, markers: 2)
        check("missing owner", expected: false, owners: 0)
        check("ambiguous owner", expected: false, owners: 2)
        check("missing output", expected: false, outputs: 0)
        check("ambiguous output", expected: false, outputs: 2)
        check("collapsed identity", expected: false, value: "Collapsed")
        check("wrong semantic row", expected: false, label: "Ended · succeeded")
        check("wrong output", expected: false, text: "other")
        check("unhittable output", expected: false, hit: false)
        check("wrong parent", expected: false, owner: CGRect(x: 16, y: 0, width: 370, height: 150))
        check("nonfinite parent", expected: false, owner: CGRect(x: 16, y: 0, width: 370, height: CGFloat.infinity))
        check("clipped fixture reading target", expected: false, output: CGRect(x: 16, y: 700, width: 350, height: 131))
        print("Tool result reading guard: 14 offline checks passed")
    }
}
