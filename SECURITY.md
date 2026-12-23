# Security policy

## Reporting a vulnerability

Report privately, by either of:

- "Report a vulnerability" on the Security tab of
  https://github.com/RdestIO/RdestStream-Server (GitHub private vulnerability
  reporting);
- e-mail to info@rdest.io.

Do not open a public issue, discussion or pull request about it.

Include:

- the affected version (release tag or commit);
- the component: an API endpoint, a panel page, the compose stack or its
  Caddy, MediaMTX or Zitadel configuration, or a subcommand (`bootstrap`,
  `certsync`, `gen-env`);
- how the instance runs: the compose files in `COMPOSE_FILE`, bundled or
  external Zitadel, any setting that matters;
- steps to reproduce or a proof of concept, and the impact you see.

Replace tokens, passwords, PATs and other `.env` values with placeholders.

Reports are acknowledged as soon as the maintainers can.

## Supported versions

Only the latest release receives security fixes.

## Out of scope

- Instances run with `DEV_MODE=true`, which skips the startup checks of
  secrets and Zitadel settings ([api.md](docs/api.md), configuration table).
- The development stack `compose.dev.yaml`: plain HTTP, placeholder secrets,
  the static token `dev-admin-token`.
- The trial mode `compose.local.yaml` with Caddy's internal CA, which
  [self-hosting.md](docs/self-hosting.md) marks as not for production.
- Cleartext publish credentials and video with the overlay
  `compose.plain-ingest.yaml`, as [security.md](docs/security.md) describes.
- The risks listed under "Known accepted risks / follow-ups" in
  [security.md](docs/security.md), within what is described there.
- Vulnerabilities in Zitadel, MediaMTX, Caddy, Postgres or ffmpeg
  themselves: report them to those projects. In scope are an outdated or
  vulnerable version shipped in the server image or pinned in the compose
  files, and any vulnerability caused by how this repository configures or
  calls them.

The security model of the stack: [docs/security.md](docs/security.md).
