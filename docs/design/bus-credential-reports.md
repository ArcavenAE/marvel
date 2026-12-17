# Bus credential reports (marvel#1730)

A seat's director shim that leaves because its bus credential was refused
(director#835, #837) sends one final `bus.beat` with `refused: true` and one of
two cause codes. This note records what marvel does with it, as ruled by the
director on 2026-12-11 (01M9HTRZBA, 01M9HV11BT, 01M9HV49PA, 01M9HV514G,
01M9HVKFFR).

## The record

`bus.beat` takes `refused` and `cause`. A refused beat must carry exactly one of
`credential-repaired` (a probe's dial was accepted) or `credential-refused` (the
shim's 5 minute bound ended, still refused). Any other cause, an empty one on a
refused beat, and any cause on a plain beat is refused with
`ErrBusBeatCause` before anything is stored. A refused beat does not stamp
`LastBusBeat`. The session keeps `BusRefusedAt`, `BusRefusedCause` and
`BusRefusedHeld`; the controller clears them once it has acted.

## What the controller does

- `credential-refused`: reported at once, never a shift. It opens no episode.
- `credential-repaired`, with a bus beat older than `api.BusHealthTimeout`: the
  seat's role shifts the way a manual shift does, through the handoff request
  (cause `bus-credential-repaired`) or at once for a role that declares no
  handoff. The shift opens a one hour episode on the role, kept in
  `Team.BusRefusals` and pruned after the hour.
- A second repaired record inside the episode is reported at warning and does not
  shift.
- A repaired record that arrives while a shift is pending or running is held. A
  shift is a whole role's. When the hold clears, a record whose seat is gone is
  dropped with one warning report and the completed shift opens the episode;
  otherwise the seat's own request opens.

Strictly older is the comparison for both bounds: a beat exactly at the timeout
is not stale, and an episode exactly one hour old still blocks.

## Delivery

Every report is a ring event (`bus.refusal-reported`; error for
`credential-refused`, warning otherwise) and one envelope, by the legs of
handoff-missing: a REQUEST from marvel with authority none to
`role://<team>/supervisor`, or to the director when the team has no supervisor
role and the leg is on. The text holds the seat key, the team, the role, the cause
code and the episode start, and no credential or server text. The dedupe id is
keyed by seat, episode and cause. A failed publish emits
`team.shift-handoff-undelivered` once and retries at the next handoff window.
Retry state is in memory, as handoff-missing's attempt record is.
