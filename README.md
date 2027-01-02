# Kestrel

Single-account Android gateway for OpenAI Responses. Go 1.25.3+, standard library only. Run `go test ./...` and `go vet ./...`. Merge a pull request into `main` to deploy. GitHub Actions runs tests and vet. Railway waits for successful checks before automatically deploying to the kestrel production service in workspace 2. Railway settings are managed on the service directly. Use one replica, serverless sleep, HTTP health check /healthz and public HTTPS port 8080. Sleep can delay the first request. Set Railway draining time to 15 seconds. On SIGTERM or interrupt Kestrel stops accepting connections, waits up to 10 seconds for active requests, then closes remaining connections. Longer requests can be interrupted during deployment.

## Android

Use the system browser (e.g. AppAuth), never an embedded WebView. Base URL is https://kestrel-667f9182.up.railway.app. Register the callback in Android. The default client is saddlebag with redirect URI `app.saddlebag:/oauth2redirect`. Set CLIENTS to a JSON object mapping client IDs to unique reverse-domain callbacks to replace this list. Private schemes can be claimed by another app. Only approve sign-ins initiated from a trusted app.

1. Open GET /oauth/authorize with response_type=code, client_id, redirect_uri, random base64url state (32 random bytes), code_challenge_method=S256 and code_challenge (unpadded base64url SHA256 of a fresh PKCE verifier). Signing in through OAuth or the dashboard remembers this browser for both. Subsequent requests still require tapping Allow. Sign out at /dashboard to clear the browser session. Check the returned state.
2. Within 60 seconds POST form-encoded grant_type=authorization_code, code, client_id, redirect_uri and code_verifier to /oauth/token. The opaque bearer token has no expiry. Encrypt it with an Android Keystore key in private storage excluded from backups. Reuse across launches. On logout POST /oauth/revoke with the same Authorization header (204), then erase it. Sign in again on 401 only. Previous timed tokens require one new login.
3. POST JSON to /v1/responses with Authorization: Bearer <token>. Native HTTP only. Supports gpt-5.4-mini, gpt-6-luna and gpt-6.1-terra subject to upstream availability. Text, inline images, function calls and structured output only. No streaming. Storage forced off. Maximum 12 MiB request, 4096 output tokens (default 1200).

Stable `saddlebag` sessions also support `gpt-6.2-sol` and `gpt-6.3-astra` on `/v1/responses` and compact `chat` and `explain`, with or without Fast mode.

Only authenticated `saddlebag` sessions can request Fast mode on `/v1/responses`. Include `"service_tier":"fast"` on each chat and tool round that should use the higher rate. Omit the field for normal processing. Other tier values are rejected. The same model restrictions, usage accounting and request limits apply.

### Low-bandwidth transfers

The default Responses reply preserves the full upstream JSON. Clients can opt into each saving independently.

- To compress an upload, send gzip bytes with `Content-Encoding: gzip` and keep `Content-Type: application/json`. Both encoded and decoded requests must fit the route limit. Kestrel returns 413 for oversized requests, 415 for unsupported encodings and 400 for corrupt gzip. After admission the server allows two minutes to read the upload. Network intermediaries and client timeouts can still interrupt it.
- Allow the HTTP client to negotiate gzip downloads. Kestrel normally compresses eligible replies over 512 bytes when the compressed body is smaller. On the compact Saddlebag route the threshold is 256 bytes and the savings must also cover the encoding header. Clients that set `Accept-Encoding` themselves may need to handle decompression.
- On `/v1/responses`, send `Prefer: return=minimal` to receive just `status` and the complete `output` array. The server signals this with `Preference-Applied: return=minimal`. This omits echoed instructions, tools and usage from the download. Token accounting, error responses and upstream requests are unchanged.

### Saddlebag Assistant and Scratch

Stable `saddlebag` sessions can POST JSON to `/v1/saddlebag/responses`. The client sends `profile`, `model` and `input`. Kestrel attaches versioned instructions, schemas and tool definitions. Chat and `explain` additionally require the local `date` (YYYY-MM-DD) and `effort` (low, medium or high). Only these two profiles accept `fast: true`. The `explain` profile offers only lookup. The phone performs all ledger operations and requires user approval to save. Text notes use `scratch` or `transcript` with Mini. Images use `photo` or `receipt` with Luna or Terra, high detail and medium effort. The transcription profiles omit transaction extraction.

