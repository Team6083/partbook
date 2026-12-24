# Contributing

## Development setup

You need Go (the version in `go.mod`), Docker (the integration tests start
MongoDB with testcontainers) and, optionally, Docker Compose for a local stack.

```sh
git clone https://github.com/team6083/partbook
cd partbook
go build ./...
go test -race ./...           # needs Docker
(cd examples && docker compose up --build)   # local stack
```

To run the tests against a MongoDB replica set you already have, set
`PARTBOOK_TEST_MONGO_URI` (a URI without a database path).

## Checks before you push

CI runs the same checks on every pull request and on pushes to `main`:

```sh
test -z "$(gofmt -l .)"       # no unformatted files
go vet ./...
golangci-lint run             # golangci-lint v2.15.0, config in .golangci.yml
go test -race ./...
```

Install the linter version CI uses with
`go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0`,
or run the `golangci/golangci-lint:v2.15.0` image. The linter must be built
with a Go at least as new as the one in `go.mod`; an older build stops with
"can't load config" (check with `golangci-lint version`).
Pull requests also run a dependency review (it fails on high severity) and
build the container image without pushing it. `govulncheck` (v1.10.0) runs on
`main` and weekly.

## API changes

`api/openapi.yaml` is the API contract. Update it in the same change as any
change to an endpoint, field, status code or error. The handler tests validate
every real response against the spec and a contract test checks that the
spec and the registered routes agree, so a change without a matching spec
update fails CI.

Keep the conventions: camelCase JSON and query parameters, lower snake_case
enum values and error codes, errors as `{"error": {"code", "message", "details"}}`.

## Configuration changes

A new or changed environment variable needs: validation in
`internal/config`, an entry in `.env.example`, and a row in
`docs/configuration.md`. Never log secrets.

## Commits and pull requests

- Small, focused commits with an imperative subject line (`Add supplier part
  deactivate`); explain the why in the body when it is not obvious.
- Branch from `main` and open a pull request; CI must be green.
- Describe what changed and how you tested it; call out behaviour changes and
  anything that needs `partbook migrate` (new indexes, data conversions).
- Do not commit secrets, `.env` files or build output.

## Releases

There is no CHANGELOG file; release notes live on the GitHub Release.

- Every push to `main` publishes the image `ghcr.io/team6083/partbook` with
  the tags `main` and `sha-<7 characters>`.
- A release is made by creating a GitHub Release whose tag is `vX.Y.Z`
  (strict semver, no leading zeros, no build metadata). Pushing the tag
  builds and pushes the image tags `X.Y.Z`, `X.Y` and `latest`. A pre-release such
  as `v1.2.3-rc.1` only gets its full version tag. Image tags have no leading
  `v`.
- A tag that is not strict semver fails the workflow before anything is
  published.
- Image signing and an SBOM are enabled by setting the repository variable
  `ENABLE_SIGNING` to `true`.
