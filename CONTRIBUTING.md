# Contributing

Thanks for helping. A few rules keep modelwire what it is.

## Principles

- **The publisher's page is the truth.** Every fact in the catalog cites
  the page it was read from and when it was checked. See "Principles" and
  "Contributing" in [README.md](README.md): write only what a page says,
  leave out what it does not, and record disagreements as `conflicts`.
- **A fact the schema cannot hold is a schema gap.** Open an issue to
  extend the schema rather than storing it in a note.
- **Fixtures are documented examples or synthetic.** A codec's test data is
  the publisher's documented example, cited by URL in the test, or made up
  for the test. Never commit answers recorded from a real account: the
  opt-in live suite (`internal/livetest`) keeps its samples out of the
  repository.
- **Third-party test data keeps its licence.** Data copied from another
  project keeps that project's licence and notice beside it (as in
  `auth/testdata` and `internal/eventstream/testdata`).
- English throughout: code, comments, docs and commit messages. Commit
  messages follow Conventional Commits (`type(scope): description`).

## Working on it

You need Go (see `go.mod`), Node 22 or later and Python 3.

```sh
npm install
npm run check   # schema validation, lint, stale types, the bundle
go vet ./...
go test ./...
```

`npm run check` needs Go for its last step. A fix comes with a test that
fails without it.

## Pull requests

Keep a pull request to one change, describe what it changes and why, and
make sure the checks pass. Security problems are reported privately: see
[SECURITY.md](SECURITY.md).
