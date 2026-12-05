FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS=linux TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ENV LDFLAGS="-s -w -X github.com/thpiron/ai-context-share/internal/version.Version=${VERSION}"
RUN GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o internal/web/wasm/decrypt.wasm ./cmd/acs-wasm && \
    cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" internal/web/wasm/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="$LDFLAGS" -o /out/acs-server ./cmd/acs-server
RUN mkdir -p /out/data

# The image doesn't bundle client binaries: the web pages send users to the
# GitHub release matching this version. To serve them from the server instead
# (air-gapped setups), mount a directory of release binaries and set
# ACS_DIST_DIR (see docs/DEPLOYMENT.md).
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/acs-server /acs-server
COPY --from=build --chown=65532:65532 /out/data /data
VOLUME /data
ENV ACS_DB=sqlite:///data/acs.db ACS_ADDR=:8080
EXPOSE 8080 9090
ENTRYPOINT ["/acs-server"]
