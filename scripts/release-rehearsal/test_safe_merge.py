import subprocess
import unittest
from unittest.mock import patch
import safe_merge as m

SHA = "a" * 40
COMMIT = "b" * 40


def pr(state="OPEN", head=SHA, checks=None):
    return dict(state=state, headRefOid=head, mergeCommit={"oid": COMMIT} if state == "MERGED" else None,
                files=[], statusCheckRollup=checks if checks is not None else [dict(__typename="CheckRun", status="COMPLETED", conclusion="SUCCESS")])


class MergeTests(unittest.TestCase):
    def test_success_matches_reviewed_head_and_merge_result(self):
        with patch.object(m, "view", side_effect=[pr(), pr(), pr("MERGED")]), patch.object(m, "gh") as gh, patch.object(m, "verify_tree") as tree, patch.object(m.subprocess, "check_output", return_value='{"merged":true,"head":{"sha":"' + SHA + '"},"merge_commit_sha":"' + COMMIT + '"}'):
            self.assertEqual(m.merge("905", SHA), COMMIT)
            self.assertIn(SHA, gh.call_args.args)
            tree.assert_called_once_with("905", SHA, COMMIT)

    def test_refuses_changed_head_and_bad_checks(self):
        for snapshots in ([pr(head="c"*40)], [pr(), pr(head="c"*40)], [pr(checks=[])],
                          [pr(checks=[dict(__typename="CheckRun", status="IN_PROGRESS", conclusion=None)])]):
            with self.subTest(snapshots=snapshots), patch.object(m, "view", side_effect=snapshots), patch.object(m, "gh") as gh:
                with self.assertRaises(RuntimeError): m.merge("905", SHA)
                gh.assert_not_called()

    def test_rejects_wrong_actual_squash_tree(self):
        with patch.object(m.subprocess, "check_call"), patch.object(m.subprocess, "check_output", side_effect=["parent", "expected-tree", "different-tree"]):
            with self.assertRaises(RuntimeError): m.verify_tree("905", SHA, COMMIT)

    def test_merge_failure_propagates(self):
        with patch.object(m, "view", side_effect=[pr(), pr()]), patch.object(m, "gh", side_effect=subprocess.CalledProcessError(1, "gh")):
            with self.assertRaises(subprocess.CalledProcessError): m.merge("905", SHA)

    def test_refuses_unmerged_or_disagreeing_result(self):
        for after in (pr(), pr("MERGED", head="c"*40)):
            with patch.object(m, "view", side_effect=[pr(), pr(), after]), patch.object(m, "gh"):
                with self.assertRaises(RuntimeError): m.merge("905", SHA)
        with patch.object(m, "view", side_effect=[pr(), pr(), pr("MERGED")]), patch.object(m, "gh"), patch.object(m.subprocess, "check_output", return_value='{"merged":false}'):
            with self.assertRaises(RuntimeError): m.merge("905", SHA)


if __name__ == "__main__": unittest.main()
