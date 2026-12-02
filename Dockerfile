# syntax=docker/dockerfile:1

ARG GO_VERSION=1.26.11

# The build stage runs on the builder platform and cross-compiles with GOOS/GOARCH,
# so multi-arch builds do not need QEMU.
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-bookworm AS build

WORKDIR /src
ENV CGO_ENABLED=0

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown

RUN mkdir -p /out/media && touch /out/media/.keep

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -buildvcs=false \
      -ldflags "-s -w \
        -X github.com/NicoTF/instantmsg-mcp/internal/version.Version=${VERSION} \
        -X github.com/NicoTF/instantmsg-mcp/internal/version.Commit=${COMMIT} \
        -X github.com/NicoTF/instantmsg-mcp/internal/version.Date=${DATE}" \
      -o /out/msgmcp ./cmd/msgmcp

FROM gcr.io/distroless/static:nonroot

COPY --from=build /out/msgmcp /msgmcp
# Pre-create the media cache directory with nonroot ownership so a named
# volume mounted over it inherits the right permissions.
COPY --from=build --chown=nonroot:nonroot /out/media/ /var/lib/msgmcp/media/

USER nonroot:nonroot
EXPOSE 8080

ENTRYPOINT ["/msgmcp"]
CMD ["gateway"]

HEALTHCHECK --interval=10s --timeout=5s --start-period=5s --retries=5 \
  CMD ["/msgmcp", "healthcheck", "--url", "http://127.0.0.1:8080/readyz"]
