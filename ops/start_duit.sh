#!/data/data/com.termux/files/usr/bin/bash
set -euo pipefail

APP_DIR="${DUIT_HOME:-/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/root/duit_app}"
TERMUX_HOME="${TERMUX_HOME:-/data/data/com.termux/files/home}"
LOG_FILE="${DUIT_LOG_FILE:-$TERMUX_HOME/duit.log}"
export TERMUX_HOME
export DUIT_LOG_FILE="$LOG_FILE"

# Load secrets from .env (never hardcode tokens in git)
if [ -f "$APP_DIR/.env" ]; then
    set -a
    # shellcheck disable=SC1091
    source "$APP_DIR/.env"
    set +a
fi

if [ ! -x "$APP_DIR/duit-core" ]; then
    echo "DUIT Core binary missing or not executable: $APP_DIR/duit-core" >&2
    exit 1
fi

export PROOT_NO_SECCOMP=1

# 1. Keep CPU awake when phone screen turns off
termux-wake-lock || true

# 2. Wait up to 40 seconds for Wi-Fi connection
for i in $(seq 1 20); do
    if ping -c 1 8.8.8.8 >/dev/null 2>&1; then
        echo "Network connected."
        break
    fi
    sleep 2
done

# 3. Ensure DNS resolvers
echo 'nameserver 1.1.1.1' > /data/data/com.termux/files/usr/etc/resolv.conf
echo 'nameserver 8.8.8.8' >> /data/data/com.termux/files/usr/etc/resolv.conf

# 4. Start Cloudflare Tunnel if not running (requires CLOUDFLARE_TUNNEL_TOKEN in .env)
if ! pgrep -f "cloudflared" > /dev/null; then
    : "${CLOUDFLARE_TUNNEL_TOKEN:?CLOUDFLARE_TUNNEL_TOKEN is not set in .env}"
    nohup bash -c 'export PROOT_NO_SECCOMP=1; termux-chroot "$TERMUX_HOME/cloudflared" tunnel --protocol http2 --edge-ip-version 4 run --token "$CLOUDFLARE_TUNNEL_TOKEN"' > "$TERMUX_HOME/tunnel.log" 2>&1 &
fi

# 5. Start DUIT Core binary with simple watchdog loop (listening on :5122)
if ! pgrep -x "duit-core" > /dev/null; then
    cd "$APP_DIR"
    nohup bash -c 'while true; do ./duit-core >> "$DUIT_LOG_FILE" 2>&1; status=$?; echo "[duit] core exited with status $status; restarting in 5s" >> "$DUIT_LOG_FILE"; sleep 5; done' >/dev/null 2>&1 &
fi

echo "DUIT_REBOOT_PERSISTENCE_READY"
