"""Fixture test for the cost meter (brief section 11).

Prices are the frozen table in prices.json. Dollar figures are counted by
hand from fixtures/run and fixtures/otel.jsonl: see fixtures/README.md.
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from decimal import Decimal as D

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import ledger  # noqa: E402
import meter  # noqa: E402

RUN = os.path.join(HERE, "fixtures", "run")
OTEL = os.path.join(HERE, "fixtures", "otel.jsonl")


class MeterFixture(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.led = ledger.read_run(RUN)
        cls.table = meter.load_prices(os.path.join(HERE, "prices.json"))
        cls.cost = meter.cost_run(cls.led, cls.table)

    def test_price_table_is_the_frozen_one(self):
        self.assertEqual(self.table["opus-5.5"], {"input": D("4"), "write_5m": D("5"), "write_1h": D("8"),
                                                   "read": D("0.20"), "output": D("20")})
        self.assertEqual(self.table["sonnet-5.5"], {"input": D("2"), "write_5m": D("2.50"), "write_1h": D("4"),
                                                     "read": D("0.10"), "output": D("10")})

    def test_cost_by_class_and_model(self):
        opus = self.cost["by_model"]["opus-5.5"]
        self.assertEqual(opus["usd"], D("0.014286"))
        self.assertEqual(opus["by_class"], {"input": D("0.000056"), "write_5m": D("0.011750"),
                                             "write_1h": D("0"), "read": D("0.000680"), "output": D("0.001800")})
        son = self.cost["by_model"]["sonnet-5.5"]
        self.assertEqual(son["usd"], D("0.006396"))
        self.assertEqual(self.cost["transcript_usd"], D("0.020682"))

    def test_cost_by_seat_and_role(self):
        self.assertEqual(self.cost["by_seat"]["orch"]["usd"], D("0.018822"))
        self.assertEqual(self.cost["by_seat"]["r1-c1-w1-g1-a1"]["usd"], D("0.001860"))
        self.assertEqual(self.cost["by_role"]["vsdd-implementer"]["usd"], D("0.006396"))

    def test_unmeasured_supervisor_is_null_and_named(self):
        self.assertIsNone(self.cost["by_seat"]["sup"]["usd"])
        self.assertEqual(self.cost["unmeasured_seats"], ["sup"])

    def test_an_unknown_model_is_unpriced_never_zero(self):
        led = json.loads(json.dumps(self.led))
        led["by_model"]["claude-mystery-9"] = {"tokens": {"input": 5, "write_5m": 0, "write_1h": 0, "read": 0, "output": 5},
                                               "requests": 1}
        c = meter.cost_run(led, self.table)
        self.assertEqual(c["unpriced_models"], ["claude-mystery-9"])
        self.assertIsNone(c["by_model"]["claude-mystery-9"]["usd"])


class ModelMatch(unittest.TestCase):
    """A model id is priced by its own entry: the entry itself, or the entry plus -YYYYMMDD."""

    def setUp(self):
        self.table = meter.load_prices(os.path.join(HERE, "prices.json"))

    def test_the_classifier_model_is_priced_with_its_own_read_price(self):
        self.assertEqual(meter.price_key("claude-sonnet-5", self.table), "sonnet-5")
        self.assertEqual(self.table["sonnet-5"], {"input": D("2"), "write_5m": D("2.50"), "write_1h": D("4"),
                                                  "read": D("0.20"), "output": D("10")})

    def test_a_later_sonnet_5_model_stays_unpriced(self):
        self.assertIsNone(meter.price_key("claude-sonnet-5-9", self.table))

    def test_a_dated_id_is_priced(self):
        for model, key in (("claude-sonnet-5-20261101", "sonnet-5"),
                           ("claude-sonnet-5-5-20261101", "sonnet-5.5"),
                           ("claude-opus-5-6-20261101", "opus-5.6")):
            self.assertEqual(meter.price_key(model, self.table), key, model)

    def test_any_other_suffix_stays_unpriced(self):
        for model in ("claude-opus-5-5-9", "claude-sonnet-5-6-fast", "claude-sonnet-5-5-2026110",
                      "claude-sonnet-5-5-202611011", "claude-sonnet-5-5-20261101-x", "claude-sonnet-5-5[1m]"):
            self.assertIsNone(meter.price_key(model, self.table), model)

    def test_the_5_5_and_5_6_ids_keep_their_own_rows(self):
        for model, key in (("claude-opus-5-5", "opus-5.5"), ("claude-sonnet-5-5", "sonnet-5.5"),
                           ("claude-opus-5-6", "opus-5.6"), ("claude-sonnet-5-6", "sonnet-5.6")):
            self.assertEqual(meter.price_key(model, self.table), key, model)


class OtelRows(unittest.TestCase):
    def setUp(self):
        self.led = ledger.read_run(RUN)
        self.table = meter.load_prices(os.path.join(HERE, "prices.json"))
        self.events = meter.read_otel(OTEL)
        with open(os.path.join(RUN, "run.json")) as f:
            self.source_map = json.load(f)["source_map"]

    def test_otel_only_source_is_priced_as_its_own_row(self):
        rows = meter.otel_rows(self.events, self.table, self.source_map)
        cl = rows["only_in_otel"]["auto_mode_classifier"]
        self.assertEqual(cl["tokens"], {"input": 50, "creation": 40, "read": 0, "output": 12})
        self.assertEqual(cl["usd"], D("0.000320"))

    def test_the_run_total_carries_the_classifier_row(self):
        total = meter.total_with_otel_only(self.led, self.events, self.table, self.source_map)
        self.assertEqual(total["usd"], D("0.021002"))
        self.assertEqual(total["rows"]["auto_mode_classifier"], D("0.000320"))

    def test_reconcile_passes_within_one_percent_per_class(self):
        r = meter.reconcile(self.led, self.events, self.source_map, pct=1.0)
        self.assertTrue(r["pass"], r)
        self.assertEqual(r["only_in_otel"], ["auto_mode_classifier"])

    def test_reconcile_names_the_class_that_is_off(self):
        events = [dict(e) for e in self.events]
        for e in events:
            if e["query_source"] == "agent":
                e["cache_read_tokens"] = int(e["cache_read_tokens"] * 1.02)  # 2% off
        r = meter.reconcile(self.led, events, self.source_map, pct=1.0)
        self.assertFalse(r["pass"])
        self.assertEqual(r["failures"], [{"source_group": "subagent", "class": "read", "transcript": 2200, "otel": 2244}])

    def test_reconcile_treats_zero_against_nonzero_as_a_failure(self):
        events = [dict(e) for e in self.events if e["query_source"] != "agent"]
        r = meter.reconcile(self.led, events, self.source_map, pct=1.0)
        self.assertFalse(r["pass"])

    def test_a_source_in_the_map_but_in_neither_group_is_only_in_otel(self):
        events = self.events + [{"event": "api_request", "query_source": "compact", "model": "claude-opus-5-5",
                                  "input_tokens": 3, "output_tokens": 1, "cache_read_tokens": 0, "cache_creation_tokens": 0}]
        r = meter.reconcile(self.led, events, self.source_map, pct=1.0)
        self.assertEqual(r["only_in_otel"], ["auto_mode_classifier", "compact"])


class SmokeCheckIsStubbed(unittest.TestCase):
    def test_the_smoke_run_check_says_it_waits_on_the_host_card(self):
        p = subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "meter.py"), "reconcile-smoke"],
                           capture_output=True, text=True)
        self.assertEqual(p.returncode, 3)
        self.assertIn("R3", p.stderr)


class FailedRequests(unittest.TestCase):
    """A failed request leaves an assistant record with the model <synthetic> and zero usage."""

    def price(self, **tokens):
        """The fixture run with one such record added to the orchestrator's transcript."""
        with tempfile.TemporaryDirectory() as d:
            run = os.path.join(d, "run")
            shutil.copytree(RUN, run)
            usage = {"input_tokens": 0, "output_tokens": 0, "cache_creation_input_tokens": 0,
                     "cache_read_input_tokens": 0}
            usage.update(tokens)
            record = {"type": "assistant", "isSidechain": False, "isApiErrorMessage": True,
                      "sessionId": "orch", "timestamp": "2026-10-15T10:00:05.000Z", "version": "2.1.283",
                      "message": {"id": "m_failed", "model": "<synthetic>", "role": "assistant",
                                  "content": [], "usage": usage}}
            with open(os.path.join(run, "orch.jsonl"), "a", encoding="utf-8") as f:
                f.write("\n" + json.dumps(record) + "\n")
            table = meter.load_prices(os.path.join(HERE, "prices.json"))
            return meter.cost_run(ledger.read_run(run), table)

    def test_a_failed_request_with_no_tokens_is_left_out_and_counted(self):
        cost = self.price()
        self.assertEqual(cost["unpriced_models"], [])
        self.assertNotIn("<synthetic>", cost["by_model"])
        self.assertEqual(cost.get("synthetic_left_out"), 1)
        self.assertEqual(cost["by_seat"]["orch"]["usd"], D("0.018822"))
        self.assertEqual(cost["transcript_usd"], D("0.020682"))

    # Guard: holds before and after the change.
    def test_guard_a_synthetic_record_holding_any_token_stays_unpriced(self):
        for name in ("input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"):
            self.assertEqual(self.price(**{name: 1})["unpriced_models"], ["<synthetic>"], name)


