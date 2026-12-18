# Kestrel

Never push directly to `main`. Start each change on a focused branch from updated `origin/main`. Inspect the working tree first, preserve unrelated work, review the staged diff and commit coherent changes.

Run `go test ./...` and `go vet ./...`. Push only the topic branch and open a pull request targeting `main`. Include the reason for the change and verification results. Resolve failing checks and review feedback before merging through GitHub. Respect required approvals.

Deploy completed features by merging the PR unless the user explicitly opts out of deployment. In that case leave the PR unmerged.

Railway waits for CI on the merge commit before deploying to workspace 2, project and service `kestrel`, environment `production`. Do not bypass CI with `railway up`. Verify the checks pass, the deployment for the merged commit succeeds and the public `/healthz` endpoint returns HTTP 200 before reporting deployment complete.
