**Migration guide: 0.x lifecycle settings translate explicitly** —
`upgrade/MIGRATION.md` has a new Lifecycle settings section, and the
`--suggest-v2` notes for `create`, `set_autostop_interval` /
`setAutostopInterval` and `set_auto_delete_interval` / `setAutoDeleteInterval`
now give the v2 lifecycle policy for each 0.x value. The `create` notes also
warn that the v2 timeout and its default (the project's, else 300 seconds)
apply. v2 deliberately has no timer that deletes a sandbox after it has been
stopped for a while; the guide lists five ways to replace an auto-stop
followed by an auto-delete.
