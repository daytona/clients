# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: AGPL-3.0
#
# The Daytona MCP image: the released Linux CLI, unmodified, running
# `daytona mcp serve`. The build context holds the release's
# daytona-linux-<arch> binaries, already checked against its SHA256SUMS
# (.github/workflows/mcp_image.yaml). No RUN step, so a multi-arch build needs
# no emulation. The base is pinned by digest; update it deliberately.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETARCH
ARG VERSION=0.0.0-dev
ARG REVISION=unknown
LABEL org.opencontainers.image.title="Daytona MCP" \
      org.opencontainers.image.description="daytona mcp serve: the Daytona MCP, or the Sandbox MCP with --sandbox-token-issuer" \
      org.opencontainers.image.source="https://github.com/daytona/clients" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.licenses="AGPL-3.0-only"
COPY --chmod=0755 daytona-linux-${TARGETARCH} /usr/local/bin/daytona
USER 65532:65532
EXPOSE 8098
ENTRYPOINT ["/usr/local/bin/daytona", "mcp", "serve"]
# Default for `docker run`; any arguments replace it, so a deployment passes
# its own --listen. Metrics stay off unless --metrics-listen is given: the
# endpoint has no authentication.
CMD ["--listen", "0.0.0.0:8098"]
