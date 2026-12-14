# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev COMMIT= BUILD_DATE=
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" -o /out/tesymate-server ./cmd/tesymate-server \
    && mkdir -p /out/data

# distroless: no shell, non-root, CA certs + tzdata included
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tesymate-server /usr/local/bin/tesymate-server
# Writable by nonroot, so a named volume mounted here inherits the ownership (certificate cache).
COPY --from=build --chown=65532:65532 /out/data /data
# 8080: plain HTTP (default); 8443: built-in HTTPS when TLS_DOMAIN or TLS_CERT_FILE is set
EXPOSE 8080 8443
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["/usr/local/bin/tesymate-server", "healthcheck"]
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/tesymate-server"]
