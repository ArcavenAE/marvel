"""Fixture test for the canary hash scanner (protocol section 4a, run plan step 9b).

Every token here is made up for the test. The scanner is given only the sha256
of a token, so the tests build the hash from a fixture token and never hold a
real canary or the preimage of any real hash.
"""
import contextlib
import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import canary_scan  # noqa: E402

TOKEN = "0123456789abcdef0123456789abcdef"  # 32 hex, made up for this test
OTHER = "fedcba9876543210fedcba9876543210"  # a second made-up token
assert len(TOKEN) == 32 and len(OTHER) == 32


def h(s):
    return hashlib.sha256(s.encode("ascii")).hexdigest()


class ScanBytes(unittest.TestCase):
    def test_planted_token_is_found_with_its_offset(self):
        data = ("lorem ipsum " + TOKEN + " dolor").encode()
        hits, windows = canary_scan.scan_bytes(data, {h(TOKEN)})
        self.assertEqual([(off, t) for off, t in hits], [(12, h(TOKEN))])
        self.assertEqual(windows, 1)

    def test_a_31_character_run_is_not_found(self):
        control, _ = canary_scan.scan_bytes(("x " + TOKEN + " y").encode(), {h(TOKEN)})
        self.assertEqual(len(control), 1)  # positive control: the full token is found
        data = ("x " + TOKEN[:31] + " y").encode()
        hits, windows = canary_scan.scan_bytes(data, {h(TOKEN)})
        self.assertEqual(hits, [])
        self.assertEqual(windows, 0)

    def test_a_one_character_off_token_is_not_found(self):
        off_by_one = TOKEN[:-1] + ("0" if TOKEN[-1] != "0" else "1")
        hits, windows = canary_scan.scan_bytes(("a " + off_by_one + " b").encode(), {h(TOKEN)})
        self.assertEqual(hits, [])
        self.assertEqual(windows, 1)

    def test_a_token_inside_a_longer_hex_run_is_found(self):
        run = "ab" * 5 + TOKEN + "cd" * 7  # 10 + 32 + 14 = 56 hex characters
        hits, windows = canary_scan.scan_bytes(("k=" + run + "\n").encode(), {h(TOKEN)})
        self.assertEqual([off for off, _ in hits], [2 + 10])
        self.assertEqual(windows, 56 - 32 + 1)

    def test_uppercase_hex_is_lowercased_before_hashing(self):
        hits, _ = canary_scan.scan_bytes(("z " + TOKEN.upper() + " z").encode(), {h(TOKEN)})
        self.assertEqual(len(hits), 1)

    def test_a_token_split_by_a_newline_is_not_found(self):
        control, _ = canary_scan.scan_bytes((TOKEN + "\n").encode(), {h(TOKEN)})
        self.assertEqual(len(control), 1)  # positive control: the unsplit token is found
        data = (TOKEN[:16] + "\n" + TOKEN[16:]).encode()
        hits, _ = canary_scan.scan_bytes(data, {h(TOKEN)})
        self.assertEqual(hits, [])

    def test_two_targets_are_reported_by_their_own_hash(self):
        data = (TOKEN + " " + OTHER).encode()
        hits, windows = canary_scan.scan_bytes(data, {h(TOKEN), h(OTHER)})
        self.assertEqual(sorted((off, t) for off, t in hits), sorted([(0, h(TOKEN)), (33, h(OTHER))]))
        self.assertEqual(windows, 2)


class ScanChunks(unittest.TestCase):
    def test_a_token_cut_by_a_chunk_boundary_is_found_at_its_stream_offset(self):
        data = ("pad " + TOKEN + " end").encode()
        for cut in (5, 12, 20, 35):
            hits, windows, nbytes = canary_scan._scan_chunks([data[:cut], data[cut:]], {h(TOKEN)})
            self.assertEqual(hits, [(4, h(TOKEN))], cut)
            self.assertEqual((windows, nbytes), (1, len(data)), cut)


