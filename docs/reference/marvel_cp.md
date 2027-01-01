## marvel cp

Copy one file to or from a daemon's cp jail

### Synopsis

Copy one regular file to or from the directory a daemon's owner has set
aside for cp. One side is a local path and the other is <cluster>:<path>,
with the path relative to that jail. A local path that holds a colon is
written with a slash before it, as in ./a:b.

Nothing is overwritten unless --replace is given, on either side. A pulled
file is created mode 0600.

A cluster reached over SSH needs a key you name, with --identity or the
cluster's identity in the config; the SSH agent and default keys are never
used. A bare TCP address is refused: use a unix socket, mrvl:// or ssh://.
A failure after the request was sent is reported as unknown: the daemon may
still have done the work.

cp is not for key material. Tokens, keys and credential files go through
`marvel credential`. A push is refused before anything is sent when any
name on the way to the file is a credential file name: a folder or file in the
local path, the working directory's included, a link in a chain, or a part of a
link's target, also one a later ".." leaves. No flag overrides that.

```
marvel cp <src> <cluster>:<dst> | cp <cluster>:<src> <dst> [flags]
```

### Options

```
      --replace            replace an existing target file
      --timeout duration   bound on the whole exchange with the daemon (default 2m0s)
      --workspace string   workspace whose jail to use (default $MARVEL_WORKSPACE, else default)
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel](marvel.md)	 - Agent orchestration control plane
