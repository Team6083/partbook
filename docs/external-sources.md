# External sources

An external source is data that is maintained outside partbook, typically as
files in a Git repository, and written into partbook by a sync job. The job
always sends the **complete state** of the source; partbook compares it with
what the source owns and creates, updates, activates, deactivates or deletes.
For a Git repository of YAML files, use the tool that comes with partbook,
[`partbook-sync`](partbook-sync.md): it checks the files, previews and applies
them as described here, and exports existing data to such files. To set up such
a repository on GitHub, see [sync-repository.md](sync-repository.md). This page
describes what the server does, also for people writing a job of their own.
The exact schemas and errors are in [`api/openapi.yaml`](../api/openapi.yaml).

The operator lists the sources in `EXTERNAL_SOURCES` and gives the job a token
with the preview or apply role (see [configuration.md](configuration.md) and
[keycloak.md](keycloak.md)). The two roles are not tied to one source: they
work on every configured source.

## Ownership

Every object the job creates is managed by the source: `managedBy` is
`{source, key, path}`. Nobody can change it through the rest of the API, not
even an admin; change it at the source. The one exception is that an admin may
delete an **inactive** part, manufacturer part or supplier part.

- The job only touches what its source owns, and what a record explicitly
  [takes over](#taking-over-existing-data) with `adopt`. Otherwise a record
  that takes a name (or MPN, SKU, ...) held by an object of partbook or of
  another source is a `duplicate` error.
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
- The `gtin` (product barcode) of a supplier part is a string of 8, 12, 13 or
  14 digits with a correct check digit and not all zeros, such as
  `"012345678905"`, never a number. It is optional and stored as given.
- `images` of a part has at most one entry, `{"url": "https://...", "alt": "..."}`.
  As with every field, a part without it has none: an apply removes the images
  that the part had. Files exported by a `partbook-sync` that did not know the
  field lack them, so add them before the first apply with this version.
  For images in the repository see
  [partbook-sync.md](partbook-sync.md#images).
- References (`parent`, `category`, `variantOf`, `variantParameters`,
  `template`, `company`, `manufacturerPart`) are keys of records in the same state, never ids. You
  cannot refer to an object that the source does not own.
- A record may have `"adopt": {"id": "...", "version": 3}` to
  [take over an existing object](#taking-over-existing-data).
- `path` says where the record is maintained. Manufacturer and supplier parts
  take the path of their part. If the source has a URL, the file opens at
  `url + "/" + path` (percent-encode each segment of the path).

### Template parts and variants

A template part (`isTemplate`) lists in `variantParameters` the keys of the
parameter templates that its variants fill in. Each must be effective for its
category, and the template part has no value of its own for it. A variant
(`variantOf`) has `parameters` only for the listed ones; every other value
comes from the template part.

```json
{"key": "r-0402", "path": "parts/r-0402.yaml", "name": "Resistor 0402", "category": "resistors",
 "isTemplate": true, "variantParameters": ["resistance"],
 "parameters": [{"template": "package", "value": "0402"}]}
```

Every preview and apply checks all records of the state, so files written for a
version without `variantParameters`, where a variant has values that its
template part does not list, are refused until they are fixed: add the
parameter to the template part's `variantParameters`, or remove the variant's
value. If the template part has its own value for the parameter, move that
value to every variant that took it from there.

The data partbook manages is checked against the source too, and the apply is
refused with `blocked_by_dependency` when it would remove an entry that a
variant outside the state (partbook's, or one the source removed) has a value
for, or remove a binding that a template part outside the state lists. Inactive
parts count, so a variant and the entry it needs (or a template part and the
binding it needs) cannot go in one apply. First apply the variant without the
value (the template part without the entry), then remove the record and the
rest.

Leave the field out when it is empty: servers without it reject it.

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
- The key of a category, template or company that an apply deletes is free only
  after that apply. A record of another kind that uses it in the same apply has
  an error on `key` ("the key belongs to a record of another type"), and nothing
  is written. Give the new record another key, or apply twice: first without
  both records, then with the new one.

### Removing records

Records that are no longer listed are removed:

- Parts, manufacturer parts and supplier parts are **deactivated**.
- Categories, parameter templates and companies are **deleted**, and only when
  nothing refers to them any more. Inactive objects count. A category, template
  or company that a removed part used therefore stays in use: keep it in the
  state, or have an admin delete the inactive objects first.

## Taking over existing data

A source can take over objects that are maintained in partbook. They keep
their ids, so links from other systems keep working; `createdAt` and
`createdBy` stay too.

**This cannot be undone.** Once an object is managed by a source, there is no
way to hand it back to partbook.

A record takes over an object with `adopt`: the object's id, and the version it
had when the record was written. Every record type takes it, also nested
manufacturer and supplier parts. [`partbook-sync export`](partbook-sync.md#export)
writes it. The steps:

1. **Export** what the source is to own.
2. **Review** the files in a pull request.
3. **Preview** them. Adoptions are reported as `adopt`, with the differences in
   content between the object and the record. Nothing else differs for an
   unedited export.
4. **Merge.**
5. **Apply.** The objects become the source's, in the same transaction as
   everything else.

What a record can refer to is still only what the source owns, so everything
the records refer to must be taken over with them: the category of a part and
its parents, the parameter templates, the companies, the template part of a
variant. The other direction is free: what partbook manages may go on referring
to adopted objects, and objects that are not listed stay as they are, also the
other manufacturer parts of an adopted part.

Records have no `links`, so a part that a source creates has none of its own and
cannot be given any. An adopted part keeps the links it has, but they can no
longer be changed or removed. `partbook-sync export` does not write them.

The [limits](#limits) within one record hold for adopted objects too. Partbook
itself does not limit the depth of categories, `parameters` and `choices`, so an
unedited export of a larger object is refused.

If someone changes an object between the export and the apply, the record fails
with `version_conflict` and nothing is written, so that the change is not
overwritten. Refresh the record ([how](partbook-sync.md#refreshing-a-record))
or, after checking the change is in the record, set `adopt.version` to the
current version. A record also fails when its object does not exist, is
inactive, or is managed by another source; partbook never creates a new object
in place of one it cannot take over.

After the apply, `adopt` has no effect and may stay in the file. Removing it
changes nothing. An adopted object is from then on like any other record of the
source: removing the record deactivates or deletes it.

## Preview

```
POST /api/v1/external-sources/{name}/preview
```

Send the state. The answer is 200 with a report of what an apply would do, and
nothing is written. A check on a proposed change (`partbook-sync preview` does
this) should fail when
`summary.errors` is not 0 (see `items[].errors`), or when `removals` is larger
than `maxRemovals`. A created record has no `changes` in the report.

In rare cases preview and apply answer 409 `duplicate` instead, without naming a
record: two names (or MPNs, SKUs) are equal for the database although the checks
did not see it, or a concurrent writer took one. Such pairs can involve digits
of other scripts than Latin, or characters newer than Unicode 6.2. The other way
round, names that differ only in the order of combining marks are an error,
although the database would take both.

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

`partbook-sync version` is step 1 and `partbook-sync apply --version` step 3;
[its page](partbook-sync.md#the-job-on-the-main-branch) has the loop for the
job.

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
- Within one record: categories are at most 50 deep (a root is 1), a category
  and a part have at most 500 `parameters`, a template at most 1000 `choices`,
  a company at most 20 `aliases`. More is a `too_long` error of that record on
  `parent`, `parameters`, `choices` or `aliases`; the entries beyond the limit
  are not checked, and the report has no `changes` for a record with such a list.
- MongoDB ends a transaction after 60 seconds by default. A state that cannot
  be written in that time is 504 `upstream_timeout`; nothing is written. On a
  slow database this can happen below the record limit. A state cannot be sent
  in parts.
- A large state takes tens of seconds. Give the job's HTTP client, and every
  proxy in front of partbook, a timeout of a few minutes and room for the body.
