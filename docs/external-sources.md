# External sources

An external source is data that is maintained outside partbook, typically as
files in a Git repository, and written into partbook by a sync job. The job
always sends the **complete state** of the source; partbook compares it with
what the source owns and creates, updates, activates, deactivates or deletes.
This page is for people writing that job. The exact schemas and errors are in
[`api/openapi.yaml`](../api/openapi.yaml).

The operator lists the sources in `EXTERNAL_SOURCES` and gives the job a token
with the preview or apply role (see [configuration.md](configuration.md) and
[keycloak.md](keycloak.md)). The two roles are not tied to one source: they
work on every configured source.

## Ownership

Every object the job creates is managed by the source: `managedBy` is
`{source, key, path}`. Nobody can change it through the rest of the API, not
even an admin; change it at the source. The one exception is that an admin may
delete an **inactive** part, manufacturer part or supplier part.

- The job only touches what its source owns. It does not adopt objects that
  were created in partbook or by another source: a record that takes a name
  (or MPN, SKU, ...) they hold is a `duplicate` error.
- Data managed by partbook may refer to yours (a part in your category). That
  can block a change or a delete (`blocked_by_dependency`).
- Removing a source from `EXTERNAL_SOURCES` does not release anything: its
  records stay managed and read-only, and no job can change them. Listing the
  name again restores that.

## The state

```json
{
  "categories": [
    {"key": "resistors", "path": "categories/resistors.yaml", "name": "Resistors",
     "parameters": [{"template": "resistance", "required": true}]}
  ],
  "parameterTemplates": [
    {"key": "resistance", "path": "templates/resistance.yaml", "name": "Resistance",
     "type": "number", "unit": "ohm"}
  ],
  "companies": [
    {"key": "acme", "path": "companies/acme.yaml", "name": "Acme",
     "isManufacturer": true, "isSupplier": true}
  ],
  "parts": [
    {"key": "r-10k", "path": "parts/r-10k.yaml", "name": "10k resistor", "category": "resistors",
     "parameters": [{"template": "resistance", "value": "10", "unit": "kohm"}],
     "manufacturerParts": [{"key": "r-10k-acme", "company": "acme", "mpn": "R10K"}],
     "supplierParts": [{"key": "r-10k-shop", "company": "acme", "manufacturerPart": "r-10k-acme",
                        "sku": "311-10K"}]}
  ]
}
```

- All four lists are required. Send `[]` for a kind the source has none of.
- A field that is left out is empty or has its default. It does not mean
  "leave unchanged".
- References (`parent`, `category`, `variantOf`, `template`, `company`,
  `manufacturerPart`) are keys of records in the same state, never ids. You
  cannot refer to an object that the source does not own.
- `path` says where the record is maintained. Manufacturer and supplier parts
  take the path of their part. If the source has a URL, the file opens at
  `url + "/" + path` (percent-encode each segment of the path).

### Keys

A key is how partbook recognises a record from one apply to the next.

- At most 100 lowercase letters and digits, separated by `.`, `_` or `-`.
- Unique within the source, across all kinds of records.
- Never change one. A new key is a new object, and the old one is removed.
  Names, paths and everything else may change freely.
- The key of a removed part, manufacturer part or supplier part stays with its
  inactive object: listing it again reactivates that object, and it cannot be
  used for another kind of record.
- A manufacturer part or supplier part cannot move to another part; use a new
  key.

### Removing records

Records that are no longer listed are removed:

- Parts, manufacturer parts and supplier parts are **deactivated**.
- Categories, parameter templates and companies are **deleted**, and only when
  nothing refers to them any more. Inactive objects count. A category, template
  or company that a removed part used therefore stays in use: keep it in the
  state, or have an admin delete the inactive objects first.

## Preview

```
POST /api/v1/external-sources/{name}/preview
```

Send the state. The answer is 200 with a report of what an apply would do, and
nothing is written. A check on a proposed change should fail when
`summary.errors` is not 0 (see `items[].errors`), or when `removals` is larger
than `maxRemovals`. A created record has no `changes` in the report.

## Apply

```
PUT /api/v1/external-sources/{name}/state
If-Match: "<version>"
```

The version of the source is the `ETag` of
`GET /api/v1/external-sources/{name}`. Do these in exactly this order:

1. Read the `ETag`.
2. Then fetch the newest version of the main branch.
3. Then apply that, with the `ETag` from step 1.

With the order of 1 and 2 swapped, an older job can overwrite newer data: it
fetches, a newer job applies, and the older one then reads the new `ETag` and
is accepted. In the right order, anything applied after step 1 makes your apply
fail with 412 `version_conflict`. **412 means start over** at step 1; do not
just read the new `ETag` and send the same state again.

```sh
base=https://partbook.example.com/api/v1/external-sources/$SOURCE
etag=$(curl -sS --fail-with-body -D - -o /dev/null -H "Authorization: Bearer $TOKEN" "$base" |
  tr -d '\r' | sed -n 's/^etag: //Ip')
git fetch origin main && git checkout --detach origin/main
./build-state > state.json    # your converter
curl -sS --fail-with-body -X PUT -H "Authorization: Bearer $TOKEN" -H "If-Match: $etag" \
  -H 'Content-Type: application/json' --data-binary @state.json "$base/state"
```

The apply is one transaction: everything is written or nothing is. The version
goes up by one when something changed, so sending the same state again is
harmless. When there are errors the answer is 400 `invalid_request` with the
failing records in `error.details.items`.

### maxRemovals

As a guard against a converter or checkout that loses data, an apply that would
remove (deactivate and delete together) more than `maxRemovals` records is
409 `too_many_removals` and writes nothing. The default is 20. For an intended
larger removal, pass `?maxRemovals=N` for that one run rather than raising it
for good.

## Limits

- The request body is at most 32 MiB.
- A state has at most `EXTERNAL_SOURCE_MAX_RECORDS` records (default 60000):
  categories, templates, companies, parts, manufacturer parts and supplier
  parts together.
- MongoDB ends a transaction after 60 seconds by default. A state that cannot
  be written in that time is 504 `upstream_timeout`; nothing is written. On a
  slow database this can happen below the record limit. A state cannot be sent
  in parts.
- A large state takes tens of seconds. Give the job's HTTP client, and every
  proxy in front of partbook, a timeout of a few minutes and room for the body.
