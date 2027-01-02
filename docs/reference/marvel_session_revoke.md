## marvel session revoke

Revoke a session's heartbeat token

### Synopsis

Revoke one session's heartbeat token.

From then on every daemon call the seat makes with that token is refused: its
heartbeats, bus beats and account calls, broker.token, run-sandboxed and
handoff put. The session keeps running and no new token reaches it. Replace it
with marvel shift --no-handoff, since the seat can no longer send a handoff.
The broker tokens the seat already holds last until their own end, so replace
the seat promptly.

A role with a heartbeat healthcheck sees those beats stop, and its restart
policy acts on the seat.

A local call is served only when the daemon classes it as outside its seats
and children; a plain terminal on its computer is the usual way. An admin
key may use the remote path. The daemon refuses a local caller it classes as
inside a seat, detached from one, started by the daemon, or unknown. The
class guards against a revoke made by mistake; it is not an access control
between programs of the same user.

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
