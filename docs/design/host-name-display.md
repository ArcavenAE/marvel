# Which computer a cluster runs on: design and build plan

- **Status:** Proposal, 2026-12-30, for review. It changes no code.
- **Asked for in:** #1881 (A), #1413 (B, the `hostname` column) and #1882 (C).
- **How it was made:** a three-round design panel (reliability, security, runtime platform, test architecture). Code claims that decide something here were checked against the source; section 7 lists what was not.
- **Code read at:** marvel `9fc9cad4`.

marvel never says which computer a cluster runs on. With one cluster per computer that costs little. With two, `get vitals --all-clusters` prints one computer's memory, swap and load twice, and nothing says so. This design reports the name once, from the daemon, and groups vitals by computer.

It is built as one chain, in this order:

- **A.** The daemon reports its computer's name. `describe daemon`, the `get sessions` header and `get vitals` show it.
- **B.** `get sessions` gains an optional `hostname` column, and `--columns cluster` shows the name when one cluster is read.
- **C.** `get vitals` across clusters groups by computer: the computer's figures once, seat memory added up.

Not in scope: a Host resource, a new default column, and choosing which computer a team runs on.

## 1. The name (A)

**One field, on the reply envelope.** `daemonrpc.Response` gains `DaemonHost` (`daemon_host,omitempty`), set in `Daemon.stamp()` beside `DaemonHome` and `DaemonBuild`. Every view reads that field, so no view makes an extra call and no two copies can disagree. `DaemonStatus` and the vitals `Snapshot` do not carry the name.

**Read live, on each reply.** A daemon outlives a rename, and a macOS host name can change with the network. A name frozen at start would become false with nothing to show it. `os.Hostname` is one sysctl on macOS and one `uname` on Linux in the normal case, with no exec.

**Shown short.** The name is cut at the first dot and lowercased, by the function `marvel work` already uses for a manifest's source (`sourceOf`), moved to where both can call it. The cut keeps an employer's or home network's domain out of pasted output. Two computers can share a short name, so the name is for reading and never for grouping.

**What each view shows:**

| View | Name reported | Name absent |
|---|---|---|
| header | `host     box-one` | `host     not reported` |
| `get vitals` | `host vitals on box-one, sampled ...` | `host vitals (host not reported), sampled ...` |
| `describe daemon`, `get vitals -o json` | `"hostname": "box-one"`, added by the client from the envelope | the key is absent |

An older daemon and a failed read look the same to the client, so no view says "older daemon". The client never fills in its own host name or the address it dialled. A name from a remote daemon goes through `drawn()` before it is printed.

`get vitals` names the computer even when vitals are off on that daemon. The envelope makes that free; `Sampler.Snapshot()` returns an empty value when the sampler is off.

**Who can read it.** `stamp()` also covers refusals and decode errors, so a key that is refused a method still learns the host name. `DaemonHome`, a path that usually holds a user name, already travels there. This is accepted, and the field's comment says so.

## 2. The columns (B)

`api.Session` gains `Host`, set by the client from the envelope, as `Cluster` is today: `json:"-"`, never on the wire. The `hostname` column reads it and shows `-` when it is empty. The column is opt-in and joins no named set.

`--columns cluster` on a single-cluster read shows `clientClusterName(rung)`, the name the header already uses. It stays `-` when the address came from `--socket` or `MARVEL_SOCKET`, which name no cluster. Setting `Session.Cluster` on a single read would also change the KEY cell, so the name is passed to the cell and `Session.Cluster` is left alone.

`get sessions -o json` does not change.

## 3. Grouping vitals by computer (C)

### 3.1 What says two clusters share a computer

A hash of the **boot id**: `kern.bootsessionuuid` on macOS, `/proc/sys/kernel/random/boot_id` on Linux. It is random, the same for every process under one kernel, and new at each boot. It is not a permanent machine id, and no name in the code or output calls it one.

**Decided:** director, 2026-12-30. Part C may group by the hashed boot id. **The cost:** marvel cannot use it to recognize a computer across restarts. After a reboot the same computer has a new id, so nothing may store the id or compare it with an earlier one. A later feature that must know a computer over time needs its own identifier and its own decision.

