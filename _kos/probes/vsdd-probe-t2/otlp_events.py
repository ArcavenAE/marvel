#!/usr/bin/env python3
"""Turn the collector's OTLP/HTTP JSON posts into meter.py's OTEL input.

Reads every file in DIR, one post per file, and prints one JSON line per
api_request log record. It reads only the fields it prints: other attributes
can hold account details. Any input it cannot read in full refuses the whole
directory: nothing is printed and the exit status is 4.
Probe-local: standard library only, no network, writes nothing.

    python3 -I -B otlp_events.py DIR > OTEL.jsonl
"""
import json
import os
import re
import sys

REFUSED = 4
TOKENS = ("input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens")
# output key -> OTLP attribute
TEXT = (("model", "model"), ("query_source", "query_source"),
        ("session_id", "session.id"), ("timestamp", "event.timestamp"))
WANTED = frozenset(TOKENS) | {name for _, name in TEXT} | {"event.name"}
SIGNALS = ("resourceLogs", "resourceMetrics", "resourceSpans")
COUNT = re.compile(r"[0-9]{1,10}")
MAX_TOKENS = 1000000000  # the same ceiling meter.py applies


class Refused(Exception):
    """Names the file and the field, never a value read from the post."""


def items(node, key, where):
    """A repeated field: absent means empty, anything but a list of objects refuses."""
    found = node.get(key, [])
    if not isinstance(found, list) or not all(isinstance(x, dict) for x in found):
        raise Refused("%s: %s is not a list of objects" % (where, key))
    return found


def log_records(path, name):
    if not os.path.isfile(path):
        raise Refused("%s: not a regular file" % name)
    try:
        with open(path, "rb") as f:
            post = json.loads(f.read())
    except (ValueError, RecursionError):
        raise Refused("%s: not JSON" % name)
    if not isinstance(post, dict) or not any(k in post for k in SIGNALS):
        raise Refused("%s: not an OTLP post (no %s)" % (name, ", ".join(SIGNALS)))
    for resource in items(post, "resourceLogs", name):
        for scope in items(resource, "scopeLogs", name):
            yield from items(scope, "logRecords", name)


def wanted_attributes(record, name):
    found = {}
    for attr in items(record, "attributes", name):
        key = attr.get("key")
        if not isinstance(key, str) or key not in WANTED:
            continue
        if key in found:
            raise Refused("%s: attribute %s appears twice" % (name, key))
        value = attr.get("value")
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


def is_api_request(record, attrs):
    # either mark is enough, so a record that carries only one is not dropped
    body = record.get("body")
    return (text(attrs, "event.name") == "api_request"
            or (isinstance(body, dict) and body.get("stringValue") == "claude_code.api_request"))


def event(attrs, name):
    out = {"event": "api_request"}
    for key, attribute in TEXT:
        out[key] = text(attrs, attribute)
    if out["model"] is None:
        raise Refused("%s: api_request record has no model" % name)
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
    events, records, seen, repeats = [], 0, set(), 0
    for name in names:
        try:
            for record in log_records(os.path.join(directory, name), name):
                records += 1
                attrs = wanted_attributes(record, name)
                if not is_api_request(record, attrs):
                    continue
                events.append(event(attrs, name))
                whole = json.dumps(record, sort_keys=True)
                repeats += whole in seen
                seen.add(whole)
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
    if repeats:
        # an exporter retry looks like this; the events are kept, since nothing is dropped here
        print("warning: %d api_request record(s) repeat an earlier one exactly and are counted again"
              % repeats, file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
