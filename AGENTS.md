# Kestrel

Always deploy completed features unless the user explicitly says otherwise. Run `go test ./...` and `go vet ./...`, then push the completed work to `main` to trigger GitHub Actions and Railway. If the user opts out of deployment, keep the changes off `main` on GitHub.

Railway waits for CI before deploying to workspace 2, project and service `kestrel`, environment `production`. Do not bypass CI with `railway up`. Verify the checks pass, the deployment for the pushed commit succeeds and the public `/healthz` endpoint returns HTTP 200 before reporting completion.
