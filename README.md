# Kestrel

Single-account Android gateway for OpenAI Responses. Go 1.25.3+, standard library only. Run `go test ./...` and `go vet ./...`. Deploy with `railway up` to the linked kestrel service in workspace 2. Railway settings are managed on the service directly. Use one replica, serverless sleep, HTTP health check /healthz and public HTTPS port 8080. Sleep can delay the first request.

## Android

Use the system browser (e.g. AppAuth), never an embedded WebView. Base URL is https://kestrel-667f9182.up.railway.app. Register the callback in Android. The default client is saddlebag with redirect URI `app.saddlebag:/oauth2redirect`. Set CLIENTS to a JSON object mapping client IDs to unique reverse-domain callbacks to replace this list. Private schemes can be claimed by another app. Only approve sign-ins initiated from a trusted app.

1. Open GET /oauth/authorize with response_type=code, client_id, redirect_uri, random base64url state (32 random bytes), code_challenge_method=S256 and code_challenge (unpadded base64url SHA256 of a fresh PKCE verifier). Sign in and check the returned state.
2. Within 60 seconds POST form-encoded grant_type=authorization_code, code, client_id, redirect_uri and code_verifier to /oauth/token. Keep the bearer token in memory. Sign in again after 15 minutes. No refresh tokens.
3. POST JSON to /v1/responses with Authorization: Bearer <token>. Native HTTP only. Supports gpt-5.4-mini, gpt-6-luna and gpt-6.1-terra subject to upstream availability. Text, inline images, function calls and structured output only. No streaming. Storage forced off. Maximum 12 MiB request, 4096 output tokens (default 1200).

## Operations

Set OPENAI_API_KEY to a dedicated project key, LOGIN_USER to the account name, PASSWORD_HASH to stdout from `go run . hash` with a unique 16+ byte password piped via stdin, and TOKEN_SECRET to 32 random bytes encoded in base64. Use Railway secret variables. RAILWAY_PUBLIC_DOMAIN is supplied by Railway. Rotate TOKEN_SECRET with password changes to invalidate outstanding tokens. Never ship these values in apps.

Global limits per process are six login attempts per minute, 20 authenticated requests per minute, 300 per 24 hours and three simultaneous requests. Restarts and sleep clear counters and pending codes. These limits can deny legitimate users access and cannot enforce a billing cap. Monitor upstream usage. The health endpoint only checks process availability.
