#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")"
if [ "$(id -u)" -eq 0 ]; then
    echo "请用普通桌面账号运行。" >&2
    exit 1
fi
dest="$HOME/.local/opt/gamesync-pad"
menu="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
mkdir -p "$dest" "$menu"
install -m 755 gamesync-sync GameSync.sh "$dest/"
install -m 644 gamesync.py icon.png README.md THIRD_PARTY_NOTICES.md "$dest/"
cat > "$menu/gamesync-pad.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=GameSync Pad
GenericName=游戏存档同步
Comment=同步电脑和平板的游戏存档
Exec="$dest/GameSync.sh"
Icon=$dest/icon.png
Terminal=false
Categories=Game;
EOF
printf '%s\n' "GameSync Pad 已安装到当前用户的应用菜单。"
if [ -n "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ] && command -v kdialog >/dev/null; then
    kdialog --msgbox "已安装 GameSync Pad，请从应用菜单打开。"
fi
