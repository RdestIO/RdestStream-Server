# Not built. These FROM lines repeat compose.yaml's ${ZITADEL_VERSION:-...}
# defaults, which Dependabot may not find, so that it can propose each new
# Zitadel release here (.github/dependabot.yml, docker; unverified until its
# first run on GitHub). scripts/compose-check.sh fails until compose.yaml's
# two defaults name the same tags and digests, and .env.example and
# docs/self-hosting.md the same release.
FROM ghcr.io/zitadel/zitadel:v4.22.1@sha256:51439038cac3dfeaf866581875ef38152538cc9068f66eed8066581f303cb228 AS zitadel
FROM ghcr.io/zitadel/zitadel-login:v4.22.1@sha256:a2a4cf615afddd950d775678c3dcde034f627ffecbfe325f8c9659972703e209 AS zitadel-login
