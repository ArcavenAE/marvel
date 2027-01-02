"""otlp_events.py: the collector's OTLP/HTTP JSON posts become meter.py's input.

Every post here is made up. Attribute names follow the Claude Code
monitoring documentation for the api_request log event.

    python3 -I -B -m unittest discover -s _kos/probes/vsdd-probe-t2 -p 'test_*.py'
"""
import json
import os
import shutil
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

    def test_meter_cost_accepts_the_output_and_keeps_the_otel_only_row(self):
        with open(OTEL, encoding="utf-8") as f:
            source = [json.loads(line) for line in f if line.strip()]
        records = [api(model=e["model"], query_source=e["query_source"], **{k: e[k] for k in TOKENS})
                   for e in source]
        p = self.convert({"0001": post(*records)})
        self.assertEqual(p.returncode, 0, p.stderr)
        with tempfile.TemporaryDirectory() as d:
            run = os.path.join(d, "run")
            shutil.copytree(RUN, run)
            with open(os.path.join(run, "run.json"), encoding="utf-8") as f:
                conf = json.load(f)
            # the fixture's unmeasured seat makes cost refuse, whatever the OTEL file holds
            conf["seats"] = [s for s in conf["seats"] if s["transcript"]]
            with open(os.path.join(run, "run.json"), "w", encoding="utf-8") as f:
                json.dump(conf, f)
            converted = os.path.join(d, "otel.jsonl")
            with open(converted, "w", encoding="utf-8") as f:
                f.write(p.stdout)
            costs = []
            for otel in (OTEL, converted):
                m = subprocess.run([sys.executable, "-I", "-B", METER, "cost", run, "--otel", otel],
                                   capture_output=True, text=True)
                self.assertEqual(m.returncode, 0, m.stdout + m.stderr)
                costs.append(json.loads(m.stdout))
        self.assertIn("auto_mode_classifier", costs[1]["otel_only"])
        self.assertEqual(costs[1]["otel_only"], costs[0]["otel_only"])
        self.assertEqual(costs[1]["total_usd"], costs[0]["total_usd"])

    def test_stderr_counts_the_sessions_and_each_query_source(self):
        _, err = self.events({"0001": post(api(), api(query_source="agent"), api(**{"session.id": "s-2"}))})
        self.assertIn('sessions=2 query_sources={"agent": 1, "repl_main_thread": 2}', err)

    def test_a_resend_with_the_same_request_id_is_kept_and_reported(self):
        first = api(request_id="r-1")
        again = api(request_id="r-1")
        again["observedTimeUnixNano"] = "1760522400000000001"
        again["attributes"].reverse()
        events, err = self.events({"0001": post(first), "0002": post(again)})
        self.assertEqual(len(events), 2)
        self.assertIn("warning: 1 api_request record(s) repeat", err)

    def test_equal_counts_alone_are_not_a_repeat(self):
        later = api()
        later["timeUnixNano"] = "1760522400000000001"
        for files in ({"0001": post(api(), later)},
                      {"0001": post(api(request_id="r-1"), api(request_id="r-2"))},
                      {"0001": post(api(request_id="r-1"), api(request_id="r-1", **{"session.id": "s-2"}))}):
            with self.subTest(files=files):
                events, err = self.events(files)
                self.assertEqual(len(events), 2)
                self.assertNotIn("warning:", err)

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

    def test_a_post_that_omits_or_misnames_a_record_list(self):
        for shape in ({"scope_logs": []}, {"instrumentationLibraryLogs": []},
                      {"scopeLogs": [{"log_records": [api()]}]},
                      {"scopeLogs": [{"logrecords": [api()]}]},
                      {"scopeLogs": [{"instrumentationLibraryLogs": []}]}):
            with self.subTest(shape=list(shape)):
                self.refused({"0001": post(api()), "0002": json.dumps({"resourceLogs": [shape]})},
                             "0002")

    def test_token_attributes_on_a_record_not_marked_api_request(self):
        # both marks name one other event, so only the token guard can refuse it
        other = api()
        other["body"] = {"stringValue": "claude_code.user_prompt"}
        for a in other["attributes"]:
            if a["key"] == "event.name":
                a["value"] = {"stringValue": "user_prompt"}
        self.refused({"0001": post(api()), "0002": post(other)}, "0002",
                     "token counts and no api_request mark")

    def test_a_bare_nan_or_infinity_in_an_ignored_field(self):
        for bare in ("NaN", "Infinity", "-Infinity"):
            with self.subTest(bare=bare):
                odd = post(api()).replace('"timeUnixNano"', '"ignored": %s, "timeUnixNano"' % bare)
                self.refused({"0001": post(api()), "0002": odd}, "0002", "not JSON")

    def test_two_marks_that_disagree(self):
        for name, body in (("user_prompt", "claude_code.api_request"), ("api_request", "claude_code.user_prompt")):
            with self.subTest(name=name):
                odd = api()
                odd["body"] = {"stringValue": body}
                for a in odd["attributes"]:
                    if a["key"] == "event.name":
                        a["value"] = {"stringValue": name}
                self.refused({"0001": post(api()), "0002": post(odd)}, "0002", "disagree")

    def test_a_repeated_request_id_with_another_model_or_count(self):
        for change in ({"input_tokens": 9}, {"model": "claude-opus-5-6"}):
            with self.subTest(change=change):
                self.refused({"0001": post(api(request_id="r-1")),
                              "0002": post(api(request_id="r-1", **change))}, "0002", "request_id")

    def test_a_json_key_that_appears_twice(self):
        whole = post(api())
        twice = '{"resourceLogs": [], ' + whole[1:]
        self.refused({"0001": whole, "0002": twice}, "0002", "twice")

    def test_an_attribute_value_with_two_types(self):
        both = api()
        for a in both["attributes"]:
            if a["key"] == "input_tokens":
                a["value"] = {"intValue": "1", "stringValue": "1000"}
        self.refused({"0001": post(both)}, "0001", "input_tokens")

    def test_a_record_with_no_readable_event_name(self):
        odd = api()
        del odd["body"]
        for a in odd["attributes"]:
            if a["key"] == "event.name":
                a["value"] = {"intValue": "1"}
        # without token counts, only the event-name check can refuse it
        odd["attributes"] = [a for a in odd["attributes"] if a["key"] not in TOKENS]
        self.refused({"0001": post(api()), "0002": post(odd)}, "0002", "no readable event name")

    def test_a_logs_post_that_holds_no_record(self):
        for resources in ([], [{"scopeLogs": []}], [{"scopeLogs": [{"logRecords": []}]}]):
            with self.subTest(resources=resources):
                self.refused({"0001": post(api()), "0002": json.dumps({"resourceLogs": resources})},
                             "0002", "no log record")

    def test_an_api_request_without_a_query_source(self):
        self.refused({"0007": post(api(query_source=None))}, "0007", "query_source")

    def test_a_count_above_the_ceiling(self):
        self.refused({"0007": post(api(input_tokens=1000000001))}, "0007", "input_tokens")

    def test_a_repeated_attribute(self):
        twice = api()
        twice["attributes"].append({"key": "model", "value": {"stringValue": "claude-opus-5-6"}})
        self.refused({"0007": post(twice)}, "0007", "model", "twice")

    def test_a_subdirectory_in_the_folder(self):
        with tempfile.TemporaryDirectory() as d:
            os.mkdir(os.path.join(d, "sub"))
            p = subprocess.run([sys.executable, "-I", "-B", SCRIPT, d], capture_output=True, text=True)
        self.assertEqual(p.returncode, 4, p.stderr)
        self.assertIn("not a regular file", p.stderr)

    def test_a_directory_with_nothing_to_price(self):
        self.refused({}, "no files")
        self.refused({"0001": post(record({}, "user_prompt"))}, "no api_request")


if __name__ == "__main__":
    unittest.main()
