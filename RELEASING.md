# Releasing

A release is a `v<version>` tag on `main`; only repository admins can push
one (ruleset `release-tags`). The tag starts
[`release-image.yml`](.github/workflows/release-image.yml), which publishes
two tags in the package `ghcr.io/rdestio/rdeststream-server`:

- `:<version>`, the server image for linux/amd64 and linux/arm64;
- `:<version>-sources`, the corresponding source of the image's Alpine
  packages, built by `scripts/image-sources.sh`. It is the only published
  copy of that source.

`<version>` is the tag without the `v`. The workflow stops before pushing
anything when either tag exists.

## Before the first release

1. **Legal advice on libdvdcss.** The image contains libdvdcss, a library
   that decrypts CSS-protected DVDs. The server never reads DVDs, but
   Alpine's ffmpeg links libdvdread, which links libdvdcss, so the image
   cannot leave it out without its own ffmpeg build. The first tag waits
   for a lawyer's answer on whether publishing it from GitHub's container
   registry raises an issue under anti-circumvention law: Directive
   2001/29/EC, article 6(2), as implemented where the publisher has its
   seat, and 17 U.S.C. § 1201.
2. **The `release` environment** (Settings → Environments → `release`):
   at least one required reviewer, and deployment tags limited to `v*`.
   The job runs in this environment and starts only after a reviewer
   approves it; the workflow can neither set nor check these settings.
3. **Package visibility.** The first run creates the package. GitHub
   documents a newly published package as private; it does not say
   whether that holds for one a workflow publishes first. The source is a
   tag in the same package, so it always has the image's visibility. The
   organisation must allow public packages (Organization settings →
   Packages → Package creation), so that the package can be made public
   after the first release.

## Release

1. On `main`, once CI has passed for the commit:
   `git tag -a v<version> -m v<version> && git push origin v<version>`.
   If CI passed on an earlier day, re-run its End-to-end job first. Alpine
   publishes package versions without a commit here, and the job fails on
   the licence findings that fail the release build.
2. Actions → Release image → the run → Review deployments → `release` →
   Approve and deploy.
3. The step "Refuse a published version" prints `no such tag` (or, on the
   first release, `no such repository yet`) for both tags. The run then
   builds and pushes by digest, builds the source bundle, adds the licence
   layer, pushes `:<version>-sources` and tags `:<version>`.
4. `docker buildx imagetools inspect ghcr.io/rdestio/rdeststream-server:<version>`
   lists linux/amd64, linux/arm64 and their attestation manifests, and
   `ghcr.io/rdestio/rdeststream-server:<version>-sources` exists.
5. First release only:
   - In the package settings: Change visibility → Public, if it is not.
     Under Manage Actions access, add `RdestStream-Server` with the role
     Write if it is not listed. The image's
     `org.opencontainers.image.source` label links the package to this
     repository, and GitHub documents that the workflows of a linked
     repository get access to the package unless the organisation turned
     that inheritance off.
   - Update what tells operators to build the image themselves, listed by
     `grep -rn 'No server image is published\|No image is published\|docker build -t ghcr.io' README.md docs .env.example`:
     the install and upgrade steps of `docs/self-hosting.md` and the
     `RDESTSTREAM_VERSION` comment in `.env.example`, whose value becomes
     the released version.

## After a failed or cancelled run

The step "Report what a failed release left" writes the versions the run
left to the job summary and to its log, in the order to delete them, and
adds one error annotation that points there. Numbered are the build and the
image with the licence layer, both without a version tag, and
`:<version>-sources` when it was pushed but `:<version>` was not. Each is
an index, and after each come the manifests it lists: one per platform, and
for the two images an attestation manifest per platform. The package keeps
each listed manifest as a version of its own. Anyone who can read the
package can pull all of them, and no source is published for the images.

