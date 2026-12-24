# Contributing to Folksonic

Thanks for looking at the code. Folksonic is a small project, so a short issue
before a large change saves everyone time.

## Before you start

- For a bug report or a feature, open an issue first, describing the problem
  and the change you have in mind. For a typo or a one-line fix, go straight to
  a pull request.
- For a security problem, do not open an issue. See [SECURITY.md](SECURITY.md).
- The protocol details matter. Subsonic clients depend on exact field names and
  response shapes, so read [docs/opensubsonic-endpoints.md](docs/opensubsonic-endpoints.md)
  before changing an endpoint.

## Setup

You need the Go version in `go.mod` (currently 1.27.5 or newer) and `git`.
The Makefile does the rest:

```sh
make check      # build, vet, gofmt and the test suite
```

`make` sets `GOGC` and `GOFLAGS` so the SQLite-to-WebAssembly package compiles
on machines with a few gigabytes of RAM. Keep them when you run `go` by hand
(`GOGC=20 GOFLAGS='-p=1 -gcflags=all=-c=1'`).

`gofmt -w` changes straight quotes to curly quotes inside doc comments. That is
the standard formatting for Go 1.19 and later; keep it.

## Before you open a pull request

Run `make check`. It must pass. CI runs the same target on every pull request.

Then check the rules that the tests do not catch:

- **Auth.** Every `/rest/*` handler calls `requireAuth`, and every `/api/*`
  handler that needs a user calls `requireUser`. A new endpoint without one of
  these is a bug unless it is deliberately public. Say so in the pull request.
- **Compatibility.** Keep Subsonic responses in the envelope. Register each new
  endpoint at both `/rest/x` and `/rest/x.view`, for GET and POST. Do not change
  the scheme that builds `ar-`, `al-` and `so-` IDs: clients store them as
  bookmarks.
- **Schema.** A change to an existing table needs a numbered migration in
  `internal/db/version.go`. Editing a `CREATE TABLE` statement alone does not
  reach databases that already exist.
- **Dependencies.** The project is pure Go and has no cgo. Do not add a
  dependency that needs cgo or an external service. Nothing may shell out
  except the configured analysis tools, in background jobs.
- **Documentation.** When you change an endpoint, a configuration key or a
  dependency, update `README.md`, and where it applies `docs/openapi.yaml` and
  `docs/opensubsonic-endpoints.md`. The test suite checks some of these, so a
  missing entry fails `make check`.
- **Tests.** Logic with non-trivial behaviour needs a `_test.go` next to it.
  For a bug fix, the test should fail without the fix.

## Commits and pull requests

- Work on a branch. Pull requests target `main`.
- Write commit messages in the form `type: summary`, for example
  `fix: reject empty tap patterns`, followed by a short paragraph on why.
- Name the issues a commit closes with one `Closes #N` line per issue:

  ```
  Closes #1040
  Closes #1041
  ```

  A line that lists several numbers closes only the first one on GitHub.
- Keep a pull request to one change. Describe what you tested and what you
  could not test. A reviewer should not have to guess.

## Licence

Folksonic is released under the MIT licence (see [LICENSE](LICENSE)). A
contribution you submit is released under the same licence.
