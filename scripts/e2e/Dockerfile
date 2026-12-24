# Client side of scripts/e2e-selfhost.sh: Node, headless Chromium (Zitadel's
# hosted login), curl and openssl. Runs on the stack's compose network.
FROM mcr.microsoft.com/playwright:v1.66.1-noble@sha256:6e51ecafc37cbc4a35e851b5610767561f89e7f0de7d2e91032b74a24f854199
WORKDIR /e2e
COPY package.json package-lock.json ./
RUN npm ci --omit=dev --no-audit --no-fund
COPY *.mjs ./
# The image's unprivileged user pwuser; Chromium needs no root.
USER 1001:1001
ENV HOME=/home/pwuser