The same authentication, limits, usage accounting and store-off policy apply as on `/v1/responses`. The response preserves status, text, refusals, function names, call IDs and arguments. These calls do not use Coach or its replay cache.

- Use gzip for photos. Text can use `Content-Encoding: deflate` with zlib framing and the public UTF-8 vocabulary in `assets/saddlebag-v1.json`.
- A successful text-only chat response can include a 16-character `Saddlebag-Base` header. The next upload can send that header with DEFLATE using the last 32 KiB of the public vocabulary followed by the previous decoded request, taken together. Kestrel reconstructs the complete body before validating it.
- If the dictionary has expired, Kestrel returns 409 and `Saddlebag-Base: missing` before reserving quota or contacting the model. Only then may a client automatically resend using the public vocabulary. A connection failure can still represent a billed generation.
- At most 16 authenticated sessions can each retain one dictionary for two minutes in process memory. The cache excludes photo and Scratch requests, transcripts, developer messages, pending draft lists and tool results. Session revocation or deletion drops its dictionary. No chat data is written to the ledger.

Generate the public asset with `node scripts/assistant-protocol.mjs ../kestrel/assets/saddlebag-v1.json` in the Saddlebag checkout. Both test suites pin the same digest. Use a new protocol version when changing a deployed template or the vocabulary. Existing versions and the generic route remain available to older apps.

### Setlist Coach

Setlist and Setlist Dev can POST to `/v1/setlist/coach` with the same bearer authentication, request IDs, limits and usage accounting. Send JSON with `date` (Damascus YYYY-MM-DD), `live` and `edit` flags, and `input` containing the context plus up to ten text messages. Set `model` to `gpt-6-luna`, `gpt-6.1-terra`, or `gpt-6.2-sol`. Clients omitting it retain the original GPT-5.4 mini default. Optional gzip is supported. Both wire and decoded bodies are limited to 1 MiB. The server attaches the versioned prompt and tool definitions, forces storage off and returns only the message and function call fields in `output`. Ordinary requests are stateless. Large responses use gzip when accepted. The standard Responses route is unchanged.

#### Optional mobile delivery

1. Use a fresh `Setlist-Turn` header (32 lowercase hex digits) for each distinct message and context. Start with a gzip request. A gateway that ignores the header returns normal JSON. No extra negotiation request is needed.
2. With the header, Kestrel returns gzip when accepted and streams `application/x-ndjson`. A blank line acknowledges receipt and continues every four seconds while waiting. A JSON string is provisional text. `{"card":"plan"}` signals progress. Only the terminal `{"output":[...]}` can be applied. An `error` object carries a numeric status after HTTP headers have been sent. An incomplete generation produces 422 and should not be retried automatically. EOF before a terminal line means delivery was interrupted.
3. After receipt, the next request can use `Content-Encoding: deflate` with a zlib wrapper and the last 32 KiB of the preceding decoded request as its preset dictionary. Send that turn key in `Setlist-Base`. The initial reply also advertises `Setlist-Dictionary`, a version of the public app vocabulary. If it matches the bundled dictionary, the client can use the version as the base for a fresh conversation or after restarting. Both schemes reconstruct the entire original JSON before validation.
4. On a missing base (409) or unsupported encoding after rollback (415), retry once using gzip and the same turn key. After a disconnect, identical retries can join in-progress work or receive its completed reply. A key reused with different decoded bytes returns 422. Every HTTP attempt still counts toward the rolling limits.

An admitted generation can run for up to 90 seconds after a disconnect. For Coach, only the opt-in route keeps temporary chat data. At most 16 turns share a process-local cache, scoped by authenticated session. It holds a request digest, up to 32 KiB of request data per turn and a compact reply of up to 128 KiB for five minutes after completion. Revocation clears the session's entries. No chat data is written to the ledger. Eviction, expiry, process replacement and oversized replies can require a new paid generation. The request log's `stream_status` field reports the terminal status separately from the initial HTTP response.

Only opt-in requests use the v2 prompt and card schema. These match the current equipment catalog and distinguish questions about the workout from requests to edit it. Generate both public assets from the Setlist checkout with `node scripts/coach-tools.mjs ../kestrel/assets/setlist-tools-v2.json ../kestrel/assets/setlist-dictionary.json`. Keep v1 compatible with deployed phones. Changes to the app vocabulary alone are safe to roll out in either order. The client can always use gzip.

