## marvel failover hold

Hold a policy, or an account as a target

### Synopsis

Hold a policy, or an account as a target

```
marvel failover hold <workspace/name> | --account <name> [flags]
```

### Options

```
      --account string   the account to hold or release as a failover target
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel failover](marvel_failover.md)	 - Hold or release an account failover policy or account, or clear its override