| | Boot id (chosen) | Hardware id |
|---|---|---|
| Fits the need | yes: only running daemons are compared, and none outlives a reboot | yes |
| Links pasted output | until the next reboot | for the life of the computer |
| Recognizes a computer after a restart | no | yes |
| macOS read | a named sysctl | a raw system call number, or cgo, which release builds turn off |
| Linux read | a file marvel already reads (`internal/childproof`) | `/etc/machine-id`, which cloned machines can share |

`kern.uuid` is not a candidate. It identifies the kernel build, so two computers on one OS version share it.

The value sent is HMAC-SHA256 with the boot id as key and a fixed marvel label as message, truncated to 16 bytes. The hash keeps marvel's value from matching the raw boot id in other files, such as macOS crash reports. It does not stop two marvel values from being compared, which is why the value is never printed.

It is read once at daemon start, and again on request if that read failed. An empty, all-zero or failed read sends no id. No source falls back to another, because two daemons on one computer could then disagree.

### 3.2 What crosses the wire, and what is printed

The `host.vitals` reply becomes the snapshot's fields plus one `identity` object: the hashed boot id, the daemon's pid and its start time. The client decodes the two into separate values and prints only the snapshot. The JSON views cannot print the identity, because the type they print does not hold it. An older client ignores the object.

The snapshot gains two optional fields, `seat_count` and `seat_rss_bytes`. Today those figures reach the client only inside a sentence. They are pointers, set only when the process table was read, so zero seats and "no figure" stay different.

### 3.3 The groups

1. A cluster that gave no answer keeps its GAP line, outside every group. Its computer is unknown.
2. Clusters with equal, non-empty ids form one group. A cluster with no id stands alone.
3. Inside a group, members with the same pid and start time are one daemon. Its seats count once, and the output says `b is the same daemon as a`. Address evidence (`samedaemon.go`) is not enough here: one daemon reached by socket and by `mrvl://` gets two different keys.
4. Members with the same pid and different start times may be one daemon that re-executed between the two reads. Both are counted and the sum is marked uncertain. Containers can also share a boot id and a pid, so the pid alone never merges.

### 3.4 What a group prints

| Rows | Source |
|---|---|
| swap, memory pressure, fseventsd, process RSS, load, CPU | the member with the newest sample, named with its age; rows are never mixed across members |
| seat memory | added across members, naming the clusters counted |
| disk free, login expiry, orphan CPU, orphan memory, and any row name the client does not know | one row per cluster, labelled |
| top processes | the same member as the computer's figures |
| orphans | each cluster's own list, labelled, with no group total |

Each daemon samples once a minute, so members can be about a minute apart. That is why one member supplies all of the computer's figures.

Three things would be false without care:

- **SEAT in the top list.** A daemon knows only its own seats, so another cluster's seat would show `-`, which reads as "not a seat". In a group of several daemons an unmatched row shows `?`, under the note `seats known to a only`.
- **A partial seat sum.** If a member has vitals off, has not sampled or sent no figure, the line says `at least` and names it, and the percentage is dropped. The sum is never called "all seats on this computer": the client knows only the clusters in its config.
- **Old orphans.** When a daemon cannot read the process table it keeps its last orphan list under a new sample time. A member whose orphan rows read `gap` prints no orphan list.

If no member has sampled, the group prints no figures and says why. A group of one prints as today, with its name.

### 3.5 JSON

`clusters` and `vitals` stay as they are. The document gains `computers`, with each answering cluster in exactly one entry:

```json
{"hostname": "box-one", "clusters": ["a", "b"], "figures_from": "a",
 "same_daemon": [], "seats": {"count": 5, "rss_bytes": 21474836480, "complete": true, "uncertain": false}}
```

Membership shows the grouping, so no reader needs the id.

## 4. Tickets and edges

Three flat tickets in one chain, each on its own PR: **A, then B, then C**. B needs A's envelope field. C needs A's name, and follows B so that two open PRs never edit the same client files.

A test marked *guard* passes on main today. It is there to fail on a wrong build, and is not proof of new behaviour.

### A

| Test | File | What it proves |
|---|---|---|
| `TestResponseCarriesLiveDaemonHost` | `internal/daemon/selfreport_test.go` | an injected reader answers `One.example` then `two`; two replies carry `one` then `two` |
| `TestResponseOmitsHostWhenTheReadFails` | same | after a control reply that carries the name, a failing reader gives a reply with no `daemon_host` key and no error |
| `TestTheHeaderPrintsTheHost` | `cmd/marvel/header_test.go` | the name, and `not reported` when absent |
| `TestDescribeDaemonCarriesHostname` | `cmd/marvel/describe_daemon_test.go` | `hostname` comes from the envelope |
| `TestGetVitalsNamesTheHost` | `cmd/marvel/get_vitals_test.go` | text and JSON name it, with vitals off too, in one call |

