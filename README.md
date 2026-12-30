# partbook

partbook is a parts master-data service: one shared, searchable catalogue of the
parts, equipment and materials a team works with, with their categories,
typed parameters, manufacturers and suppliers. The MVP is a REST API only; there
is no web UI yet. The API contract is [`api/openapi.yaml`](api/openapi.yaml)
(OpenAPI 3.1).

## Features

- Category tree with parameter templates (number with unit, text, choice,
  boolean) bound to categories; child categories inherit and may tighten the
  bindings of their parents.
- Parts with parameter values, template/variant relations (a template part
  lists the parameters its variants fill in; every other value is inherited
  from it) and search by words (in names, descriptions, parameter values, part
  numbers and company names, ranked by how well the name matches), category,
  flags and parameter values (including ranges with unit conversion).
- Companies (manufacturers and suppliers), manufacturer parts (company + MPN)
  and supplier parts (company + SKU or URL, pack size, optional product barcode
  as `gtin`).
- Soft deactivation of parts, manufacturer parts and supplier parts; hard
  deletes for admins only.
- Audit log of every change, written in the same transaction as the change.
- Batch import (many kinds of objects in one request) with a preview step.
- [External sources](docs/external-sources.md): data maintained elsewhere, such
  as in a Git repository, previewed and applied as a whole and read-only here.
  There is a [template with GitHub Actions workflows](docs/sync-repository.md)
  for such a repository.
- Authentication with OIDC access tokens, roles read from the token.
- Operations endpoints: health, readiness and Prometheus metrics on a separate port.

## Quick start

You need Docker with the Compose plugin.

```sh
cd examples
cp .env.example .env    # then edit .env
docker compose up --build
```

This starts a single-node MongoDB replica set, runs `partbook migrate` once
(creates the indexes and upgrades stored data), then starts the server:

- API: <http://localhost:8080/api/v1>
- Ops: <http://localhost:9090/readyz>

`examples/.env` (gitignored) holds the configuration and the host ports
(`PARTBOOK_API_PORT`, `PARTBOOK_OPS_PORT`). Its `OIDC_ISSUER` is a
placeholder: point it at your identity provider (see
[docs/keycloak.md](docs/keycloak.md)) before expecting authenticated requests
to succeed. Other local changes to the stack go in
`examples/docker-compose.override.yml` (gitignored), which Compose merges
automatically. Without a reachable issuer the server still starts, but every
authenticated call answers 503 `upstream_unavailable`.

Every setting is documented in [docs/configuration.md](docs/configuration.md);
[`.env.example`](.env.example) lists them all with their defaults.

## Subcommands

The image's entrypoint is `/partbook`; the default command is `serve`.

| Command   | What it does |
| --------- | ------------ |
| `serve`   | Runs the API server and the ops server (default). |
| `migrate` | Creates the MongoDB indexes, converts stored data of earlier versions and rebuilds the search text of parts, then exits. Idempotent. |
| `check-variants` | Lists the variants with values that their template part does not list in `variantParameters`. Read-only; see below. |
| `help`    | Prints usage. |

`migrate` is a one-off job that uses the same image and the same configuration
as `serve`. Run it once per release, before starting the new version (in
Compose it is the `migrate` service; on an orchestrator, a one-shot job). The
server never creates indexes, so a database that has not been migrated has no
uniqueness guarantees. `migrate` also rewrites audit events written by earlier
versions, whose `changes` was an object of `{before, after}` pairs, into the
current list form. The server reads both, so nothing breaks before it has run,
and running it again (for example after a rolling upgrade, during which the old
version may still have written events) is safe.

As its last step `migrate` recomputes the text that `GET /parts?q=` searches,
for every part, and writes the ones that differ (the log says how many). It
works in batches and is safe with servers running. Until it has run, `q` does
not find parts written by an earlier version. **After a rolling upgrade, run it
again:** a server of the previous version drops that text from every part it
writes, and does not update it when a company or part number changes. The text
of one part is at most 4 MiB; `migrate` logs a warning with the id of each part
whose text it had to cut, and `q` does not find such a part by the rest.