class NullModel(unittest.TestCase):
    def test_an_otel_event_with_a_null_model_is_refused_by_name(self):
        with tempfile.TemporaryDirectory() as d:
            otel = os.path.join(d, "otel.jsonl")
            shutil.copyfile(OTEL, otel)
            with open(otel, "a", encoding="utf-8") as f:
                f.write("\n" + json.dumps({"event": "api_request", "query_source": "agent", "model": None}) + "\n")
            p = subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "meter.py"), "cost", RUN,
                                "--otel", otel], capture_output=True, text=True)
        self.assertEqual(p.returncode, 4, p.stderr)
        self.assertIn("refused: otel_bad_model:", p.stderr)

    def test_a_transcript_record_with_a_null_model_is_refused_by_name(self):
        with tempfile.TemporaryDirectory() as d:
            run = os.path.join(d, "run")
            shutil.copytree(RUN, run)
            record = {"type": "assistant", "isSidechain": False, "sessionId": "orch", "version": "2.1.283",
                      "timestamp": "2026-10-15T10:00:05.000Z",
                      "message": {"id": "m_null", "model": None, "role": "assistant", "content": [],
                                  "usage": {"input_tokens": 1, "output_tokens": 1}}}
            with open(os.path.join(run, "orch.jsonl"), "a", encoding="utf-8") as f:
                f.write("\n" + json.dumps(record) + "\n")
            p = subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "meter.py"), "cost", run,
                                "--otel", OTEL], capture_output=True, text=True)
        self.assertEqual(p.returncode, 4, p.stderr)
        self.assertIn("refused: transcript_bad_model:", p.stderr)


