**`.v0`: state waits ride out brief server errors, build contexts skip
junctions** — with the 0.244.0 bundle, a state read during a `.v0` wait
(start, stop, pause, create snapshot, fork, resize, delete with wait, and the
others) that gets HTTP 502, 503 or 504 backs off and reads again, as for a
429, instead of failing the wait; the operation's own request is still not
retried. Python's `.v0` also leaves Windows directory junctions out of
build contexts, so a context with a junction no longer archives what it
points to.
