These are documented-shape fixtures, not recordings. No live plex.tv call was
made, and the token and client identifier are dummy values.

The create, pending and claimed shapes follow Plex's
[PIN flow documentation](https://forums.plex.tv/t/authenticating-with-plex/609370).
The expired fixture models a 404 response for a PIN that no longer exists.
`expiresIn` is provided by Plex; curatebrr adds no expiry, polling schedule or
retry limit. The exact expired response body is illustrative and is not parsed.

These fixtures do not verify a live response from plex.tv.
