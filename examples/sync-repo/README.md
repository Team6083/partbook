# Parts data

This repository is the source of truth for part data in
[partbook](https://github.com/Team6083/partbook). What is merged into `main` is
written to the server; records of this repository can only be changed here.

Setting the repository up is described in
[sync-repository.md](https://github.com/Team6083/partbook/blob/main/docs/sync-repository.md).

## Folders

```
partbook.yaml     names the source and where images are; do not change it
categories/       one category per file
templates/        one parameter template per file
companies/        one company per file
parts/            one part per file, with its manufacturer and supplier parts
```

A record is one `*.yaml` file. Subfolders and file names are free. The fields
of each kind are described in
[partbook-sync.md](https://github.com/Team6083/partbook/blob/main/docs/partbook-sync.md#files).

### Images

Put the image next to the file of the part (PNG, JPEG, GIF or WebP, up to
5 MiB; about 800 pixels wide is plenty) and name it in the file:

```yaml
images:
  - path: ./r-10k.jpg
    alt: Resistor on tape
```

Anybody can see it, so use only pictures that may be published.
[More](https://github.com/Team6083/partbook/blob/main/docs/partbook-sync.md#images)

## Changing data

Work on a branch of this repository (a fork gets no preview) and open a pull
request.

- **Add** a record: add a file with a new `key`: lowercase letters and digits,
  separated by `.`, `_` or `-`, unique among all records.
- **Change** a record: edit its file. You may also rename or move the file.
- **Remove** a record: delete its file (or its item in the part's file). Parts,
  manufacturer parts and supplier parts are deactivated. Categories, templates
  and companies are deleted, which works only when nothing uses them any more,
  including removed parts.
- **Never change a `key`.** A changed key removes the old object and creates a
  new one, and links to the old one no longer lead to current data.

To check the files before pushing, with the version that is pinned in
`.github/actions/setup-partbook-sync/action.yml`:

```sh
go run github.com/team6083/partbook/cmd/partbook-sync@<version> check
```

## The preview comment

The comment on a pull request shows what merging it would change on the server
at the time the preview ran, and for which commit. It is updated on every push,
and when the pull request is edited, such as a change of its base branch.

| In the comment | Meaning |
| -------------- | ------- |
| Removals | Records that would be deactivated or deleted. Check that each one is meant. |
| Errors | The pull request cannot be applied; fix them. |
| Taken over | Objects maintained in partbook become records of this repository. **This cannot be undone.** |
| Changes, New records | What would be changed and created. |

If more records would be removed than the limit (20 unless changed), the
preview fails. When that is intended, add the label `large-removal`: the
preview runs again and passes, still showing the count. The label does not
change the limit of the apply, see below.

Pull requests from forks and from Dependabot have no preview, and GitHub shows
the skipped `preview` check as passed. Do not merge data changes without a
preview comment: push the branch to this repository and open the pull request
from there.

## When an apply fails

Merging starts the `apply` workflow. When it fails, nothing was written (unless
the log says that this is unknown; then run it again), and later merges fail too
until the cause is fixed. The log names the problem.

- **`too_many_removals`**: check that the removals are intended. Then open
  *Actions*, *apply*, *Run workflow* on `main` and set `max_removals` to at
  least the number in the log. This applies the newest `main`, so look at what
  was merged since. Only one run waits at a time: a newer merge replaces a
  waiting run, also yours, and then fails for the same reason; start it again.
- **`version_conflict` on a record with `adopt`**: the object was edited in
  partbook after it was
  [exported](https://github.com/Team6083/partbook/blob/main/docs/partbook-sync.md#refreshing-a-record).
  Export it again in a new pull request, or, after making sure that the file
  has the edit, set `adopt.version` to the current version of the object.
- **`blocked_by_dependency`**: data that partbook manages still uses what you
  remove or change. Have it changed there, or keep the record.
- **Other errors**: fix the files in a new pull request.

After fixing something on the server, start the `apply` workflow by hand. See
also how partbook
[handles external sources](https://github.com/Team6083/partbook/blob/main/docs/external-sources.md).
