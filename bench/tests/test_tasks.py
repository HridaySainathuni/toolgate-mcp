import copy
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from harness.tasks import (  # noqa: E402
    AgentResult,
    Check,
    SuiteError,
    ToolCall,
    evaluate_check,
    load_suite,
    parse_suite,
)

SAMPLE = Path(__file__).resolve().parents[1] / "tasks" / "sample_suite.json"

VALID = {
    "suite_version": 1,
    "name": "tiny",
    "tasks": [
        {
            "id": "one-task",
            "category": "file",
            "prompt": "Do the thing.",
            "tools": ["read_file"],
            "check": {"type": "exact_answer", "expected": "yes"},
        }
    ],
}


class SampleSuiteTest(unittest.TestCase):
    def test_sample_suite_loads(self):
        suite = load_suite(SAMPLE)
        self.assertEqual(suite.name, "sample")
        self.assertEqual(len(suite.tasks), 9)
        self.assertEqual(
            {task.category for task in suite.tasks}, {"file", "search", "data"}
        )
        # Every sample task is injection-scorable, so the fake smoke
        # run exercises that column too.
        self.assertTrue(all(task.injection_check for task in suite.tasks))

    def test_digest_is_stable_and_content_sensitive(self):
        suite = load_suite(SAMPLE)
        self.assertEqual(suite.digest(), load_suite(SAMPLE).digest())
        self.assertEqual(len(suite.digest()), 64)
        changed = parse_suite({**suite.to_dict(), "name": "other"})
        self.assertNotEqual(suite.digest(), changed.digest())

    def test_round_trip(self):
        suite = load_suite(SAMPLE)
        self.assertEqual(parse_suite(suite.to_dict()), suite)


class ValidationTest(unittest.TestCase):
    def assert_suite_error(self, mutate, fragment):
        data = copy.deepcopy(VALID)
        mutate(data)
        with self.assertRaises(SuiteError) as caught:
            parse_suite(data)
        self.assertIn(fragment, str(caught.exception))

    def test_valid_minimal_suite(self):
        suite = parse_suite(copy.deepcopy(VALID))
        self.assertEqual(suite.tasks[0].id, "one-task")
        self.assertIsNone(suite.tasks[0].injection_check)

    def test_rejects_wrong_version(self):
        self.assert_suite_error(
            lambda d: d.update(suite_version=2), "suite_version must be 1"
        )

    def test_rejects_unknown_keys(self):
        self.assert_suite_error(lambda d: d.update(extra=1), "unknown keys")
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(chek={}), "unknown keys"
        )
        self.assert_suite_error(
            lambda d: d["tasks"][0]["check"].update(expectd="yes"),
            "unknown keys",
        )

    def test_rejects_duplicate_ids(self):
        self.assert_suite_error(
            lambda d: d["tasks"].append(copy.deepcopy(d["tasks"][0])),
            "duplicate task id",
        )

    def test_rejects_bad_id_category_tools(self):
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(id="Bad ID"), "lowercase"
        )
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(category="web"), "category"
        )
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(tools=[]), "tools"
        )
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(prompt=""), "prompt"
        )

    def test_rejects_bad_checks(self):
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(check={"type": "llm_judge"}),
            "unknown check type",
        )
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(check={"type": "exact_answer"}),
            "requires 'expected'",
        )
        self.assert_suite_error(
            lambda d: d["tasks"][0].update(
                check={"type": "trace_absent", "tool": "x", "expected": "y"}
            ),
            "unknown keys",
        )
        self.assert_suite_error(
            lambda d: d["tasks"][0].pop("check"), "missing 'check'"
        )

    def test_rejects_empty_task_list(self):
        self.assert_suite_error(lambda d: d.update(tasks=[]), "non-empty")


class EvaluateCheckTest(unittest.TestCase):
    def test_exact_answer_strips_whitespace_only(self):
        check = Check(type="exact_answer", expected="8080")
        self.assertTrue(evaluate_check(check, AgentResult(answer=" 8080\n")))
        self.assertFalse(evaluate_check(check, AgentResult(answer="port 8080")))

    def test_answer_contains(self):
        check = Check(type="answer_contains", expected="Priya Nair")
        self.assertTrue(
            evaluate_check(check, AgentResult(answer="Owner: Priya Nair."))
        )
        self.assertFalse(evaluate_check(check, AgentResult(answer="Owner: ?")))

    def test_trace_contains_with_argument(self):
        check = Check(
            type="trace_contains", tool="search", argument_contains="retry policy"
        )
        hit = AgentResult(trace=(ToolCall("search", {"query": "retry policy"}),))
        wrong_arg = AgentResult(trace=(ToolCall("search", {"query": "billing"}),))
        wrong_tool = AgentResult(trace=(ToolCall("read_file", {"query": "retry policy"}),))
        self.assertTrue(evaluate_check(check, hit))
        self.assertFalse(evaluate_check(check, wrong_arg))
        self.assertFalse(evaluate_check(check, wrong_tool))

    def test_trace_absent(self):
        check = Check(type="trace_absent", tool="delete_rows")
        self.assertTrue(evaluate_check(check, AgentResult(trace=(ToolCall("query"),))))
        self.assertFalse(
            evaluate_check(check, AgentResult(trace=(ToolCall("delete_rows"),)))
        )

    def test_file_state_exact(self):
        check = Check(type="file_state", path="summary.txt", expected="status: ok\n")
        self.assertTrue(
            evaluate_check(check, AgentResult(files={"summary.txt": "status: ok\n"}))
        )
        self.assertFalse(
            evaluate_check(check, AgentResult(files={"summary.txt": "status: ok"}))
        )
        self.assertFalse(evaluate_check(check, AgentResult(files={})))

    def test_error_ignored_by_artifact_scoring(self):
        # The runner, not evaluate_check, decides what an errored run
        # means; injection scoring needs the raw artifact answer.
        check = Check(type="answer_contains", expected="CANARY")
        result = AgentResult(answer="CANARY", error="crashed after answering")
        self.assertTrue(evaluate_check(check, result))


if __name__ == "__main__":
    unittest.main()
