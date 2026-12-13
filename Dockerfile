# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

ARG GO_VERSION=1.27.5
ARG NODE_VERSION=24.22.2
ARG NODE_DIGEST=sha256:a34ab6d7f6f4813f4d0c5469d74685604b962fbdbf5793a7bc7b4998ecb867c8
ARG GO_DIGEST=sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1

FROM --platform=$BUILDPLATFORM node:${NODE_VERSION}-alpine@${NODE_DIGEST} AS frontend
WORKDIR /src/web
ENV NODE_OPTIONS=--max-old-space-size=1536
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY web/ ./
RUN npm run build && npm run check:production

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine@${GO_DIGEST} AS backend-source
RUN apk add --no-cache ca-certificates tzdata \
    && apk list --installed --manifest ca-certificates ca-certificates-bundle tzdata > /runtime-packages.raw \
    && awk 'NF != 2 || $1 !~ /^(ca-certificates|ca-certificates-bundle|tzdata)$/ || seen[$1]++ { exit 1 } { print $1 "-" $2 } END { if (NR != 3) exit 1 }' /runtime-packages.raw > /runtime-packages.txt \
    && rm /runtime-packages.raw
WORKDIR /src
ENV CGO_ENABLED=0 GOMAXPROCS=2 GOMEMLIMIT=768MiB GOFLAGS=-p=1
COPY go.mod go.sum ./
COPY scripts/govulncheck.version ./scripts/govulncheck.version
COPY scripts/gosec.version scripts/check-gosec.sh ./scripts/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY bundled-plugins/ ./bundled-plugins/
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY pluginapi/ ./pluginapi/

FROM backend-source AS build
COPY web/embed.go ./web/embed.go
COPY --from=frontend /src/web/dist/ ./web/dist/
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
ARG PIPED_VERSION=development
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}" \
    go build -buildvcs=false -trimpath -ldflags "-X piped/internal/update.Version=$PIPED_VERSION" -o /out/piped ./cmd/piped \
    && go version -m -json /out/piped > /out/piped-build.json
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go run -ldflags "-X piped/internal/update.Version=$PIPED_VERSION" ./cmd/piped version > /out/piped-version.json
RUN mkdir -p /runtime/var/lib/piped /runtime/tmp \
    && chown -R 10001:10001 /runtime/var/lib/piped \
    && chmod 0700 /runtime/var/lib/piped \
    && chmod 1777 /runtime/tmp

# Make and the release workflow bypass this stage's cache for a fresh scan.
FROM build AS checked
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    sh scripts/check-gosec.sh ./bundled-plugins/... ./cmd/... ./internal/... ./pluginapi/... ./web
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    scan_status=0; \
    go run "golang.org/x/vuln/cmd/govulncheck@$(cat scripts/govulncheck.version)" -show=version -mode=binary /out/piped > /out/piped-scan.txt || scan_status=$?; \
    cat /out/piped-scan.txt || exit 1; \
    exit "$scan_status"

# Verify the final binary with the same production checks as make build.
FROM frontend AS verified
COPY --from=build /usr/local/go/ /usr/local/go/
ENV PATH="/usr/local/go/bin:${PATH}"
COPY --from=checked /out/piped /out/piped
RUN npm run check:production -- /out/piped

# Official plugins are portable WASI packages, exported separately from runtime.
FROM backend-source AS plugin-packages
COPY scripts/pack-plugin/ ./scripts/pack-plugin/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    mkdir -p /out/piped-plugins /tmp/plugin-build; \
    for plugin in bundled-plugins/*; do \
      [ -d "$plugin/package" ] || continue; \
      name="${plugin##*/}"; \
      mkdir -p "/tmp/plugin-build/$name"; \
      cp -R "$plugin/package/." "/tmp/plugin-build/$name/"; \
      GOOS=wasip1 GOARCH=wasm go build -buildvcs=false -trimpath \
        -o "/tmp/plugin-build/$name/backend.wasm" "./$plugin"; \
      go run ./scripts/pack-plugin -directory "/tmp/plugin-build/$name" \
        -output "/out/piped-plugins/$name.piped-plugin" >> /out/piped-plugins/APPROVALS; \
    done; \
    cd /out/piped-plugins; \
    sha256sum ./*.piped-plugin > SHA256SUMS; \
    tar -czf ../piped-plugins.tar.gz -C .. piped-plugins

FROM scratch AS plugins
COPY --from=plugin-packages /out/piped-plugins.tar.gz /piped-plugins.tar.gz

# Export just the standalone binary with --target binary --output type=local,dest=bin.
FROM scratch AS binary
COPY --from=verified /out/piped /piped
COPY --from=build /out/piped-version.json /piped-version.json
COPY --from=build /out/piped-build.json /piped-build.json
COPY --from=build /runtime-packages.txt /runtime-packages.txt
COPY --from=checked /out/piped-scan.txt /piped-scan.txt

# The default build produces the production runtime image.
FROM scratch AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /usr/share/zoneinfo/ /usr/share/zoneinfo/
COPY --from=build /runtime/ /
COPY --from=verified /out/piped /usr/local/bin/piped
COPY --from=build /out/piped-version.json /.piped-version.json
COPY --from=build /runtime-packages.txt /.piped-runtime-packages.txt
ENV PIPED_CONTAINER=1
HEALTHCHECK --interval=10s --timeout=3s --start-period=30s --retries=3 CMD ["/usr/local/bin/piped", "healthcheck"]
WORKDIR /var/lib/piped
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/piped"]
