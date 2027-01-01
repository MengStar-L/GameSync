#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")"
if [ "${1:-}" = "--return-from-mode" ]; then
    [ -f "${XDG_DATA_HOME:-$HOME/.local/share}/gamesync-desktop/game-mode-result.txt" ] || exit 0
fi
exec /usr/bin/python3 -IB ./gamesync.py "$@"
