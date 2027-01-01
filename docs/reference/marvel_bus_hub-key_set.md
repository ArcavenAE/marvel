## marvel bus hub-key set

Approve the hub by its whole SHA256 host key fingerprint

### Synopsis

Approve the hub by its whole SHA256 host key fingerprint

```
marvel bus hub-key set <fingerprint> [flags]
```

### Options

```
      --replace string   the value now set, required to change it to a different one
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel bus hub-key](marvel_bus_hub-key.md)	 - Read, set or clear the approved host key of the bus hub
