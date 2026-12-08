**A stale events stream no longer ends other sandboxes' waits** — when the
client chose a sandbox's events stream from an earlier API response and that
stream answered not-found, only the first such sandbox was asked about again
on its region's stream; every other sandbox of that region on the same stream
took its not-found as final, so `delete()` could return with the sandbox
reported `destroyed` while it was still being deleted, and other waits raised
a not-found error for a live sandbox. Every not-found from such a stream is
now no answer: the client stops using that stream for the region and asks
about all of that region's sandboxes it placed there on the region's stream
at once, and a later not-found from the region's stream is final as usual
(once, also when the stream the response named has a region's name);
sandboxes of other regions on the same stream stay on it. A stream chosen
from an API response is also kept apart from a region's own stream of the
same name, and a region the API moves to another stream takes only its own
sandboxes along, so no sandbox waits on a stream of another region. Python,
TypeScript and Go.
