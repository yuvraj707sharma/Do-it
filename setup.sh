#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT_DIR"

echo ""
echo "=========================================="
echo "  Do-it (DUIT) - One-Command Local Setup"
echo "=========================================="
echo ""

if ! command -v go >/dev/null 2>&1; then
  echo "[!] Go is not installed or not in PATH."
  echo "    Install Go 1.24+ from https://go.dev/dl/ and re-run ./setup.sh"
  exit 1
fi

if [ ! -f .env ]; then
  cp .env.example .env
  echo "[+] Created .env from .env.example"
fi

if ! grep -Eq '^META_MODEL_API_KEY=.+' .env; then
  echo ""
  read -r -p "Paste your META_MODEL_API_KEY (or press Enter to skip for now and open /setup UI): " API_KEY || true
  if [ -n "${API_KEY:-}" ]; then
    tmp_env="$(mktemp)"
    awk -v key="$API_KEY" '{ if ($0 ~ /^META_MODEL_API_KEY=/) print "META_MODEL_API_KEY=" key; else print $0 }' .env > "$tmp_env"
    mv "$tmp_env" .env
    echo "[+] Saved META_MODEL_API_KEY to .env"
  fi
fi

echo ""
echo "[+] Building Do-it Relay (relay/duit-core)..."
(cd relay && go build -o ./duit-core ./cmd/relay)

echo "[+] Build done!"
echo ""
echo "Starting Do-it..."
echo "Open http://127.0.0.1:5122/setup in your browser to pair your WhatsApp number."
echo ""

if command -v xdg-open >/dev/null 2>&1; then
  (sleep 2 && xdg-open "http://127.0.0.1:5122/setup" >/dev/null 2>&1 || true) &
elif command -v open >/dev/null 2>&1; then
  (sleep 2 && open "http://127.0.0.1:5122/setup" >/dev/null 2>&1 || true) &
fi

exec ./relay/duit-core