When a new version changes the definition of an index that keeps its name,
`migrate` drops and creates it again and logs a line. It does not do this to a
unique index that stays unique, because nothing would enforce uniqueness in
between: it fails before changing anything, and the error names the index, what
differs and what to do (stop the servers, drop the index, run `migrate` again).
It drops the indexes that earlier versions created and no longer need, and
leaves every index it does not know alone. Runs at the same time do not disturb
each other: while one drops changed indexes, the others wait.

**Upgrading to the version that adds `links` to parts:** stop every server of an
earlier version before anyone writes links, also through the batch import. An
earlier version replaces the whole part when it changes one, without the fields
it does not know, so any change of a part, such as a new name, erases its links.
`migrate` cannot bring them back. The same goes for going back to an earlier
version later. In a rolling upgrade, wait until the last old server has stopped.

A variant has own values only for the parameters that its template part lists
in `variantParameters`. Versions without that field let a variant override any
value, so data they wrote may break the rule. It is still read as before, and
only writes of such a value are refused. `partbook check-variants` (same image
and configuration as `serve`, after `migrate`) lists each such variant with its
template part and the parameter templates. It never writes and exits 0 when
there are none, 1 when there are some, 2 on failure. For each parameter, either
keep the variants' own values: clear the template part's value if it has one,
then add the parameter to its `variantParameters`. Variants that took the
template part's value lose it that way, so note it first and set it on them
afterwards. Or clear the variants' values
so that they take the template part's. Parameters that are not of the category
cannot be listed: bind them to the category first. Data of an external source is
fixed in its files.

Any configuration error is printed to stderr, all at once, and the process
exits with code 1. A server that cannot start (for example, the port is in
use) also exits with 1.

## Running the tests

```sh
go test -race ./...
```

