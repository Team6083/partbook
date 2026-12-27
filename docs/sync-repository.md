# Setting up a data repository on GitHub

How to keep data in a GitHub repository that is previewed on pull requests and
applied on `main`. [`examples/sync-repo`](../examples/sync-repo) is the
template: two workflows, a `CODEOWNERS` sample, a README for the people who
maintain the data, and sample records. For what the tool does, see
[partbook-sync.md](partbook-sync.md); for other CI systems, its
[jobs](partbook-sync.md#jobs).

## Requirements

- **Plan.** Use a private repository unless the data may be public. A private
  repository needs GitHub Pro, Team or Enterprise for environment secrets,
  branch restrictions of environments and branch rulesets; without them the
  apply secret cannot be protected.
- **Network.** A GitHub-hosted runner must reach the partbook server and the
  identity provider. Otherwise use a
  [self-hosted runner](https://docs.github.com/en/actions/reference/security/secure-use)
  (change `runs-on`; it needs `bash`, `git` and `gh`), and only with a private
  repository: in a public one, a pull request from a fork can edit a workflow
  to run its code on the runner. Do not use one that runs code from forks.

## 1. Register the source

Pick a name for the source and add it to the server's `EXTERNAL_SOURCES`, and
set the preview and apply roles; see [configuration.md](configuration.md). A
URL given there for the source should lead to the files on `main`.

## 2. Create two clients

One that can only preview and one that can apply, as in
[Clients for a sync job](keycloak.md#clients-for-a-sync-job).

## 3. Copy the template

Copy everything in `examples/sync-repo`, including `.github/`, into the new
repository. Before the first push:

- set your source name in `partbook.yaml`, and `imageUrl` if parts will have
  [images](partbook-sync.md#images) in a public repository;
- **delete the sample records** (`categories/`, `templates/`, `companies/`,
  `parts/`), or they are written to your server;
- set the version of the tool in
  `.github/actions/setup-partbook-sync/action.yml`: a release tag, or the full
  hash of a commit of this repository that has `cmd/partbook-sync`. All
  workflows fail until it is set;
- edit `.github/CODEOWNERS`.

Push to `main`. The `apply` run of this push fails, as nothing is configured
yet. It also makes GitHub create the `partbook-apply` environment, without any
restriction: do step 5 before adding the apply secret.

Dependabot of this repository does not update the copy's actions; add a
`.github/dependabot.yml` for `github-actions` if you want that.

## 4. Variables and the preview secret

Under *Settings*, *Secrets and variables*, *Actions*, at repository level:

| Kind | Name | Value |
| ---- | ---- | ----- |
| Variable | `PARTBOOK_URL` | Base URL of the server |
| Variable | `OIDC_ISSUER` | The issuer, exactly |
| Variable | `PARTBOOK_PREVIEW_CLIENT_ID` | Preview client id |
| Variable | `PARTBOOK_APPLY_CLIENT_ID` | Apply client id |
| Secret | `PARTBOOK_PREVIEW_CLIENT_SECRET` | Preview client secret |

Everyone who can push a branch can read the preview secret, by editing the
workflow of a pull request. That is why that client can only preview.

## 5. The environment for apply

Under *Settings*, *Environments*, create or open `partbook-apply`:

1. *Deployment branches and tags*: **Selected branches and tags**, with one
   branch rule, `main`.
2. Add the **environment** secret `PARTBOOK_APPLY_CLIENT_SECRET`.

Never make the apply secret a repository secret (or an organization secret):
those are given to the workflows of any branch, so anybody who can push a branch
could write to partbook without review. An environment secret is given only to
jobs of that environment, and the branch rule admits only `main`. You can also
require a reviewer for the environment (for private repositories this needs
Enterprise).

## 6. Protect main

Under *Settings*, *Rules*, *Rulesets*, add a branch ruleset for the default
branch:

- require a pull request with at least one approval, dismiss stale approvals,
  and require review from code owners;
- require the status checks `check` and `preview` (GitHub offers a check by
  name once it has run, so you may have to come back after step 8);
- block force pushes;
- give nobody a bypass.

Also consider *Require branches to be up to date before merging*: otherwise two
pull requests can each pass their preview and still fail to apply together.

**What a required `preview` does not do.** The job is skipped for pull requests
from forks and from Dependabot, which get no secrets, and GitHub counts a
skipped job as passed. Such a pull request is not blocked, although nothing was
previewed. Review is what stops it: merge data changes only with a preview
comment. To preview a fork's change, push it to a branch of the repository and
open a pull request from there. Likewise, a pull request that edits the
workflows runs its own version of them, so have the owners of `.github/` review
such changes.

## 7. The label

Create the label `large-removal`. On a pull request it lets the preview pass
with more removals than the server's default. It has no effect on the apply.

## 8. First preview

Open a pull request from a branch with one small change, for example a single
company. `check` and `preview` should pass and a comment should show
`Create 1`.

## 9. First apply

Merge it. The `apply` run should print the report and end with the new version
of the source. The README of the template says what to do when it fails.

## Moving existing data

Data that partbook manages can be moved into the repository with
[`export`](partbook-sync.md#export), which keeps the objects and their ids.
**This cannot be undone**: once applied, these objects can only be changed in
the repository, and cannot be handed back
([details](external-sources.md#taking-over-existing-data)).

1. Start with one small category:
   `partbook-sync export --category <id>`, with the environment of a user who
   can read, run in a branch.
2. Open a pull request. The preview should report `adopt` with no changes of
   content. Review it.
3. Merge soon: objects edited in partbook after the export fail with
   `version_conflict`.
4. Check the result in partbook, then export the next category into the same
   directory.
