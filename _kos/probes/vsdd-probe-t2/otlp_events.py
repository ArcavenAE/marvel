#!/usr/bin/env python3
"""Turn the collector's OTLP/HTTP JSON posts into meter.py's OTEL input.

Reads every file in DIR, one post per file. 
The converter parses complete files and emits only the listed fields. It
retains recognized API-request records, including repeats; supported
non-billing records are skipped. Session and timestamp are retained for
inspection but are not used by the meter to bind events to a run.
Completeness and run membership require separate verified collection
evidence.
A refused directory prints nothing and exits 4.
Probe-local: standard library only, no network, writes nothing.

    python3 -I -B otlp_events.py DIR > OTEL.jsonl
"""
import collections
import json
import os
import re
import sys

REFUSED = 4
TOKENS = ("input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens")
# output key -> OTLP attribute
TEXT = (("model", "model"), ("query_source", "query_source"),
        ("session_id", "session.id"), ("timestamp", "event.timestamp"))
WANTED = frozenset(TOKENS) | {name for _, name in TEXT} | {"event.name", "request_id"}
SIGNALS = ("resourceLogs", "resourceMetrics", "resourceSpans")
BODY_PREFIX = "claude_code."
COUNT = re.compile(r"[0-9]{1,10}")
MAX_TOKENS = 1000000000  # the same ceiling meter.py applies


class Refused(Exception):
    """Names the file and the field, never a value read from the post."""


def items(node, key, where, required=False):
    """A repeated field: anything but a list of objects refuses, and so does absence when required."""
    if required and key not in node:
        raise Refused("%s: %s is missing" % (where, key))
    found = node.get(key, [])
    if not isinstance(found, list) or not all(isinstance(x, dict) for x in found):
        raise Refused("%s: %s is not a list of objects" % (where, key))
    return found


class Twice(ValueError):
    pass


def unique(pairs):
    found = dict(pairs)
    if len(found) != len(pairs):
        raise Twice()
    return found


def bare(word):
    raise ValueError(word)  # NaN and Infinity are not JSON


def log_records(path, name):
    if not os.path.isfile(path):
        raise Refused("%s: not a regular file" % name)
    try:
        with open(path, "rb") as f:
            post = json.loads(f.read(), object_pairs_hook=unique, parse_constant=bare)
    except Twice:
        raise Refused("%s: a JSON key appears twice" % name)
    except (ValueError, RecursionError):
        raise Refused("%s: not JSON" % name)
    if not isinstance(post, dict) or not any(k in post for k in SIGNALS):
        raise Refused("%s: not an OTLP post (no %s)" % (name, ", ".join(SIGNALS)))
    held = 0
    for resource in items(post, "resourceLogs", name):
        for scope in items(resource, "scopeLogs", name, required=True):
            for record in items(scope, "logRecords", name, required=True):
                held += 1
                yield record
    if "resourceLogs" in post and not held:
        raise Refused("%s: a logs post holds no log record" % name)


def wanted_attributes(record, name):
    found = {}
    for attr in items(record, "attributes", name):
        key = attr.get("key")
        if not isinstance(key, str) or key not in WANTED:
            continue
        if key in found:
            raise Refused("%s: attribute %s appears twice" % (name, key))
        value = attr.get("value")
        if isinstance(value, dict) and len(value) > 1:
            raise Refused("%s: attribute %s has more than one value" % (name, key))
        found[key] = value if isinstance(value, dict) else {}
    return found


def text(attrs, key):
    value = attrs.get(key, {}).get("stringValue")
    return value if isinstance(value, str) and value else None


def count(attrs, key, name):
    value = attrs.get(key)
    if value is None:
        raise Refused("%s: api_request record has no %s" % (name, key))
    # OTLP JSON may carry integers as strings
    raw = value.get("intValue", value.get("stringValue"))
    if type(raw) is int:
        number = raw
    elif isinstance(raw, str) and COUNT.fullmatch(raw):
        number = int(raw)
    else:
        number = -1
    if not 0 <= number <= MAX_TOKENS:
        raise Refused("%s: %s is not a token count" % (name, key))
    return number


def is_api_request(record, attrs, name):
    # either mark is enough, so a record that carries only one is not dropped
    body = record.get("body")
    body = body.get("stringValue") if isinstance(body, dict) else None
    marks = {text(attrs, "event.name")}
    if isinstance(body, str) and body.startswith(BODY_PREFIX):
        marks.add(body[len(BODY_PREFIX):])
    marks.discard(None)
    if len(marks) > 1:
        raise Refused("%s: a record's event.name and body disagree" % name)
    if not marks:
        raise Refused("%s: a log record has no readable event name" % name)
    if marks == {"api_request"}:
        return True
    if any(key in attrs for key in TOKENS):
        raise Refused("%s: a record has token counts and no api_request mark" % name)
    return False


def event(attrs, name):
    out = {"event": "api_request"}
    for key, attribute in TEXT:
        out[key] = text(attrs, attribute)
    if out["model"] is None:
        raise Refused("%s: api_request record has no model" % name)
    # meter.py groups by source and cannot order an unnamed one beside a named one
    if out["query_source"] is None:
        raise Refused("%s: api_request record has no query_source" % name)
    for key in TOKENS:
        out[key] = count(attrs, key, name)
    return out


def convert(directory):
    """-> (events, files read, log records read, records seen more than once)"""
    try:
        names = sorted(os.listdir(directory))
    except OSError:
        raise Refused("%s: not a readable directory" % directory)
    if not names:
        raise Refused("%s: no files" % directory)
    events, records, seen, repeats = [], 0, {}, 0
    for name in names:
        try:
            for record in log_records(os.path.join(directory, name), name):
                records += 1
                attrs = wanted_attributes(record, name)
                if not is_api_request(record, attrs, name):
                    continue
                found = event(attrs, name)
                events.append(found)
                # a resend can differ in its observed time or attribute order, so go by the request
                request = text(attrs, "request_id")
                key = (found["session_id"], request) if request else json.dumps(record, sort_keys=True)
                priced = [found[k] for k in ("model",) + TOKENS]
                if key in seen:
                    if seen[key] != priced:
                        raise Refused("%s: a request_id repeats with another model or token count" % name)
                    repeats += 1
                seen[key] = priced
        except OSError:
            raise Refused("%s: cannot be read" % name)
    if not events:
        raise Refused("%s: no api_request record in %d file(s)" % (directory, len(names)))
    return events, len(names), records, repeats


def main(argv):
    if len(argv) != 1:
        print("usage: otlp_events.py DIR", file=sys.stderr)
        return 2
    try:
        events, files, records, repeats = convert(argv[0])
    except Refused as e:
        print("refused: %s" % e, file=sys.stderr)
        return REFUSED
    for e in events:
        print(json.dumps(e, sort_keys=True))
    print("files=%d records=%d events=%d" % (files, records, len(events)), file=sys.stderr)
    sources = collections.Counter(e["query_source"] for e in events)
    print("sessions=%d query_sources=%s" % (len({e["session_id"] for e in events if e["session_id"]}),
                                             json.dumps(sources, sort_keys=True)), file=sys.stderr)
    if repeats:
        # an exporter retry looks like this; the repeats are retained
        print("warning: %d api_request record(s) repeat an earlier request and are counted again"
              % repeats, file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
