# syntax=docker/dockerfile:1
# One image per service (ADR-0019): a static Go binary on distroless, non-root, built for
# arm64 (Graviton, ADR-0015) by cross-compiling, so no emulation. Base images are pinned
# by digest; Renovate updates them.
#
#   docker buildx build -f deploy/docker/service.Dockerfile --build-arg SERVICE=trip \
#     --platform linux/arm64 .
FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
ARG SERVICE
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    test -n "$SERVICE" && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOTOOLCHAIN=local \
    go build -trimpath -ldflags='-s -w -buildid=' -o /out/service ./services/$SERVICE/cmd/$SERVICE

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG SERVICE
LABEL org.opencontainers.image.source="https://github.com/h2a26/go" \
      org.opencontainers.image.title="$SERVICE"
COPY --from=build /out/service /service
USER nonroot:nonroot
ENTRYPOINT ["/service"]
CMD ["serve"]