class ScanFiles(unittest.TestCase):
    def test_a_tree_is_walked_and_the_report_names_file_and_offset_and_prints_no_content(self):
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "sub", "agents"))
            with open(os.path.join(d, "sub", "agents", "a.jsonl"), "w") as f:
                f.write('{"t": "' + TOKEN + '"}\n')
            with open(os.path.join(d, "clean.txt"), "w") as f:
                f.write("nothing here\n")
            rep = canary_scan.scan_tree(d, {h(TOKEN)})
            self.assertEqual(len(rep["hits"]), 1)
            self.assertTrue(rep["hits"][0]["where"].endswith(os.path.join("sub", "agents", "a.jsonl")))
            self.assertEqual(rep["hits"][0]["offset"], len('{"t": "'))
            self.assertEqual(rep["files"], 2)
            self.assertGreater(rep["bytes"], 0)
            self.assertNotIn(TOKEN, json.dumps(rep))


class ScanGit(unittest.TestCase):
    def git(self, repo, *args, stdin=None):
        env = {"PATH": os.environ.get("PATH", ""), "HOME": repo, "GIT_CONFIG_NOSYSTEM": "1"}
        r = subprocess.run(["git", "-C", repo] + list(args), input=stdin, capture_output=True, env=env, check=True)
        return r.stdout.decode().strip()

    def test_an_object_reachable_only_from_a_non_head_ref_is_found(self):
        with tempfile.TemporaryDirectory() as d:
            self.git(d, "init", "-q")
            blob = self.git(d, "hash-object", "-w", "--stdin", stdin=("note " + TOKEN + "\n").encode())
            # a ref straight to a blob: no commit, so no signing is involved
            self.git(d, "update-ref", "refs/factory-artifacts/notes", blob)
            rep = canary_scan.scan_git(d, {h(TOKEN)})
            self.assertEqual(len(rep["hits"]), 1)
            self.assertIn(blob, rep["hits"][0]["where"])
            self.assertEqual(rep["hits"][0]["offset"], 5)
            self.assertNotIn(TOKEN, json.dumps(rep))

    def test_a_clean_repo_has_no_hit_and_counts_its_windows(self):
        with tempfile.TemporaryDirectory() as d:
            self.git(d, "init", "-q")
            blob = self.git(d, "hash-object", "-w", "--stdin", stdin=b"no token here\n")
            self.git(d, "update-ref", "refs/factory-artifacts/clean", blob)
            rep = canary_scan.scan_git(d, {h(TOKEN)})
            self.assertEqual(rep["hits"], [])
            self.assertEqual(rep["objects"], 1)
            self.assertEqual(rep["bytes"], len(b"no token here\n"))


class Unreadable(unittest.TestCase):
    """A scan that could not read everything must say so (review of 213d2bac): an absent or
    unreadable root is recorded, and it never reads as clean."""

    def test_a_root_that_does_not_exist_is_recorded_as_unreadable(self):
        with tempfile.TemporaryDirectory() as d:
            gone = os.path.join(d, "no-such-dir")
            rep = canary_scan.scan_tree(gone, {h(TOKEN)})
            self.assertEqual(rep["unreadable"], [gone])
            self.assertEqual(rep["files"], 0)

    def test_a_subdirectory_that_cannot_be_listed_is_recorded_as_unreadable(self):
        with tempfile.TemporaryDirectory() as d:
            with open(os.path.join(d, "ok.txt"), "w") as f:
                f.write("clean\n")
            locked = os.path.join(d, "locked")
            os.makedirs(locked)
            os.chmod(locked, 0)
            try:
                rep = canary_scan.scan_tree(d, {h(TOKEN)})
            finally:
                os.chmod(locked, 0o700)
            self.assertEqual(rep["unreadable"], [locked])
            self.assertEqual(rep["files"], 1)


