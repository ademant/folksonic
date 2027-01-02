---
name: ship-change
description: The end-to-end workflow for changing tinysonic/folksonic code in this repo — proposal, GitHub issue, branch, implementation with tests, verification, commit, push, pull request and merge. Use whenever the user asks to implement, fix, add or change something in the code, says "create issue", "commit", "push", "open PR" or "merge PR #N", or a diagnosed bug needs fixing. Complements CLAUDE.md with the practical details of this machine.
---

# Shipping a change

CLAUDE.md defines the rules (discuss → issue → implement → commit with `Closes #N`). This skill adds what it takes to follow them here.

The repo is checked out on several hosts; look at `hostname` and `free -g`. The production server (`nextcloud-ubuntu-4gb-hel1-13`, 4 GB) needs the low-memory Go flags. Development machines do not, and have no production database or music library. Go may be missing from `PATH`: `export PATH=$HOME/.local/go/bin:$PATH`.

Pass `--repo ademant/folksonic` to every `gh` command (`gh api` takes the repo in its path). Without it `gh` picks the upstream `tsirysndr/tinysonic`.

## 1. Proposal

For anything beyond a typo or one-line fix, present the plan before touching code: what exists already (look it up), the design, tests, docs, and the **decisions the user has to make**, each with a recommendation. Flag conflicts with project principles explicitly (e.g. a new external dependency vs "pure Go"). Wait for an explicit OK on that proposal; the answer often only settles some decisions — follow the recommendation for the rest and say so.

## 2. Issue and branch

```bash
git checkout main && git pull
git checkout -b <feat|fix|chore>/<short-name>
gh issue create --repo ademant/folksonic --title "…" --body "## Problem … ## Solution … ## Impact …"
```
Record the user's decisions in the issue body. If the user only asked for the issue, stop there.

## 3. Implement

- Read the current code first; files change between sessions (other branches get merged).
- Run `git status` before starting. Uncommitted changes that predate the task are common; they are not yours to commit. Leave them out, and never use `git add -A` or `git add .`.
- For a bug fix, write the regression test from the real failing path and **show it fails without the fix** (temporarily restore the old file, run the test, restore the fix). Quote the failure; it proves the test catches the bug.
- Schema changes need a new idempotent step at the end of the `migrations` slice in `internal/db/version.go` (not in `migrate()` or `migrateLegacy`, which only hold the older history); think about how long it takes on the production database (5k+ songs, FTS triggers).
- Update README (and CLAUDE.md layout table if files moved) in the same change.
- New `/api` routes, Subsonic endpoints and refusal codes have their own checklist: see the `add-endpoint` skill.

## 4. Verify

`make check` runs build, vet, gofmt and tests with the low-memory Go flags (needed on small hosts such as the 4 GB server). On a development machine, `.claude/skills/ship-change/scripts/check-fast.sh` runs the same checks side by side in about half a minute and ends with `ALL-OK` or `FAILED`; it hands over to `make check` when memory is short. Plain `go build/test` outside make needs them exported:
```bash
export GOGC=20 GOFLAGS='-p=1 -gcflags=all=-c=1'
```
Run one of these two, not only `go test`: they also run gofmt and vet, which is what CLAUDE.md requires. The doc-consistency tests in `internal/server/apidocs_test.go` are part of them (see *Repo gotchas*), so a doc left out of date fails the build.

Run tests of concurrent code (watcher, scanner, caches, streaming) also with `go test -race -count=20 -run <pattern> <package>`. A run that prints nothing at all is hanging: give it a `-timeout`.

For user-facing flows, also smoke-test a real binary on a temporary config/database (separate port, `--no-scan --no-watch`). Report anything you could not check (e.g. a real client app, the production library).

## 5. Commit — only when asked

"Close on commit" or "commit" is the user's request to commit. It does not authorise a push.

