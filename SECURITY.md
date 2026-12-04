# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub Security Advisories:
open the repository's **Security** tab at
<https://github.com/team6083/partbook> and choose **Report a vulnerability**.
Do not open a public issue or pull request for a security problem.

Include what you found, how to reproduce it (a request, a configuration, a
token shape) and the version or commit you tested. We will acknowledge the
report, work on a fix with you in the advisory, and publish the advisory when a
fixed release is available.

## Supported versions

Only the latest release receives security fixes. Please upgrade to it before
reporting, if you can.

## Scope

In scope: the partbook server and its container image, including
authentication and role checks, input validation, the audit log and the
import endpoint.

Out of scope, and the responsibility of whoever deploys partbook:

- The identity provider, MongoDB and the network in front of the service.
- The ops port (`METRICS_LISTEN_ADDR`) is unauthenticated by design; keep it
  off the ingress.
- Token lifetime and role assignment (see `docs/keycloak.md`): a token stays
  valid until it expires, and roles are read from it.
- Vulnerabilities in dependencies that are not reachable from partbook's code
  (we track reachable ones with `govulncheck`).
