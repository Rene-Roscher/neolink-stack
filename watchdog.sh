#!/bin/sh
# Integrated watchdog - checks proxy for stale packets, restarts neolink if needed
INTERVAL=30
STALE_THRESHOLD=2  # consecutive checks with no new packets before restart
STATE_FILE="/tmp/watchdog-state"
STALE_COUNT=0

echo "$(date): Watchdog started (interval=${INTERVAL}s, threshold=${STALE_THRESHOLD})"

while true; do
    sleep "$INTERVAL"

    PACKETS=$(wget -qO- http://127.0.0.1:4442/status 2>/dev/null | sed -n 's/.*"packets":\([0-9]*\).*/\1/p')

    if [ -z "$PACKETS" ]; then
        echo "$(date): Proxy not reachable"
        STALE_COUNT=0
        continue
    fi

    PREV=$(cat "$STATE_FILE" 2>/dev/null || echo "0")
    echo "$PACKETS" > "$STATE_FILE"

    if [ "$PACKETS" = "$PREV" ] && [ "$PREV" != "0" ]; then
        STALE_COUNT=$((STALE_COUNT + 1))
        echo "$(date): No new packets ($PACKETS) - stale count: $STALE_COUNT/$STALE_THRESHOLD"

        if [ "$STALE_COUNT" -ge "$STALE_THRESHOLD" ]; then
            echo "$(date): RESTARTING neolink container..."
            # Restart via Docker socket API
            if curl -sf --unix-socket /var/run/docker.sock -X POST "http://localhost/containers/neolink/restart?t=10" 2>/dev/null; then
                echo "$(date): Neolink restart triggered"
            else
                echo "$(date): Failed to restart neolink!"
            fi
            STALE_COUNT=0
            sleep 30  # wait for neolink to come back
        fi
    else
        if [ "$STALE_COUNT" -gt 0 ]; then
            echo "$(date): Recovered (packets: $PREV -> $PACKETS)"
        fi
        STALE_COUNT=0
    fi
done
