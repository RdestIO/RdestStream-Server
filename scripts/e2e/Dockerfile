# Client side of scripts/e2e-selfhost.sh: Node, headless Chromium (Zitadel's
# hosted login), curl and openssl. Runs on the stack's compose network.
FROM mcr.microsoft.com/playwright:v1.62.1-noble@sha256:dcc5531e97840b9b5e794f2814476b21571c5124a3fca2267d73041f56e7580e
WORKDIR /e2e
COPY package.json package-lock.json ./
RUN npm ci --omit=dev --no-audit --no-fund
COPY *.mjs ./
# The image's unprivileged user pwuser; Chromium needs no root.
USER 1001:1001
ENV HOME=/home/pwuser
