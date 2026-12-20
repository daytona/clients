**CLI: a saved sign-in stays with the API it was saved for** — a saved login
or `login --token` now records the API URL it was saved for and is sent only
there; a login is also refreshed and exchanged for platform tokens only
there. A command or a running `daytona mcp` that started before the same
profile was signed in to another API refuses the new credential (exit 3)
instead of sending it to the API it started with, and so does a profile
whose credential was saved for another API URL than the profile names.
Credentials saved by earlier releases belong to the profile's saved API URL
and keep working. A platform token whose exchange finishes after the profile
was signed in again or logged out is neither saved nor used, and a cached one
is used only with the sign-in it was exchanged from.
