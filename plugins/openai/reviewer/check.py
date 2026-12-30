"""Offline checks of the review script and recorded relay results."""
import json
from pathlib import Path
import unittest

HERE = Path(__file__).resolve().parent
SOURCE = HERE.parents[2]
CASES = json.loads((HERE.parent / "plugin.json").read_text())[
    "extensions"]["com.openai"]["review"]["test_cases"]


def fixture(suffix):
    path = SOURCE / "relay-native/test/fixtures" / ("mcp-script" + suffix)
    return json.loads(path.read_text())


script = fixture(".json")["scenarios"]
golden = fixture(".golden.json")
results = {row["name"]: row["result"] for row in golden}


def data(name):
    return results[name]["structuredContent"]


class Rehearsal(unittest.TestCase):
    def test_recordings(self):
        self.assertEqual([r["name"] for r in script], [r["name"] for r in golden])

    def test_review_script(self):
        prompts = []
        guide = (HERE / "README.md").read_text()
        for group, routes in [
            ("positive", ["machines", "peers", "peers, send, wait",
                          "peers, send, reply, wait", "inbox, wait"]),
            ("negative", ["", "", ""])
        ]:
            self.assertEqual(len(CASES[group]), len(routes))
            for case, route in zip(CASES[group], routes):
                self.assertEqual(case.get("tools_triggered", ""), route)
                prompts.append(case["prompt"])
        self.assertEqual([line[2:] for line in guide.splitlines()
                          if line.startswith("> ")], prompts)

    def test_report(self):
        rows = json.loads((HERE / "sample-report.json").read_text())["tests"]
        self.assertTrue(all(r["status"] in ("passed", "failed") for r in rows))
        self.assertEqual([r["name"] for r in rows if r["status"] == "failed"],
                         ["checkout_timeout"])
        for case in CASES["positive"][2:4]:
            self.assertIn("checkout_timeout", case["expected_behavior"])

    def test_target_and_delivery(self):
        sent = data("send with expect_reply")
        peer = next(p for p in data("peers")["peers"] if p["peer_id"] == sent["to"])
        self.assertTrue(peer["addressable"])
        self.assertEqual(peer["status"], "online")
        self.assertTrue(results["send to a display name"]["isError"])
        for row in (sent, data("wait with a timeout")):
            self.assertEqual(row["status"], "pending")
            self.assertNotIn("reply", row)

    def test_follow_up_and_recovery(self):
        sent, follow, answer = map(data, ("send with expect_reply", "reply", "wait"))
        self.assertEqual(follow["delivery_state"], "delivered")
        self.assertEqual(answer["status"], "resolved")
        self.assertTrue(answer["reply"])
        thread = next(t for t in data("inbox")["threads"]
                      if t["message_id"] == sent["message_id"])
        self.assertEqual(thread["status"], "answered")
        self.assertTrue(answer["reply"].startswith(thread["reply_preview"]))
        for row in (follow, answer, thread):
            self.assertEqual(row["message_id"], sent["message_id"])
        self.assertEqual(follow["to"], sent["to"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
