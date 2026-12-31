## marvel config vars

Set the host values behind {var:<name>} in a recipe

### Synopsis

Set the host values behind {var:<name>} in a recipe

```
marvel config vars
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel config](marvel_config.md)	 - Manage marvel cluster configuration
* [marvel config vars list](marvel_config_vars_list.md)	 - Show the host values
* [marvel config vars set](marvel_config_vars_set.md)	 - Set a host value
