## marvel bus hub-key

Read, set or clear the approved host key of the bus hub

### Synopsis

Read, set or clear the approved host key of the bus hub (bus.hub.host_key).

Setting it approves the hub: while the leaf link is down, marvel gives the
broker any remembered address where the hub shows this key. Read the value on
the hub itself with `marvel keys host-fingerprint`, never over the network.

The daemon saves the value to its config file and applies it at once, with no
reexec. Changing or clearing it forgets every address the old value proved. It
needs an admin key and works over --cluster.

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel bus](marvel_bus.md)	 - Inspect the cluster's message bus
* [marvel bus hub-key get](marvel_bus_hub-key_get.md)	 - Print the approved host key of the hub
* [marvel bus hub-key set](marvel_bus_hub-key_set.md)	 - Approve the hub by its whole SHA256 host key fingerprint
* [marvel bus hub-key unset](marvel_bus_hub-key_unset.md)	 - Clear the approved host key of the hub