A run whose "Build and push by digest" failed in `image-licenses.sh`
pushed nothing: the window of step 2 below holds no version of it. A
re-run of the same commit fails again when the finding comes from the
Alpine packages, such as a version of a package with notices kept in
`licenses/notices/` other than the one they name
([licenses/README.md](licenses/README.md#another-version-of-a-package-with-kept-notices)):
instead of step 4, fix it in a new commit on `main` and release that
commit with a new tag.

Clean up before any other release runs, whether a re-run, a queued tag or a
new tag:

1. On the package page, in the list of its versions, delete each numbered
   version, and no other, in the order listed: an index before the
   manifests listed in it, so that no version is left that lists a deleted
   one. A listed manifest that is already gone once its index is deleted
   needs nothing more.
2. A line starting "Also delete" names a window: every untagged version
   published between two times, both included: the start of the run, and
   the end of a 30-second pause at the start of the report step, which
   leaves time for a push the stopped step had in flight and for a clock
   difference between the runner and the registry. It appears when a step
   stopped before naming what it pushed, when the manifests of an index
   could not be read, or when the digest of `:<version>-sources` could not
   be read. Delete the untagged versions published in that window, and
   `:<version>-sources` if the line names it and the package has it. The
   package page shows when each version was published. The exact times
   are `created_at` in the API, whose `metadata.container.tags` shows a
   version's tags; `gh api` needs the `read:packages` scope, which
   `gh auth login` does not request:

   ```sh
   gh auth refresh -s read:packages
   gh api --paginate /orgs/RdestIO/packages/container/rdeststream-server/versions
   ```

   Every push of the failed run is inside the window, and the next run of
   the workflow starts after it ends.
3. If another release ran before the cleanup, its versions were published
   after the window, but a push whose digest the package already has
   reuses that version. Before deleting a version, check that the later
   release does not use it: keep the digests of its `:<version>`, of its
   `:<version>-sources` and of the build the `-sources` image's
   description label names, and every digest
   `docker buildx imagetools inspect --raw` lists for each of them.
4. Re-run the failed jobs and approve `release` again. The run starts from
   the beginning; while `:<version>-sources` exists it stops at the first
   check.

## First release: "cannot tell whether … exists"

What GHCR answers the workflow's token for a package that does not exist
yet is not known in advance. If the first run stops at "Refuse a published
version" with `cannot tell whether … exists` (exit 2), nothing was pushed.
The same steps apply when that step passes but "Build and push by digest"
is refused permission to push to the package.

1. Note the answer from the log: `cannot tell whether … exists (HTTP
   <status>, <code>)` or `the token endpoint … answered <status>`.
2. Create the package once from a workstation, logged in to `ghcr.io` with
   a classic personal access token with `write:packages`, by pushing an
   image without third-party content:

   ```sh
   mkdir throwaway && echo throwaway > throwaway/throwaway
   printf 'FROM scratch\nCOPY throwaway /\n' > throwaway/Dockerfile
   docker build -t ghcr.io/rdestio/rdeststream-server:throwaway throwaway
   docker push ghcr.io/rdestio/rdeststream-server:throwaway
   ```

3. Package settings → Manage Actions access → Add repository →
   `RdestStream-Server`, role Write.
4. Re-run the failed job and approve `release` again. "Refuse a published
   version" now prints `no such tag`.
5. After the release has succeeded: delete the `throwaway` version, revoke
   the token, run `docker logout ghcr.io`.

Never remove the check or make it treat "cannot tell" as "absent": during a
registry outage a re-run would then replace a published version.

## Keeping the source available

- `:<version>-sources` is never deleted or retagged while `:<version>`, or
  any digest named in the `-sources` image's description label, is in the
  package. The label names the tagged image's digest and the untagged build
  its licence layer sits on. The tags are deleted together, and
  `:<version>-sources` stays for at least three years after `:<version>`
  is deleted, unless legal advice sets another period.
- Never run a cleanup of untagged versions on this package, by hand, with
  `actions/delete-package-versions` or any retention tool. The
  per-platform manifests and attestations of a tagged image, and the build
  its licence layer sits on, are untagged versions: deleting them breaks
  the image or removes a digest the source names.
