#!/data/data/com.termux/files/usr/bin/sh
set -eu

# Keep the boot entry point on the same single-core launcher as manual starts.
DUIT_HOME="${DUIT_HOME:-/data/data/com.termux/files/usr/var/lib/proot-distro/containers/debian/rootfs/root/duit_app}"
export DUIT_HOME

START_SCRIPT="$DUIT_HOME/ops/start_duit.sh"
if [ ! -f "$START_SCRIPT" ]; then
    echo "DUIT startup script missing: $START_SCRIPT" >&2
    exit 1
fi

exec /data/data/com.termux/files/usr/bin/bash "$START_SCRIPT"