Before committing, check the branch: `git branch --show-current`. On `main`, create the feature branch first. Uncommitted work carries over to a new branch with `git checkout -b`, so this works after the code is written.

Git has no global identity here. Commit as the user, per command, without changing git config:
```bash
git -c user.name=ademant -c user.email=<user's email> commit -F - <<'EOF'
<type>: <summary>

<why and what>

Closes #N

Co-Authored-By: <attribution line from the current system reminder>
EOF
```
One `Closes #N` line per issue. Stage the files by name, the ones this change touched, and check with `git status` that nothing else is staged.

## 6. Push and PR — only when asked

```bash
git push -u origin <branch>
gh pr create --repo ademant/folksonic --base main --head <branch> --title "…" --body "Closes #N … ## Testing …"
```
The Testing section lists what was run and what was not. End the body with the PR attribution line from the current system reminder.

GitHub runs `make check` and CodeQL on the pull request (about 3 minutes). Opening the PR is not the end: wait for CI and read the result.
```bash
gh pr checks <PR> --repo ademant/folksonic
gh api repos/ademant/folksonic/actions/jobs/<id>/logs | grep -E 'FAIL|_test.go'                        # "check" failed
gh api repos/ademant/folksonic/check-runs/<id>/annotations -q '.[]|[.path,.start_line,.message]|@tsv'   # "CodeQL" failed
```
`<id>` is the last number of the URL that `gh pr checks` prints. CodeQL does not recognise `clamp`: it reports `int(clamp(intParam(…)))` and `make([]T, 0, size)` with a size from the request. Keep such counts `int64`, and size slices by the data that exists.

### Several steps in one go

When the user asks for a series (e.g. one branch per `order: NN` label), work in label order and stack the branches: each starts from the previous one, every PR has base `main`, and its body names the PRs to merge first. They are merged in ascending order. Before each step, `git fetch` and see which PRs were merged meanwhile. A fix for an earlier step is committed on that step's branch and merged forward into each later one; then push them all.

Where an issue leaves a point open, take its proposal or a sensible default and list it in the PR under *Decisions on open points*. List what differs from the issue as well.

## 7. Merge — only when asked

The `gh` token cannot merge PRs ("Resource not accessible by personal access token"). Merge locally with the same commit GitHub would create, then confirm:
```bash
git checkout main && git pull
git -c user.name=ademant -c user.email=<user's email> merge --no-ff <branch> -m "Merge pull request #<PR> from ademant/<branch>"
git push origin main
gh pr view <PR> --json state; gh issue view <N> --json state
```

If production runs a branch build, say that `main` lacks the fix until merged; after merging, deploying `main` is safe again (prod-deploy skill).

## Repo gotchas

- **Endpoint docs are tested.** `TestOpenAPIDocumentsEveryAPIRoute` fails when an `/api` route is missing from `docs/openapi.yaml`. `TestOpenSubsonicListMatchesRegistrations` compares the `## Implemented` list in `docs/opensubsonic-endpoints.md` with the `register(...)` calls. Every backticked word under `## Implemented` counts as an endpoint name, so write parameter and type words there as plain text.
- **Migrations are re-run in tests.** `TestMigrateAnalysis` runs the migrations again and checks the values. A migration that rewrites rows (for example `UPDATE songs SET mtime = 0`) can change what an existing assertion sees, so update that assertion and say why in a comment.
- **Flaky tests.** A test that fails now and then is a bug in the test or the code. Repeat it with `-count=200`, find the cause and fix it; don't just run CI again.
- **Test states skip `Start`.** `newTestState` does not wire what `Start` does, for example `Progress.SetSongChanged(s.evictSong)`. The change feed lags by `changeSettleMs` (2 s), so a test that reads it after a write has to wait that long.
- **Build-time memory.** `make check` sets the low-memory Go flags. Plain `go test` on a small host can be OOM-killed, so run it with `GOGC=20 GOFLAGS='-p=1 -gcflags=all=-c=1'` exported.
