// Run with: swiftc ios/RepowireUITests/RecallGestureGuard.swift scripts/test-recall-gesture-guard.swift -o /tmp/recall-gesture-guard && /tmp/recall-gesture-guard
import CoreGraphics
import Foundation

@main
struct RecallGestureGuardRegression {
  static func main() {
    func check(
      _ name: String, expected: Bool, references: Int = 1, owners: Int = 1, closes: Int = 1,
      label: String = "Peer ID, p-gpu", hit: Bool = true,
      reference: CGRect = CGRect(x: 16, y: 624.6666666666666, width: 370, height: 106),
      owner: CGRect = CGRect(x: 0, y: 62, width: 402, height: 812)
    ) {
      let guardValue = RecallGestureGuard(
        referenceCount: references, ownerCount: owners, closeCount: closes,
        referenceLabel: label, hittable: hit, reference: reference, owner: owner,
        close: CGRect(x: 0, y: 78, width: 402, height: 54),
        readable: CGRect(x: 0, y: 132, width: 402, height: 742))
      precondition(guardValue.permitsCanonicalPeerReading == expected, name)
    }
    check("exact frame", expected: true)
    check(
      "retained AX representation", expected: true,
      owner: CGRect(x: 0, y: 62, width: 402, height: 811.9999999999999))
    check("missing reference", expected: false, references: 0)
    check("ambiguous reference", expected: false, references: 2)
    check("missing owner", expected: false, owners: 0)
    check("ambiguous owner", expected: false, owners: 2)
    check("ambiguous Close", expected: false, closes: 2)
    check("wrong canonical peer", expected: false, label: "Peer ID, p-other")
    check("unhittable", expected: false, hit: false)
    check(
      "wrong owner containment", expected: false,
      owner: CGRect(x: 0, y: 62, width: 402, height: 200))
    check(
      "nonfinite", expected: false, owner: CGRect(x: 0, y: 62, width: 402, height: CGFloat.infinity)
    )
    check(
      "clipped reference", expected: false,
      reference: CGRect(x: 16, y: 830, width: 370, height: 106))
    print("RecallGestureGuard: 12 offline checks passed")
  }
}
