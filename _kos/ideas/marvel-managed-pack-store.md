# A marvel-managed store for sideshow content packs that seats cannot edit

**Status: idea. Pre-hypothesis. Nothing here is measured or committed, and
parts of it may contradict each other.**

Captured: 2026-12-03
Source: operator asks I-1024 and I-1025, recorded by director.
Tags: [atelier]
Subject: marvel. The store, the attach and the session digest are marvel's,
and without marvel there is no idea to file. Sideshow (the install target) and
wardrobe (the content) are objects it serves. It was first drafted at the
orchestrator as a boundary idea; review applied the subject test and it moved
here.
Related: ADR-008 at the orchestrator (pack management phased across sideshow
and marvel), and `docs/spec/29148/proposed-nodes/question-pack-management-ruling.yaml`

## The ask

The operator, verbatim: "we need some structured file storage in marvel where
durable, sideshow-managed content packs can be injected into file storage
managed by marvel, that are not editable by seats, but are used to initialize
agents, are versioned".

Five properties are in that sentence:

1. the storage is marvel's, and it has structure;
2. sideshow puts packs into it, and stays the pack manager;
3. the content is durable;
4. a seat cannot edit it;
5. it is what an agent is initialized from, and it is versioned.

A second ask the same day (I-1025), verbatim: "we would need some kind of
design that injexts read only files onto seats, workspaces, in some way that
can be used by a seat, a team or across them, that can use different versions,
even at the same time, then direct which files are referenced/used at agent
init time".

It adds four more:

6. the files are injected onto seats and workspaces, not only held in a store;
7. the scope of an injection is a seat, a team, or several teams;
8. different versions are in use at the same time;
9. something directs which files an agent reads at init.

## What exists today

- Wardrobe is installed by hand into a directory in the user's home, as a
  detached git checkout made read-only with `chmod`. The update steps are in
  its README: fetch, make writable, check out a commit, make read-only again.
- The launcher reads a seat's role from that directory at spawn and hands the
  text to the seat as its system prompt. A digest of the rendered prompt is
  printed on the spawn line.
- Sideshow has its own pack store in the user's home, with frozen
  compositions and signed tarballs. The site overlay added on 2026-12-03 is
  found there when no other root is set.
- Marvel knows none of this. A team manifest names a launcher script; which
  wardrobe commit that script reads is whatever is on disk on that host.

Three things that happened on 2026-12-03 are the case for the idea:

- Two fleet hosts ran different wardrobe commits for most of the day, and a
  third host could not be reached to be read at all. Nothing in marvel could
  say which commit a running seat was started from.
- "Not editable by seats" is a file mode today. The same account that runs a
  seat owns the files, so the property holds only while no seat runs
  `chmod`. A seat on one host was refused that step by its permission
  classifier and the install was run by director instead, which is the
  boundary working by a side effect and not by design.
- A director install had 31 of 37 commands resolving into a checkout a seat
  could switch branches in. The fix was a content-addressed directory per
  installed set. That is the same shape this idea asks for, built once, for
  one tool.

## What it might look like

A store marvel owns, addressed by content:

```
<marvel home>/packs/<pack name>/<version or digest>/...   read-only
```

There is no single "current" link: property 8 rules it out. Which version a
seat gets is decided by a declaration, per scope, at spawn.

- **Inject.** Sideshow gains a marvel install target ("sideshow becomes
  marvel-aware with a direct install target" is ADR-008's phase-later
  sentence). Sideshow verifies the signature and composition, then hands
  marvel a tree; marvel records the digest, the pack name and version, and
  who injected it and when.
- **Declare, by scope.** A pack can be named at three levels: the workspace
  (every team in it), the team, and the role or seat. The narrowest
  declaration wins, so one team can run a newer version of a pack while the
  team beside it stays on the old one, and one seat can trial a version its
  own team does not yet use. This is ADR-008's phase next ("marvel manifests
  describe which packs a workspace needs"), with the scopes added.
- **Select.** A declaration names more than a pack: it says which files in it
  the seat's init reads (this role, this identity, these fragments, this
  overlay). Marvel resolves the declarations into one list per seat, the
  seat's bill of materials: pack, digest, and the paths init will read.
