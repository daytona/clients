**Mac reservations** — `charge_pending` in Python, `chargePending` in
TypeScript and `ChargePending` in Go tell whether a purchase still waits for
billing. While it is true, the purchase is not final, even if its status is
`failed`: do not buy again with a new idempotency key; send the same request
with the same key later. `daytona reservation` shows such a purchase as
`failed (payment pending)`, and `reservation create` names the key to repeat.
`reservation create` and `reservation renew` also name it when they get no
answer.
