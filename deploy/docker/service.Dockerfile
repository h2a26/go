# syntax=docker/dockerfile:1
# One image per service (ADR-0019): a static Go binary on distroless, non-root, built for
# arm64 (Graviton, ADR-0015) by cross-compiling, so no emulation. Base images are pinned
# by digest; Renovate updates them after 14 days.
#
#   docker buildx build -f deploy/docker/service.Dockerfile --build-arg SERVICE=trip \
#     --platform linux/arm64 .
FROM --platform=$BUILDPLATFORM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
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
