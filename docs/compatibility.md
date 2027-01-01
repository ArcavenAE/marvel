# Upgrade and rollback of the store

Read this before moving a daemon to another build. It says what a daemon does
with the store it finds, and what it takes to go back. It describes today's
behavior. marvel is before v1 and promises no store stability between releases.

The store is `~/.marvel/state/marvel.bolt` unless the daemon was started with
`--state-bolt`.

<!-- store-schema -->
This build writes store schema **2**.
<!-- /store-schema -->

## What a daemon does with the store

The test `TestUpgradeDocMatchesSchemaBehavior` makes each of these stores,
opens it and compares the result with this table. "Version stamp" is the value
on disk before and after the start.

<!-- store-open -->
| Store on disk | Daemon start | Version stamp | Backup file | Migration logged |
|---|---|---|---|---|
| newer than this build | refused | 3 then 3 | none | no |
| current | opens | 2 then 2 | none | no |
| version 1 | opens | 1 then 2 | written | no |
| version 1, backup file already there | refused | 1 then 1 | already there | no |
| version 1, daemon started in / | refused | 1 then 1 | none | no |
| no version stamp | opens | none then 2 | none | no |
| version stamp of 0 | opens | 0 then 0 | none | no |
<!-- /store-open -->

## Upgrade

A version 1 store is migrated on the first start of a newer daemon. The
migration is one way. Every team that declared no working directory is given the
directory the daemon started in, so start the daemon from the directory its
seats run in. A daemon started in `/` with such a team refuses and changes
nothing.

<!-- store-backup -->
A migration writes its backup to `<store>.v1.bak`.
<!-- /store-backup -->

The backup is mode 0600. The migration writes nothing to the log
([marvel#524](https://github.com/ArcavenAE/marvel/issues/524)), so look for the
file. If a backup of that name is already there beside a version 1 store, the
daemon refuses to start: an earlier migration was interrupted or the file is
stale. Move it aside, keeping it, and start again.

## Rollback

A daemon refuses a store stamped newer than the schema it knows, so a version 1
binary cannot open a migrated store. To go back across the migration:

1. Stop the daemon.
2. Move the version 2 store aside. Keep it.
3. Copy `<store>.v1.bak` to the store path.
4. Move `<store>.v1.bak` aside too, so that a later upgrade can take a new one.
5. Start the old binary.

Everything written after the migration is lost by this.

Between two builds that write the same schema there is no store step: both open
it. Whether an older build keeps what a newer one recorded is not checked here.

A rollback can have other steps than the store. The admin guide's
[Version skew](admin-guide.md#version-skew) section covers the daemon, the CLI
and the bus.
