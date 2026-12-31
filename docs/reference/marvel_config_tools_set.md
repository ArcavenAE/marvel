## marvel config tools set

Set a tool to an absolute path

### Synopsis

Set a tool to an absolute path.

The daemon reads the file each time it checks or starts a team from a library,
so no restart is needed.
The file is replaced whole.

```
marvel config tools set <name> <path>
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel config tools](marvel_config_tools.md)	 - Set the programs a recipe may ask for as tool:<name>
