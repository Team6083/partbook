# partbook-sync

`partbook-sync` keeps data in a Git repository of YAML files and writes it into
partbook as an [external source](external-sources.md). It checks the files
without a server, previews and applies them through the API, and exports
existing data to such files.

## Installation

With Go installed:

```sh
go install github.com/team6083/partbook/cmd/partbook-sync@<version>
```

or run it without installing, with
`go run github.com/team6083/partbook/cmd/partbook-sync@<version> check`. Pin
the version in CI jobs. `partbook-sync --version` prints it.

`go run ...@version` exits 1 whenever the tool fails, so the
[exit codes](#exit-codes) are lost. Do not use it in the apply job, which
starts over on code 3.

## Files

The data directory (`--dir`, default the current directory):

```
partbook.yaml     required: marks the directory and names the source
categories/       one category per file
templates/        one parameter template per file
companies/        one company per file
parts/            one part per file, with its manufacturer and supplier parts
```

- `partbook.yaml` holds the format and the name of the source, which must be in
  the server's `EXTERNAL_SOURCES`. Without it every command fails, so that a
  wrong directory is never taken for a source without records.

  ```yaml
  formatVersion: 1
  source: sample
  ```

  `imageUrl` is optional, for [images](#images) in the repository.

- A record is one `*.yaml` file. The top folder says what it is. Subfolders are
  free and mean nothing; for example, parts foldered by category let you set
  code owners per folder. A missing folder is an empty list.
- `key` identifies a record ([rules](external-sources.md#keys)); never change
  it. The file name means nothing, so files can be renamed and moved.
- The record's `path` is the path of its file; it is not written in the file.
- Inside the four folders, `.yml` and `.json` files, other spellings such as
  `.YAML`, symbolic links and unreadable files are errors. Other files
  (`README.md`, ...) are ignored.
- Outside the four folders, any `*.yaml` or `*.yml` file but `partbook.yaml` is
  an error, so that a record in `part/` is not lost, and so is a folder that
  cannot be read. Files and folders whose names start with a dot (`.github`,
  `.pre-commit-config.yaml`, ...) are skipped. A symbolic link to a folder
  beside the four is an error; other links are not followed. Other files are
  ignored.
- Each file holds exactly one YAML document. Unknown and repeated fields, empty
  files and empty list items are errors.
- Text is taken as written: `mpn: 0805`, `value: 10.0`, `value: 1e3` and
  `name: no` need no quotes. `true` and `false` are the only booleans.
- A `#` after a space starts a comment, so `name: Screw #8-32` would be read as
  `Screw`. A comment that follows something on its line therefore needs a space
  after the `#`; without one it is an error. Write `name: "Screw #8-32"`, or
  `name: Screw # a comment`. The same holds for a line of its own that starts
  with `#` where the text of an unquoted value could go on, or inside `[]` or
  `{}`. Other lines of their own may start with `#x`, and so may a field
  (`#unit: mm`) or list item (`#- x`) that was commented out.

The fields are those of the [state](external-sources.md#the-state); a field
that is left out is empty or has its default. A working directory is in
[`examples/sync-repo`](../examples/sync-repo)
(`go run ./cmd/partbook-sync check --dir examples/sync-repo` at the root of
this repository checks it).

`categories/resistors.yaml` (`parent` and `parameters` are optional):

```yaml
key: resistors
name: Resistors
description: Fixed resistors.
parent: electronics
parameters:
  - template: resistance
    required: true
```

`templates/resistance.yaml` (`type` is `number`, `text`, `choice` or
`boolean`; a choice has `choices`):

```yaml
key: resistance
name: Resistance
type: number
unit: ohm
```

`companies/acme.yaml` (`isManufacturer`, `isSupplier` or both):

```yaml
key: acme
name: Acme
website: https://acme.example.com
isManufacturer: true
isSupplier: true
aliases:
  - Acme Components
defaultCurrency: USD
```

`parts/resistors/r-10k.yaml`:

```yaml
key: r-10k
name: 10k resistor 0402
category: resistors
# unit: m, trackingMode: quantity, isTemplate: false, variantOf: <part key>,
# isVirtual: false, isPurchaseable: true, isAssembly: false,
# variantParameters: [<template key>, ...] (template parts only)
parameters:
  - template: resistance
    value: 10
    unit: kohm
manufacturerParts:
  - key: r-10k-acme
    company: acme
    mpn: AC0402-10K
supplierParts:
  - key: r-10k-shop
    company: acme
    manufacturerPart: r-10k-acme
    sku: 311-10K
    gtin: "012345678905"
    packQuantity: 100
```

A template part lists in `variantParameters` the parameter templates that its
variants fill in; a variant has values for those only (see
[external sources](external-sources.md#template-parts-and-variants)):

```yaml
key: r-0603
name: Resistor 0603
category: resistors
isTemplate: true
variantParameters:
  - resistance
parameters:
  - template: package
    value: "0603"
```

```yaml
key: r-0603-1k
name: 1k resistor 0603
category: resistors
variantOf: r-0603
parameters:
  - template: resistance
    value: 1
    unit: kohm
```

`check` also reports variants of older files with values that the template part
does not list, and says how to fix them. It needs a server that knows the
field when any list is not empty; update the server first. Update
`partbook-sync` too before you export: older versions leave the field out.

`gtin` is the product barcode of a supplier part (UPC-A, EAN-8, EAN-13 or
GTIN-14; expand a UPC-E to UPC-A first): 8, 12, 13 or 14 digits with a correct
check digit, not all zeros. It needs a server and a `partbook-sync` that both know the field;
update the server first. Quote it. `partbook-sync` reads the text as
written either way, but other YAML tools read an unquoted barcode as a number
and drop its leading zeros.

### Images

A part can have one image, a file in the repository or an address elsewhere:

```yaml
images:
  - path: ./r-10k.jpg     # relative to this file
    alt: Resistor on tape # optional, up to 200 characters
```

```yaml
images:
  - url: https://example.com/r-10k.jpg
```

- partbook stores addresses only, so `path` needs a pattern for them in
  `partbook.yaml`. On GitHub:

  ```yaml
  imageUrl: https://raw.githubusercontent.com/<owner>/<repository>/{commit}/{path}
  ```

  `{commit}` becomes the last commit that changed the image and `{path}` its
  path in the repository. So the part changes when its image does, not with
  every commit.
- **Anybody can see the image.** Browsers load it without signing in, so this
  works for a public repository only; mind the rights to pictures of
  manufacturers and shops. For a private one use `url`.
- The file is a PNG, JPEG, GIF or WebP image of at most 5 MiB inside the data
  directory. Git LFS, conversions by
  `.gitattributes` and symbolic links are not supported. Small images load
  faster in lists: about 800 pixels wide is plenty.
- A variant without `images` shows the image of its template part.
- `check` looks at the files only. `preview` and `apply` need `git`, the image
  committed, and the whole history (`fetch-depth: 0` with `actions/checkout`).
  A repository made from an older template needs that added to its `apply.yml`
  first: otherwise the pull request passes and the apply fails.
  The address works once the commit is pushed.
- `images` needs a server and a `partbook-sync` that both know the field; update
  the server first. `export` writes the images of parts as `url`.

## Commands

```
partbook-sync check   [--dir DIR]
partbook-sync version [--dir DIR]
partbook-sync preview [--dir DIR] [--max-removals N] [--markdown FILE]
partbook-sync apply   [--dir DIR] --version N [--max-removals N]
partbook-sync export  [--dir DIR] [--category ID ...] [--no-adopt]
partbook-sync help
```

- `check` needs no server. It prints every problem at once, one per line as
  `path: [key] field: message`. It applies the rules of the server that need no
  stored data. Only the server can tell that a name, MPN or SKU is taken by
  data outside the source, that a key belongs to a removed record, that an
  object to adopt is missing or has changed, or that
  other data blocks a change or removal: that is what `preview` is for.
- `version` prints the version number of the source, and nothing else.
- `preview` runs `check`, asks the server what an apply would change and prints
  it: removals first, then errors, then the objects of partbook that would be
  [taken over](external-sources.md#taking-over-existing-data), then the rest.
  It fails when there are errors or more removals than allowed.
  `--markdown FILE` also writes a report for a pull request comment,
  of at most 60,000 characters; it says how much it left out, and always has
  the counts.
- `apply` runs `check`, then sends the files. The server writes everything or
  nothing.
- [`export`](#export) writes existing data as files.

`--max-removals N` allows one run to deactivate and delete more than the
server's default of 20 records (see
[maxRemovals](external-sources.md#maxremovals)).

### Why apply needs --version

`apply` is refused if anything was applied since version `N`. That only
protects newer data if `N` is read **before** the newest version of the main
branch is fetched: otherwise an older job can fetch, a newer job can apply, and
the older one can then read the new number and overwrite the newer data. The
tool therefore never reads the version itself during `apply`.

## Environment

Needed by every command but `check` and `help`. Secrets are never flags.

| Variable | Meaning |
| -------- | ------- |
| `PARTBOOK_URL` | Base URL of the server, such as `https://partbook.example.com`; the tool adds `/api/v1`. |
| `PARTBOOK_TOKEN` | An access token. |
| `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | Instead of `PARTBOOK_TOKEN`: a client that gets its own token (client credentials), found through OpenID discovery. `OIDC_ISSUER` must be the issuer exactly. |

Set one of the two ways, not both. [keycloak.md](keycloak.md#clients-for-a-sync-job)
describes the clients. Redirects are not followed, so give the final URL. Use
`https`. A preview or apply may take up to 10 minutes and is never sent twice.

`version` works with any user of the service, `preview` needs the preview or
apply role, `apply` the apply role, and `export` only reads as a user.

## Exit codes

| Code | Meaning |
| ---- | ------- |
| 0 | Success. |
| 1 | The data has problems: `check` or report errors, or too many removals. |
| 2 | Anything else: usage, configuration, network, server. |
| 3 | Version conflict: something else was applied. Start over. |

## Jobs

For GitHub Actions, ready workflows are in
[`examples/sync-repo`](../examples/sync-repo), and
[sync-repository.md](sync-repository.md) sets such a repository up. Other CI
systems need the two jobs below.

### On a pull request

With the credentials that can only preview, and a pinned version of the tool:

```sh
partbook-sync preview --markdown preview.md
```

Post `preview.md` as a comment, also when the command fails.

### The job on the main branch

With the apply credentials, which pull requests must not be able to read:

```sh
#!/bin/sh
set -eu
attempt=1
while :; do
  version=$(partbook-sync version)   # first
  # then the newest files; full names, as a tag named main would win
  git fetch origin +refs/heads/main:refs/remotes/origin/main
  git checkout --detach refs/remotes/origin/main
  status=0
  partbook-sync apply --version "$version" || status=$?
  # 3: something else was applied meanwhile. Start over, a few times at most.
  if [ "$status" -ne 3 ] || [ "$attempt" -ge 5 ]; then
    exit "$status"
  fi
  attempt=$((attempt + 1))
done
```

## Export

```sh
partbook-sync export --dir data
partbook-sync export --dir data --category 0123456789abcdef01234567
```

`export` writes the data that partbook manages (not that of an external source)
as files. `partbook.yaml` must exist already. Without `--category` it writes
everything; with it (repeatable, category ids) the parts of those categories
and their subcategories, and what they need: categories, parameter templates,
companies and template parts, each part with its manufacturer and supplier
parts.

Every record has `adopt`, the id and version of its object:

```yaml
key: acme
adopt:
  id: 65f0c1a2b3c4d5e6f7a8b9c0
  version: 3
name: Acme
isManufacturer: true
```

The next apply of the files [takes the objects over](external-sources.md#taking-over-existing-data)
for good: they keep their ids, are changed only in the files from then on, and
cannot be handed back to partbook. Preview before merging. With `--no-adopt`
the field is left out, to load the files into **another** server that does not
have this data; applying them where they came from would fail with `duplicate`
errors. Files have no `links`, so the other server will not have those of the
parts.

- Keys are made from names, and for manufacturer and supplier parts from the
  part's key and the MPN or SKU. Where nothing is left (a name in Chinese, a
  supplier part without SKU) the key is the kind and the object's id. Files are
  named `<key>.yaml`, parts and categories in folders named by category keys.
- Existing files are never overwritten. Objects that a file adopts already, and
  objects the source manages, are not written again; references to them use
  their keys. So you can export one category after another into one directory.
  With `--no-adopt` the files do not say which object they are, so export in
  one run, with every `--category` you want.
- Inactive parts, manufacturer parts and supplier parts cannot be written, nor
  can those of an inactive part; their number is printed. Any other active
  record that refers to an inactive one (a variant of an inactive template)
  stops the export, as does a reference to another source's data.
- A manufacturer or supplier part that partbook manages under a part whose file
  exists already is listed with its `adopt` values and not written; add it to
  that part's file.
- Then `check` runs on the whole directory.

The data is read page by page, not at one instant. An object edited meanwhile,
or later, fails at apply with `version_conflict` instead of being overwritten.
This is not so with `--no-adopt`: do not edit the data while exporting.

### Refreshing a record

When an object changed after it was exported, delete its file and run `export`
again, without `--category` or with all the ones you used before. The file
comes back with the current content and version. Deleting a part's file also refreshes its
manufacturer and supplier parts. Your own edits to the file are lost, so make
them again.

The key comes out the same when nothing that it is made from changed. It is
different when the name (MPN, SKU) changed, or when you had edited the key by
hand. If other files refer to the old key, put that key back into the new file
(`check` reports references to a key that is missing). Before the first apply
this is safe; never change a key afterwards.
