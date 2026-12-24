# Not built. These FROM lines repeat compose.yaml's ${ZITADEL_VERSION:-...}
# defaults, which Dependabot may not find, so that it can propose each new
# Zitadel release here (.github/dependabot.yml, docker; the first zitadel
# group pull request came on 2026-12-23). scripts/compose-check.sh fails
# until compose.yaml's two defaults name the same tags and digests, and
# .env.example and docs/self-hosting.md the same release.
FROM ghcr.io/zitadel/zitadel:v4.23.2@sha256:4faf6b9c782592d2292f608baa730b9f93d24bba0104d0eb77475e7f6be95323 AS zitadel
FROM ghcr.io/zitadel/zitadel-login:v4.23.2@sha256:a1fb209813750e6ca03b04d204c90c854d9b41ad3faa9951895ad9dc493873bf AS zitadel-login
