# syntax=docker/dockerfile:1

# Cineko local server: the client built with the "server" tag, a Chromium that
# Playwright drives, and a virtual display that /browser/ shows through noVNC.

ARG GO_VERSION=1.27
ARG UBUNTU_VERSION=24.04

FROM golang:${GO_VERSION} AS build
WORKDIR /src
ENV GOWORK=off GOFLAGS=-mod=vendor CGO_ENABLED=0

# The Playwright driver and Chromium change only with the playwright-go
# version, so they are fetched before the sources to keep this layer cached.
COPY go.mod go.sum ./
COPY scripts/playwright-version.sh scripts/playwright-version.sh
RUN PLAYWRIGHT_DRIVER_PATH=/opt/playwright/driver \
    PLAYWRIGHT_BROWSERS_PATH=/opt/playwright/browsers \
    GOFLAGS= go run "github.com/mxschmitt/playwright-go/cmd/playwright@$(bash scripts/playwright-version.sh go)" install chromium \
 # The driver's node binary is installed owner-executable only, and the
 # server does not run as root.
 && chmod -R a+rX /opt/playwright

COPY . .
ARG VERSION=""
RUN go build -trimpath -tags server \
      -ldflags "-s -w -X main.desktopVersion=${VERSION:-$(cat VERSION)}" \
      -o /out/cineko-server .

FROM ubuntu:${UBUNTU_VERSION}
ENV DEBIAN_FRONTEND=noninteractive

COPY --from=build /opt/playwright /opt/playwright

# install-deps adds the shared libraries this Chromium build needs. The rest
# is the display stack: an X server that speaks VNC, a window manager so the
# booking window can be minimized and restored, and noVNC with its WebSocket
# bridge.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates tzdata tini \
      tigervnc-standalone-server openbox novnc websockify \
      fonts-noto-cjk fonts-noto-color-emoji \
 && /opt/playwright/driver/node /opt/playwright/driver/package/cli.js install-deps chromium \
 && rm -rf /var/lib/apt/lists/*

# UID 1000 matches the usual first user on a Linux host, which keeps a
# bind-mounted token file readable. The base image's own UID 1000 user goes.
RUN (userdel --remove ubuntu 2>/dev/null || true) \
 && useradd --create-home --uid 1000 --shell /usr/sbin/nologin cineko \
 && install -d -o cineko -g cineko /data \
 && install -d -m 1777 /tmp/.X11-unix

COPY --from=build /out/cineko-server /usr/local/bin/cineko-server
COPY docker/entrypoint.sh /usr/local/bin/cineko-entrypoint

ENV CINEKO_DATA_DIR=/data \
    CINEKO_SERVER_LISTEN=0.0.0.0:8080 \
    CINEKO_BROWSER_VIEW_URL=http://127.0.0.1:6080 \
    CINEKO_PLAYWRIGHT_DRIVER_PATH=/opt/playwright/driver \
    PLAYWRIGHT_DRIVER_PATH=/opt/playwright/driver \
    PLAYWRIGHT_BROWSERS_PATH=/opt/playwright/browsers \
    DISPLAY=:99 \
    LANG=C.UTF-8 \
    TZ=Asia/Seoul

USER cineko
WORKDIR /home/cineko
VOLUME /data
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
  CMD python3 -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/healthz', timeout=3)"

ENTRYPOINT ["tini", "--", "cineko-entrypoint"]
CMD ["cineko-server"]
