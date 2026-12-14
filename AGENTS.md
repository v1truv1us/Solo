# Build Solo with Solo

Use one Solo ledger for this checkout, including its linked worktrees. Read
[the Solo skill](skills/solo/SKILL.md) for the lifecycle and JSON commands.

1. Use an installed Solo binary that supports `--scope`. If none is available,
   build the current checkout with `go build -o /tmp/solo-dev ./cmd/solo` and
   use that binary by absolute path. Initialize from the main checkout once if
   needed. Do not initialize an independent ledger in each worktree.
2. Check the existing backlog before opening another task. Give code-change
   tasks narrow repo-relative scopes with `solo task create --scope ...`, or
   set them with `solo task update --scope ... --version ...` before claiming.
3. Mark the task ready, then claim it with `solo session start TASK --worker NAME`.
   Do the edits, tests, and commit in the returned worktree. If the work expands,
   use `solo session scope-add TASK --paths ...` before touching new paths.
4. If another task holds an overlapping scope, coordinate or choose a different
   ready task. Do not work around a conflicting claim with a second checkout.
5. Run `go test ./...` for Go changes. End the Solo session after verification,
   or write a handoff with what remains. Include the commit and test result in
   the session notes. The ledger is local; share branches or commits through
   Git, not by committing `.solo/` state.