class GitOutcomes(unittest.TestCase):
    """Every --git outcome prints its JSON, and a hit found before a failure still wins (review of ef54b755)."""

    def git(self, repo, *args, stdin=None):
        env = {"PATH": os.environ.get("PATH", ""), "HOME": repo, "GIT_CONFIG_NOSYSTEM": "1"}
        r = subprocess.run(["git", "-C", repo, "-c", "init.defaultBranch=main"] + list(args), input=stdin,
                           capture_output=True, env=env, check=True)
        return r.stdout.decode().strip()

    def run_cli(self, *args):
        return subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "canary_scan.py")] + list(args),
                              capture_output=True)

    def test_a_git_scan_with_a_hit_prints_the_hit_and_exits_1(self):
        with tempfile.TemporaryDirectory() as d:
            self.git(d, "init", "-q")
            blob = self.git(d, "hash-object", "-w", "--stdin", stdin=("note " + TOKEN + "\n").encode())
            self.git(d, "update-ref", "refs/factory-artifacts/notes", blob)
            r = self.run_cli("--hash", h(TOKEN), "--git", d)
            self.assertEqual(r.returncode, 1, r.stderr[-300:])
            self.assertIn(b'"hit_count": 1', r.stdout)
            self.assertNotIn(b"Traceback", r.stderr)
            self.assertNotIn(TOKEN.encode(), r.stdout + r.stderr)

    def test_a_clean_git_scan_prints_its_report_and_exits_0(self):
        with tempfile.TemporaryDirectory() as d:
            self.git(d, "init", "-q")
            blob = self.git(d, "hash-object", "-w", "--stdin", stdin=b"no token here\n")
            self.git(d, "update-ref", "refs/factory-artifacts/clean", blob)
            r = self.run_cli("--hash", h(TOKEN), "--git", d)
            self.assertEqual(r.returncode, 0, r.stderr[-300:])
            self.assertIn(b'"unreadable_count": 0', r.stdout)

    def failing_after_a_hit(self, d):
        """A tree holding a-hit (the token) then b-boom (a blob the stub cannot read). The tree is
        listed first, then its blobs in name order, so the hit is read before the failure."""
        self.git(d, "init", "-q")
        a = self.git(d, "hash-object", "-w", "--stdin", stdin=("note " + TOKEN + "\n").encode())
        b = self.git(d, "hash-object", "-w", "--stdin", stdin=b"BOOM\n")
        tree = self.git(d, "mktree", stdin=("100644 blob %s\ta-hit\n100644 blob %s\tb-boom\n" % (a, b)).encode())
        self.git(d, "update-ref", "refs/factory-artifacts/tree", tree)
        real = canary_scan._scan_chunks

        def fake(chunks, targets):
            data = b"".join(chunks)
            if b"BOOM" in data:
                raise OSError("simulated cat-file failure")
            return real([data], targets)
        return fake

    def test_a_failure_after_a_hit_keeps_the_hit_and_marks_the_root_unreadable(self):
        with tempfile.TemporaryDirectory() as d:
            fake = self.failing_after_a_hit(d)
            try:
                with mock.patch.object(canary_scan, "_scan_chunks", fake):
                    rep = canary_scan.scan_git(d, {h(TOKEN)})
            except OSError:  # the old code let the failure escape and the hit with it
                rep = {}
            self.assertEqual(len(rep.get("hits", [])), 1)
            self.assertEqual(rep.get("unreadable"), [d])

    def test_a_failure_after_a_hit_still_exits_1(self):
        with tempfile.TemporaryDirectory() as d:
            fake = self.failing_after_a_hit(d)
            out = io.StringIO()
            try:
                with mock.patch.object(canary_scan, "_scan_chunks", fake), contextlib.redirect_stdout(out):
                    rc = canary_scan.main(["--hash", h(TOKEN), "--git", d])
            except Exception as e:  # the old code raised here
                rc = "raised " + type(e).__name__
            self.assertEqual(rc, 1)
            report = json.loads(out.getvalue() or "{}")
            self.assertEqual(report.get("hit_count"), 1)
            self.assertEqual(report.get("unreadable_count"), 1)


