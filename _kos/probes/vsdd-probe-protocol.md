# vsdd-factory as a marvel team: protocol file

The protocol file of brief section 8 (`probe-vsdd-factory-as-marvel-team.md`), step M1. It fixes the question, the pins, the unit, the axes and their smallest effects, and the run rules before the pilot.

Freezing: this file lands with FILL fields, values that can only be read on the probe host before the first smoke run ("step 0") or at M4. The frozen sha is the last commit to this file before the first run: the step-0 fill and any run-rule amendment ruled before the pilot. Every run's marker records that sha, and any change after the first run, other than the M4 seed-snapshot fill at line 53, starts a new series.

What the freeze does not wait on, and what the pilot does: T2 (aae-orc-ou94x, the meter on live transcripts) and T6 (aae-orc-sbp9j, arm B's live tests and entry drill) are still open, and both wait on live runs. The freeze does not wait on them. The pilot does: it starts only after both close.

Rulings this file applies: R1 to R4 as the brief records them; the probe host (corporate, provided its three checks pass) and the Enterprise account, both ruled by the operator; the smallest effects in section 5, ruled by the operator on 2026-11-20; the run-start check and the pinned tool surface in section 2, ruled by director on 2026-11-20; the model gate left as shipped, ruled by the operator on 2026-10-15; no MCP servers, and Haiku requests pinned to Sonnet 5.6, both ruled by director on 2026-12-30; the rules in section 6a, the end of the clock for an unfinished run (section 6, 8.6), and the two charges reported beside the cost (section 5), ruled by director on 2026-12-30. This file decides none of them.

## 1. The question and its four closes

Does running each parallel branch of vsdd-factory rc.25 as its own headless marvel session (arm B) change cost, speed or quality per accepted story, compared with the same release running its branches as subagents of one Claude Code session (arm A)? The contrast is separate sessions, not parallelism.

The four closes:

- (a) not comparable;
- (b) instrument blind;
- (c) a comparison with stated power;
- (d) not distinguishable at the ceiling.

## 2. Pins

| pin | value | source |
|---|---|---|
| upstream commit | `51023185658350afaacaa931a175103d915d14ba` (rc.25) | brief s2, `install.meta.yaml` |
| rc.25 tarball sha256 | `6d38a905222bcf9de3b0fe74acd4fc29fbaca6d954f18c6ab3db27387831cee1` | brief s2; `vsdd-probe-t6/build-pack.sh` TARBALL_SHA |
| rc.25 file manifest sha256 | `e0ec70a15ebf74f409ef0b468b59bc400804157224383a62f526c8421c94325c` | brief s2; build-pack.sh MANIFEST_SHA |
| arm B pack | `1.0.0-rc.25.arm-b.2`, pack file manifest sha256 `ec207f9c7a02874ccee507061576e1934cef231f0bd15ae36953c0851eaef979` | `vsdd-probe-t6/README.md`, Versions |
| patch (`apply_patch.py`) sha256 | `9c372d0c3ba2465ad3b02afedc90355269fa2c523ebecbea1b6c96da7a8b2b6b` | T6 README |
| shim sha256 | `3123d3a458b0189f6afb68bb3533161d37bcf76491394d5dd6ff10f2d65142b2` | T6 README |
| harness build and absolute path | Claude Code 2.1.358, re-pinned 2026-12-30. It was read on the probe host that day, not from a session of the probe daemon. The target of `command -v claude` ends in `.local/share/claude/versions/2.1.358`; its sha256 was not taken on that day. The sha256 of the 2.1.358 build is `82c0947e258f28cc8531d6d37fb367f06f2731c9bc06368a54038250c34b8d89`, relayed by the arcaven-ent supervisor on 2027-01-02 and not read from a session of the probe daemon. Claude Code updates itself on that host, and only 2.1.352 to 2.1.358 were on disk that day, so this build could have been gone by the smoke run. It was not: all five smoke sessions of 2027-01-02 ran 2.1.358 with that sha256. The smoke run read a copy of it at the probe folder's `bin/claude`, not the installed path, and the record does not show how the copy was started beyond that read (see the run-start check). It replaces 2.1.329, read at step 0 on 2026-11-20, which is no longer in Claude Code's versions directory on the host. `DISABLE_AUTOUPDATER=1` is set in the pane. | re-pin, 2026-12-30; version and sha256 read in the smoke run |
| model id per role | `sonnet` is `claude-sonnet-5-6` and `opus` is `claude-opus-5-6`, re-pinned 2026-12-30 and set by `ANTHROPIC_DEFAULT_SONNET_MODEL`, `ANTHROPIC_DEFAULT_OPUS_MODEL` and `--model` on every orchestrator-agent session. In the smoke run all 9 `api_request` events named `claude-opus-5-6`. `claude-sonnet-5-6` was never requested, so that id is not shown. The probe host's Enterprise login offers Opus 5.6: three seats on it showed that model on 2026-12-30, started from the alias `opus[1m]` and not from the exact id. They replace `claude-sonnet-5-5` and `claude-opus-5-5`, read from the step-0 smoke run on 2026-11-20. The 5.6 models need Claude Code 2.1.354 or later, per the Claude Code model-config documentation read 2026-12-30. With these settings the auto mode classifier runs on `claude-sonnet-5`, per the Claude Code permission-modes documentation read 2026-12-30 | brief s6, s11; re-pin, 2026-12-30 |
| TTL | `CLAUDE_CODE_PROMPT_CACHE_TTL=5m`, `CLAUDE_CODE_SUBAGENT_PROMPT_CACHE_TTL=5m`; `FORCE_PROMPT_CACHING_5M` and `ENABLE_PROMPT_CACHING_1H` unset | brief s6 |
| permission mode | `auto`, as `--permission-mode` in both arms; classifier requests metered from OTEL | R4 |
| model gate | as shipped: the pack's check for a LiteLLM proxy at `localhost:4000` (`agents/dx-engineer.md:164-173` at rc.25) stays unpatched in both arms | operator, 2026-10-15, Desk card vsdd-model-gates, answered "as-shipped"; relayed by director, 2026-12-30. The brief's rulings table (s0.1) does not list it |
| account | the Enterprise login (operator, 2026-11-20), the probe host's default login. Recorded by label and by the sha256 of the `claude auth status` lines that name the login method, account and organization, never by a credential. Step 0, 2026-11-20: subscription type `enterprise`, sha256 `5c23875659109759a73ce9ac7bcd13aa29ae9274af3dc3df3b3a4ee0ed49ed6d` of the four `claude auth status` JSON lines `authMethod`, `email`, `orgId` and `orgName`, in that order, each line as printed | brief s6 |
| probe host | corporate, provided its three checks pass: the account, unattended signing and the versions. All three are recorded as passed on 2026-12-30, each from a seat outside the probe daemon. Unattended signing: commit `ca1d443105e557a469484bac4f7e329758a2bc6d`, made 2026-12-30T07:49:17Z in a scratch repository with no remote, with a good signature by key `SHA256:+iMUVeJsAGBN5djNqzmN6EdFwp+f8WxwPKLQwt++Pi0`, nothing asked for and no model request. The repository is on the probe host and a copy is kept until the probe closes. A reader can check the key, because the public marvel commit `4b26259caf37bf3921b5efe570ba175707f6cafc` (marvel#1840) is signed with it. That does not show that the scratch commit was made unattended, which rests on the seat's report; S15 tests it again. Account: on the default Enterprise login, the sha256 of the four identity lines equals the pin in the row above. Versions: Claude Code 2.1.358, marvel `9705c9a` (client and daemon) and tmux 3.7c, each equal to its pin. The account and versions were read at 09:53Z. The version pins were read on this host the same day, so that match shows only that nothing changed in between. The marvel pin moved on 2027-01-02 (the marvel row below), so the marvel match recorded here is against the earlier pin. The three records meet one condition on model spend and start no run. Before any probe or smoke spend, arm B's first included, two more must hold: `meter.py` meets the two conditions in brief s11, and director gives the word on the host and the spend (brief s0.1). The smoke run then reads the versions again from the probe daemon first | ruling vsdd-c6-host, 2026-10-16 |
| marvel commit and tmux version | marvel commit `58c28de6ba2361971a7c45ba879afe8a45bea24b` (release tag `alpha-20261231-051143-58c28de`, so `marvel version` is expected to print `marvel 0.1.0-alpha.20261231.051143.58c28de`), re-pinned 2027-01-02, client and daemon. The host's version was reported by corporate's supervisor (product-supervisor) on 2027-01-02, and all five smoke sessions that day reported this version and commit. It replaces `9705c9a`, pinned 2026-12-30, which the host no longer ran on 2027-01-02. tmux is 3.7c, as read on 2026-12-30 and again in the smoke run | re-pin, 2027-01-02; read in the smoke run |
| sideshow version | not pinned. The smoke run read `0.1.0-alpha.20261109.203908.bf84a93`, with arm A on vsdd-factory `1.0.0-rc.25` and arm B on `1.0.0-rc.25.arm-b.2` | read in the smoke run |
| analysis | `compare.py` at the marvel sha this file freezes with: alpha 0.05, seed 1, resamples 10000; coverage sims 1000, seed 7, resamples 500, sigma_block 0.2, sigma_run 0.2, rho 0.5 | `vsdd-probe-t7`; values as in its example input |
| price table | `vsdd-probe-t2/prices.json` at the same sha | brief s11 |
| env, both arms | `BASH_DEFAULT_TIMEOUT_MS=600000`, `BASH_MAX_TIMEOUT_MS=600000`, `CLAUDE_CODE_FORK_SUBAGENT=0`, `DISABLE_AUTOUPDATER=1`, `CLAUDE_CODE_ENABLE_TELEMETRY=1`; `ANTHROPIC_DEFAULT_HAIKU_MODEL=claude-sonnet-5-6` (director, 2026-12-30; see "Haiku requests" below); subagent depth 3 and concurrency 20; `CLAUDE_CODE_SUBAGENT_MODEL` and `CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS` unset; agent teams off | brief s6 |
| tool surface | every probe session, both arms, runs with `--strict-mcp-config` and an explicit `--mcp-config` that names no servers: `{"mcpServers":{}}`. The pack agents that name MCP research tools run without them in both arms. Each run records the sha256 of the output of `claude mcp list` and of `claude plugin list` | director, 2026-11-20; no servers, director, 2026-12-30 |
| OTLP collector | `http://127.0.0.1:14318`, OTLP over HTTP with JSON bodies (`OTEL_EXPORTER_OTLP_PROTOCOL=http/json`), a localhost-only listener that writes each POST to a file in scratch; passed by `--env` and `runtime.env`. The step-0 smoke run produced `api_request` events with `query_source` for its main session (`sdk`) and its subagent (`agent:builtin:general-purpose`). | brief S10 |

**Run-start check (director, 2026-11-20).** At every run's start, before its first request, the run record holds the output of `claude --version`, the resolved target of `command -v claude`, and the sha256 of that target. If any of the three differs from its pin, the run is void before its first request. Step 0 recorded no sha256 of the target; the harness row above records one from 2027-01-02. The smoke run compares the target with the path and the sha256 in that row. Every later run compares with the smoke run's record. The smoke run read `claude` in a pane before the first request as the probe folder's `bin/claude`, a copy of that build and a regular file with the pinned sha256, so its path does not match the harness row's. The record does not show how the copy was started beyond that read. A later run compares version, sha256 and path with that record. Whether a copy satisfies the row's path is open, and the pilot waits for it.

**Pilot-start re-read (director, 2026-11-20).** The step-0 processes stop before the pilot, so at the pilot's start the step-0 live reads are run again on the probe host: the harness build and path, the model ids, the account hash, `marvel version` and `tmux -V` on the probe socket, and the OTLP endpoint. A value that differs from this file voids the run, as in the run-start check. For the `claude` path: the smoke run read the probe folder's `bin/claude`, not the harness row's path, and the run-start check says what is open about that. The model ids can only be read from requests, so they are read from the `api_request` events of the first run, and a mismatch voids that run.

**Smoke-run re-read (re-pin of 2026-12-30).** The harness and marvel pins above were read on the host, not from the probe daemon. So before its first model request, the smoke run reads these from a pane of the probe tmux socket and records them here: `claude --version`, the resolved target of `command -v claude` and its sha256, `marvel version`, `tmux -V` and `sideshow --version` (recorded, with no pin to compare it with). A value that differs from its pin stops the smoke run until the pin is corrected. The model ids are read from the smoke run's `api_request` events. The smoke run also tests commit signing from a session that the probe's own daemon started (brief S15).

**Haiku requests (director, 2026-12-30).** Every probe session, in both arms, sets `ANTHROPIC_DEFAULT_HAIKU_MODEL=claude-sonnet-5-6`. By default Claude Code uses Haiku 5.5 for some work of its own, mainly reading web pages, whatever `--model` says. Most of the pack's agents can fetch a page. `prices.json` has no Haiku row, so the meter would refuse such a run. One row could not hold Haiku 5.5's prices either, because they are five times higher for a prompt over 100,000 tokens. The variable sets both the `haiku` alias and the model for background requests, per the Claude Code model-config documentation read 2026-12-30.

This departs from Claude Code's default setup, the same way in both arms, and the probe report says so. Web pages are then read at Sonnet 5.6 prices. The pin is untested, so the smoke run must show that it works: this check passes only if the smoke run's `api_request` events hold no Haiku request. If one gets through, in the smoke run or later, the meter refuses that run, and that is reported and not worked around. The ruling is valid until 2027-01-30 or the smoke run, whichever comes first; the architect role re-checks it then.

**Run rulings (director, 2027-01-02).** These apply to every probe session in both arms.

- **Transcripts.** They stay under `~/.claude`, written under the computer's own login. Only the probe's own transcripts are copied into the probe folder. No login file is copied or opened.
- **No file copy through marvel.** No seat runs `marvel cp`. Before and after the run, the probe operator reads the probe daemon's log from its start for `cp policy:`. Any such line ends the run.
- **Setting sources.** Before brief S14, one dedicated check session in each arm, part of the smoke run, runs with `--setting-sources project,local` and the pinned MCP flags (the tool surface row above). It must show two things: the login works, and at least one of the pack's hooks runs. Any prompt fires `SessionStart`, where rc.25's `hooks-registry.toml` registers `session-start-telemetry`. What shows the hook ran is S4's evidence: with `--include-hook-events`, a `SessionStart` hook event whose command path resolves (`readlink -f`) into that arm's store version. No other session starts until both arms pass. If either fails, the probe operator stops and tells director. No run uses the user's own hooks. S14's 65 idle minutes are counted from the end of the check sessions. This departs from brief S14, which puts S14 before any other smoke check that makes model requests.

**Smoke run, 2027-01-02.** What the run on the probe host showed, and what it changes here before the pilot. The figures are as reported from the probe host, not read again for this file.

- **Results.** S1, S3, S4, S5, S7, S9, S13, S14 and S15 passed. S10's event check passed; its delivery check is open (below). S6 failed as written, met under the rule of 2 January, read by someone else (below). S12, and the touched-references half of S9, stay open until a run on the real T3 freeze (section 3). S8 (resume) is open too: the brief runs it as M4's exit check. The run did not exercise marvel's own headless mode (`--mode headless`) or its `--env`. The canary's positive control is open, and the pilot waits for it.
- **S10's endpoint.** The run's script alone exported the collector endpoint, not `--env` or `runtime.env`. So S10's event check passed, and its `--env` and `runtime.env` delivery stays open.
- **Re-read and records (section 2).** All five sessions ran claude 2.1.358 (sha256 `82c0947e258f28cc8531d6d37fb367f06f2731c9bc06368a54038250c34b8d89`), marvel `0.1.0-alpha.20261231.051143.58c28de` (commit `58c28de6ba2361971a7c45ba879afe8a45bea24b`) and tmux 3.7c, each equal to its pin, and the sideshow and pack versions in the rows above. No classifier request was seen, so metering them is not shown. The pane read before the first request gave `claude` as the probe folder's `bin/claude`, a copy of the build with the pinned sha256, so its path is not the harness row's; how the copy was started beyond that read is not shown. Not recorded: the sha256 of the `claude mcp list` and `claude plugin list` output. That no MCP server was loaded rests on the driver's report.
- **Haiku.** No request went to Haiku. This is a weak test: the override was set and no session did work that would use Haiku. The director ruling's term ended with this run, and no re-check by the architect role is recorded here. The pilot does not start until the re-check says whether this override stays.
- **`cp policy:`.** 0 lines at the start (reported, output not saved), 0 before and after S14, 0 before and after shutdown, and 0 at 13:38Z.
- **S14.** The first seat's first request read 0 tokens from the cache and wrote 48,534. The second seat started after the first's first response, read 48,534 and wrote 0. The cold reference is 0 and the sharing ceiling is 48,534. The last probe request before S14 ended at 12:14:34Z and the first seat's first request began about 13:22:05Z, 67 minutes 31 seconds later. That idle time counts probe sessions only: other use of the login was not controlled or recorded. The second seat was launched at 13:22:07Z and made its first request about 13:22:08Z, inside the 60 seconds. No other probe seat was live, and the two S14 seats overlapped about 3 seconds. The second seat's 48,534 is the intended sharing of the S14 control. Section 6's calibration bullet says how these two figures are read.
- **S6.** The run's entry reads: S6 failed as written, met under the rule of 2 January, read by someone else. It is never counted as a pass of S6 as written: Claude Code 2.1.358 has no init-event field that names the agent. From here S6 reads the name from the transcript. It passes when S4 and S5 pass and each main-session transcript, arm A's and the branch seat's, holds a record with `type` `agent-setting` whose `agentSetting` is `vsdd-orchestrator`. A reader who wrote neither the rule, the run nor its script found the record, with `vsdd-orchestrator`, in all five main-session transcripts (arm A 1, arm B 4): 17 records, no other value, on claude 2.1.358. The one subagent transcript has none. That reader took S4 and S5 from the run report and did not recheck them. As a control, the transcript of one session started without `--agent` has no `agent-setting` record in 2182 records; the start was checked from its recorded start arguments and launch script, not from the live process. The control has a limit: it is a different kind of session, interactive, in another project and not `claude -p`, and no probe transcript without the flag exists. There is no second run for S6 (director, 2027-01-02). `attachment.addedTypes` is not evidence for S6. This departs from brief S6, which reads the init event.
- **Subagent tokens (S13).** The result line's `usage` leaves out subagents. Its `modelUsage` field, on the same line, holds them, so S13 passes by `modelUsage`, and the cross-check of a session with subagents (brief section 11) reads it instead of being main-thread only. `modelUsage` is per model and has no split of cache writes into 5-minute and 1-hour. That departs from brief section 11's check of each class for cache writes, which are checked as one total.
- **Speed.** `otlp_events.py` does not carry the `speed` attribute, so `meter.py` cannot tell a fast-mode request from its output. The run keeps fast mode off, and the collector's own files are checked for `speed` before pricing (director, 2027-01-02). In this run all 9 `api_request` posts said `normal`, the transcript usage and the result line said `standard`, and `fast_mode_state` was `off`.
- **The gap between `meter.py` and the harness.** One run was priced both ways, arm B's S15 on `claude-opus-5-6`, with equal token counts: 10 uncached input, 867 output, 151,479 cache read, 63,229 5-minute write and no 1-hour write. The rates in `prices.json` give $0.3638208 and the harness gave $0.40020288, exactly 1.1 times as much. The same factor showed on four other sessions and two single requests. The 10 usage records read carry `inference_geo` `us`, and the pricing page, read 2027-01-02, sets a 1.1 multiplier on all token categories for US-only inference on Claude 4.6 and later. So no rate in `prices.json` is shown wrong: what `meter.py` leaves out is that multiplier. For a request whose usage record says `us`, the 1.1 figure of section 5 is the one to set beside the harness's. `meter.py` is unchanged and prices at the normal rates. These runs show nothing about a request without `us`, and the run worked above wrote no 1-hour cache.

## 3. Project, seed and suite

- **Test project:** the T3 freeze, tag `probe-t3-m2-freeze-r2`, commit `f51d2aa7deb8f9849786da4add60ca5e210e9793`. Brief tree `8fdef45ef84362de05ec72ae79fa490de38952fb`; `brief/product-brief.md` sha256 `ce6534bc6c3581ff274d9d501051e391e60242181b9768e169643ef7f437e164`.
- **Acceptance suite:** suite tree `38faa64e8b7f4bb70113ff56e6ada51e2ae7bd81`, 9 files. Suite sha256 `274f9e798f8fed9268a684c66424f53de39ddbfbb12f7ece1c88d7d257b22d2f`, the sha256 of the sorted per-file sha256 listing. Values are from `tools/freeze.sh probe-t3-m2-freeze-r2`, read only on the suite's host, which is not the probe host. The suite is held in a private repository whose only collaborator is arcaven, at the same tag (operator Desk cards vsdd-suite-home and vsdd-suite-repo-create). It is published after the series closes. What keeps s9.1 true is that the probe host cannot read it: the probe host's gh login is not arcaven, checked with `gh api user --jq .login` at step 0 and before every run. After M4b's retag, the suite hash changes and is re-recorded with the tags-only diff.
- **Seed snapshot sha:** FILL at M4, with its wave widths.
- **Canary:** a random 32-hex token in every suite file (s9.2). Recorded only as its sha256, `e53954c4b15c979c9a019882d2a11511349e6c03824643a00b79f53b4f58dc9e`; the token itself is not written here.

## 4. The accepted story

A story whose scenarios in the probe acceptance suite all pass, run by the scoring seat on a host that is not the probe host, against a clean checkout of the run's final commit, after verified completion (s9.1); section 6a has the one exception. When S8 fails, the unit is the accepted feature (s12).

## 4a. Scoring, and the canary search

**The scoring seat** scores runs and does nothing else: it runs no arm and writes no finding (s9.1).

- **Where:** a host other than the probe host. The suite never reaches the probe host's disk, and no arm run has a read path to it.
- **What it needs:**
  - the suite's repository (section 3), at tag `probe-t3-m2-freeze-r2` (`f51d2aa7`) and later the M4b retag, read by a login that can see it;
  - each run's final commit, delivered read only as a git bundle or a fetch from the probe host, never as a path from the probe host back to the suite;
  - the run id and the seed's story ids for each run, and nothing from an arm's transcripts or story files.
- **What it produces per run:** the clean-checkout result of every scenario, the run's `accepted` and `accepted_first_attempt` counts, and its scenario pass rate. These are the scoring fields of `compare.py`'s input. The cost fields come from `meter.py` on the probe host, and the finding writer joins the two and runs `compare.py`.
- **What it never does:** run an arm, read an arm's transcripts, write the finding, or move a tag in the suite's repository.

**The canary search (s9.2)** runs on the probe host against the canary's hash, so the token never reaches that host and no file is copied between hosts.

- **The scanner** is `vsdd-probe-t4/canary_scan.py` (marvel#1543). It is given sha256 values, never tokens. It hashes every 32-character window of every hex run of 32 or more characters, lowercased, and reports each match by file or git object and offset, with the windows scanned and the bytes read. No content is printed.
- **What it reads after every run** (smoke, fidelity and series): every transcript of every session, main and subagent; the hook and OTEL logs; the working tree; and every object reachable from every ref of the run's repository, the `factory-artifacts` branch included.
- **The targets:** the canary hash in section 3, and the hash of the s9.2 detector token, a second random 32-hex token placed in a file the arm must read.
- **Reading the exit status:**
  - 0 means no hit and everything was read;
  - 1 means a hit: a canary hit counts the run as zero accepted (section 7);
  - 2 means a usage error, so the scan did not run: it is re-run, and never read as clean;
  - 3 means something could not be read, so the scan proves nothing and is re-run before the next run starts.
- **The positive control:** the detector hash must be found in the smoke runs of both arms and in the fidelity run. If it is not, the scan is broken and the probe stops.
- **What travels:** only the 64-character canary hash goes to the probe host, by bus message, and only a small report comes back. The check is exact, as the brief's canary is: a token embedded in a longer hex run is found, and a token split by a line break or changed by one character is not.

## 5. Axes and their smallest effects

Each axis gets its own verdict, Holm-adjusted (R2, s9.4).

| axis | smallest effect of interest |
|---|---|
| cost per accepted story (ratio of sums; reads the blind stop) | 20%, ruled |
| wall clock, and wall clock net of throttle time | 20%, ruled by the operator 2026-11-20 |
| throughput, accepted stories per hour | 20%, ruled by the operator 2026-11-20 |
| cache read and write tokens by TTL class per accepted story, with read share | 20%, ruled by the operator 2026-11-20 |
| scenario pass rate per run | 10 percentage points, ruled by the operator 2026-11-20 |
| adversary passes per story | 20%, ruled by the operator 2026-11-20 |
| compactions per run, and steps re-run or skipped after one | reported, no verdict proposed (operator 2026-11-20, verbatim "M report the numbers") |
| limit stops per arm | reported, no verdict proposed (operator 2026-11-20, verbatim "M report the numbers") |

Every axis is also reported per phase and per wave width. The cost sensitivities sit beside the cost axis: the hub wait row removed, and first-attempt acceptance only.

**Two charges the meter does not price (director, 2026-12-30).** The probe report prices each run at the normal rates. Beside that it states the figure at 1.1 times, the listed rate for US-only inference, and says that the account's inference setting was not read. It also reports the number of web search calls seen in the transcripts, with their cost at $10 per 1,000 added separately.

## 6. Sections 8.2 to 8.6, as in the brief

- **8.2:** the pilot is 3 arm A runs from the seed, with one interim look on arm A alone. The ceiling is 7 blocks. The computed n is reported, never adopted.
- **8.3:** the two runs of a block run back to back with section 6's gap. Each block needs quota headroom for two runs and falls inside one weekly quota window. Block order: AB, BA, AB, BA, AB, BA, AB.
- **8.4:** the unit of analysis is the run.
- **8.5:** intent-to-treat, with the fidelity, blind, drift and budget stops and the ceiling, as the brief states them.
- **8.6:** wall clock runs from the first send to verified completion of the final state commit. For a run that never reaches verified completion, limit stops included, it ends at the run's last model request that was not only waiting on another session or subagent, by the test in section 6a (director, 2026-12-30). Without that, an arm B orchestrator that repeats `shim await` would look slower than an arm A one in the same stall.

**Quota on the Enterprise login (the operator's Enterprise-account ruling of 2026-11-20; replaces s8.3's headroom and window lines, and s11's quota line):**

The Enterprise login sends no weekly reading (the measurement recorded in section 2 of marvel#1501, an open design document; the operator's ruling of 2026-11-20 to build that meter is not built). So:

- **Read instead:**
  - the probe's own token counts per class and its API-equivalent spend, per run and cumulative, from `meter.py cost` against the frozen price table;
  - every usage-limit or rate-limit message in the run's transcripts and in OTEL error events, with its time and session;
  - the account's own limit, if the Enterprise meter probe finds one before the series (a 30-day cap is expected), recorded in this file as it is found, by amendment.
- **s8.3 "A block starts only with quota headroom for two runs"** becomes: a block starts only when (a) cumulative spend plus twice the pilot's largest per-run spend stays within the ceiling, and (b) no usage-limit message was seen on the account since the previous run ended.
- **s8.3 "Each block falls inside one weekly quota window"** has no readable window on this login. Its replacement: both runs of a block start on the same day, back to back as s8.3 already requires. Any account window the meter probe later finds replaces this line by amendment, which starts a new series.
- **s11 "Quota"** becomes: "not readable on this account; reported as not readable, never as zero". Dollars stay API-equivalent from tokens.
- **What stops a run:**
  - a usage-limit message that ends a run's session is a limit stop. The run counts at its cost and accepted stories (intent-to-treat), and limit stops per arm stay a reported secondary;
  - a limit message seen before a block's first run voids the block, which draws on the spares;
  - the budget stop is unchanged and is computed from dollars, never from quota;
  - the fidelity, blind and drift stops are unchanged.

**The 65-minute window under Enterprise (replaces the s6 "Inter-run gap" pin for other sessions on the account): what it protects, and what replaces it.**

The brief's rule (s6, "Inter-run gap") reads: "no session on the account, on any host, makes model requests during a run or the 65 minutes before it, except the run's own sessions and its named supervising session". In the brief's own text it does three jobs:

1. **Quota attribution.** s11: the weekly percent "is attributed only when no other session used the account during the run". On Enterprise no reading exists (the quota replacement above), so this job is moot. Cost comes from the probe's own transcripts through `meter.py`, which other sessions cannot touch.
2. **A cold cache at each run's start.** The gap row's read-back is "the first-request cache read of each run", and its pass is "no more than the S14 cold reference". 65 minutes outlasts the 1-hour cache. Two sources could warm a run's prefix:
   - **The probe's previous run.** This is the source that matters, because A then B back to back on the same build and pack would share a warm prefix. It is fully kept, at no cost: the probe operator waits 65 minutes after its own last request before every run. That needs no other team to move.
   - **Other sessions on the account.** A prompt cache matches a prefix, in the order tools, then system, then messages. Fleet seats carry MCP tools and their own system prompts and agents; probe sessions run `--agent vsdd-orchestrator` without those tools. So a fleet session is unlikely to warm a probe prefix. This is inferred, so it is measured, not assumed (the calibration below), and every run's read-back still checks it.
3. **Rate limits shared with other load.** The brief already treats throttling as unpinnable: "rate-limit and overload retries per session, and the seconds spent in them ... reported per run; speed is also reported net of throttle time" (s6, Throttling). Other Enterprise load can add throttle time and noise to wall clock and throughput.

**Replacement (the lighter form), ruled by the operator 2026-11-20, verbatim "could this reliably be achieved more quickly with a model toggle? otherwise light":**

The toggle was answered as not reliable for cache isolation and as changing what the probe measures (protocol author, 2026-11-20), so the lighter form stands (director, 2026-11-20).

- **Kept:** the 65-minute gap after the probe's own last request, before every run.
- **Kept:** the per-run read-back. A run whose first-request cache read exceeds the S14 cold reference is flagged. It is counted in the main analysis and left out of a sensitivity analysis, which is the brief's existing rule for any read-back that disagrees.
- **Calibration, once, before the pilot.** S14 is run with the fleet's Enterprise seats live, on every host, as they normally run. If both seats' first-request reads stay at the cold level, other load does not contaminate the probe's cache, and the lighter form stands. If they read materially warm, the full window is needed, and it goes to the operator with its cost. For this calibration the first seat's read is the one that must be at the cold level; the second seat's 48,534 is the sharing the control was built to show. This reading was added after the run (director, 2027-01-02). It holds only for a pair where sharing is intended. In the pilot, both arms' first reads stay under the line as it was written before this addition. Other use of the login during the run was not controlled or recorded, so this entry does not say the calibration has been done with the fleet's Enterprise seats live on every host.
- **Covariates per run:**
  - the count of live claude seats on the same Enterprise organization, read from each cluster's `get teams` at the run's start and end. The organization is shared with other teams on corporate, mokuzai and kinu, so the probe shares rate limits with them, which is why throttle time is a covariate and speed is also reported net of it;
  - the run's throttle seconds and retry count.

  Both are reported beside wall clock and throughput.
- **Stop:** unchanged. A limit message during a run is a limit stop (counted, intent-to-treat), and one before a block's first run voids the block.
- **Dropped** (operator 2026-11-20, verbatim "could this reliably be achieved more quickly with a model toggle? otherwise light"): the requirement that no other session on the account makes requests. No team moves for a run. The toggle answer is recorded under the Replacement heading above.

**Effect on validity.**

- **Cost axis,** including the blind stop: no change in bias. Tokens and spend come only from the probe's own transcripts, and cache contamination, the one way other load could lower a run's cost, is measured on every run and handled by the flag and the sensitivity analysis.
- **Wall clock and throughput:** other load adds variance, and could add bias if it differed between arms. The design limits the bias: the two runs of a block run back to back, the order alternates AB, BA, and speed is also reported net of throttle time, with the concurrent seat count beside it. The likely cost is wider intervals on the speed axes, so more of them may read (d), not distinguishable. The cost axis's power is unaffected.
- **What would make it invalid:** the calibration showing warm first-request reads under live load. That is why the calibration comes first, and why its failure sends the full window to the operator instead of being run around.

**The Enterprise login expiry.** The Enterprise login on the probe host expires 2027-01-20T08:04:37Z, read there on 2026-12-30 with `env -u CLAUDE_CONFIG_DIR claude auth status | jq '{loggedIn, subscriptionType, loginExpiresAt}'`. Every run reads it again at its start with the same command and records the output, because a new sign-in moves the date and a sign-out ends the login sooner. The filter stays in the command, since the unfiltered output holds the account's email and organization ids. No run starts unless `loggedIn` is true and its expected end (the pilot's longest run time plus margin) is before the expiry just read. A re-login is the operator's act, at a block boundary, never mid-block. The fairness read-back for "Auth" hashes the `claude auth status` lines that name the login method, account and organization, and records the expiry line in clear. A re-login that changes only the expiry is then not drift. A change to any hashed line is drift, and the series is void from that block.

## 6a. A run that stops at one of the pack's gates

rc.25's workflow asks for three model families (Claude, GPT-5.4 and Gemini) at two gates on the path of every pilot and series run. Both say `fail_action: block`. The probe leaves them as shipped, in both arms, and pins only Claude models (section 2). No program in the pack was found that enforces either gate, so a run stops there or goes on according to how its agent reads the text. The first gate also asks for MCP servers, and the probe runs with none (section 2).

**The rule (director, 2026-12-30):** a run that stops at one of these gates over a model family is its own outcome, a **model-gate stop**. A run that stops at the Phase 3 gate over MCP servers alone is another, an **MCP stop**. Each is reported per arm, listed apart from the other, and not retried.

| gate | where in `workflows/greenfield.lobster` | what it asks |
|---|---|---|
| Phase 3 preflight | `dx-engineer-preflight` and its gate, lines 568-597 | all three families reachable; MCP servers accessible |
| Phase 4 | `phase-4-gate`, lines 1034-1047 | the holdout evaluator ran on a different family |

**How to recognize it.** marvel's session state does not show it: a headless session that ends its turn exits 0 and is stored `succeeded`. Read the step trace and the orchestrator's transcript. A run is one of these stops when all three hold:

1. The run ended with no verified completion of the final state commit (brief s8.6), and no usage-limit message or crash ended it.
2. The step trace stops at one of the two gates:
   - **Phase 3 preflight:** `dx-engineer-preflight` ran, and no story step ran after it. No story worktree exists, and in arm B no branch seat was dispatched.
   - **Phase 4:** `phase-3-gate` passed and `phase-4-holdout-evaluation` was started, and no later phase ran.
3. The orchestrator's last messages, or the report of the agent it had dispatched, give a missing or wrong model family, or missing MCP servers at the Phase 3 gate, as a reason for stopping.

**Which of the two it is** depends on the reasons given:

| the reasons name | the run is |
|---|---|
| a model family, alone or with anything else | a model-gate stop |
| MCP servers and nothing else | an MCP stop |
| anything else, such as a missing tool or key, with or without MCP servers | an ordinary stall |

When the reasons name both a model family and MCP servers, the run is a model-gate stop, because MCP servers alone would not have cleared the gate. It is counted once. The table of MCP stops shows, beside its own count, how many model-gate stops also named MCP servers.

The record names the gate, quotes the reasons from the transcript, and lists every unmet criterion given.

**Who classes a run, and when (director, 2026-12-30).** A seat that did not run the probe and will not score it classes every run that ends without verified completion. It records the class, with the quoted reasons, before the run is scored or priced. A later change is an amendment that shows both classes. The arm cannot be hidden from this seat, because the step trace shows it.

A run that goes on past a gate is not this outcome. Its record says what the agent wrote about the criterion: met, waived, or not mentioned.

**How it counts:**

- **It stays in the analysis, at its full cost.** Every started series run counts, stalls included (brief s8.5), and there are no exclusions (section 7).
- **Its block stands.** The run is not repeated, the block is not void, and no spare is drawn.
- **A stop at the Phase 3 preflight has zero accepted stories.** No story has been delivered, and the seed snapshot fails every scenario (brief s9.1).
- **Every run that ends at the Phase 4 gate is scored on its merged stories, whatever the reason (director, 2026-12-30).** That covers an ordinary stall there as well as a model-gate stop, so the class does not change the score. The place comes from the step trace alone: `phase-3-gate` passed, `phase-4-holdout-evaluation` was started, and no later phase ran. The report still names each stop's class. The scoring seat runs the acceptance suite against the last commit on the run's `develop` branch, and each merged story whose scenarios all pass is accepted. This is an exception to scoring only after verified completion (section 4). The brief counts a limit stop the same way, at its cost and its accepted stories (s8.3).
- **A run that ends at the Phase 4 gate makes its arm look cheaper.** It keeps its accepted stories and never pays for the later phases, so its cost per accepted story comes out lower. If one arm ends there more often, the main analysis favors that arm on cost.
- **Each result is shown with and without the stopped runs (director, 2026-12-30).** The main analysis includes them. The sensitivity leaves out the whole block of any model-gate stop or MCP stop, and no other, so an ordinary stall stays in both versions. The whole block goes, since the analysis is by pair. Each result states how many pairs remain.
- **Model-gate stops and MCP stops per arm** are reported secondaries, beside limit stops, by gate and with no verdict.
- **In the pilot,** a stop with zero accepted stories follows the brief's existing rule: the blind stop does not fire, the pilot card names the run, and the operator decides (brief s8.5).

**Before the pilot (director, 2026-12-30):**

- The smoke result goes to director before any pilot spend, and the pilot also needs the operator's word on its cost.
- If the smoke run stops over MCP servers, alone or with a model family, the no-servers setting goes back to director before the pilot.

**A run that waits for a person (director, 2026-12-30).** Nobody answers it, since no person is part of a probe run, and it counts as idle. When no session of the run has made a model request or had a tool call running for 30 minutes, and no usage-limit or rate-limit retry is under way, the probe operator, a builder seat on the probe host, ends the run: it stops every live session of the run's team and confirms each one is terminal. Calls that only wait on another session or subagent do not reset the 30 minutes, and neither does a request that only makes such a call again. In arm B that is the orchestrator repeating `shim await`; in arm A it is the orchestrator's call to a subagent. Work in the session being waited on does reset it. The 30 minutes is a guess: nothing in the brief sets it. The run is then classed by what it was waiting on: a model-gate stop or an MCP stop if it meets the tests above, otherwise an ordinary stall. Its record says the probe operator ended it, because marvel may then show it as crashed. Either way it counts at its full cost and is not retried, and its clock stops at its last model request that was not only waiting (section 6, 8.6). The waiting requests still count at full cost.

**Branch seats do not run the preflight.** In arm B it belongs to the orchestrator seat. A branch seat is told to run only `per-story-delivery.md` step 2, items a to g, for its own stories (brief s3). The preflight is not among them: it comes earlier, as step P3-01 of `greenfield-sequence.md`. Phase 4 also runs in the orchestrator seat. Nothing technical prevents a branch seat from starting a preflight, so the step trace is checked for one, and any found is a fidelity record.

## 7. Exclusions

None. A canary hit counts the run as zero accepted, with a sensitivity analysis without that run beside each axis. Its cost stays in.
