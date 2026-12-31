## marvel config companies accept

Accept a library by name, version and tree hash

### Synopsis

Accept a library by name, version and tree hash.

The daemon reads the file at each apply and launch, so no restart is needed.
The file is replaced whole. add-cluster, repoint, use-cluster and remove-cluster
do not take this command's lock, so one of them run at the same moment can lose
one of the two writes.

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
