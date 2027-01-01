#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")"
if [ "$(id -u)" -eq 0 ] || [ "$(uname -m)" != aarch64 ]; then
    echo "请在 ARM64 平板上使用普通桌面账号安装。" >&2
    exit 1
fi
/usr/bin/python3 -IB -c 'from PySide6 import QtWebEngineWidgets,QtWebChannel'
test -x /usr/bin/systemd-creds
dest="$HOME/.local/opt/gamesync-desktop"
menu="${XDG_DATA_HOME:-$HOME/.local/share}/applications"
mkdir -p "$dest/web/assets" "$menu"
if [ "${1:-}" != "--register-only" ]; then
    install -m 644 web/assets/* "$dest/web/assets/"
    install -m 644 gamesync.py maintenance.py game_mode.py mode_prompt.py bridge.js icon.png README.md THIRD_PARTY_NOTICES.md "$dest/"
    install -m 755 gamesync-core "$dest/gamesync-core.new"
    mv -f "$dest/gamesync-core.new" "$dest/gamesync-core"
    install -m 755 GameSync.sh install.sh "$dest/"
    install -m 644 gamesync-game-mode.service "$dest/"
    install -m 644 web/index.html "$dest/web/"
fi
autostart="${XDG_CONFIG_HOME:-$HOME/.config}/autostart"
mkdir -p "$autostart"
if [ -x /usr/libexec/armada/launch-steam ] && [ -x /usr/bin/steamos-session-select ]; then
    units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
    mkdir -p "$units"
    install -m 644 gamesync-game-mode.service "$units/"
    systemctl --user daemon-reload
fi
cat > "$autostart/gamesync-return.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=GameSync
Comment=按本机 Steam 集成设置启动后台同步，回到桌面时显示存档同步结果
OnlyShowIn=KDE;
Exec="$dest/GameSync.sh" --return-from-mode
Icon=$dest/icon.png
Terminal=false
EOF
cat > "$menu/gamesync-desktop.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=GameSync
GenericName=游戏存档同步桌面版
Comment=管理游戏库、Steam、WebDAV 和存档备份
Exec="$dest/GameSync.sh"
Icon=$dest/icon.png
Terminal=false
Categories=Game;
StartupWMClass=gamesync-desktop
EOF
printf '%s\n' "已安装到应用菜单 → 游戏 → GameSync"