class Cli(unittest.TestCase):
    def run_cli(self, *args):
        return subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "canary_scan.py")] + list(args),
                              capture_output=True)

    def test_exit_1_on_a_hit_0_on_none_and_2_on_a_bad_hash(self):
        with tempfile.TemporaryDirectory() as d:
            with open(os.path.join(d, "f.txt"), "w") as f:
                f.write(TOKEN + "\n")
            hit = self.run_cli("--hash", h(TOKEN), "--tree", d)
            self.assertEqual(hit.returncode, 1)
            self.assertNotIn(TOKEN.encode(), hit.stdout + hit.stderr)
            none = self.run_cli("--hash", h(OTHER), "--tree", d)
            self.assertEqual(none.returncode, 0)
            bad = self.run_cli("--hash", "not-a-hash", "--tree", d)
            self.assertEqual(bad.returncode, 2)
            nothing = self.run_cli("--hash", h(TOKEN))
            self.assertEqual(nothing.returncode, 2)


    def test_a_readable_tree_reports_no_unreadable_and_exits_0(self):
        with tempfile.TemporaryDirectory() as d:
            with open(os.path.join(d, "ok.txt"), "w") as f:
                f.write("clean\n")
            r = self.run_cli("--hash", h(TOKEN), "--tree", d)
            self.assertEqual(r.returncode, 0)
            self.assertEqual(json.loads(r.stdout).get("unreadable_count"), 0)

    def test_exit_3_when_nothing_was_found_but_something_could_not_be_read(self):
        with tempfile.TemporaryDirectory() as d:
            gone = os.path.join(d, "no-such-dir")
            r = self.run_cli("--hash", h(TOKEN), "--tree", gone)
            self.assertEqual(r.returncode, 3)
            out = json.loads(r.stdout)
            self.assertEqual(out["hit_count"], 0)
            self.assertEqual(out.get("unreadable_count"), 1)
            self.assertEqual(out["roots"][0]["unreadable"], [gone])

    def test_a_hit_keeps_exit_1_even_when_something_else_was_unreadable(self):
        with tempfile.TemporaryDirectory() as d:
            with open(os.path.join(d, "f.txt"), "w") as f:
                f.write(TOKEN + "\n")
            r = self.run_cli("--hash", h(TOKEN), "--tree", d, "--tree", os.path.join(d, "no-such-dir"))
            self.assertEqual(r.returncode, 1)
            self.assertEqual(json.loads(r.stdout).get("unreadable_count"), 1)

    def test_a_git_root_that_is_not_a_repository_takes_exit_3_and_prints_no_traceback(self):
        with tempfile.TemporaryDirectory() as d:
            r = self.run_cli("--hash", h(TOKEN), "--git", d)
            self.assertEqual(r.returncode, 3)
            self.assertNotIn(b"Traceback", r.stderr)
            out = json.loads(r.stdout)
            self.assertEqual(out.get("unreadable_count"), 1)
            self.assertEqual(out["roots"][0]["kind"], "git")


