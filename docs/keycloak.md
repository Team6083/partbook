# Identity provider setup (Keycloak)

partbook receives OIDC access tokens from its callers (frontends, scripts) and
verifies them. It never signs anyone in, so it needs only a client that gives
the tokens an audience and carries the roles. These steps use Keycloak
terminology; any OIDC provider that issues RS256 JWT access tokens with the
same claims works.

Set `OIDC_ISSUER` to the realm's issuer URL (for example
`https://idp.example.com/realms/example`). partbook fetches
`<issuer>/.well-known/openid-configuration` and the keys it points to on the
first request.

## Client

Create one client, `partbook-api`. It is the audience of the tokens (set
`OIDC_AUDIENCE=partbook-api`) and, if you use client roles, the owner of the
roles.

- partbook never logs in as this client, so it has no client secret to manage.
- Authentication flows: turn **all** off: standard flow, implicit flow, direct
  access grants and service accounts roles. Nobody logs in through
  `partbook-api`.

Each frontend or script that calls partbook uses its own client to log in and
must get tokens whose `aud` contains `partbook-api` (next section).

## Mappers

partbook rejects tokens whose `aud` does not contain `partbook-api`, so the
audience must be in the access token. Frontends add it themselves: on each
calling client (the frontend's own client), add a mapper to its dedicated
client scope:

- Mapper type: **Audience**
- Included Client Audience: `partbook-api`
- Add to access token: on

Add to ID token and introspection are not needed. The roles are read from the
standard `realm_access.roles` and `resource_access.<client>.roles` claims of
the access token; the default `roles` client scope provides them.

`GET /me` reports the `email` claim of the access token, which the built-in
`email` client scope provides. It is a default scope of new clients; without it
`email` is null. Nothing else depends on it.

## Roles

Define the roles either as realm roles or as client roles of `partbook-api`
(recommended: they stay with the service). Then tell partbook which role means
what with environment variables; each value is a comma-separated list where
`role` is a realm role and `client-id:role` is a client role, and any single
match is enough:

| Variable | Meaning |
| -------- | ------- |
| `MAINTAINER_ROLES` | May create, change, deactivate and import data, and read the audit log. |
| `ADMIN_ROLES` | Maintainer rights plus delete. |
| `ALLOWED_ROLES` | Optional. Who may use the service at all (read access); unset allows every authenticated caller. Maintainers and admins always pass. |

A caller who fails `ALLOWED_ROLES` gets 403 `missing_role` from every endpoint
but `GET /me`, which answers with `allowed: false` so a frontend can tell them.

Example with client roles (role names are placeholders):

```sh
MAINTAINER_ROLES=partbook-api:maintainer
ADMIN_ROLES=partbook-api:admin
ALLOWED_ROLES=partbook-api:user
```

Example with realm roles, or a mix:

```sh
MAINTAINER_ROLES=parts-maintainer
ADMIN_ROLES=parts-admin,partbook-api:admin
ALLOWED_ROLES=parts-user
```

To make a role reach the token:

- On each calling client, turn **Full scope allowed** off. Otherwise every role
  of the user ends up in the token.
- In the client's dedicated scope, under Scope, assign only the roles partbook
  needs (the roles named in the three variables).

Roles are read from the access token on every request, so a change takes
effect when the user's next token is issued.

partbook accepts only access tokens: the signature must be RS256, the payload
claim `typ` must be `Bearer` (ID, Refresh and Offline tokens are rejected), `iss`
must equal `OIDC_ISSUER` exactly, `aud` must contain `OIDC_AUDIENCE`, and `sub`,
`exp` are required. Keys are taken from the issuer's JWKS (keys with
`use` = `sig` or no `use`).

## Token lifetime

Because partbook does not look up roles anywhere else, a token stays valid until
it expires. Keep it short:

- Access token lifespan: **5 minutes**.
- Refresh tokens: turn **Revoke Refresh Token** on and set **Refresh Token Max
  Reuse** to 0, so a refresh token can be used once (rotation).
- Do not give the `offline_access` scope or role to users of this service (no
  offline tokens).

`OIDC_CLOCK_SKEW` (default 60 s) is the tolerance for clock differences between
the identity provider and partbook.

## Logout redirect URIs

Not applicable. partbook has no login flow and no logout; the frontends that
log users in own their own redirect and logout URIs.
