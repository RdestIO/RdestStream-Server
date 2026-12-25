# Contributing to RdestStream Server

Contributions are welcome as pull requests on
https://github.com/RdestIO/RdestStream-Server. Everyone taking part follows
the [Code of Conduct](CODE_OF_CONDUCT.md). Vulnerabilities are reported
privately, as [SECURITY.md](SECURITY.md) describes, not in issues or pull
requests.

## Before you write code

A new feature is discussed in GitHub Discussions before code is written.
Bug fixes can go straight to a pull request.

## Build and test

Everything builds and runs in Docker; nothing needs Go or Node on the host.
Each job of `.github/workflows/ci.yml` is one command that runs the same way
on a workstation. [AGENTS.md](AGENTS.md#build-and-test) lists them, with
the development stack and the ports the end-to-end test needs.

## Pull requests

A pull request needs:

- a description of what changes and why, with the issue or discussion it
  belongs to;
- tests for the change, and every CI command passing;
- updated documentation (`README.md`, `docs/`) when behaviour, the API,
  configuration or operation changes;
- a regenerated `THIRD-PARTY-NOTICES.md` (`sh scripts/third-party-notices.sh`;
  CI runs it with `--check`) when a Go module, an npm package in the
  panel's build or a compose image is added or removed; when a licence or
  licence text changes (for a compose image, its licence file at the new
  tag); when a Go file that names a `LICENSE.<name>` next to it is added
  or removed or its first line changes; when a component shipped in two
  versions is bumped; or when the runtime image's name, the `apk add` line
  or the licence label in the `Dockerfile`, or the image name or
  platforms in `.github/workflows/release-image.yml` change. The file
  names components without versions: any other version bump needs no
  regeneration unless the new version's licence text differs, which
  `--check` reports. The script also fails when `release-image.yml` loses
  a line the file describes: the strict licence gate, the existence check
  before the first push, the licence layer built with an SBOM, or the
  `-sources` tag. A new licence among the image's Alpine packages needs
  its text in `licenses/` and an entry in `scripts/image-licenses.sh`; a
  package under a licence whose text is its own notice, with no licence
  file in its upstream archives, needs that notice in
  `licenses/notices/<origin>/`, or the release's source bundle step fails.
  The end-to-end test fails on any finding of `scripts/image-licenses.sh`,
  as the release build does; one is a version of such a package other
  than the one those files name, which Alpine can publish without a
  change here ([licenses/README.md](licenses/README.md#another-version-of-a-package-with-kept-notices));
- no secrets: no tokens, passwords, PATs, keys or `.env` files, not even in
  tests or examples, and no host names or addresses of real deployments;
- a `Signed-off-by:` line on every commit (below).

Code, comments, documentation, log lines and API error messages are in
English. The panel's strings are in `web/src/i18n/en.ts` (English, the
default) and `web/src/i18n/pl.ts` (Polish); a new string goes into both,
under the rules of [AGENTS.md](AGENTS.md#language).

## Releases

Maintainers release by pushing a `v<version>` tag, as
[RELEASING.md](RELEASING.md) describes, with the rules for keeping each
release's source available.

## AI-assisted contributions

Code written with AI coding agents is welcome under the same rules as any
other contribution. The person who opens the pull request answers for every
line of it and signs off every commit (next section); an agent cannot
certify the Developer Certificate of Origin and never adds a
`Signed-off-by:` line. The pull request states that
an agent wrote the change. Instructions for agents are in
[AGENTS.md](AGENTS.md).

## Developer Certificate of Origin

Every commit carries a sign-off certifying the Developer Certificate of
Origin 1.1 (https://developercertificate.org):

```text
Developer Certificate of Origin
Version 1.1

Copyright (C) 2004, 2006 The Linux Foundation and its contributors.

Everyone is permitted to copy and distribute verbatim copies of this
license document, but changing it is not allowed.


Developer's Certificate of Origin 1.1

By making a contribution to this project, I certify that:

(a) The contribution was created in whole or in part by me and I
    have the right to submit it under the open source license
    indicated in the file; or

(b) The contribution is based upon previous work that, to the best
    of my knowledge, is covered under an appropriate open source
    license and I have the right under that license to submit that
    work with modifications, whether created in whole or in part
    by me, under the same open source license (unless I am
    permitted to submit under a different license), as indicated
    in the file; or

(c) The contribution was provided directly to me by some other
    person who certified (a), (b) or (c) and I have not modified
    it.

(d) I understand and agree that this project and the contribution
    are public and that a record of the contribution (including all
    personal information I submit with it, including my sign-off) is
    maintained indefinitely and may be redistributed consistent with
    this project or the open source license(s) involved.
```

`git commit -s` adds the line from your `user.name` and `user.email`:

```text
Signed-off-by: Your Name <you@example.com>
```

The name and e-mail must equal the commit's author exactly. CI checks every
commit of a pull request (`scripts/dco-check.sh`; run it locally with
`sh scripts/dco-check.sh origin/main HEAD`), with these exceptions:

- a merge commit is skipped when it only merges its parents. A merge that
  changes anything beyond the automatic merge (a conflict resolution or
  other edits, as `git show --remerge-diff` shows them) is checked like any
  commit, so its author signs it off; merges of more than two parents are
  always checked. The commits a merge brings in are checked themselves;
- co-authors (`Co-authored-by:`) need no sign-off, only the author does;
- pull requests opened by the bots listed in the `dco` job of
  `.github/workflows/ci.yml` (`dependabot[bot]`) are not checked. The list
  matches the account that opened the pull request, not commit authors.

To sign off commits already made: `git commit --amend -s` for the last one,
`git rebase --signoff origin/main` for all of a branch.

## Licence of contributions

This project is licensed under the [Apache License 2.0](LICENSE).
Contributions are accepted under the same licence (inbound = outbound, as
section 5 of the licence states); there is no contributor licence
agreement.