class GitRoot(unittest.TestCase):
    """git searches upward for a repository, so a --git path that is not itself a repository root
    would scan the enclosing one and could report a run repository clean without reading it."""

    def git(self, home, repo, *args, stdin=None):
        env = {"PATH": os.environ.get("PATH", ""), "HOME": home, "GIT_CONFIG_NOSYSTEM": "1",
               "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
               "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid"}
        r = subprocess.run(["git", "-C", repo] + list(args), input=stdin, capture_output=True, env=env, check=True)
        return r.stdout.decode().strip()

    def repo_with_token(self, d, *init):
        repo = os.path.join(d, "repo")
        os.makedirs(repo)
        self.git(d, repo, "init", "-q", *init)
        blob = self.git(d, repo, "hash-object", "-w", "--stdin", stdin=("note " + TOKEN + "\n").encode())
        self.git(d, repo, "update-ref", "refs/factory-artifacts/notes", blob)
        return repo

    def scan(self, root, cwd=None):
        r = subprocess.run([sys.executable, "-I", "-B", os.path.join(HERE, "canary_scan.py"),
                            "--hash", h(TOKEN), "--git", root], capture_output=True, cwd=cwd)
        return r.returncode, json.loads(r.stdout or "{}")

    def assert_refused(self, root):
        rc, rep = self.scan(root)
        self.assertEqual(rc, 3, "a path that is not a repository root must exit 3")
        self.assertEqual(rep.get("hit_count"), 0, "the enclosing repository must not be scanned")
        self.assertEqual(rep["roots"][0]["unreadable"], [root])

    def assert_scanned(self, root):
        rc, rep = self.scan(root)
        self.assertEqual((rc, rep.get("hit_count"), rep.get("unreadable_count")), (1, 1, 0))

    def test_a_plain_directory_inside_a_repository_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            inner = os.path.join(self.repo_with_token(d), "run")
            os.makedirs(inner)
            self.assert_refused(inner)

    def test_a_directory_inside_a_bare_repository_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_refused(os.path.join(self.repo_with_token(d, "--bare"), "objects"))

    def test_a_directory_holding_an_empty_git_folder_is_refused(self):
        # git ignores an empty .git and searches upward, so testing for .git or HEAD is not enough
        with tempfile.TemporaryDirectory() as d:
            inner = os.path.join(self.repo_with_token(d), "run")
            os.makedirs(os.path.join(inner, ".git"))
            self.assert_refused(inner)

    def test_git_variables_in_the_environment_do_not_redirect_the_scan(self):
        # with GIT_DIR set, git reads that repository whatever --git says
        with tempfile.TemporaryDirectory() as d, tempfile.TemporaryDirectory() as other:
            elsewhere = os.path.join(self.repo_with_token(other), ".git")
            plain = os.path.join(d, "plain")
            os.makedirs(plain)
            with mock.patch.dict(os.environ, {"GIT_DIR": elsewhere}):
                self.assert_refused(plain)

    def test_an_empty_git_value_is_refused(self):
        # git -C "" stays in the working directory, so a clean repository there reads as a clean run
        with tempfile.TemporaryDirectory() as d:
            self.git(d, d, "init", "-q")
            rc, rep = self.scan("", cwd=d)
            self.assertEqual(rc, 3, "an empty --git value must exit 3")
            self.assertEqual(rep["roots"][0]["unreadable"], [""])

    def redirected(self, d, how):
        """A folder whose .git sends git to another repository, one that holds the token."""
        other = self.repo_with_token(d)
        root = os.path.join(d, "root")
        os.makedirs(root)
        gitdir = os.path.join(other, ".git")
        if how == "symlink":
            os.symlink(gitdir, os.path.join(root, ".git"))
        else:
            with open(os.path.join(root, ".git"), "w") as f:
                f.write("gitdir: " + gitdir + "\n")
        if how == "core.worktree":
            self.git(d, other, "config", "core.worktree", root)
        return root

    def test_a_git_symlink_to_another_repository_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_refused(self.redirected(d, "symlink"))

    def test_a_git_file_naming_another_repository_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_refused(self.redirected(d, "file"))

    def test_a_git_file_with_core_worktree_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_refused(self.redirected(d, "core.worktree"))

    def linked_worktree(self, d):
        repo = self.repo_with_token(d)
        tree = self.git(d, repo, "mktree", stdin=b"")
        commit = self.git(d, repo, "commit-tree", tree, "-m", "fixture")
        linked = os.path.join(d, "linked")
        self.git(d, repo, "worktree", "add", "-q", "--detach", linked, commit)
        return linked

    def test_a_linked_worktree_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_refused(self.linked_worktree(d))

    def test_a_repository_git_folder_scans(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_scanned(os.path.join(self.repo_with_token(d), ".git"))

    def test_a_replaced_object_is_still_read(self):
        with tempfile.TemporaryDirectory() as d:
            repo = self.repo_with_token(d)
            blob = self.git(d, repo, "rev-parse", "refs/factory-artifacts/notes")
            clean = self.git(d, repo, "hash-object", "-w", "--stdin", stdin=b"no token here\n")
            self.git(d, repo, "replace", blob, clean)
            self.assert_scanned(repo)

    def grafted_repo(self, d, *init):
        """A token held only by a parent commit, which a grafts file then drops."""
        repo = os.path.join(d, "repo")
        os.makedirs(repo)
        self.git(d, repo, "init", "-q", *init)
        blob = self.git(d, repo, "hash-object", "-w", "--stdin", stdin=("note " + TOKEN + "\n").encode())
        tree = self.git(d, repo, "mktree", stdin=("100644 blob %s\tnote\n" % blob).encode())
        old = self.git(d, repo, "commit-tree", tree, "-m", "old")
        empty = self.git(d, repo, "mktree", stdin=b"")
        tip = self.git(d, repo, "commit-tree", empty, "-p", old, "-m", "tip")
        self.git(d, repo, "update-ref", "refs/heads/main", tip)
        info = os.path.join(repo, "info" if "--bare" in init else os.path.join(".git", "info"))
        os.makedirs(info, exist_ok=True)
        with open(os.path.join(info, "grafts"), "w", encoding="ascii") as f:
            f.write(tip + "\n")  # a graft line naming no parents
        return repo

    def test_a_grafts_file_does_not_hide_history(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_scanned(self.grafted_repo(d))

    def test_a_grafts_file_does_not_hide_history_in_a_bare_repository(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_scanned(self.grafted_repo(d, "--bare"))

    def with_linked_worktree(self, d, *init):
        """A repository with no token in it, and a linked worktree."""
        repo = os.path.join(d, "repo")
        os.makedirs(repo)
        self.git(d, repo, "init", "-q", *init)
        empty = self.git(d, repo, "mktree", stdin=b"")
        commit = self.git(d, repo, "commit-tree", empty, "-m", "fixture")
        self.git(d, repo, "update-ref", "refs/heads/main", commit)
        linked = os.path.join(d, "linked")
        self.git(d, repo, "worktree", "add", "-q", "--detach", linked, commit)
        return repo, linked

    def test_a_ref_that_belongs_to_a_linked_worktree_is_read(self):
        for name in ("refs/bisect/x", "refs/worktree/x", "refs/rewritten/x"):
            for init in ((), ("--bare",)):
                with self.subTest(name=name, init=init), tempfile.TemporaryDirectory() as d:
                    repo, linked = self.with_linked_worktree(d, *init)
                    blob = self.git(d, linked, "hash-object", "-w", "--stdin",
                                    stdin=("note " + TOKEN + "\n").encode())
                    self.git(d, linked, "update-ref", name, blob)
                    self.assert_scanned(repo)

    def test_a_broken_ref_of_a_linked_worktree_is_not_read_as_clean(self):
        with tempfile.TemporaryDirectory() as d:
            repo, linked = self.with_linked_worktree(d)
            own = self.git(d, linked, "rev-parse", "--absolute-git-dir")
            os.makedirs(os.path.join(own, "refs", "worktree"), exist_ok=True)
            with open(os.path.join(own, "refs", "worktree", "gone"), "w", encoding="ascii") as f:
                f.write("1" * 40 + "\n")
            rc, rep = self.scan(repo)
            self.assertEqual((rc, rep["roots"][0]["unreadable"]), (3, [repo]))

    def test_git_is_told_not_to_skip_broken_refs_or_trust_the_commit_graph(self):
        # neither can be forced from outside the scanner, so this reads the calls it makes
        with tempfile.TemporaryDirectory() as d:
            repo, _ = self.with_linked_worktree(d)
            with mock.patch.object(canary_scan.subprocess, "run", wraps=subprocess.run) as run:
                canary_scan.scan_git(repo, {h(TOKEN)})
            walks = [c for c in run.call_args_list if "rev-list" in c.args[0]]
            self.assertTrue(walks, "no rev-list call was seen")
            for call in walks:
                self.assertIn("core.commitGraph=false", call.args[0])
                self.assertEqual(call.kwargs["env"].get("GIT_REF_PARANOIA"), "1")

    def detached_token_worktree(self, d):
        """A token held only by the detached HEAD of a linked worktree."""
        repo, linked = self.with_linked_worktree(d)
        blob = self.git(d, linked, "hash-object", "-w", "--stdin", stdin=("note " + TOKEN + "\n").encode())
        tree = self.git(d, linked, "mktree", stdin=("100644 blob %s\tnote\n" % blob).encode())
        commit = self.git(d, linked, "commit-tree", tree, "-m", "detached")
        self.git(d, linked, "update-ref", "--no-deref", "HEAD", commit)
        return repo, linked

    def test_a_linked_worktree_entry_without_a_usable_gitdir_is_not_read_as_clean(self):
        for how in ("missing", "empty"):
            with self.subTest(how=how), tempfile.TemporaryDirectory() as d:
                repo, linked = self.detached_token_worktree(d)
                gitdir = os.path.join(self.git(d, linked, "rev-parse", "--absolute-git-dir"), "gitdir")
                if how == "missing":
                    os.rename(gitdir, gitdir + ".moved")
                else:
                    with open(gitdir, "w", encoding="ascii"):
                        pass
                rc, rep = self.scan(repo)
                self.assertEqual((rc, rep["roots"][0]["unreadable"]), (3, [repo]),
                                 "a linked worktree entry whose gitdir file is %s must be reported unreadable" % how)

    # Guards: these hold before and after the change.
    def test_guard_a_ref_whose_object_is_gone_is_not_read_as_clean(self):
        with tempfile.TemporaryDirectory() as d:
            repo = self.repo_with_token(d)
            with open(os.path.join(repo, ".git", "refs", "factory-artifacts", "gone"), "w", encoding="ascii") as f:
                f.write("1" * 40 + "\n")
            rc, rep = self.scan(repo)
            self.assertEqual((rc, rep["roots"][0]["unreadable"]), (3, [repo]))

    def test_guard_a_commit_only_in_a_linked_worktree_is_found_from_the_main_repository(self):
        # what makes refusing linked worktrees safe: their detached HEADs are read from the main one
        with tempfile.TemporaryDirectory() as d:
            repo = os.path.join(d, "repo")
            os.makedirs(repo)
            self.git(d, repo, "init", "-q")
            blob = self.git(d, repo, "hash-object", "-w", "--stdin", stdin=("note " + TOKEN + "\n").encode())
            tree = self.git(d, repo, "mktree", stdin=("100644 blob %s\tnote\n" % blob).encode())
            commit = self.git(d, repo, "commit-tree", tree, "-m", "fixture")
            self.git(d, repo, "worktree", "add", "-q", "--detach", os.path.join(d, "linked"), commit)
            self.assertEqual(self.git(d, repo, "for-each-ref"), "", "no ref may hold the commit")
            self.assert_scanned(repo)

    def test_guard_a_linked_worktree_whose_folder_was_moved_away_is_still_read(self):
        with tempfile.TemporaryDirectory() as d:
            repo, linked = self.detached_token_worktree(d)
            os.rename(linked, linked + ".moved")
            self.assert_scanned(repo)

    def test_guard_a_clean_repository_with_a_linked_worktree_exits_0(self):
        with tempfile.TemporaryDirectory() as d:
            repo, _ = self.with_linked_worktree(d)
            rc, rep = self.scan(repo)
            self.assertEqual((rc, rep.get("hit_count"), rep.get("unreadable_count")), (0, 0, 0))

    def test_guard_a_folder_inside_the_git_folder_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_refused(os.path.join(self.repo_with_token(d), ".git", "objects"))

    def test_guard_a_repository_root_still_scans(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_scanned(self.repo_with_token(d))

    def test_guard_a_symlink_to_a_repository_root_still_scans(self):
        with tempfile.TemporaryDirectory() as d:
            link = os.path.join(d, "link")
            os.symlink(self.repo_with_token(d), link)
            self.assert_scanned(link)

    def test_guard_a_bare_repository_still_scans(self):
        with tempfile.TemporaryDirectory() as d:
            self.assert_scanned(self.repo_with_token(d, "--bare"))


if __name__ == "__main__":
    unittest.main()
