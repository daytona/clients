**A failed sandbox token refresh is not retried on every call** — when the
proactive refresh of a sandbox access token fails while the held token is
still valid, calls keep using that token and the refresh is tried again
after 5 seconds, or after the API's retry hint when it is longer, instead of
on the very next call. A call cancelled while the refresh runs holds the next
one back the same way (Python and Go), since the refresh carries on without
it. Under a rate limit this no longer sends one token request per toolbox
call. Python, TypeScript and Go.
