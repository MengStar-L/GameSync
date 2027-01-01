<p align="center">
  <img src="./resource/im1.png" width="108" alt="GameSync logo">
</p>

<h1 align="center">GameSync</h1>

<p align="center">
  <strong>把 PC 游戏存档、封面、备份和多设备同步整理到一个干净的桌面应用里。</strong>
</p>

<p align="center">
  <img alt="Windows" src="https://img.shields.io/badge/Windows-AMD64-0078D4?style=for-the-badge&logo=windows&logoColor=white">
  <img alt="WebDAV" src="https://img.shields.io/badge/Storage-WebDAV-397A58?style=for-the-badge&logo=nextcloud&logoColor=white">
  <img alt="Auto Update" src="https://img.shields.io/badge/Auto%20Update-GitHub%20Release-181717?style=for-the-badge&logo=github">
  <img alt="Release" src="https://img.shields.io/github/v/release/MengStar-L/GameSync?style=for-the-badge&logo=github&label=Release">
</p>

<p align="center">
  <a href="#适合谁">适合谁</a>
  ·
  <a href="#主要功能">主要功能</a>
  ·
  <a href="#下载安装">下载安装</a>
  ·
  <a href="#首次配置">首次配置</a>
  ·
  <a href="#日常使用">日常使用</a>
  ·
  <a href="#数据安全">数据安全</a>
  ·
  <a href="#常见问题">常见问题</a>
</p>

---

GameSync 是一个 Windows 桌面工具，用来管理那些没有稳定云存档的 PC 游戏、独立游戏、第三方平台游戏、模拟器存档或手动安装的游戏。你可以把每个游戏的存档目录登记进 GameSync，然后让它帮你完成同步、备份、恢复和冲突处理。

它的目标很简单：少一点手动复制存档，少一点“我到底哪台电脑上的存档更新”的焦虑。

## 适合谁

- 你经常在多台 Windows 电脑之间玩同一个游戏。
- 你有不少非 Steam 游戏、独立游戏、Galgame、模拟器游戏或手动安装游戏。
- 你希望像 Steam Cloud 一样同步存档，但又想自己掌控云端存储。
- 你想给重要存档留手动备份和自动备份，必要时可以回滚。
- 你想给游戏库补封面、标签、简介，并在一个界面里启动和整理。

## 主要功能

### 存档同步

- 为每个游戏指定本地存档目录。
- 手动同步，或在启动游戏前自动检查云端是否有新存档。
- 只上传发生变化的文件，减少重复上传和存储占用。
- 本地和云端都改动时，会提示冲突，由你选择保留本地或云端。

### 备份与恢复

- 给单个游戏创建手动备份。
- 游戏结束后可生成自动备份。
- 从备份恢复到指定版本。
- 配置备份可用于迁移游戏列表、账号设置和偏好。

### 游戏库整理

- 以卡片形式管理游戏。
- 支持标签、常玩游戏、搜索和排序。
- 可记录游玩时长和最近游玩时间。
- 可使用 RAWG 补充游戏资料，使用 SteamGridDB 搜索竖版封面。

### 自动更新

- 在程序内点击“检查更新”即可查看新版本。
- 下载完成后点击“更新并重启”，程序会自动替换文件并重新打开。
- 更新包会校验文件大小和 SHA256，降低损坏包或错误包带来的风险。

## 下载安装

一加 Pad Pro 的 Armada OS 桌面有两个 ARM64 版本可选。

- [GameSync 桌面版](linux/README.md)与 Windows 共用游戏库、Steam、标签、WebDAV、动态和设置页面。支持备份恢复和定时同步，首次启动可从轻量版导入已保存的主连接和匹配的存档目录。运行 `python scripts/package-linux.py` 可生成 `build/bin/linux/GameSync-Desktop-linux-arm64.tar.gz`。
- [GameSync Pad 轻量版](pad/README.md)支持手动双向同步和冲突预览。运行 `python scripts/package-pad.py` 可生成 `build/bin/pad/GameSync-Pad-linux-arm64.tar.gz`。

