"""otlp_events.py: the collector's OTLP/HTTP JSON posts become meter.py's input.

Every post here is made up. Attribute names follow the Claude Code
monitoring documentation for the api_request log event.

    python3 -I -B -m unittest discover -s _kos/probes/vsdd-probe-t2 -p 'test_*.py'
"""
import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "otlp_events.py")
METER = os.path.join(HERE, "meter.py")
RUN = os.path.join(HERE, "fixtures", "run")
OTEL = os.path.join(HERE, "fixtures", "otel.jsonl")

TOKENS = ("input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens")
SECRET = "made-up-account@example.invalid"


def value(v):
    # OTLP JSON may carry integers as strings
    if isinstance(v, str):
        return {"stringValue": v}
    return {"intValue": str(v)}


def record(attrs, name="api_request"):
    attrs = dict(attrs, **{"event.name": name, "user.email": SECRET})
    return {"timeUnixNano": "1760522400000000000", "body": {"stringValue": "claude_code." + name},
            "attributes": [{"key": k, "value": value(v)} for k, v in attrs.items()]}


def api(**over):
    attrs = {"model": "claude-sonnet-5-6", "query_source": "repl_main_thread", "session.id": "s-1",
             "event.timestamp": "2026-10-15T10:00:01.000Z",
             "input_tokens": 1, "output_tokens": 2, "cache_read_tokens": 3, "cache_creation_tokens": 4}
    attrs.update(over)
    return record({k: v for k, v in attrs.items() if v is not None})


def post(*records):
    return json.dumps({"resourceLogs": [{"scopeLogs": [{"logRecords": list(records)}]}]})


class Case(unittest.TestCase):
    def convert(self, files):
        with tempfile.TemporaryDirectory() as d:
            for name, text in files.items():
                with open(os.path.join(d, name), "w", encoding="utf-8") as f:
                    f.write(text)
            return subprocess.run([sys.executable, "-I", "-B", SCRIPT, d], capture_output=True, text=True)

    def events(self, files):
        p = self.convert(files)
        self.assertEqual(p.returncode, 0, p.stderr)
        return [json.loads(line) for line in p.stdout.splitlines()], p.stderr

    def refused(self, files, *needles):
        p = self.convert(files)
        self.assertEqual(p.returncode, 4, p.stderr)
        self.assertEqual(p.stdout, "", "a refused directory prints no event")
        for needle in ("refused:",) + needles:
            self.assertIn(needle, p.stderr)
        self.assertNotIn(SECRET, p.stderr)


class Converts(Case):
    def test_each_api_request_record_of_each_post_is_one_line_with_numbers(self):
        events, err = self.events({
            "0001": post(api(), record({"prompt": "hello"}, "user_prompt"), api(query_source="agent")),
            "0002": post(api(**{"session.id": "s-2"})),
            "0003": json.dumps({"resourceMetrics": []}),
        })
        self.assertEqual([e["query_source"] for e in events], ["repl_main_thread", "agent", "repl_main_thread"])
        self.assertEqual(events[0], {
            "event": "api_request", "query_source": "repl_main_thread", "model": "claude-sonnet-5-6",
            "input_tokens": 1, "output_tokens": 2, "cache_read_tokens": 3, "cache_creation_tokens": 4,
            "session_id": "s-1", "timestamp": "2026-10-15T10:00:01.000Z"})
        self.assertEqual(events[2]["session_id"], "s-2")
        self.assertIn("files=3 records=4 events=3", err)

    def test_no_other_attribute_is_printed(self):
        p = self.convert({"0001": post(api())})
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertNotIn(SECRET, p.stdout + p.stderr)

    def test_meter_reconcile_accepts_the_output(self):
        with open(OTEL, encoding="utf-8") as f:
            source = [json.loads(line) for line in f if line.strip()]
        records = [api(model=e["model"], query_source=e["query_source"], **{k: e[k] for k in TOKENS})
                   for e in source]
        p = self.convert({"0001": post(*records[:2]), "0002": post(*records[2:])})
        self.assertEqual(p.returncode, 0, p.stderr)
        with tempfile.TemporaryDirectory() as d:
            otel = os.path.join(d, "otel.jsonl")
            with open(otel, "w", encoding="utf-8") as f:
                f.write(p.stdout)
            m = subprocess.run([sys.executable, "-I", "-B", METER, "reconcile", RUN, "--otel", otel],
                               capture_output=True, text=True)
        self.assertEqual(m.returncode, 0, m.stdout + m.stderr)
        self.assertTrue(json.loads(m.stdout)["pass"])

    def test_a_record_marked_only_by_its_body_is_not_dropped(self):
        bare = api()
        bare["attributes"] = [a for a in bare["attributes"] if a["key"] != "event.name"]
        events, _ = self.events({"0001": post(bare)})
        self.assertEqual(len(events), 1)

    def test_a_repeated_record_is_counted_and_reported(self):
        events, err = self.events({"0001": post(api()), "0002": post(api())})
        self.assertEqual(len(events), 2)
        self.assertIn("warning: 1 api_request record(s) repeat", err)


class Refuses(Case):
    def test_a_truncated_file_beside_a_good_one(self):
        whole = post(api())
        self.refused({"0001": whole, "0002-cut": whole[: len(whole) // 2]}, "0002-cut", "not JSON")

    def test_an_api_request_without_a_model(self):
        self.refused({"0007": post(api(model=None))}, "0007", "model")

    def test_an_api_request_without_each_token_field(self):
        for field in TOKENS:
            with self.subTest(field=field):
                self.refused({"0007": post(api(**{field: None}))}, "0007", field)

    def test_a_token_value_that_is_not_a_count(self):
        for bad in ("many", "-1", "1.5", ""):
            with self.subTest(bad=bad):
                self.refused({"0007": post(api(input_tokens=bad))}, "0007", "input_tokens")

    def test_a_file_that_is_not_an_otlp_post(self):
        for text in ("[]", "{}", json.dumps({"body": post(api())}), ""):
            with self.subTest(text=text[:20]):
                self.refused({"0001": post(api()), "0002": text}, "0002")

    def test_a_post_whose_records_are_not_a_list(self):
        self.refused({"0001": json.dumps({"resourceLogs": [{"scopeLogs": [{"logRecords": {}}]}]})},
                     "0001", "logRecords")

    def test_a_directory_with_nothing_to_price(self):
        self.refused({}, "no files")
        self.refused({"0001": post(record({}, "user_prompt"))}, "no api_request")


if __name__ == "__main__":
    unittest.main()