The integration tests start a real MongoDB (a single-node replica set) with
[testcontainers](https://golang.testcontainers.org/), so Docker must be
running. To use a MongoDB replica set you already have, set
`PARTBOOK_TEST_MONGO_URI` to its URI (without a database path); every test gets
its own database:

```sh
PARTBOOK_TEST_MONGO_URI='mongodb://localhost:27017/?replicaSet=rs0' go test -race ./...
```

The handler tests also validate every response against `api/openapi.yaml`, so
the spec and the implementation cannot drift apart. See
[CONTRIBUTING.md](CONTRIBUTING.md) for the other checks.

## Project layout

```
cmd/partbook/       main package (version and commit are set with -ldflags)
cmd/partbook-sync/  command line tool for external sources kept as YAML files
internal/app/       serve and migrate subcommands, graceful shutdown
internal/config/    environment variables: parsing, validation, masking
internal/auth/      access token verification, roles middleware
internal/roles/     role list syntax and matching
internal/api/       HTTP handlers and routing for /api/v1
internal/httpx/     shared middleware: request id, headers, CORS, access log
internal/ops/       /healthz, /readyz, /metrics
internal/store/     MongoDB access, transactions, indexes (migrate)
internal/catalog/   categories, parameter templates, bindings
internal/parts/     parts, parameter values, inheritance, search, lifecycle
internal/search/    the searchable text of parts and its normalization
internal/sourcing/  companies, manufacturer parts, supplier parts
internal/units/     unit table and exact number/quantity arithmetic
internal/imports/   batch import
internal/external/  apply the desired state of an external source
internal/syncrepo/  the YAML files of an external source: read and write
internal/synccli/   the partbook-sync commands
internal/audit/     audit events
api/openapi.yaml    API contract (OpenAPI 3.1)
examples/           docker-compose.yml and its environment file, a data repository template
docs/               configuration, identity provider setup, external sources, partbook-sync, data repository
```

## Operations endpoints

Served on `METRICS_LISTEN_ADDR` (default `:9090`), never on the API port. Keep
this port off the ingress. Set it to `off` to disable the ops server.

| Path       | Meaning |
| ---------- | ------- |
| `/healthz` | The process is alive. Does not check dependencies. |
| `/readyz`  | 200 when MongoDB answers a ping; 503 otherwise, and 503 immediately after SIGTERM/SIGINT. |
| `/metrics` | Prometheus metrics: `partbook_http_requests_total{route,method,status}`, `partbook_http_request_duration_seconds{route,method}`, and the Go and process collectors. `route` is the route pattern, not the raw path. |

On SIGTERM or SIGINT the server first makes `/readyz` answer 503, keeps
accepting connections for about 5 seconds so load balancers notice, then stops
accepting and waits for in-flight requests for up to `SHUTDOWN_TIMEOUT`.

Logs are JSON, one object per line, on stdout. Each request writes one
`http_request` line with `method`, `route`, `status`, `duration_ms` and
`request_id`; successful health checks are not logged. Tokens, headers and
query strings are never logged. The `X-Request-ID` request header is used when
present, otherwise one is generated; it is echoed in the response.

## API overview

Everything is under `/api/v1`; [`api/openapi.yaml`](api/openapi.yaml) is the
authoritative description of every endpoint, field and error. In short:

- `GET /me`, `GET /units`
- Categories and parameter templates: `/categories`, `/categories/{id}/parameters`,
  `/parameter-templates`
- Parts: `/parts` (search and filter), `/parts/{id}`, parameter values
  (`/parts/{id}/parameters/{templateId}`), `/parts/{id}/variants`,
  `deactivate` and `activate`. `GET /parts?groupVariants=true` lists variants
  under their template part instead of in rows of their own
- Companies, `/manufacturer-parts`, `/supplier-parts` (each with `deactivate`
  and `activate`; supplier and manufacturer parts of a part are also under
  `/parts/{id}/...`)
- A manufacturer part and the supplier part of the same company can be created
  together (`supplierPart` in `POST /parts/{id}/manufacturer-parts`): both are
  written or neither
- Lists can carry related data, so clients need no request per row:
  `include=part` on `/manufacturer-parts` and `/supplier-parts`,
  `include=manufacturerParts` on `/parts` and `/parts/{id}/variants`
- `GET /audit-events`
- `POST /imports`
- [External sources](docs/external-sources.md): `/external-sources/{name}`,
  `POST .../preview`, `PUT .../state`

Conventions: JSON fields and query parameters are camelCase, enum values are
lower snake_case, times are RFC 3339 in UTC, ids are 24-character hex strings,
and exact numbers are decimal strings. Growing lists use `?cursor=&limit=` and
return `{items, nextCursor}`. Errors always have the shape
`{"error": {"code", "message", "details"}}`. Every response carries
`X-App-Version`, `X-App-Commit`, `X-Request-ID` and `X-Content-Type-Options: nosniff`.
A create answers 201 with a `Location` header holding the path of the new
object. Request bodies are limited to 1 MiB; only `POST /imports` accepts up to
10 MiB, and the preview and apply of an external source up to 32 MiB. Unknown body fields are rejected, each listed in `details.fields` with
the code `unknown_field` and its JSON path.

## Roles

Roles are read from the access token on every request; nothing is cached.

| Role       | May |
| ---------- | --- |
| user       | Read everything (including inactive objects) and use `/units`. |
| maintainer | Everything a user can, plus create, change and deactivate/activate objects, run imports, and read the audit log. |
| admin      | Everything a maintainer can, plus delete objects. |

Two more roles exist for [external sources](docs/external-sources.md):
`external_source_preview` and `external_source_apply` (which includes preview),
set by `EXTERNAL_SOURCE_PREVIEW_ROLES` and `EXTERNAL_SOURCE_APPLY_ROLES`.
Maintainer and admin do not include them, and they include no maintainer or
admin right. Their holders pass `ALLOWED_ROLES`.

Three settings decide who has which of the first three roles (each is a comma-separated list of
`role` for a realm role or `client-id:role` for a client role; any single
match is enough):

- `ADMIN_ROLES` (required): admins.
- `MAINTAINER_ROLES` (required): maintainers. Admins are always maintainers.
- `ALLOWED_ROLES` (optional): who may use the service at all. Unset means no
  restriction: every authenticated caller is a user. Maintainers, admins and
  holders of an external source role always pass.

So admin implies maintainer, and maintainer implies user. The order of checks
is 401 `unauthenticated`, then 403 `missing_role` (not in `ALLOWED_ROLES`),
then 403 `forbidden` (the action needs a role the caller lacks).

`GET /me` needs only a valid token. It returns the caller's `sub`, `name`,
`email` (null when the token has none), `roles` (partbook's roles in effect:
`user`, `maintainer`, `admin`, `external_source_preview`,
`external_source_apply`), `allowed` (whether they pass `ALLOWED_ROLES`),
`isMaintainer` and `isAdmin`. A caller who is not allowed gets `allowed: false`
and no roles there, and 403 `missing_role` everywhere else.

## Data rules worth knowing

- **Values are stored as written.** The server validates but does not rewrite
  them (units are the exception: an accepted alias is stored as the canonical
  symbol). A parameter value is a string; numbers can be decimals (`12.7`),
  fractions (`1/2`) or mixed (`1 1/4`). Exact rational conversion between
  units happens only at query time, for filtering and sorting, and its result
  is never stored or returned.
- **Inheritance is computed when reading.** A category's effective parameters
  are the bindings from the root down to it; a variant part shows its template
  part's values for the other parameters than its own, each marked with its source
  (`own` or `template`). Nothing inherited is written to the database.
- **Images are links.** A part's `images` (at most one for now) hold an https
  URL and an optional text. partbook checks the form of the URL only; it stores
  no files and never fetches the image. `effectiveImages` is what to show: the
  part's own images, or those of its template part for a variant that has none.
  Unlike parameter values, a variant may have its own in place of those.
- **Related resources.** A part's `links` (at most 20) point to CAD files,
  drawings, datasheets, guides and the like: a `kind`, an http or https URL and a
  title, optional except for kind `other`. As with images, partbook checks the
  form of the URL only and never fetches it. `effectiveLinks` is what to show:
  for a variant the links of its template part, then its own.
- **Missing required parameters do not block writes.** A part response lists
  `missingParameters`, and `GET /parts` can filter on them. A template part
  does not list those of its `variantParameters`, which it leaves to its
  variants; a variant lists every one of them it has no value for.
- **Optimistic concurrency.** Every object has a `version`. `GET` of one
  object returns it as a strong `ETag` (`"12"`), and so does every write that
  returns the object. PATCH, PUT, DELETE, deactivate and activate must send
  it as `If-Match`: absent is 428 `if_match_required`, a stale one is 412
  `version_conflict` (`details.version` holds the current value). Exactly one
  entity-tag is allowed: a list of several, or a header that is not a quoted
  entity-tag, is 400. Weak tags never match and `*` is not accepted. The header
  is checked before the body. A change that changes nothing answers 200 with
  the same `ETag` and records no event. `version` in a body or list item is
  read-only and ignored on input. Setting a part's parameter value uses the part's ETag; replacing a
  category's bindings uses the category's ETag (also returned by
  `GET /categories/{id}/parameters`). The batch import is the exception, see
  below.
- **Names are not trimmed.** Names with leading or trailing whitespace are
  rejected with 400 rather than silently changed. Uniqueness of names, MPNs and
  SKUs is case-insensitive.
- **Deactivate, do not delete.** Parts, manufacturer parts and supplier parts
  are deactivated (they stay readable; lists show only active ones by
  default). Deletes are admin-only.
- **Ownership.** Each object is managed by partbook or by one external source;
  `managedBy` (`{source, key, path}`, null for partbook) says which. A managed
  object is changed at its source: the API refuses to modify, deactivate or
  activate it with 409 `managed_externally`, and to delete it unless it is an
  inactive part, manufacturer part or supplier part. Data managed by partbook
  may reference managed data. See
  [External sources](docs/external-sources.md).
- **Blocked by dependencies.** A delete is refused with 409
  `blocked_by_dependency` while something still refers to the object, and so is
  a change that would break objects depending on it (removing a company's
  manufacturer or supplier role while it has such parts, a parameter template
  change that invalidates stored values, a part unit that no longer fits the
  `packUnit` of its supplier parts). `details.blockers` lists per type
  `{objectType, count, sample}`, the sample being up to five `{id, label}`.

## Batch import

`POST /api/v1/imports` creates and updates many kinds of objects in one
request (maintainer or admin). CSV-to-JSON conversion is the caller's job.

1. Send the batch with `dryRun=true`. This is the default, so a forgotten
   parameter never writes (giving `dryRun` more than once is 400). The server
   checks everything as the real run would and returns a report per item (what
   it would do, errors, warnings). Nothing is written. For a valid
   request the answer is 200, unless there is no report to give: 409
   `duplicate` after losing a race with another writer, or 500.
2. Fix the errors in the report; check the warnings (for example
   `possible_duplicate`, which never blocks).
3. Send the same body with `dryRun=false`. The server checks again and writes
   only if there is no error. The write is all or nothing: one transaction.
   If any item has an error, nothing is written and the answer is the
   standard error body with the per-item results in `error.details.items` and
   the counts in `error.details.summary`: 412 `version_conflict` if any update
   item's `version` is stale, else 428 `if_match_required` if an update item
   has no `version`, else 400 `invalid_request`.

An item without `id` creates an object; an item with `id` and `version`
updates it (the batch carries each version in its item instead of
`If-Match`). Items in one batch refer to each other with `ref` (a temporary
name, unique in the batch): wherever an object is referenced you give either
`xxxId` (an existing object) or `xxxRef` (an item of this batch). A batch may
hold at most `IMPORT_MAX_ITEMS` items (default 1000); more is 413
`payload_too_large`.

Kinds are processed in a fixed order, and items of one kind in the order given
(categories after the parent their `parentRef` names), so the order can matter:
creating a name before the item that renames its current holder is
`duplicate`, and two objects cannot swap names directly. Put the rename first,
go through a temporary name, or send two imports. The same holds for mpn and
sku.

## Audit

Every write records an audit event in the same transaction as the change, so
there is never a change without an event or the reverse. An event has `actor`
(`{id, name}`, the token `sub` and display name), `action`, `objectType`,
`objectId`, `at`, `changes`, and `importId`. `changes` is a list of
`{field, from, to}`. `field` is a JSON path to a single value
(`name`, `parameters[0].value`, `aliases[1]`): objects and arrays are expanded,
so only the values that differ are listed.

- `create`: every field, with `from` null.
- `update`: only what changed.
- `deactivate` and `activate`: the `status` field.
- `delete`: every field of the object as it was, with `to` null, including
  `createdAt`, `createdBy`, `updatedAt`, `updatedBy` and `version` (no other
  action lists those; events written by earlier versions do not have them).
  Deleting a part also writes one `delete` event per manufacturer part and
  supplier part deleted with it.
- Batch imports: the action is always `import` and all events of one batch share
  an `importId`. An object created by the import has an event listing all its
  fields with `from` null; an object that already existed lists only what the
  import changed.

Reading the audit log (`GET /audit-events`) needs the maintainer role. Filter by
`objectType` (+ `objectId`), `actor` or `importId`; results are newest first.

## Design notes

Deliberate behaviours that may surprise you:

- **Lazy OIDC discovery.** The server does not contact the identity provider
  at startup. Discovery and the JWKS fetch happen on the first token
  verification, so partbook starts even when the IdP is down. While the IdP is
  unreachable, authenticated requests answer 503 `upstream_unavailable`
  (never 401). Unknown key ids trigger a JWKS refetch at most once a minute.
  Once keys are cached, failed refreshes keep the old keys. A key fetch that
  fails, cached keys or not, also makes the server run discovery again (at the
  latest with the next attempt) in case `jwks_uri` changed. A JWKS with no
  usable signing key is logged as an error and, while nothing is cached, also
  answers 503.
- **405 for wrong methods.** A known path with an unsupported method answers 405
  `method_not_allowed` with an `Allow` header, in the standard error format;
  unknown paths answer 404 `not_found`.
- **Strict JSON.** Unknown fields in a request body are rejected with 400
  `invalid_request` (field code `unknown_field`), and a value of the wrong
  JSON type with field code `invalid`. (In an import, either one inside an
  item is an error of that item.)
- **MongoDB must be a replica set.** Writes, the audit log and imports use
  transactions, which MongoDB only supports on a replica set (a single-node
  one is enough).
- **Search scans.** `q` is matched against a stored text of each part without a
  full-text index, and the relevance sort is computed per matching part.
- **In-memory filtering and sorting.** `GET /parts` sorts and pages by
  relevance, name or update time in the database, but filters on parameter values in memory, reading
  the parts in batches. A parameter sort holds every part that passes the plain
  filters in memory and is refused above 20000 of them. The company and
  part-number lists sort and page in memory. Categories and parameter
  templates are sorted by the database, and audit events are filtered, sorted
  and paged by the database. This is fine for the intended data volume
  (thousands of parts, not millions).
- **The server never creates indexes.** Run `partbook migrate` (see above).

## License

Apache License 2.0, see [LICENSE](LICENSE). To report a vulnerability, see
[SECURITY.md](SECURITY.md); to contribute, see [CONTRIBUTING.md](CONTRIBUTING.md).
