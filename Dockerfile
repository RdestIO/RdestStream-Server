# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# Base images are pinned by digest next to their tag; Dependabot bumps both.
# The panel and the server binary are built once, on the build machine's own
# platform (the Go binary cross-compiled for the target); only the runtime
# stage runs per target platform, so a multi-platform build emulates no
# compiler.

FROM --platform=$BUILDPLATFORM node:26.15.1-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS webbuild
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The built SPA is embedded into the binary via web/embed.go (go:embed).
COPY --from=webbuild /web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /out/server ./cmd/server

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# Release builds pass LICENSE_GATE=strict, so a licence finding fails them,
# and SOURCE_IMAGE, the image publishing this image's corresponding source.
ARG LICENSE_GATE=warn
ARG SOURCE_IMAGE=
# The licences label covers the server; /licenses lists the packages. The
# release workflow sets source to its own repository and adds version and
# revision.
LABEL org.opencontainers.image.title="RdestStream Server" \
      org.opencontainers.image.vendor="Rdest.io" \
      org.opencontainers.image.source="https://github.com/RdestIO/RdestStream-Server" \
      org.opencontainers.image.licenses="Apache-2.0"
# LICENSE is needed by image-licenses.sh (the Apache-2.0 text); NOTICE and
# THIRD-PARTY-NOTICES.md change with every dependency bump and come after
# the apk layer, so that a bump does not re-run apk add.
COPY LICENSE /licenses/
COPY licenses/ /licenses/texts/
COPY scripts/image-licenses.sh /tmp/image-licenses.sh
# apk upgrade installs the fixes the Alpine branch published after the base
# image was built (busybox, for one).
# ffmpeg powers stream thumbnails (frame grab) and ffprobe resolution stats.
# image-licenses.sh writes /licenses/alpine-packages.md and .tsv and checks
# the package licences, the upgraded packages included.
# /uploads and /bootstrap are owned by app: a new empty named volume mounted
# there takes over that owner, so the server can write app recording uploads
# and the bootstrap subcommand its result file.
# DL3017, DL3018: versions are not pinned; the stable branch publishes fixes
# only, and each image records its versions in /licenses/alpine-packages.tsv.
# hadolint ignore=DL3017,DL3018
RUN apk upgrade --no-cache && apk add --no-cache ffmpeg && sh /tmp/image-licenses.sh /licenses "$LICENSE_GATE" "$SOURCE_IMAGE" && rm /tmp/image-licenses.sh && adduser -D -H -u 10001 app && mkdir -p /uploads /bootstrap && chown app /uploads /bootstrap
COPY NOTICE THIRD-PARTY-NOTICES.md /licenses/
COPY --from=build /out/server /usr/local/bin/server
# app, numeric so that a runtime can tell it is not root without reading
# /etc/passwd.
USER 10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/server"]
