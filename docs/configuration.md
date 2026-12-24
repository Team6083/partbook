# Configuration

partbook is configured only through environment variables. [`.env.example`](../.env.example)
lists every variable with its default; `examples/.env.example` is a minimal
working set for the Compose example (copy it to `examples/.env`).

The `serve` and `migrate` subcommands read the same configuration and validate
all of it, so `migrate` needs the same variables as `serve` (in practice it
only uses `MONGO_URI`, but a missing `OIDC_ISSUER` still stops it).

## General rules

- **Empty is unset.** A variable that is set to an empty string (or only
  whitespace) is treated as not set. Values are trimmed of surrounding
  whitespace.
- **Durations** use Go syntax (`500ms`, `30s`, `5m`, `1h30m`) plus a `d`
  suffix for days of 24 hours (`90d`). Days must come first and be a whole
  number (`1d12h` is valid, `1.5d` is not).
- **Lists** are comma separated. Whitespace around entries is trimmed and
  empty entries are ignored.
- **Role lists** (`ALLOWED_ROLES`, `MAINTAINER_ROLES`, `ADMIN_ROLES`): an entry
  without a colon is a realm role (`maintainer`); `<client-id>:<role>` is a
  client role (`partbook-api:maintainer`). A caller matches a list when any
  single entry matches. Both forms can be mixed in one list.
- **Startup validation.** All variables are validated before anything starts.
  Every problem is reported at once on stderr, then the process exits with
  code 1:

  ```
  partbook: invalid configuration (2 problem(s)):
    - OIDC_ISSUER: required but not set
    - LOG_LEVEL: "verbose" is not one of debug, info, warn, error
  ```

- **Effective configuration log.** On success the first log line
  (`msg=starting`, JSON on stdout) contains the effective configuration under
  `config`, including defaults. Secrets are masked (see below). When
  `ALLOWED_ROLES` is unset it shows `no restriction`; an unset
  `CORS_ALLOWED_ORIGINS` shows `none`.

## Variables

| Variable | Required | Default | Format and validation | Effect |
| -------- | -------- | ------- | --------------------- | ------ |
| `LISTEN_ADDR` | no | `:8080` | `host:port`, port 0-65535 | Address of the business API (`/api/v1`). |
| `METRICS_LISTEN_ADDR` | no | `:9090` | `host:port`, or `off` | Address of the ops server (`/healthz`, `/readyz`, `/metrics`). `off` disables it. Keep it off the ingress. |
| `LOG_LEVEL` | no | `info` | exactly `debug`, `info`, `warn` or `error` | Minimum level of the JSON log. |
| `SHUTDOWN_TIMEOUT` | no | `30s` | duration, greater than 0 | Maximum time to wait for in-flight requests after SIGTERM/SIGINT. Starts after the 5 second grace period during which `/readyz` already answers 503. |
| `OIDC_ISSUER` | yes | none | absolute `http(s)` URL without query or fragment | Issuer URL. Must equal the token `iss` and the `issuer` in `<OIDC_ISSUER>/.well-known/openid-configuration` exactly. Contacted lazily on the first request, not at startup. |
| `OIDC_AUDIENCE` | yes | none | non-empty string | The token `aud` must contain this value (`partbook-api`). |
| `OIDC_CLOCK_SKEW` | no | `60s` | duration, 0 or greater | Leeway for the token `exp` and `nbf`. |
| `ALLOWED_ROLES` | no | unset (no restriction) | role list | Who may use the service at all. Callers who match nothing get 403 `missing_role`, except from `GET /me`, which answers them with `allowed: false`. Maintainers and admins always pass. |
| `MAINTAINER_ROLES` | yes | none | role list, at least one entry | May create, change and deactivate/activate data, run imports and read the audit log. Admins are always maintainers. |
| `ADMIN_ROLES` | yes | none | role list, at least one entry | Everything a maintainer can, plus deletes. |
| `MONGO_URI` | yes | none | MongoDB connection string that names the database in its path | Connection to MongoDB; the database is the URI path (`mongodb://host:27017/partbook`). MongoDB must be a replica set (transactions). **Secret: the password is masked.** |
| `CORS_ALLOWED_ORIGINS` | no | unset (CORS off) | list of exact origins `scheme://host[:port]`; no path, query, fragment, userinfo or trailing slash | Origins allowed to call the API from a browser. Matching is exact; credentials are never allowed; preflight results are cached for 600 seconds. When it is set, `If-Match` and `If-None-Match` are allowed as request headers, and `X-App-Version`, `X-App-Commit`, `X-Request-ID`, `ETag` and `Location` are exposed to the browser. |
| `IMPORT_MAX_ITEMS` | no | `1000` | integer greater than 0 | Maximum number of items, all kinds together, in one batch import. More is 413 `payload_too_large`. |

Hard-coded values (not configurable): request body limit 1 MiB (10 MiB for
`POST /imports`),
`ReadHeaderTimeout` 10 s, `IdleTimeout` 120 s, 5 s shutdown grace period.

## Secrets and masking

partbook has no `*_KEY`, `*_SECRET` or `*_TOKEN` variables. The only secret is
the password inside `MONGO_URI` (and any `*password*` option in it):

- In the effective-configuration log the password is replaced by `xxxxx`
  (`mongodb://app:xxxxx@host:27017/partbook`). A URI without credentials is
  logged as is.
- Error messages about an invalid `MONGO_URI` have the password removed too.

- The value of every URI option whose name contains `password` (for example
  `tlsCertificateKeyFilePassword`) is replaced by `xxxxx` as well.

Other credentials in the URI are not recognised, so keep secrets in the
user-info password or a `*password*` option. Tokens, `Authorization`
headers and request query strings are never logged.

## Examples

Minimal:

```sh
OIDC_ISSUER=https://idp.example.com/realms/example
OIDC_AUDIENCE=partbook-api
MAINTAINER_ROLES=partbook-api:maintainer
ADMIN_ROLES=partbook-api:admin
MONGO_URI=mongodb://mongo:27017/partbook?replicaSet=rs0
```

Realm roles instead of client roles, restricted to one group of users:

```sh
ALLOWED_ROLES=parts-user
MAINTAINER_ROLES=parts-maintainer
ADMIN_ROLES=parts-admin
```

Ops server disabled:

```sh
METRICS_LISTEN_ADDR=off
```
