#!/usr/bin/env bash
# Installs the nightly check as a systemd user timer (scripts/systemd/lusql-nightly.*).
# Safe to repeat: it rewrites the units and re-enables the timer.
#   ./scripts/install_nightly.sh            install and enable
#   ./scripts/install_nightly.sh --remove   disable and remove
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
dest="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
if [ "${1:-}" = "--remove" ]; then
  systemctl --user disable --now lusql-nightly.timer 2>/dev/null || true
  rm -f "$dest/lusql-nightly.service" "$dest/lusql-nightly.timer"
  systemctl --user daemon-reload
  echo "removed the lusql nightly timer"
  exit 0
fi
uv="$(command -v uv)" || { echo "uv is not on PATH" >&2; exit 1; }
mkdir -p "$dest"
sed -e "s|@REPO@|$repo|g" -e "s|@UV@|$uv|g" "$repo/scripts/systemd/lusql-nightly.service" \
  > "$dest/lusql-nightly.service"
cp "$repo/scripts/systemd/lusql-nightly.timer" "$dest/lusql-nightly.timer"
systemctl --user daemon-reload
systemctl --user enable --now lusql-nightly.timer
systemctl --user list-timers lusql-nightly.timer --no-pager
echo "Run it now: systemctl --user start lusql-nightly.service; logs: journalctl --user -u lusql-nightly"
