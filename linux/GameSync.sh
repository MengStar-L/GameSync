#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")"
if [ "${1:-}" = "--return-from-mode" ]; then
    data="${XDG_DATA_HOME:-$HOME/.local/share}/gamesync-desktop"
    [ -z "${ARMADA_PLASMA_NESTED:-}" ] || exit 0
    if [ ! -f "$data/game-mode-result.txt" ]; then
        [ -f "$data/steam-auto-launch.enabled" ] && [ ! -f "$data/steam-integration.disabled" ] || exit 0
        [ -f "$data/steam-integration.prompted" ] || exit 0
        set -- --background
    fi
fi
exec /usr/bin/python3 -IB ./gamesync.py "$@"