def record(mid, usage, model="<synthetic>"):
    return {"type": "assistant", "isSidechain": False, "sessionId": "orch", "version": "2.1.283",
            "timestamp": "2026-10-15T10:00:05.000Z",
            "message": {"id": mid, "model": model, "role": "assistant", "content": [], "usage": usage}}


def zero_usage(**extra):
    usage = {"input_tokens": 0, "output_tokens": 0, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
             "server_tool_use": {"web_search_requests": 0}, "service_tier": None}
    usage.update(extra)
    return usage


class CostCommand(unittest.TestCase):
    """The cost command on the fixture run with its unmeasured supervisor taken out, so it can price."""

    def cost(self, *records, dead_seat=(), otel_extra=()):
        with tempfile.TemporaryDirectory() as d:
            run = os.path.join(d, "run")
            shutil.copytree(RUN, run)
            with open(os.path.join(run, "run.json"), encoding="utf-8") as f:
                conf = json.load(f)
            conf["seats"] = [s for s in conf["seats"] if s["name"] != "sup"]
            if dead_seat:
                conf["seats"].append({"name": "dead", "kind": "branch", "role": "vsdd-implementer",
                                      "transcript": "dead.jsonl"})
                with open(os.path.join(run, "dead.jsonl"), "w", encoding="utf-8") as f:
                    f.writelines(json.dumps(r) + "\n" for r in dead_seat)
            with open(os.path.join(run, "run.json"), "w", encoding="utf-8") as f:
                json.dump(conf, f)
            with open(os.path.join(run, "orch.jsonl"), "a", encoding="utf-8") as f:
                f.writelines("\n" + json.dumps(r) for r in records)
            otel = os.path.join(d, "otel.jsonl")
            shutil.copyfile(OTEL, otel)
            with open(otel, "a", encoding="utf-8") as f:
                f.writelines("\n" + json.dumps(e) for e in otel_extra)
            return subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "meter.py"), "cost", run,
                                   "--otel", otel], capture_output=True, text=True)

    def priced(self, *records, **kw):
        p = self.cost(*records, **kw)
        self.assertEqual(p.returncode, 0, p.stderr)
        return json.loads(p.stdout)["cost"]

    def refused(self, cause, *records, **kw):
        p = self.cost(*records, **kw)
        self.assertEqual(p.returncode, 4, p.stderr or p.stdout[:200])
        self.assertIn("refused: %s:" % cause, p.stderr)
        self.assertNotIn("Traceback", p.stderr)
        self.assertEqual(p.stdout.strip(), "")

    def test_guard_a_run_with_one_failed_request_is_priced(self):
        cost = self.priced(record("m_failed", zero_usage()))
        self.assertEqual(cost["synthetic_left_out"], 1)
        self.assertEqual(float(cost["transcript_usd"]), 0.020682)

    def test_a_seat_with_only_failed_requests_is_priced_at_zero_and_named(self):
        cost = self.priced(dead_seat=[record("m_dead", zero_usage())])
        self.assertEqual(float(cost["by_seat"]["dead"]["usd"]), 0.0)
        self.assertEqual(cost.get("seats_all_left_out"), ["dead"])

    def test_a_later_copy_holding_usage_is_not_dropped_behind_an_empty_one(self):
        self.refused("conflicting_duplicates", record("m_failed", zero_usage()),
                     record("m_failed", zero_usage(output_tokens=7)))

    def test_a_later_copy_with_other_usage_is_judged_by_itself(self):
        self.refused("unpriced_model", record("m_failed", zero_usage()),
                     record("m_failed", zero_usage(server_tool_use={"web_search_requests": 2})))

    def test_two_copies_of_a_priced_message_with_different_usage_are_refused(self):
        usage = {"input_tokens": 0, "output_tokens": 0, "cache_creation_input_tokens": 0,
                 "cache_read_input_tokens": 0}
        self.refused("conflicting_duplicates", record("m_two", usage, "claude-opus-5-5"),
                     record("m_two", dict(usage, output_tokens=1), "claude-opus-5-5"))

    def test_a_synthetic_record_without_the_known_fields_is_not_left_out(self):
        for usage in ({}, {"input": 5}, zero_usage(input_tokens=None)):
            with self.subTest(usage=usage):
                self.refused("unpriced_model", record("m_odd", usage))

    def test_a_synthetic_record_with_any_number_above_zero_is_not_left_out(self):
        for extra in ({"server_tool_use": {"web_search_requests": 1}}, {"iterations": [{"output_tokens": 3}]}):
            with self.subTest(extra=extra):
                self.refused("unpriced_model", record("m_more", zero_usage(**extra)))

    def test_a_negative_number_is_refused(self):
        for rec in (record("m_neg", zero_usage(server_tool_use={"web_search_requests": -1})),
                    record("m_neg", zero_usage(input_tokens=-1), "claude-opus-5-5")):
            with self.subTest(model=rec["message"]["model"]):
                self.refused("transcript_bad_usage", rec)

    def test_a_usage_or_token_of_the_wrong_type_is_refused_by_name(self):
        for usage in (None, 5, "none", zero_usage(input_tokens="5"),
                      zero_usage(cache_creation={"ephemeral_5m_input_tokens": "1"})):
            with self.subTest(usage=usage):
                self.refused("transcript_bad_usage", record("m_type", usage, "claude-opus-5-5"))

    def test_an_otel_token_of_the_wrong_type_is_refused_by_name(self):
        self.refused("otel_bad_tokens", otel_extra=[{"event": "api_request", "query_source": "agent",
                                                    "model": "claude-sonnet-5-5", "input_tokens": "5"}])

    def test_two_copies_of_a_message_with_different_models_are_refused(self):
        for first, second in (("claude-opus-5-5", "claude-sonnet-5-5"), ("claude-opus-5-5", "<synthetic>"),
                              ("<synthetic>", "claude-opus-5-5")):
            with self.subTest(first=first, second=second):
                self.refused("conflicting_duplicates", record("m_two", zero_usage(), first),
                             record("m_two", zero_usage(), second))

    def test_a_token_count_that_is_not_finite_is_refused_by_name(self):
        for bad in (float("nan"), float("inf"), float("-inf")):
            for name, rec in (
                    ("priced", record("m_fin", zero_usage(input_tokens=bad), "claude-opus-5-5")),
                    ("split", record("m_fin", zero_usage(cache_creation={"ephemeral_1h_input_tokens": bad}),
                                     "claude-opus-5-5")),
                    ("synthetic", record("m_fin", zero_usage(input_tokens=bad))),
                    ("synthetic, nested", record("m_fin", zero_usage(server_tool_use={"web_search_requests": bad})))):
                with self.subTest(bad=bad, record=name):
                    self.refused("transcript_bad_usage", rec)

    def test_an_otel_token_count_that_is_not_finite_is_refused_by_name(self):
        for bad in (float("nan"), float("inf")):
            with self.subTest(bad=bad):
                self.refused("otel_bad_tokens", otel_extra=[{"event": "api_request", "query_source": "agent",
                                                            "model": "claude-sonnet-5-5", "input_tokens": bad}])

    KNOWN = ("input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens")
    SPLIT = ("ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens")
    OTEL_COUNTS = ("input_tokens", "cache_creation_tokens", "cache_read_tokens", "output_tokens")

    def bad_counts_refused(self, bad, why):
        """bad in each transcript field, each split field and each OTEL count, one run per place."""
        for name in self.KNOWN + self.SPLIT:
            extra = {"cache_creation": {name: bad}} if name in self.SPLIT else {name: bad}
            with self.subTest(transcript=name):
                p = self.cost(record("m_bad", zero_usage(**extra), "claude-opus-5-5"))
                self.assert_refusal(p, "transcript_bad_usage", why)
        for name in self.OTEL_COUNTS:
            with self.subTest(otel=name):
                p = self.cost(otel_extra=[{"event": "api_request", "query_source": "agent",
                                           "model": "claude-sonnet-5-5", name: bad}])
                self.assert_refusal(p, "otel_bad_tokens", why)

    def assert_refusal(self, p, cause, why):
        self.assertNotIn("Traceback", p.stderr)
        self.assertEqual(p.returncode, 4, p.stderr or p.stdout[:200])
        self.assertIn("refused: %s:" % cause, p.stderr)
        self.assertIn(why, p.stderr)
        self.assertEqual(p.stdout.strip(), "")

    def test_a_float_token_count_is_refused_as_not_whole(self):
        for bad in (1.5, 5.0):
            with self.subTest(bad=bad):
                self.bad_counts_refused(bad, "not a whole number")

    def test_a_huge_token_count_is_refused_as_above_the_limit(self):
        for bad in (1000000001, 10 ** 400):
            with self.subTest(digits=len(str(bad))):
                self.bad_counts_refused(bad, "above 1000000000")

    def test_floats_that_add_up_to_infinity_are_refused(self):
        big = zero_usage(input_tokens=1e308)
        p = self.cost(record("m_inf1", big, "claude-opus-5-5"), record("m_inf2", big, "claude-opus-5-5"))
        self.assert_refusal(p, "transcript_bad_usage", "not a whole number")

    # Guard: holds before and after the change.
    def test_guard_a_count_at_the_limit_is_read(self):
        self.assertIsNone(ledger.bad_usage(zero_usage(input_tokens=1000000000), False))