两个版本共享 WebDAV 存档，各自保留本机备份和同步记录。建议选定一个版本日常使用。Linux ARM64 桌面版从 v0.1.22 起和 Windows 一同发布。在发布页下载 `GameSync-Desktop-linux-arm64.tar.gz`，解压后在平板运行 `./install.sh`。首次打开可选择「全部启用」完成 Steam 集成，后续可在「设置 → 软件更新」中升级。以下安装步骤适用于 Windows。

1. 打开 [最新版本下载页](https://github.com/MengStar-L/GameSync/releases/latest)。
2. 下载 Windows 压缩包：

```text
GameSync-vX.Y.Z-windows-amd64.zip
```

3. 解压到一个普通目录，例如：

```text
D:\Apps\GameSync
```

4. 双击运行：

```text
GameSync.exe
```

同一路径下的 GameSync.exe 只运行一个管理器。再次双击会唤回已有窗口，放在不同目录的副本可以独立运行。游戏库、Steam 列表和详情页的竖版封面均使用 2∶3 比例，建议选用 600 × 900 的图片。

为了让程序内自动更新顺利工作，建议把整个解压目录保留在一起，不要单独移动或删除其中的更新器文件。也建议不要放在 `C:\Program Files` 这类需要管理员权限的目录里。

## 首次配置

GameSync 使用你自己的 WebDAV 服务器保存游戏目录、同步索引、存档、封面和备份。Nextcloud、坚果云、群晖、NAS 或其他支持 WebDAV 的服务都可以使用。第一次同步前，请准备一个可读写的 WebDAV 账号，推荐使用应用专用密码。服务器还必须支持强 ETag、`If-Match` 与 `If-None-Match` 条件写入；应用会在验证连接时检测这些能力，避免多设备并发覆盖目录。

### 需要准备的内容

| 需要填写的字段 | 在 GameSync 中的用途 |
| --- | --- |
| 服务器地址 | WebDAV 服务入口，例如 Nextcloud 的用户 DAV 地址 |
| 用户名 | WebDAV 登录用户名 |
| 密码 | WebDAV 密码或应用专用密码 |
| 根目录 | GameSync 在服务器中使用的目录，默认 `GameSync` |

第一次添加的连接会成为主连接。你可以继续保存其他 WebDAV 连接，并通过“迁移 WebDAV”把目录、存档、备份和封面完整迁移到另一台服务器；迁移校验成功前不会停用原连接。

主连接不能直接删除或改成另一个同步空间。备用连接仍被游戏、封面、同步锚点或历史备份引用时也不能删除；请先完成迁移并清理对应引用。

### 可选 API Key

| API Key | 作用 |
| --- | --- |
| RAWG API Key | 搜索游戏资料、简介、评分、发行时间和标签 |
| SteamGridDB API Key | 搜索游戏竖版封面 |

这两个 API Key 不是同步存档必需的，只影响游戏资料和封面搜索。

## 添加游戏

在主界面点击“添加游戏”，通常只需要确认这些内容：

| 字段 | 怎么填 |
| --- | --- |
| 游戏名称 | 在 GameSync 中显示的名字 |
| 启动文件 | 游戏的 `.exe` 或启动入口 |
| 存档目录 | 真正需要同步的存档文件夹 |
| 封面 | 可以选本地图片，也可以用 RAWG / SteamGridDB 搜索 |
| 同步连接 | 此游戏使用哪个 WebDAV 连接 |
| 冲突策略 | 手动选择、本地优先或云端优先 |

保存后，可以先点一次“手动同步”，让云端生成第一份同步记录。之后再在另一台电脑上添加同一个游戏并同步，就能拉取云端存档。

## 日常使用

### 手动同步

进入游戏卡片或右键菜单，点击“立即同步”。GameSync 会扫描本地存档目录，和云端记录对比后自动上传或下载变化。

### 启动前同步

如果开启启动前同步，GameSync 会在启动游戏前先检查云端状态：

| 检查结果 | 会发生什么 |
| --- | --- |
| 只有本地变化 | 上传本地存档到云端 |
| 只有云端变化 | 下载云端存档到本地 |
| 本地和云端一致 | 直接启动游戏 |
| 两边都改过 | 提示冲突，等待你选择 |

### 直接从 Steam 启动

可以让 Steam 在启动游戏前等待 GameSync。Windows 端将空文件 `steam-auto-launch.enabled` 放在 `state.json` 旁并重启管理器即可启用。Linux 桌面版在「设置 → Steam 集成」中启用。桌面管理器每 10 秒检查一次最近使用的 Steam 账号，只在 Steam 完全退出后补写启动选项。首次修改前会在原文件旁保存 `localconfig.vdf.before-gamesync`。新加入的游戏需已开启同步、设置本机存档目录并能找到游戏程序。

电脑上从 Steam 启动已接入的游戏会按需唤醒 GameSync，管理器静默留在托盘。平板游戏模式会自动启动后台服务，在游戏模式右上角显示短暂的同步通知。云端不可达时可以选择用本地存档继续，发现冲突时先回到管理器处理。若要移除启动选项，请在管理器中关闭对应游戏的同步，退出 Steam 并等待检查完成。移动或卸载管理器前请先移除启动选项。

启动检查仍会读取云端目录版本和游戏清单。两个不同的游戏可以同时传输存档，同一游戏的写入按顺序执行。计时从原游戏命令启动后开始。若 Steam 明确移除游戏，管理器等待约 2 秒确认退出。仅有进程消失时仍等待约 10 秒，避免误判启动器切换。

退出后先打包本地备份。云端暂时不可用时，管理器会保存待同步记录，运行期间每 30 秒检查一次。备份压缩包按独立队列退避重试。启动前或恢复联网后会重新比较双方进度，发现冲突时停止自动处理。

### 备份存档

打开游戏详情里的“存档备份”，可以创建新备份、查看已有备份，或恢复到某个备份版本。恢复前会覆盖当前本地存档，请确认当前进度是否还需要保留。

### 更新程序

进入“设置 -> 软件更新”，点击“检查更新”。如果有新版本，下载后点击“更新并重启”即可。

## 数据安全

GameSync 会尽量避免把敏感内容暴露到不该出现的位置：

- 本地 `state.json` 中的 WebDAV 密码、RAWG Key、SteamGridDB Key 会使用 Windows 数据保护机制保存。
- 为了支持完整恢复，手动导出的配置备份会包含连接凭据；请把它当作敏感文件妥善保管，不要上传到公开位置。
- 云端目录不会保存明文 WebDAV 密码、本地安装路径或本地封面缓存路径。
- 存档备份恢复前会校验文件哈希，并阻止压缩包内路径逃逸。
- 同步下载失败时，会尝试回滚本地已替换或已删除的文件。

仍然建议你妥善保管 WebDAV 应用密码、恢复密码和配置备份文件。

## 常见问题

### 支持哪些云端存储？

GameSync 只使用 WebDAV。目录索引、存档对象、历史备份和封面都会写入你配置的 WebDAV 根目录。

### 可以只在本机使用吗？

可以。你可以先把它当作游戏库使用；云端同步、跨设备恢复和自动同步需要一个配置完整且可读写的 WebDAV 连接。

### 为什么提示同步冲突？

通常是因为两台设备都在上一次成功同步之后改过同一个游戏的存档。此时请选择你想保留的一侧：本地代表当前电脑，云端代表远端记录。

### 为什么检查更新显示“未配置更新源”？

这通常说明你运行的不是完整正式发布包，或只单独复制了主程序文件。请从 GitHub Releases 下载完整压缩包，并保留解压后的目录结构。

### RAWG 或 SteamGridDB 搜索失败怎么办？

先确认你在“设置 -> 同步偏好”中填写了对应 API Key。存档同步不依赖这两个服务，即使不填写也可以正常同步和备份。

### 我应该同步哪个目录？

请选择游戏真正写入存档的文件夹，不要选择游戏安装目录。第一次同步前建议先打开目录确认里面确实是存档文件。

---

<p align="center">
  <sub>Made for calmer game saves, cleaner libraries, and fewer lost evenings.</sub>
</p>