### B

| Test | File | What it proves |
|---|---|---|
| `TestColumnsClusterNamesASingleCluster` | `cmd/marvel/split_columns_test.go` | the cluster's name shows where main prints `-`; with `MARVEL_SOCKET` set it stays `-`; KEY is unchanged |
| `TestHostnameColumnIsOptIn` | same | registered, absent from the default table and from `wide` |
| `TestHostnameColumnAcrossClusters` | `cmd/marvel/fanout_test.go` | two fakes, two names, each on its own rows; an empty name shows `-` |
| `TestHostnameColumnMakesNoExtraCall` (*guard* once the column exists) | same | the fakes see one `get` each |

### C

| Test | File | What it proves |
|---|---|---|
| `TestVitalsGroupsClustersOnOneComputer` | `cmd/marvel/get_vitals_allclusters_test.go` | one id, two clusters: `swap used` once, 2 and 3 seats read 5 |
| `TestVitalsGroupUsesTheNewestSample` | same | the newest member's figures, with its cluster named |
| `TestVitalsGroupMarksAPartialSeatSum` | same | `at least`, the missing member named, no percentage; zero seats is not missing |
| `TestVitalsGroupCountsOneDaemonOnce` | same | equal pid and start time count once; equal pid with another start time marks the sum uncertain |
| `TestVitalsGroupLabelsWhatOneDaemonCannotKnow` | same | `?` for an unmatched seat; no orphan list from a member whose orphan rows are `gap`; login expiry kept per cluster |
| `TestVitalsJSONNeverPrintsTheIdentity` | same | sentinel id, pid and start time appear in neither JSON view, while `computers` groups the clusters |
| `TestSnapshotCarriesSeatCountAndBytes` | `internal/hostvitals/vitals_memory_test.go` | set from the table, absent when it was not read |
| `TestBootIDIsHashedAndNeverEmpty` | new, beside the reader | same input, same value; the raw value never appears; empty, zero and failed reads give none |
| `TestBootIDReadsOnlyTheBootSource` | same | the fake fails on any other source, so `kern.uuid` cannot return |
| `TestVitalsSameNameDifferentIDStaysApart` (*guard*) | `cmd/marvel/get_vitals_allclusters_test.go` | a name never groups |
| `TestVitalsWithoutAnIDNeverGroups` (*guard*) | same | two empty ids are not equal |

**For every ticket.** The host name and boot id readers are function fields on the daemon, as `readTable` is, so no test depends on the machine it runs on. A test that would only fail to compile on main should read raw JSON instead, so that it fails on its assertion. `TestRPCWireGoldens` does not notice a new optional field that its fixture lacks (`watcher` is missing today), so a PR that changes a result shape adds the field to the fixture by hand.

**Not yet measurable:** two real daemons on one computer, and two computers on one OS version giving different ids. The guards and the boot-source test are the nearest checks that can fail.

## 5. Cost of merging

Additive on the wire: older clients and older daemons keep working, and existing JSON keys keep their meaning. The visible changes are one more header line, a name in the `get vitals` heading, and in C a new layout when clusters share a computer. Every reply gains one host name read; it was not timed.

## 6. Choices and dissent

- **Boot id, not a permanent id:** 4 of 4. The request behind this work said "a stable machine id", so the choice was put to director, who allowed it on 2026-12-30 (section 3.1).
- **Name on the envelope:** 4 of 4 in the last round, after a 2 to 2 split. The other option was one more call per cluster.
- **One copy of the name:** 3 of 4. The security panelist would also keep it in the snapshot, so that the JSON is the daemon's own words.
- **Never print the id:** 4 of 4, after two panelists first wanted it in JSON.
- **Merging orphan and top lists across daemons:** withdrawn by its proposer for the first build.

## 7. Not checked

- No Linux host was used. The Linux facts come from the code and general knowledge, including how containers and cloned machines behave.
- The boot id was seen to hold across sleep on one Mac only.
- Nothing was run with two daemons on one computer.