class WriteSplit(unittest.TestCase):
    def test_a_split_above_the_total_is_kept_as_recorded_and_listed(self):
        tokens, unsplit = ledger.tokens_of({"cache_creation_input_tokens": 100, "cache_creation": {
            "ephemeral_5m_input_tokens": 100, "ephemeral_1h_input_tokens": 50}})
        self.assertEqual((tokens["write_5m"], tokens["write_1h"], unsplit), (100, 50, True))

    # Guard: holds before and after the change.
    def test_guard_a_split_below_the_total_fills_the_five_minute_count(self):
        tokens, unsplit = ledger.tokens_of({"cache_creation_input_tokens": 100, "cache_creation": {
            "ephemeral_5m_input_tokens": 10, "ephemeral_1h_input_tokens": 50}})
        self.assertEqual((tokens["write_5m"], tokens["write_1h"], unsplit), (50, 50, True))

    def test_a_one_hour_count_above_the_total_keeps_the_split_as_recorded(self):
        for total, five, hour in ((0, 0, 740), (10, 10, 740), (100, 0, 159)):
            with self.subTest(total=total, five=five, hour=hour):
                tokens, unsplit = ledger.tokens_of({"cache_creation_input_tokens": total, "cache_creation": {
                    "ephemeral_5m_input_tokens": five, "ephemeral_1h_input_tokens": hour}})
                self.assertEqual((tokens["write_5m"], tokens["write_1h"], unsplit), (five, hour, False))
                self.assertGreaterEqual(min(tokens.values()), 0)


class MeterCli(unittest.TestCase):
    def test_the_fixture_has_an_unmeasured_supervisor_so_cost_refuses_it(self):
        p = subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "meter.py"), "cost", RUN, "--otel", OTEL],
                           capture_output=True, text=True)
        self.assertEqual(p.returncode, 4, p.stderr)
        self.assertIn("unmeasured_seat: sup", p.stderr)
        self.assertEqual(p.stdout.strip(), "")


if __name__ == "__main__":
    unittest.main()
