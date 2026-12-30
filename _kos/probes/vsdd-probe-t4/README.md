# vsdd probe T4: canary hash scanner

Probe-local script for the canary search in protocol section 4a (run plan step
9b). Ticket aae-orc-8jkl7. Standard library Python only; it reads and writes
nothing.

| file | job |
|---|---|
| `canary_scan.py` | takes the sha256 of one or more canary tokens, hashes every 32-character window of every hex run of 32 or more characters under the roots it is given, and reports each match by file or object and offset, with the windows scanned and the bytes read. No content is printed. |
| `test_canary_scan.py` | the fixture test. Every token in it is made up. |

The scanner is given hashes, never tokens. Roots are directory trees or files
(`--tree`: transcripts, hook and OTEL logs, a working tree) and git
repositories (`--git`: every object reachable from every ref). The check is
exact: a token embedded in a longer hex run is found, and a token split by a
line break or changed by one character is not.

## Run

```sh
python3 -I -B -m unittest discover -s _kos/probes/vsdd-probe-t4 -p 'test_*.py'
python3 -I -B _kos/probes/vsdd-probe-t4/canary_scan.py --hash SHA256 --tree RUN_DIR --git REPO
```

`--git` takes a repository: a work tree's top level, its `.git` folder, or a bare repository's own
folder. The path is accepted only when git's common directory for it is that path or its `.git`
folder. Anything else is reported unreadable, including an empty value, a folder inside a
repository, and a `.git` file or symlink that leads elsewhere.

A linked worktree is refused: name the main repository instead, which also reads each linked
worktree's `HEAD` and own refs (`refs/bisect`, `refs/worktree` and `refs/rewritten`). A submodule
folder has a `.git` file, so it is refused with exit 3.

`GIT_*` variables from the caller are not passed to git, and replace refs and grafts files are
ignored. A clean exit says nothing about reflog entries (older stashes among them), unreachable
objects, files staged in an index, submodule repositories or history cut off by a shallow clone. It
also says nothing about what only a pseudoref names, in the main repository or a linked worktree:
`ORIG_HEAD`, `FETCH_HEAD`, `MERGE_HEAD`, `CHERRY_PICK_HEAD`, `REBASE_HEAD`, `REVERT_HEAD`,
`BISECT_HEAD` and `AUTO_MERGE`.

Exit 0 means no hit and everything was read, 1 a hit, 2 a usage error, and 3 no hit but something
could not be read (a missing root, a directory that cannot be listed, a file that cannot be
opened, a git failure). A scan that could not read everything never exits 0, because it proves
nothing about what it did not read.
