**Waits near the events stream's subscription limit are answered sooner** —
when sandboxes the client stopped waiting on and new sandboxes to wait on went
out together, Python and TypeScript asked about the new sandboxes before
releasing the old ones, so near the server's limit on one stream the new
requests were refused and retried, and their waits saw their first answer
seconds late. The client now releases the old sandboxes first, as Go
already did.
