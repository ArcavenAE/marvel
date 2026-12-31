## marvel config vars set

Set a host value

### Synopsis

Set a host value.

The daemon reads the file each time it checks or starts a team from a library,
so no restart is needed.
The file is replaced whole.

```
marvel config vars set <var> <value>
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel config vars](marvel_config_vars.md)	 - Set the host values behind {var:<name>} in a recipe
