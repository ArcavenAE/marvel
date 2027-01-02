## marvel session revoke

Revoke a session's heartbeat token

### Synopsis

Revoke one session's heartbeat token.

The daemon refuses the old token from then on and says it was revoked. The
session keeps running. No new token reaches it, so its heartbeats and account
readings stay refused until the seat is replaced with marvel shift.

A role with a heartbeat healthcheck sees those beats stop, and its restart
policy acts on the seat.

```
marvel session revoke <session-key>
```

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel session](marvel_session.md)	 - Act on one session
