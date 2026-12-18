# Kestrel

Never push directly to `main`. Start each change on a focused branch from updated `origin/main`. Inspect the working tree first, preserve unrelated work, review the staged diff and commit coherent changes.

Run `go test ./...` and `go vet ./...`. Push only the topic branch and open a pull request targeting `main`. Include the reason for the change and verification results. Resolve failing checks and review feedback before merging through GitHub. Respect required approvals.

Deploy completed features by merging the PR unless the user explicitly opts out of deployment. In that case leave the PR unmerged.

Railway waits for CI on the merge commit before deploying to workspace 2, project and service `kestrel`, environment `production`. Do not bypass CI with `railway up`. Monitor both the PR and the production rollout. After merge, follow CI and Railway for the exact merge SHA through replacement of the previous deployment. Check Railway project events and logs for both deployment IDs, including crashes during shutdown, and verify public `/healthz` returns HTTP 200. Investigate failures and report any handover issues even if the new deployment succeeds. Continue monitoring until the rollout is verified.
