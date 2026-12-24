# SPDX-License-Identifier: AGPL-3.0-only
#
# Build from the repo root:  docker build -f deploy/Dockerfile .
# Release builds pass --build-arg VERSION=v0.1.0 --build-arg COMMIT=<sha>.
# The Go build runs on the build machine's platform and cross-compiles for
# the target, so a multi-arch image (linux/amd64, linux/arm64) needs no
# emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN LDFLAGS="-s -w -X github.com/soupyframe/ngcdb/internal/version.Version=${VERSION} -X github.com/soupyframe/ngcdb/internal/version.Commit=${COMMIT}" \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="$LDFLAGS" -o /out/ngcdb ./cmd/ngcdb \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="$LDFLAGS" -o /out/ngcdbctl ./cmd/ngcdbctl  && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="$LDFLAGS" -o /out/collect-azure ./cmd/collect-azure  && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="$LDFLAGS" -o /out/collect-proxmox ./cmd/collect-proxmox
# The agent for every host platform, whatever this image's own is: hosts fetch
# it from the server (GET /api/agent, the UI's "Add a host").
RUN LDFLAGS="-s -w -X github.com/soupyframe/ngcdb/internal/version.Version=${VERSION} -X github.com/soupyframe/ngcdb/internal/version.Commit=${COMMIT}" \
 && for t in linux/amd64 linux/arm64 windows/amd64; do \
      os=${t%/*} arch=${t#*/} ext=; if [ "$os" = windows ]; then ext=.exe; fi; \
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="$LDFLAGS" -o "/out/agents/ngcdb-agent_${os}_${arch}${ext}" ./cmd/ngcdb-agent || exit 1; \
    done

FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
ARG COMMIT=
LABEL org.opencontainers.image.title="ngcdb" \
      org.opencontainers.image.description="CMDB with schema as data, intended vs observed values and an open ingest contract" \
      org.opencontainers.image.source="https://github.com/soupyframe/ngcdb" \
      org.opencontainers.image.licenses="AGPL-3.0-only AND Apache-2.0" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}"
# The collectors run from this image too, as compose services behind a
# profile (deploy/docker-compose.yml): one image for a small deployment.
COPY --from=build /out/ngcdb /out/ngcdbctl /out/collect-azure /out/collect-proxmox /usr/local/bin/
COPY --from=build /out/agents /agents
COPY schema-packs /schema-packs
ENV NGCDB_AGENT_DIR=/agents
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/ngcdb"]
CMD ["serve"]
