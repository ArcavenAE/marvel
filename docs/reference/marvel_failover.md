## marvel failover

Hold or release an account failover policy or account, or clear its override

### Synopsis

Switches for account failover, set by a person on the host (design section 2.1).

hold <workspace/name>    the policy is evaluated and shown, but starts no move
hold --account <name>    no policy moves a scope onto that account
release ...              the same targets, put back
clear <workspace/name>   remove the policy's account override record and end its
                         fault; refused while a move is running, or while one is
                         in a state this release does not know; it changes no
                         hold, policy or seat, and moved roles go back at their
                         next start; a move stopped before any role was shifted
                         shows no commands: leave its override in place; release
                         the hold or enable the policy, and marvel can propose
                         again, subject to the cooldown and the move limit;
                         after a stopped or faulted move, wait until
                         the team's shift or seat replacement has ended, copy the
                         commands the listing shows, then clear, and then run
                         each marvel shift <team> --role <role> of them, one at a
                         time: the policy's roles are
                         back on their first login. That shift asks only the
                         oldest live seat of the role for its handoff and ends
                         the others unasked, so save their work first. Then
                         release or enable the policy if it is held or disabled,
                         and marvel can propose the move again after the cooldown
                         and, with the default limit of one move in a window, not
                         before the recorded reset

hold and release are local only, and an apply never clears a hold.

### Options inherited from parent commands

```
      --cluster string       named cluster from ~/.marvel/config.yaml
  -i, --identity string      private key file for SSH auth (overrides cluster identity)
      --marvel-home string   marvel's state root, an absolute path (default ~/.marvel); sets $MARVEL_HOME, and the flag wins over the variable
      --socket string        explicit daemon address (overrides --cluster)
```

### SEE ALSO

* [marvel](marvel.md)	 - Agent orchestration control plane
* [marvel failover clear](marvel_failover_clear.md)	 - Clear a policy's account override record
* [marvel failover hold](marvel_failover_hold.md)	 - Hold a policy, or an account as a target
* [marvel failover release](marvel_failover_release.md)	 - Release a hold
