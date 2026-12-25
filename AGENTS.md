# AGENTS.md

Instructions for AI coding agents working in this repository. They bind
human contributors too; [CONTRIBUTING.md](CONTRIBUTING.md) holds the rest of
the contribution rules. `CLAUDE.md` and `.github/copilot-instructions.md`
only point here: every instruction lives in this file.

## The project

RdestStream Server pairs Android publisher devices by one-time PIN, keeps
stream configuration in Postgres, decides every publish and read of
[MediaMTX](https://github.com/bluenviron/mediamtx) through MediaMTX's HTTP
auth hook, and serves the web panel. The production stack (`compose.yaml`)
runs Caddy, the server, MediaMTX, Postgres and a bundled Zitadel for
sign-in. The publisher app lives in
[RdestIO/RdestStream-Android](https://github.com/RdestIO/RdestStream-Android).

| Path | Contents |
|---|---|
| `cmd/server` | the one binary: the server, and the subcommands `gen-env`, `bootstrap`, `certsync`, `check-config` |
| `internal/api` | HTTP API (chi), auth middleware, rate limiters and database gates, the MediaMTX hook, recordings, uploads, `/docs/integration` |
| `internal/auth` | JWT verification, playback tokens, derived keys, generated secrets |
| `internal/store` | Postgres access (pgx, hand-written SQL); `migrations/` (goose, embedded in the binary) |
| `internal/config` | configuration from the environment; `strict.go` refuses unsafe values at start |
| `internal/bootstrap` | provisioning of the bundled Zitadel (`bootstrap` service) |
| `internal/certsync` | Caddy's certificate copied for MediaMTX's RTSPS (`certsync` service) |
| `internal/zitadel` | Zitadel API client (user directory) |
| `internal/genenv`, `internal/usage`, `internal/mp4probe`, `internal/recmux` | `.env` secrets; app usage statistics; MP4 checks of uploads; MP4 assembly of recordings for seeking |
| `web` | the panel (React, Vite, TypeScript), built in the `Dockerfile` and embedded through `web/embed.go` |
| `docs` | API contract (`api.md`), integration guide (`integration.md`, compiled in by `docs/embed.go`), operator and security documents |
| `deploy` | Caddyfile, MediaMTX configurations, Postgres init script, Zitadel pin file for Dependabot |
| `scripts` | CI checks, the end-to-end test (`e2e-selfhost.sh`, its browser client in `scripts/e2e`), the notices generator |
| `compose*.yaml` | production stack (`compose.yaml`), its overlays, development stack (`compose.dev.yaml`) |

## Build and test

Builds, tests and linters run in Docker. On the host the scripts need only
Docker with Compose v2, a POSIX shell, git and curl; never install Go, Node
or a linter there.

Each job of `.github/workflows/ci.yml` runs one command; run the same
command from the repository root:

| CI job | Command |
|---|---|
| Go | `sh scripts/ci/go.sh`: go vet, gofmt, go test against `compose.yaml`'s Postgres, govulncheck |
| Web | `sh scripts/ci/web.sh`: npm ci, the panel's tests, its build, npm audit |
| Lint | `sh scripts/ci/lint.sh`: go-lint, shellcheck, hadolint, actionlint, zizmor, compose-check |
| Third-party notices | `sh scripts/third-party-notices.sh --check` |
| DCO | `sh scripts/dco-check-test.sh`; the sign-off check, `git fetch origin` and `sh scripts/dco-check.sh origin/main HEAD` (CI checks the pull request's base..head), passes once the human submitter has signed off |
| End-to-end | `sh scripts/e2e-selfhost.sh`, below |

- The scripts read the Go and Node images from the `Dockerfile` and
  Postgres from `compose.yaml`; `scripts/ci/lint.sh` pins the linter
  images. They remove the containers and networks they create, also after
  a failure or an interrupt. `GO_MODCACHE` (`scripts/ci/go.sh`) and
  `GO_LINT_MODCACHE` (`scripts/go-lint.sh`) name a Docker volume that keeps
  the Go module cache between runs; whoever sets one removes it.
- `scripts/ci/web.sh` builds a copy of `web/` inside its container and
  writes nothing into the checkout.
- Development stack: `docker compose -f compose.dev.yaml up -d --build`;
  panel and API on `http://localhost:8080`, static admin token
  `dev-admin-token`.
- Remove every container, network and volume you create, and every image
  you build.

End-to-end test: `sh scripts/e2e-selfhost.sh` builds the image from the
checkout, starts `compose.yaml` with `compose.build.yaml` and
`compose.local.yaml` (bundled Zitadel, Caddy's internal CA), runs its checks
in order and removes everything it created; a pass ends with
`PASS in <N>s`. It needs Docker with Compose v2, a POSIX shell, curl, and
these host ports free: 80/tcp, 443/tcp and 443/udp, 8322/tcp, 8004/udp,
8005/udp, and `E2E_WEBRTC_ICE_PORT` (default 28189) over tcp and udp. For a
held port it prints the listening sockets (Linux, `ss`) and the containers
publishing it, and probes one that no container publishes 6 times, 10 s
apart, before it fails.
`E2E_LOG_DIR` keeps the redacted service logs of a failed run;
`E2E_MEMORY_REPORT=1` prints each container's peak memory and process count.
Run it before you hand over a change to compose files, `deploy/`,
bootstrap, authentication, pairing, publishing, playback, the panel's
sign-in, or the image's licence check (`licenses/`,
`scripts/image-licenses.sh`): it fails on any finding of that check, as a
release build does.

## Definition of done

- A behaviour change starts with a test that fails without it: Go tests
  next to the code (`*_test.go`), the panel's Vitest tests in `web/src`.
  Bug fixes add the test that reproduces the bug.
- The commands of the table above exit 0, the end-to-end test included for
  the changes named with it. The DCO sign-off check is the human
  submitter's step before pushing: an agent may run it and report its
  result, and never repairs a failure.
- Documentation changes in the same change: `docs/api.md` for any
  endpoint, field, error code, limit or environment variable;
  `docs/integration.md` for anything in the device contract;
  `docs/self-hosting.md` (Settings) and `.env.example` for configuration
  read from `.env`; `docs/security.md` for a security property; `README.md`
  when one of its statements changes.
- `THIRD-PARTY-NOTICES.md` is regenerated (`sh scripts/third-party-notices.sh`)
  when a component is added or removed, a licence or licence text changes,
  a component shipped in two versions is bumped, or the runtime image's
  name, the `apk add` line, the licence label, or the release image's name
  or platforms change (CONTRIBUTING.md lists every case); it names
  components without versions, so another version bump leaves it as it is
  unless `--check` reports a difference.
- Schema changes are a new file in `internal/store/migrations`, numbered one
  above the highest number present (gaps in the sequence are not free
  numbers), with `-- +goose Up` and `-- +goose Down` sections like the
  existing files. Never edit, rename, renumber or delete an existing
  migration: deployed databases have applied it. The server runs
  `goose.Up` at start, which refuses to start on a file numbered below the
  database's current version.

## Security rules

[docs/security.md](docs/security.md) documents the security properties;
a change keeps every one of them or updates the document with a human's
approval. The ones a change breaks most easily:

- Unauthenticated routes ("Anti-abuse"): every request passes the global
  per-client-bucket limiter (`globalRateLimit`, `internal/api/router.go`),
  except the health check, the MediaMTX hook and the embed status poll,
  which has its own limit. A new route reachable without an account that
  checks a secret or reads the database also gets its own per-bucket limit,
  and its database work goes through the gates sized in `dbGateSizes`.
- Viewer endpoints check team visibility (`checkStreamVisibleToCaller`);
  views stay owner-scoped in SQL ("Authentication & authorization").
- No secret in logs, error messages or URLs that get logged: tokens,
  passwords, keys, PATs and full ingest URLs stay out. The access log
  records the path only (`redactPath`); "Browser hardening" lists what
  Caddy's logs drop.
- Credentials at rest ("Known accepted risks / follow-ups"): a credential
  the panel or the app shows again is stored encrypted, like publish
  passwords and restream keys (AES-256-GCM, `enc1:` prefix,
  `internal/auth/credentials.go`; columns wired in
  `internal/store/credentials.go`); one that is never shown again is stored
  as its SHA-256 only, like device tokens.
- Configuration: a security-relevant setting is checked in
  `internal/config/strict.go` (`ValidateStrict`, skipped only with
  `DEV_MODE`), with a test in `strict_test.go`; its error never quotes the
  value.
- Supply chain ("Supply chain and releases"): images are pinned by tag and
  digest, actions by full commit SHA with the version in a comment.
  `scripts/compose-check.sh` enforces memory and process limits, log
  rotation, `no-new-privileges`, dropped capabilities, non-root users and
  digest pins for every service of `compose.yaml` and its overlays, and the
  digest pins of `compose.dev.yaml` ("Containers").
- `scripts/go-lint-baseline.tsv` only shrinks: fix a new finding in the
  code, and remove the lines the script reports as no longer found.

## Compatibility

Paired phones and third-party apps in the field keep working across
releases. The device contract of `docs/integration.md` (the QR format,
pairing, `/api/v1/devices/*`, the app identification headers) changes only
by adding, as its "Compatibility and versioning" states; an incompatible
change needs a new API version and a human decision. The update endpoints
(`/api/v1/app`, `/api/v1/app/download`, `/api/v1/app/changelog`) keep
answering released app versions. Every API change is documented in
`docs/api.md`, and in `docs/integration.md` when it touches the device
contract, in the same change.

## Language

- English for code, identifiers, comments, documentation, log messages, API
  `message` texts, commit messages and pull requests.
- The panel is in English and Polish: the stored choice, else the
  browser's preferred language, else English.
  `web/src/components/LanguageSwitch.tsx` (top bar, login, invite and
  public view pages) changes and stores it. Files:
  - `web/src/i18n/en.ts`: the English dictionary, default and fallback;
    `Messages = typeof en` is the shape every dictionary has.
  - `web/src/i18n/pl.ts`: `pl: Messages`.
  - `web/src/i18n/format.ts`: the active locale and `formatNumber`,
    `formatDecimal`, `formatDate`, `formatTime`.
  - `web/src/i18n/strings.ts`: what components import (`t`, `useLanguage`,
    `setLanguage`, `lookup`, the formatters).
  - `web/src/test/setup.ts`: pins every test to English and en-US formats.

Rules for panel copy:

1. Every user-visible string (text, `aria-label`, `title`, `alt`,
   placeholders, notices, errors, confirmations) is a key in `en.ts`, then
   in `pl.ts`; a key missing from either fails `tsc` and so the build.
   Components hold no user-visible words. Symbols that read the same in
   both languages stay in code, such as `—`, `<1`, `⬆`/`⬇` and the ` · `
   separator, and so do the unit symbols a formatting helper writes next to
   a formatted number (`B`, `KB`, `MB`, `GB`, `TB`, `b/s`, `kb/s`, `Mb/s`,
   `h`, `m`, `s`, `%`), in `strings.ts` or a page's or component's own
   helper such as `formatRate` in `StatsPage.tsx`. Polish appears only in
   `pl.ts` and in tests of Polish output.
2. Read `t.section.key` while rendering or in a handler. Never copy `t` or
   part of it into module scope, a state initial value, a ref or a
   `useMemo`. State holds the cause of a message (an error code, a
   dictionary key, the caught error, a kind), never its text; the text is
   rendered from it, so a language switch translates a message already on
   screen. One exception: on the signed-in panel pages and in their dialogs
   (`components/*Modal.tsx`), the state variables named `error`, `notice`
   and `actionError` hold message text and keep its language until the
   next message replaces it. No other state holds copy; the login, invite
   and public view pages follow the rule.
3. No `useEffect`, `useMemo` or `useCallback` dependency derives from `t`,
   the language or translated text: a language change re-renders the tree
   in place (`App.tsx` calls `useLanguage()`), and such a dependency would
   refetch or repeat side effects. Never `key={language}`.
4. Values the server sends (error codes, statuses, buckets, audit actions)
   are shown through `lookup(t.section.map, code) ?? code` or a typed index
   over a closed union; wire values are English codes, never compared with
   translated text. The panel shows the API's English `message` only for
   codes it does not map: a new code the panel shows gets a string in both
   dictionaries.
5. Numbers, dates and times go only through `formatNumber`,
   `formatDecimal`, `formatDate`, `formatTime`, `formatBytes`,
   `formatBitrate`, `formatDuration`, `formatUptime` and `formatLastSeen`;
   outside `format.ts` no `toLocaleString`, `Intl.*Format`, `toFixed` or
   hard-coded locale. Counts in dictionary functions go through
   `formatNumber`; identifiers (SDK level, version code, PIN, year) stay
   unformatted.
6. Plural forms, quotation marks („…” in `pl.ts`, “…” in `en.ts`) and
   word order live in dictionary functions, each dictionary with its own
   `plural` helper (English: one, other; Polish: one, few for 2–4 except
   12–14, many); components pass numbers and raw values, never pre-built
   phrases.
7. English copy is in sentence case and short, with one term per concept,
   the one `en.ts` already uses; no copy that only restates a control's
   name.
8. Tests run in English with en-US formats; assertions use `t.*` or English
   literals, test data is English. A test of Polish calls
   `setLanguage('pl')`, or sets `navigator.languages` and calls
   `initLanguage()`.
9. A new language: `xx.ts` exporting `xx: Messages` with its own `plural`
   helper and its name as `languageName`; `'xx'` in `Language`,
   `LANGUAGES` and `dictionaries` (`strings.ts`); its plural and format
   cases in `strings.test.tsx`.
10. `npm run build` keeps the committed `web/dist/.gitkeep`
    (`keepDistGitkeep`, `web/vite.config.ts`); nothing else under
    `web/dist` is committed.

## Writing style

Docs, comments, UI copy and pull request texts are written for a competent
reader. Do not define terms the reader already uses, explain what a named
control or a common operation does, or add preambles, reassurance or
closing summaries. Every sentence adds a fact, an action or a constraint.
A comment says why the code does what it does when the code cannot say it;
it does not narrate the code. State limits as numbers, and name the file,
variable or command they come from. Nothing private goes into the tree:
no secrets, no host names or addresses of real deployments, no personal
data.

## Commits and pull requests

- Every commit carries a `Signed-off-by:` line of its author, who is the
  human submitting the change (Developer Certificate of Origin,
  CONTRIBUTING.md); that person adds it before pushing. An agent never adds
  a `Signed-off-by:` line, in no name and by no means: no `git commit -s`,
  `--signoff`, `--amend -s`, `git rebase --signoff`, and no hand-written
  trailer. The DCO is a certification only a person can make. CI checks
  every commit of a pull request (`scripts/dco-check.sh`).
- The pull request states that an agent wrote the change.
- An agent never pushes, tags, creates releases or publishes images. A `v*`
  tag starts `.github/workflows/release-image.yml`; the procedure is
  [RELEASING.md](RELEASING.md).
- An agent never changes workflow `permissions:`, `.trivyignore.yaml`,
  `scripts/go-lint-baseline.tsv` or the DCO job's bot exemption, and never
  adds a `#nosec` or `lint:ignore`, to make a gate pass, unless a human
  approved the reason; the pull request quotes it.

## Decisions for a human

Ask before:

- adding a dependency: a Go module, an npm package (`web` or
  `scripts/e2e`), a base or compose image, a GitHub Action;
- anything licence-relevant: `LICENSE`, `NOTICE`, `TRADEMARKS.md`,
  `licenses/`, copyright headers, the licence label in the `Dockerfile`, a
  dependency under a licence `THIRD-PARTY-NOTICES.md` does not list yet;
- a new environment variable, or a new default of an existing one;
- any change to `.github/workflows/release-image.yml`;
- weakening or removing a property of `docs/security.md`.

New features are discussed in GitHub Discussions before code is written;
bug fixes go straight to a pull request. Vulnerabilities are reported
privately as [SECURITY.md](SECURITY.md) describes, never in issues or pull
requests.
