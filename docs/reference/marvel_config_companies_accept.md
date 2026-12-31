## marvel config companies accept

Accept a library by name, version and tree hash

### Synopsis

Accept a library by name, version and tree hash.

The daemon reads the file each time it checks or starts a team from a library,
so no restart is needed.
The file is replaced whole.

```
marvel config companies accept <name> <version> <hash>
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel config companies](marvel_config_companies.md)	 - Set the library folders, accepted libraries and spawn log
