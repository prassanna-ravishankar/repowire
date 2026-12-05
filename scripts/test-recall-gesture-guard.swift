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
    func resultCheck(
      _ name: String, expected: Bool, owners: Int = 1, searches: Int = 1,
      label: String = "Search this agent", query: String = "café", count: Int = 1,
      identifier: String = "recall.result.history:recall-session:turn-0", hit: Bool = true,
      frame: CGRect = CGRect(x: 16, y: 278, width: 370, height: 265),
      owner: CGRect = CGRect(x: 0, y: 62, width: 402, height: 812)
    ) {
      let guardValue = RecallResultGuard(
        ownerCount: owners, searchCount: searches, searchLabel: label, query: query,
        resultCount: count, resultIdentifier: identifier, hittable: hit, owner: owner,
        result: frame, readable: CGRect(x: 0, y: 116, width: 402, height: 680.6666666666666))
      precondition(guardValue.permitsExactResultTap == expected, name)
    }
    // This is the actual post-swipe guard; its inputs deliberately contain no old explanation/anchor.
    resultCheck("current owner remains valid after explanation virtualization", expected: true)
    resultCheck("missing current owner", expected: false, owners: 0)
    resultCheck("ambiguous current owner", expected: false, owners: 2)
    resultCheck("missing current search", expected: false, searches: 0)
    resultCheck("ambiguous current search", expected: false, searches: 2)
    resultCheck("wrong search scope", expected: false, label: "Other search")
    resultCheck("changed query", expected: false, query: "other")
    resultCheck("missing result", expected: false, count: 0)
    resultCheck("ambiguous result", expected: false, count: 2)
    resultCheck("wrong exact result", expected: false, identifier: "recall.result.other")
    resultCheck("unhittable result", expected: false, hit: false)
    resultCheck(
      "clipped result", expected: false, frame: CGRect(x: 16, y: 700, width: 370, height: 265))
    resultCheck(
      "nonfinite current owner", expected: false,
      owner: CGRect(x: 0, y: 62, width: CGFloat.infinity, height: 812))
    resultCheck(
      "wrong current parent", expected: false, owner: CGRect(x: 0, y: 62, width: 402, height: 100))
    print("Recall guards: 12 action-owner + 14 current-result offline checks passed")
  }
}
