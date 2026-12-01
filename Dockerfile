FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2 AS receiver-deps
COPY deploy/debian.sources /etc/apt/sources.list.d/debian.sources
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates git build-essential autoconf automake libtool pkg-config \
    libpopt-dev libconfig-dev libssl-dev libavahi-client-dev libsoxr-dev \
    libavcodec-dev=7:7.1.5-0+deb13u1 libavformat-dev=7:7.1.5-0+deb13u1 \
    libavutil-dev=7:7.1.5-0+deb13u1 libswresample-dev=7:7.1.5-0+deb13u1 \
    && rm -rf /var/lib/apt/lists/*
FROM receiver-deps AS receiver-build
WORKDIR /src/shairport-sync
RUN git init && git remote add origin https://github.com/mikebrady/shairport-sync.git \
    && git fetch --depth 1 origin 7ce90d89529dd760488f20592a7cbff626672f6c \
    && git checkout --detach FETCH_HEAD
COPY adapter /adapter
RUN sh /adapter/apply.sh && autoreconf -fi \
    && ./configure --with-ssl=openssl --with-avahi --with-soxr --with-ffmpeg \
       --without-airplay-2 --sysconfdir=/etc \
    && make -j2 \
    && cc -I. -I/adapter -include config.h -include utilities/debug.h -pthread \
       /adapter/test_backend.c -o /tmp/backend-test -lconfig -lm \
    && /tmp/backend-test \
    && mkdir -p /out/licenses \
    && cp shairport-sync /out/ \
    && cp LICENSES /out/licenses/shairport-sync-LICENSES

FROM golang:1.27.4-trixie@sha256:f18c3d73a184fb0582828510722e723b63a93f7188d11dd223d9be6f6880e65d AS go-toolchain

FROM receiver-deps AS test
COPY --from=go-toolchain /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg=7:7.1.5-0+deb13u1 flac=1.5.0+ds-2 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=receiver-build /out/shairport-sync /usr/local/bin/shairport-sync
WORKDIR /test
COPY . .
RUN go test -race ./...
RUN sh scripts/e2e.sh && E2E_FLAC_ENCODING=verbatim sh scripts/e2e.sh

FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie@sha256:f18c3d73a184fb0582828510722e723b63a93f7188d11dd223d9be6f6880e65d AS go-build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/bridge ./cmd/bridge
COPY scripts/web-e2e ./scripts/web-e2e
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/web-e2e ./scripts/web-e2e
RUN GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/bridge.exe ./cmd/bridge

FROM scratch AS windows-tools
COPY --from=go-build /out/bridge.exe /bridge.exe

FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2 AS runtime
COPY deploy/debian.sources /etc/apt/sources.list.d/debian.sources
RUN apt-get update && apt-get install -y --no-install-recommends \
    ffmpeg=7:7.1.5-0+deb13u1 flac=1.5.0+ds-2 avahi-daemon=0.8-16 avahi-utils=0.8-16 dbus=1.16.2-2 \
    libpopt0 libconfig11 libssl3t64 libavahi-client3 libsoxr0=0.1.3-4+b2 \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /run/bridge /run/dbus /var/lib/bridge /etc/bridge \
    && mkdir -p /run/avahi-daemon && chown avahi:avahi /run/avahi-daemon \
    && chmod 0770 /run/avahi-daemon \
    && dbus-uuidgen --ensure=/etc/machine-id
RUN apt-get update && apt-get install -y --no-install-recommends tini=0.19.0-3+b8 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=receiver-build /out/shairport-sync /usr/local/bin/shairport-sync
COPY --from=receiver-build /out/licenses /usr/share/doc/bridge/licenses
COPY LICENSE /usr/share/doc/bridge/licenses/shairport-sonos-LICENSE
COPY --from=go-build /out/bridge /usr/local/bin/bridge
COPY deploy/dbus.conf /etc/bridge/dbus.conf
COPY deploy/wsl.conf /etc/wsl.conf
COPY deploy/windows-run.sh /usr/local/bin/bridge-windows-run
COPY deploy/windows-stop.sh /usr/local/bin/bridge-windows-stop
COPY deploy/windows-start.sh /usr/local/bin/bridge-windows-start
COPY deploy/windows-watch.sh /usr/local/bin/bridge-windows-watch
RUN chmod 0755 /usr/local/bin/bridge-windows-*
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/bridge"]
CMD ["web", "--state-dir", "/var/lib/bridge"]

FROM runtime AS web-test
COPY --from=go-build /out/web-e2e /usr/local/bin/web-e2e
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/web-e2e"]
CMD ["--bridge", "/usr/local/bin/bridge"]

FROM runtime AS final
