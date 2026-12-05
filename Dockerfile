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
RUN mkdir -p /out/data /out/dist && \
    for p in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do \
      os=${p%/*}; arch=${p#*/}; ext=; [ "$os" = windows ] && ext=.exe; \
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="$LDFLAGS" -o /out/dist/acs-$os-$arch$ext ./cmd/acs || exit 1; \
    done

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/acs-server /acs-server
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build /out/dist /dist
VOLUME /data
ENV ACS_DB=sqlite:///data/acs.db ACS_ADDR=:8080 ACS_DIST_DIR=/dist
EXPOSE 8080 9090
ENTRYPOINT ["/acs-server"]
