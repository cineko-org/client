# syntax=docker/dockerfile:1

# Cineko local server: the client, a Chromium that Playwright drives, and the
# programs for the virtual displays that /browser/ shows through noVNC. The
# server starts one display per signed-in person when that person first needs
# it, and stops it when they leave.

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
RUN go build -trimpath \
      -ldflags "-s -w -X main.clientVersion=${VERSION:-$(cat VERSION)}" \
      -o /out/cineko-server .

FROM ubuntu:${UBUNTU_VERSION}
ENV DEBIAN_FRONTEND=noninteractive

COPY --from=build /opt/playwright /opt/playwright

# install-deps adds the shared libraries this Chromium build needs. The rest
# is the display stack: an X server that speaks VNC, a window manager so the
# booking window can be minimized and restored, and noVNC with its WebSocket
# bridge. xprintidle reads how long the display has had no input, which
# tells a person paying in the remote view from a view left open in a tab.
# xrandr, from x11-xserver-utils, puts the screen back to its own size after
# a phone has looked at it.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates tzdata tini \
      tigervnc-standalone-server openbox novnc websockify xprintidle x11-xserver-utils \
      fonts-noto-cjk fonts-noto-color-emoji \
 && /opt/playwright/driver/node /opt/playwright/driver/package/cli.js install-deps chromium \
 && rm -rf /var/lib/apt/lists/*

# A payment provider's window is a Chrome pop-up with a size of its own
# choosing, often wider than a phone. Maximized, it fits whatever screen the
# remote view has given the display. Chrome marks such windows with the
# "pop-up" role; the booking windows have the "browser" role and are left
# alone.
RUN sed -i 's#</applications>#  <application role="pop-up"><maximized>true</maximized></application>\n</applications>#' /etc/xdg/openbox/rc.xml \
 && grep -q 'role="pop-up"' /etc/xdg/openbox/rc.xml

# Openbox starts with four desktops, and the mouse wheel on the empty
# background switches between them. The payment window opens on the first one,
# so a person who scrolled while the view was black never saw it. One desktop
# leaves nothing to switch to, and the menu can no longer add another.
RUN sed -i -e 's#<number>4</number>#<number>1</number>#' \
      -e 's#<manageDesktops>yes</manageDesktops>#<manageDesktops>no</manageDesktops>#' /etc/xdg/openbox/rc.xml \
 && grep -q '<number>1</number>' /etc/xdg/openbox/rc.xml \
 && grep -q '<manageDesktops>no</manageDesktops>' /etc/xdg/openbox/rc.xml

# UID 1000 matches the usual first user on a Linux host, which keeps a
# bind-mounted token file readable. The base image's own UID 1000 user goes.
RUN (userdel --remove ubuntu 2>/dev/null || true) \
 && useradd --create-home --uid 1000 --shell /usr/sbin/nologin cineko \
 && install -d -o cineko -g cineko /data \
 && install -d -m 1777 /tmp/.X11-unix

COPY --from=build /out/cineko-server /usr/local/bin/cineko-server

ENV CINEKO_DATA_DIR=/data \
    CINEKO_SERVER_LISTEN=0.0.0.0:8080 \
    CINEKO_VIRTUAL_DISPLAYS=on \
    CINEKO_SCREEN_GEOMETRY=1920x1200 \
    CINEKO_PLAYWRIGHT_DRIVER_PATH=/opt/playwright/driver \
    PLAYWRIGHT_DRIVER_PATH=/opt/playwright/driver \
    PLAYWRIGHT_BROWSERS_PATH=/opt/playwright/browsers \
    LANG=C.UTF-8 \
    TZ=Asia/Seoul

USER cineko
WORKDIR /home/cineko
VOLUME /data
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
  CMD python3 -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/healthz', timeout=3)"

ENTRYPOINT ["tini", "--"]
CMD ["cineko-server"]
