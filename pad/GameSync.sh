#!/bin/sh
set -eu
cd "$(dirname "$0")"
if [ ! -x ./gamesync-sync ] || ! /usr/bin/python3 -I -c 'from PySide6 import QtWidgets' ; then
    msg="请在平板主目录内完整解压，确认 gamesync-sync 有可执行权限，并已安装 PySide6。"
    printf '%s\n' "$msg" >&2
    if command -v kdialog >/dev/null; then kdialog --error "$msg"; fi
    exit 1
fi
exec /usr/bin/python3 -IB ./gamesync.py
