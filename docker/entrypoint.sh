#!/usr/bin/env bash
# Starts the virtual display, its VNC bridge, and the Cineko server, and ends
# the container when any of them stops.
set -euo pipefail

display="${DISPLAY:-:99}"
# Larger than the 1440x1100 booking window, which opens 80 pixels from the
# corner. The remote view resizes the screen to the device looking at it, and
# the server sets it back with xrandr, which only takes the sizes Xtigervnc
# offers by itself. 1920x1200 is one of them.
geometry="${CINEKO_SCREEN_GEOMETRY:-1920x1200}"
export CINEKO_SCREEN_GEOMETRY="$geometry"
view_port=6080
vnc_port=5900

# A lock left by a killed container would make the X server refuse to start.
rm -f "/tmp/.X${display#:}-lock" "/tmp/.X11-unix/X${display#:}"

# The VNC port has no password, so it listens on the container's loopback
# only. The Cineko server is the single way in and checks each request.
Xtigervnc "$display" -geometry "$geometry" -depth 24 -rfbport "$vnc_port" \
  -localhost=1 -SecurityTypes None -AlwaysShared -desktop Cineko &
display_pid=$!

for _ in $(seq 1 50); do
  [[ -S "/tmp/.X11-unix/X${display#:}" ]] && break
  sleep 0.1
done
if [[ ! -S "/tmp/.X11-unix/X${display#:}" ]]; then
  echo "cineko: the virtual display did not start" >&2
  exit 1
fi

openbox &
window_manager_pid=$!
websockify --web /usr/share/novnc "127.0.0.1:${view_port}" "127.0.0.1:${vnc_port}" &
bridge_pid=$!

"$@" &
server_pid=$!

stopping=0
# shellcheck disable=SC2317,SC2329 # The trap below calls it.
stop_server() {
  stopping=1
  kill -TERM "$server_pid" 2>/dev/null || true
}
trap stop_server TERM INT

# Returns when the first process ends or a signal arrives.
set +e
wait -n "$server_pid" "$display_pid" "$window_manager_pid" "$bridge_pid"

# Whatever ended first, the server gets the chance to close its browsers and
# release its Soxy sessions before the container goes away.
kill -TERM "$server_pid" 2>/dev/null
wait "$server_pid"
status=$?
kill "$bridge_pid" "$window_manager_pid" "$display_pid" 2>/dev/null

if [[ "$stopping" -eq 0 && "$status" -eq 0 ]]; then
  # Nobody asked for a stop, so a clean server exit here means a helper died.
  echo "cineko: a display helper stopped; restarting is required" >&2
  status=1
fi
exit "$status"
