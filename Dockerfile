# syntax=docker/dockerfile:1.7
# Multi-stage build producing a fully static binary on distroless/static.

ARG GO_VERSION=1.27
ARG NODE_VERSION=22

FROM --platform=$BUILDPLATFORM node:${NODE_VERSION}-alpine AS ui
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --include=dev --no-fund --no-audit
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates git

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
COPY --from=ui /src/web/dist ./web/dist
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -tags ui -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
      -o /out/torqbit ./cmd/torqbit

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title="torqbit" \
      org.opencontainers.image.description="Privacy-first FinOps & AI cost control agent" \
      org.opencontainers.image.source="https://github.com/torqbit/torqbit" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/torqbit /usr/local/bin/torqbit
COPY quotas.yaml /etc/torqbit/quotas.yaml
USER 65532:65532
EXPOSE 8080 8081 9090
ENTRYPOINT ["/usr/local/bin/torqbit"]
CMD ["serve", "--config", "/etc/torqbit/quotas.yaml"]
