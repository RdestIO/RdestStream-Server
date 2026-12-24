# Client side of scripts/e2e-selfhost.sh: Node, headless Chromium (Zitadel's
# hosted login), curl and openssl. Runs on the stack's compose network.
FROM mcr.microsoft.com/playwright:v1.66.0-noble@sha256:34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe
WORKDIR /e2e
COPY package.json package-lock.json ./
RUN npm ci --omit=dev --no-audit --no-fund
COPY *.mjs ./
# The image's unprivileged user pwuser; Chromium needs no root.
USER 1001:1001
ENV HOME=/home/pwuser
