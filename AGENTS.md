# Kestrel

Always deploy completed features to production unless the user explicitly says otherwise.

Run `go test ./...` and `go vet ./...` before deploying. Confirm `railway status` targets workspace 2, project and service `kestrel`, environment `production`. Deploy with `railway up`. Verify the new deployment is online and the public `/healthz` endpoint returns HTTP 200 before reporting completion.