## Operations

Set OPENAI_API_KEY to a dedicated project key, LOGIN_USER to the account name, PASSWORD_HASH to stdout from `go run . hash` with a unique 16+ byte password piped via stdin, and TOKEN_SECRET to 32 random bytes encoded in base64. Use Railway secret variables. RAILWAY_PUBLIC_DOMAIN is supplied by Railway. Rotate TOKEN_SECRET with password changes to invalidate outstanding tokens. Never ship these values in apps.

Before rollout mount a persistent volume writable by UID 65532 and set STATE_FILE to an absolute file path there (e.g. /data/kestrel.json). Run one process. Missing configuration or unreadable state stops startup. The file stores HMAC session identifiers and request timestamps. Protect backups, since restoring old state can restore revoked sessions. A stolen bearer permits access until revoked. For a lost device rotate TOKEN_SECRET and never reuse the old value.

Rolling limits persist across sleep and restarts. Each device session gets 12 requests per minute, with 20 per minute and 300 per 24 hours shared across the account. Authenticated JSON attempts count even on validation failures or busy responses. Back off on 429. A rolling quota denial includes `Retry-After` in seconds until all applicable windows have room. Three concurrent requests, six login attempts and 30 token exchanges per minute are enforced in memory (concurrency has no time window). Pending codes disappear on restart.

Service logs correlate X-Request-ID, session fingerprint, status, duration, model and reported input/output tokens. The JSON request log includes the route, encoded body bytes read and written (`request_bytes`, `response_bytes`), decoded request and upstream reply sizes (`decoded_bytes`, `upstream_bytes`), upload read and decode time (`read_ms`), upstream wait including body read (`upstream_ms`), upstream HTTP status (zero if unavailable) and client cancellation. Byte counts exclude headers. A write does not confirm delivery. Compare with Railway HTTP logs for edge disconnects. No request or response content is logged.

Warnings fire at 240 and 270 daily attempts and on quota denials. Configure log alerts for those warnings. Request limits cannot enforce a billing cap. Monitor upstream usage. Health checks only report process availability.
The installed app and / open the dashboard directly when the browser is signed in. Signed-out visitors see the landing page. Open /dashboard with the gateway credentials to monitor rolling quotas, hourly attempts, stored app sessions and cumulative reported tokens. The dashboard refreshes every 30 seconds except while managing sessions. Under App sessions, choose Manage sessions to set or clear a display name, reset the session's minute counter and last request time, or delete the session to revoke its bearer token. Shared limits and token totals are unchanged. Choose Done to resume refresh. Sign out to clear its browser cookie.
Railway uses RAILWAY_RUN_UID=0 with STATE_FILE=/data/kestrel.json to initialize the root-owned mount. Linux startup drops privileges to UID/GID 65532 before serving.

## CI performance checks

Each PR compares its GitHub merge candidate with the PR base. Pushes to main
compare against the previous tip. Both binaries use the candidate's
[gateway fixtures](gateway_test.go) on one runner. Review fixture changes
alongside the results. Keep fixtures compatible with both revisions.

The performance job summary shows median time, allocated bytes, allocations,
and body bytes for home and login HTML, the outgoing Responses API
request, a compact chat reply and a Coach reply. The proxy uses in-memory state and a fake upstream, excluding disk,
network, and model latency. Negative deltas indicate improvements.
Variable payload sizes or growth above 5% fail CI. A slowdown above 25%
must appear in both the median and at least six of seven alternating pairs
to fail. Allocation metrics are informational.

Run a local sample with
`go test -run '^$' -bench BenchmarkGateway -benchmem -cpu 1 .`.

Run `go test -run TestWireBudgets -v -bench BenchmarkWire -cpu 1 .` for
the [wire fixtures](wire_test.go). A real HTTP/1.1 loopback server measures
headers, framing and encoded bodies in both directions for chat, a base64
photo and Coach. Tests enforce separate upload and download budgets. CI also
reports transfer time estimated at 64 kbit/s (8,000 bytes/s). This excludes
TCP/IP, TLS, round trips, radio conditions and model latency. The synthetic
fixtures approximate observed request sizes and contain no production data.