- **Attach.** At spawn marvel gives the seat a read-only view of exactly the
  trees on its list, at paths named in the seat's environment. The launcher
  reads the role from those paths, not from the user's home. Two seats side
  by side can hold different digests of the same pack, because each view
  points at its own digest directory and nothing is copied or switched.
- **Record.** The session record carries the digest of every pack the seat
  was started from. `marvel describe session` then answers "which wardrobe is
  this seat running" on any host, which today takes a login to that host.
- **Roll back.** Old digests stay. Rolling back is changing a declaration to
  the earlier digest; a running seat keeps what it was started with.

## The hard part: "not editable by seats"

A file mode is not a boundary when the seat and the store share an account.
Candidates, weakest first:

1. Read-only modes plus the seat's permission rules denying writes to the
   store path. Cheap. It is what exists now, moved to a known path.
2. A sandbox profile on the seat's process that denies writes to the store.
   Marvel already generates a privacy-folder deny block for seats; a store
   deny is the same mechanism.
3. A check instead of a wall: marvel hashes the store at spawn and on a
   schedule against the recorded digests, and refuses to start a seat from a
   tree that does not match. Tampering is then detected even if it is
   possible.
4. A different owner: the store belongs to an account or a service the seat's
   account cannot write as. Strongest, and the most setup per host.

2 and 3 together may be enough, and neither needs a new account. Which of
these the operator means by "not editable" is an open question.

## How it sits with what is ruled

- **ADR-008** already plans this in outline: marvel "attaches
  already-installed packs", with "read-only plus sideloaded directories" and
  "no union/overlay mounts", gated on a workspace-VFS study. This idea is
  narrower than that phase: a store and a read-only attach, with no virtual
  filesystem. It may be a first step that does not wait for the study, or it
  may be the thing the study should decide. Not settled here.
- **Independence (SOUL 2, ADR-005).** Sideshow must still install to a plain
  directory with no marvel present, and marvel must still start a seat whose
  launcher reads from the user's home. The store is the better path when both
  are present, never the only one.
- **Custody (SOUL 3, ADR-009).** A pack is content, not a credential. A pack
  that carries a secret does not belong in the store; the store should refuse
  one, or at least say so.
- **Marvel stays thin.** ADR-008 says "no pack subsystem, no second package
  manager". Storing and attaching a tree someone else verified is not
  managing packages; resolving versions, fetching or verifying signatures
  would be. The line needs stating before anything is built.

## Open questions

1. Is the unit a pack version, a content digest, or both? A version a human
   reads and a digest a machine checks is the usual answer.
2. Who may inject: the operator only, director, or any seat through sideshow
   with a reviewed pack? Today's install grant (a seat may install wardrobe
   once the PR is merged with a review from the other lane) is a rule about
   people; the store could carry it as a check on a signature.
3. One store per host, or one per cluster that hosts read? A per-host store
   repeats today's "three hosts, three states" unless marvel reports each
   host's digests in one place.
4. What else goes in besides wardrobe: the site overlay, a project's own team
   section, skills, the launcher itself?
5. Does a seat's handoff or a shift pick up a newer pack, or does a session
   chain stay on the digest it started with until someone says otherwise?
6. Does "structured" mean more than name and version: a declared layout that
   marvel validates (roles here, fragments there), or just a tree?

7. When two scopes declare the same pack at different versions, the narrowest
   wins. Is that always right, or can a workspace pin a floor (a safety pack
   no team may replace with an older one)?
8. Is the list of files init reads a thing a manifest author writes, or does
   the pack state its own entry points and the manifest only pick among them?
9. How does a seat see its view: a directory per seat made of links into the
   store, a read-only mount, or only environment variables naming store
   paths? ADR-008 rules out union and overlay mounts.
10. Does anything need to be shared across clusters, or is "across teams"
    always within one host's store?

## Smallest probe

Half of it exists. Wardrobe's slice step already prints `tree=<short commit>`
on every spawn line, and refuses a dirty root unless told to allow it (then
`tree=dirty`). What is missing is the reading: `marvel describe session` does
not show that line, and nothing compares it across hosts. Showing it there
gives the "which version is this seat on" answer without a store, and shows
how often hosts disagree, before one is designed.

## Next

If this crystallizes, it becomes a frontier question and a probe brief here;
sideshow's install target would be a question in sideshow's own graph.
