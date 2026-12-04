# AHA2 第一版部署

- 部署日期：2026-09-01
- 监听地址：`0.0.0.0:8766`
- Managed Process：`aha2-v1`
- 版本：`0.1.0`
- 当前 Windows 运行产物：`dist/aha2-windows-amd64-v0.1.0-r3.exe`

## 访问

本机：

```text
http://127.0.0.1:8766
```

局域网：

```text
http://<Windows 主机 IP>:8766
```

公网部署必须在 AHA2 前增加 HTTPS 反向代理，不应直接公开明文 HTTP。

## Windows 用户级安装

Windows 只提供一个安装器：`AHA2-Setup-User-x64.exe`。它是用户级安装，安装和升级都不请求
UAC，程序安装到当前用户的 `%LOCALAPPDATA%\Programs\AHA2`，默认数据目录为：

```text
%LOCALAPPDATA%\AHA2
```

数据目录必须位于本机磁盘；SQLite 数据目录不支持映射盘或 UNC 网络共享。安装器不需要管理员权限，
程序目录、数据目录和登录任务都属于当前登录用户，AHA2 进程始终以该用户的最低权限运行。

安装向导还允许选择 HTTP 端口和访问范围：

- 仅本机：监听 `127.0.0.1`，默认。
- 局域网：可监听 `0.0.0.0` 或指定网卡 IPv4。

用户级安装不创建 Windows 防火墙规则，也不创建 Windows 服务；需要局域网访问时请按自己的网络
策略放行端口。安装包在程序目录同时安装 `aha2.exe` 和 GUI 子系统的 `aha2-tray.exe`。安装程序通过
原始登录用户进程注册唯一的 `AHA2 User` Windows 登录计划任务；任务使用交互式、最低权限的用户
令牌，在安装完成后以及该用户每次登录时直接启动：

```text
aha2-tray.exe --server "<LOCALAPPDATA>\Programs\AHA2\aha2.exe" --listen "<IP>:<端口>" --data-dir "<数据目录>"
```

`aha2-tray.exe` 自身使用 Windows GUI 子系统，不创建控制台窗口；它负责启动、监控和停止
`aha2.exe serve`。计划任务 action 直接指向 tray，不长期依赖 PowerShell、Windows Script Host
或 VBS launcher。PowerShell 仅在安装期间用于注册任务。

tray 会把 `aha2.exe serve` 的 stdout/stderr 持久化到 `<数据目录>\logs\aha2-server.log`，
并在其中记录每次启动的命令行、PID、退出码或启动错误；单个文件上限 10 MB，超出后把当前文件
轮转为 `aha2-server.log.1`（最多保留两份）。Go panic、runtime fatal error 和崩溃退出信息因此
不会随隐藏窗口消失。日志只包含进程输出和启动参数，凭据校验拒绝带用户信息、query 或 fragment
的 Agent API URL，因此不会写入请求体或密码。

仅使用本机 Workspace 时，Agent API 地址可留空，AHA2 会使用 loopback 地址。SSH 远程
Workspace 默认通过既有 SSH 连接建立反向隧道，不需要在安装器中填写地址。只有 AHA2 位于
无法建立隧道的反向代理之后时，才需要提供 HTTPS 基址：

```text
--agent-api-url https://<AHA2-host>
```

非 loopback 明文 HTTP 地址无法配置，也不再提供 `--allow-insecure-agent-api`。这不会启用
`--allow-cross-origin`；浏览器 Origin 校验仍保持开启。
该启动参数是 Agent API 地址的初始默认值；安装后可在“高级设置 → 其他设置”中修改排障用的
手动覆盖，普通 Workspace 会显示自动选择结果。特殊 NAT、跳板机、HTTPS 反向代理环境仍可
用该隐藏覆盖排除故障。

升级安装只替换程序文件。如果检测到已有的 `AHA2 User` 登录任务，安装器会先停止它，安装完成后
重新启用，但不会用 `Register-ScheduledTask -Force` 重写旧任务的程序路径和参数。也就是说，
在已有安装上重跑安装器时，向导里选的数据目录、监听地址、端口和安装路径都不会进入旧任务；
如果把端口改成了别的值，安装器会按新端口做健康检查，30 秒后超时并回滚。要修改监听地址、
端口、数据目录或安装路径，必须先删除 `AHA2 User` 登录任务（或先卸载再安装），然后重新运行
安装器。若安装在切换完成前失败，安装器只尝试恢复升级前的用户任务/tray。卸载会先停止
`aha2-tray.exe` 与 `aha2.exe` 及其子进程，再删除登录任务和开始菜单快捷方式，但保留所选数据
目录，避免误删数据库、Secret Store 和 Setup Token；确认不再需要时应由当前用户另行备份并删除。

登录用户模式不使用 Windows Service Control Manager。GUI tray 保持 AHA2 控制面进程不可见，
计划任务在 tray 异常退出后以 1 分钟间隔最多重试 3 次；仍未恢复时，可从开始菜单选择
“启动 AHA2”，或在该用户下次登录时自动启动。用户注销后 AHA2 会随该登录会话结束，不提供
未登录状态下的后台服务。

完成页可以选择打开 `http://127.0.0.1:8766`。Release 中的统一 `SHA256SUMS`
可用于校验下载完整性。

### 从旧版机器级安装迁移

旧版本曾同时发布一个机器级安装器：需要 UAC、装到 `Program Files`、默认数据目录在
`ProgramData`、可创建防火墙规则并清理旧服务。该机器级安装器已从构建、Release 资产和部署
zip 中移除，仓库也不再提供对应的服务和防火墙处理。如果机器上装过旧机器级版本，按下面的
顺序迁移：

1. 先卸载旧机器级安装（需要管理员权限）。旧卸载器会停止 AHA2、删除唯一的 `AHA2 User`
   登录任务，删除它创建的防火墙规则，并停止、禁用和尽力删除遗留的 `AHA2` 服务。不要在
   这一步之前运行用户级安装器。
2. 再运行 `AHA2-Setup-User-x64.exe`。在向导的数据目录页手动选回旧的 `ProgramData` 数据
   目录（当前用户需要对该目录有写权限）；不选的话会默认落到 `%LOCALAPPDATA%\AHA2`，
   看起来像数据丢了。
3. 安装完成后确认 `AHA2 User` 登录任务指向用户级程序
   （默认 `%LOCALAPPDATA%\Programs\AHA2\aha2-tray.exe`），并且新实例已健康启动。登录页
   应能读到旧数据目录里的 `setup-token`。
4. 手工检查并删除残留的旧程序目录、旧的 `AHA2` Windows 服务和旧的防火墙规则（旧卸载器
   通常会清理，但仍值得确认）。

不要在旧机器级安装还在时先装用户级：用户级安装器会把已存在的旧登录任务当作需要保留的
任务，重新启用后直接使用，新安装看起来成功，实际运行的仍是 `Program Files` 里的旧程序。

### 职责边界

仓库只负责编译出包。远端的构建机把应用代码、Web 资源和飞书插件编译成 Windows 包，产物里
只有可执行文件和清单，不带任何部署逻辑。预检、停止 AHA2、备份运行数据和旧二进制、替换、
回滚、health 检查以及备份保留，全部由目标机器上的本机安装器负责。仓库里的构建脚本不读取
安装目录、不碰运行数据、也不重启任何进程。

旧版本随仓库下发的 operator 部署脚本已移除，不再作为受支持的入口，也不随 tar 包分发；
替代方案是“构建机出包 + 本机安装器部署”。这样部署步骤不再受 Windows PowerShell 编码和
执行策略影响，仓库和安装器的职责也不再混在一起。

### 构建 Windows 包

在构建机上执行：

```bash
./local_build.sh --version 0.5.23
# 等价于
bash scripts/build-windows-package.sh --version 0.5.23 --output-dir dist
```

`local_build.sh` 只是 `scripts/build-windows-package.sh` 的薄包装；两者都只构建，没有部署模式。
`--version` 缺省时依次取 `VERSION` 环境变量、最近的 git tag、`0.0.0`；也可用 `--output-dir`
把包写到仓库外的干净目录，用 `--commit` 覆盖清单里的 commit。构建在源树的临时副本里进行，
Web 构建和嵌入资源都写在副本中，仓库里只写 `--output-dir`；没有 `.git` 的源码快照也能用
`--commit` 构建。

构建产物（即官方 PackageDir 中的 `dist/` 目录）：

```text
<output-dir>/aha2-windows-amd64.exe
<output-dir>/aha2-tray-windows-amd64.exe
<output-dir>/plugins/feishu/windows-amd64/aha2-channel-feishu.exe
<output-dir>/plugins/feishu/windows-amd64/plugin.json
<output-dir>/browser-host/            # host 源码 + Playwright 1.49.0
<output-dir>/node/node.exe            # 固定版本 Node.js 运行时
<output-dir>/node/LICENSE
<output-dir>/release-manifest.json
```

`release-manifest.json` 由构建步骤生成，记录 `version`、`commit`、`built_at`、生成方式
（脚本、命令行、Web/Go/Node 版本）以及每个产物文件的相对路径、大小和 SHA256。它只是产物
清单，不含部署步骤，也不包含自身。构建脚本写清单前会检查三个 PE 文件的 `MZ` 头、飞书
清单里的打包占位符已被真实哈希替换，以及四个输入文件都存在；写完后还会校验清单的身份
（版本、commit、Web 版本）、路径安全、必需文件范围、`browser-host/` 全量覆盖以及
`node/node.exe`、`node/LICENSE` 两个精确文件；缺一项或出现安装器不会复制的文件就直接
失败，不会产出不完整的包。

安装器构建使用同一份清单：`scripts/build-windows-installer.ps1` 读取
`-InputManifest`（默认 `dist\release-manifest.json`），调用
`scripts/verify-windows-package.mjs` 做双向校验：清单里的每一项都必须有安装输入，
安装器会复制的每一个文件（包括递归的 `browser-host/` 以及 `node/node.exe`、
`node/LICENSE`）也必须在清单里；
随后逐文件比对大小和 SHA256。清单身份不止检查格式：版本、commit 和
`generator.web_version` 必须互相一致，Web 版本里的 12 位哈希必须等于 commit 前缀，
构建日期必须是真实日期。期望 commit 来自安装器所在 git 检出（`git rev-parse HEAD`）
或调用方传入的 `-ExpectedCommit`（Release 作业传 `$GITHUB_SHA`），绝不使用清单自身
的 commit 自证；因此构建需要 Node.js，且清单被篡改或安装输入被增删时构建会直接失败。
安装器把清单原样安装到 `{app}\release-manifest.json`，因此目标机部署脚本校验的清单
与实际安装的字节完全一致。清单枚举的包内路径是固定的：

- `aha2-windows-amd64.exe` → `{app}\aha2.exe`
- `aha2-tray-windows-amd64.exe` → `{app}\aha2-tray.exe`
- `plugins/feishu/windows-amd64/*` → `<数据目录>\plugins\channels\feishu\*`
- `browser-host/*` → `{app}\browser-host\*`（相对路径不变）
- `node/node.exe`、`node/LICENSE` → `{app}\node\node.exe`、`{app}\node\LICENSE`

### Release 的可部署 Windows 包布局

Release 的 Windows 作业直接调用 `scripts/build-windows-package.sh` 生成 `dist/package`
（包内 `dist/`），再用其中的清单和文件构建用户级安装器，最后由
`scripts/assemble-windows-package.py` 把官方 PackageDir 布局打成
`AHA2-Windows-Package-x64.zip`。该组包脚本只写文件条目，不写目录元数据，避免归档里
出现无部署价值、却需要额外路径校验的目录条目；Release 与 Linux 测试执行同一脚本。
写入前，包目录、安装器目录、Setup 和 `dist/` 下每个条目都先做 `lstat` 检查：
符号链接、Windows junction/reparse point 和其他非常规文件一律报错退出，既不跟随
链接目标，也不静默跳过目录链接。目录遍历同样不吞错：`os.walk` 扫到无法读取的
子目录（权限不足、`scandir` 失败等）会带着路径和系统原因报错，组包以非 0 退出，
不会打出缺文件的包。

```text
AHA2-Windows-Package-x64.zip
  dist/
    aha2-windows-amd64.exe
    aha2-tray-windows-amd64.exe
    plugins/feishu/windows-amd64/
    browser-host/
    node/
    release-manifest.json
  installer/
    AHA2-Setup-User-x64.exe
```

部署侧以解压后的目录作为 `PackageDir`，需要
`<PackageDir>\installer\AHA2-Setup-User-x64.exe` 和
`<PackageDir>\dist\release-manifest.json`；用户级安装器
`AHA2-Setup-User-x64.exe` 也作为单个资产单独发布，Linux/macOS 资产不变。
发布作业用 `scripts/verify-windows-package-archive.py` 检查 zip：用户级安装器与
`dist/release-manifest.json` 必须存在；清单不能为空，必须包含完整的必需文件范围
（`scripts/windows-package-scope.json`），commit 与 Web 版本必须和当前 Release 期望值
一致；`dist/` 下的文件集合必须与清单双向一致，并逐个比对 zip 内的 SHA256。缺少
`browser-host/` 或 `node/` 必需文件、清单为空、混入未列出文件、成员路径逃逸或
重复、目录或符号链接成员、Windows 保留名或非法字符（如 `CON.txt`、`NUL`、`a|b`、
`a?b`）、哈希不符，都会让发布失败。

Agent API stdio helper 不再需要单独构建或安装：它是一个只用 Node 标准库的单文件脚本，通过
`go:embed` 打在 `aha2.exe` 里，运行时才上传到工作区 `.aha2-context/share/agent-proxy/`。因此
构建链路不产出 `dist/agent-proxy`，安装包也不带按平台的 helper；Windows 上的 AHA2 服务 Linux
工作区时，只要工作区有可用的 node（backend 本身是 node 脚本时由 shebang 保证）。旧版本安装到
`{app}\agent-proxy` 的预编译 helper 会在升级安装时删除。

### PowerShell 脚本编码

会被 Windows PowerShell 5.1 执行的仓库内脚本（`scripts/*.ps1` 与 `installer/windows/*.ps1`）必须保存为
**UTF-8 with BOM**（文件头 `EF BB BF`）。5.1 会把无 BOM 的文件按系统 ANSI 代码页解析；中文字符串
会变成乱码，并可能在第一条语句执行前就抛 ParserError。打包和下载链路（包括 `tar`）必须原样保留
BOM，不得重新编码或裁剪文件头。`scripts/test-windows-installer.ps1` 会检查每个脚本的 BOM 并用
PowerShell Parser 解析；`scripts/ps1_encoding_test.go` 在非 Windows CI 上检查 BOM 和 tar 往返。

### 部署归属与失败处理

部署不再是仓库的一部分。目标机器上的本机安装器按顺序负责：

- 预检：安装目录可写，以及数据目录和安装目录所在卷的可用空间。目标机只运行预构建产物，
  不需要 Go、Node 等构建工具链。
- 停服：停止 `aha2-tray.exe`、`aha2.exe`、飞书插件及其后端子进程，确认退出后再替换文件。
- 备份：备份运行数据（`aha2.db` 与 `aha2.db-wal`；`aha2.db-shm` 是易失缓存，不备份）、
  Secret Store、Setup Token、旧二进制和原登录任务，并在备份后校验大小与 SHA256。
- 替换与回滚：原子替换二进制和数据库；失败时恢复备份，无法验证时保持服务停止并输出人工恢复步骤。
- health 与备份保留：启动后检查 `/healthz`，再按保留策略清理旧备份。

部署过程中的阶段、结果 JSON、日志和人工恢复步骤都由本机安装器生成和保存，不在本仓库内。
旧版本的部署结果 JSON 只作为历史记录，不再由本仓库产出。

## macOS 用户级安装

macOS 只提供用户级归档包（按架构区分，不需要 `sudo` 或管理员权限）：

```text
AHA2-macos-amd64.tar.gz
AHA2-macos-arm64.tar.gz
```

解压后执行安装脚本：

```bash
tar -xzf AHA2-macos-arm64.tar.gz
cd AHA2-macos-arm64
./install.sh
```

默认安装位置：

- 可执行文件：`~/.local/bin/aha2`（可通过 `XDG_BIN_HOME` 或 `--bin-dir` 调整）
- 持久数据目录：`~/Library/Application Support/AHA2`（可通过 `AHA2_DATA_DIR` 或 `--data-dir` 调整）
- 内置飞书渠道插件：`~/Library/Application Support/AHA2/plugins/channels/feishu/`（含 `aha2-channel-feishu` 权限 `0755` 与 `plugin.json` 权限 `0644`）
- LaunchAgent：`~/Library/LaunchAgents/com.aha2.controlplane.plist`

LaunchAgent 默认执行：

```text
~/.local/bin/aha2 serve --listen 127.0.0.1:8766 --data-dir "$HOME/Library/Application Support/AHA2"
```

服务启用 `RunAtLoad` 和 `KeepAlive`。安装脚本会先对 `gui/$UID` domain 执行 `launchctl bootout`（如已有旧任务），再写入文件并执行 `launchctl bootstrap gui/$UID` 与 `kickstart`。升级直接重新运行新版 `./install.sh`，不会删除已有数据目录。

用户级卸载（同样不需要 `sudo`，保留持久数据）：

```bash
"$HOME/Library/Application Support/AHA2/uninstall.sh"
```

卸载脚本会 `bootout` LaunchAgent，删除 `~/.local/bin/aha2`、plist 与飞书插件文件，并保留 `~/Library/Application Support/AHA2` 中的数据库、凭据与日志。

静态校验与归档构建：

```bash
bash scripts/test-macos-user-package.sh
bash scripts/build-feishu-plugin.sh darwin/amd64
bash scripts/build-feishu-plugin.sh darwin/arm64
bash scripts/build-macos-user-package.sh --version v0.1.0 \
  --input-exe ./dist/aha2-darwin-amd64 \
  --feishu-plugin ./dist/plugins/feishu/darwin-amd64/aha2-channel-feishu \
  --feishu-manifest ./dist/plugins/feishu/darwin-amd64/plugin.json \
  --arch amd64 --output-dir ./dist
bash scripts/build-macos-user-package.sh --version v0.1.0 \
  --input-exe ./dist/aha2-darwin-arm64 \
  --feishu-plugin ./dist/plugins/feishu/darwin-arm64/aha2-channel-feishu \
  --feishu-manifest ./dist/plugins/feishu/darwin-arm64/plugin.json \
  --arch arm64 --output-dir ./dist
```

首次安装后直接读取 Owner Setup Token（无需 `sudo`）：

```bash
cat "$HOME/Library/Application Support/AHA2/setup-token"
```

### 从旧版 `.pkg` 系统级安装迁移

若机器上已安装旧版 `AHA2-macos-*.pkg`（系统级 LaunchDaemon + `/Library/Application Support/AHA2`），先停服卸载旧系统包以释放 `127.0.0.1:8766`，再迁移数据并安装新版用户级包：

```bash
# 1. 停止并卸载旧系统级安装（不会删除 /Library/Application Support/AHA2）
sudo /usr/local/share/aha2/uninstall.sh

# 2. 复制旧数据到用户级数据目录并修改归属
mkdir -p "$HOME/Library/Application Support"
sudo cp -a "/Library/Application Support/AHA2" "$HOME/Library/Application Support/AHA2"
sudo chown -R "$(id -un):$(id -gn)" "$HOME/Library/Application Support/AHA2"
chmod 0700 "$HOME/Library/Application Support/AHA2"

# 3. 运行新版用户级安装脚本（更新插件并注册用户级 LaunchAgent）
./install.sh
```

确认新实例正常运行且数据完整后，再按需备份或删除旧 `/Library/Application Support/AHA2`。

## Linux 用户级安装

Linux 只提供用户级归档包（不需要 `sudo` 或系统级 deb/rpm）：

```text
AHA2-linux-amd64.tar.gz
AHA2-linux-arm64.tar.gz
```

解压后执行安装脚本：

```bash
tar -xzf AHA2-linux-amd64.tar.gz
cd AHA2-linux-amd64
./install.sh
```

默认安装位置（尊重 XDG 环境变量，也可通过 `--bin-dir`、`--data-dir`、`--config-dir` 覆盖）：

- 可执行文件：`${XDG_BIN_HOME:-$HOME/.local/bin}/aha2`
- 持久数据目录：`${XDG_DATA_HOME:-$HOME/.local/share}/aha2`（服务通过 `AHA2_DATA_DIR` 传入，`aha2` 原生支持 `--data-dir` 与 `AHA2_DATA_DIR`）
- 内置飞书渠道插件：`<data>/plugins/channels/feishu/`（含 `aha2-channel-feishu` 权限 `0755` 与 `plugin.json` 权限 `0644`）
- 用户配置：`${XDG_CONFIG_HOME:-$HOME/.config}/aha2/aha2.env`（默认 `AHA2_LISTEN=127.0.0.1:8766`，升级时保留已有配置）
- systemd 用户单元：`${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/aha2.service`

安装脚本在 systemd `--user` 可用时自动执行 `systemctl --user daemon-reload` 和 `systemctl --user enable --now aha2.service`；在无 systemd 用户总线的容器或无头会话里，会完成文件与单元写入并给出手动启动命令。如需注销后保持后台运行，可按需启用 `loginctl enable-linger "$USER"`。

常用检查、升级与卸载：

```bash
systemctl --user status aha2.service
curl http://127.0.0.1:8766/healthz
cat "${XDG_DATA_HOME:-$HOME/.local/share}/aha2/setup-token"

# 升级：解压新版归档直接重跑 ./install.sh，不会删除数据目录或覆盖 aha2.env
# 卸载（保留数据与配置）：
"${XDG_DATA_HOME:-$HOME/.local/share}/aha2/uninstall.sh"
```

### 从旧版 deb/rpm 系统级安装迁移

若机器上已安装旧版 `aha2` deb/rpm（系统服务 + `/var/lib/aha2`），先停服卸载旧系统包以释放 `127.0.0.1:8766`，再迁移数据到用户目录并运行新版 `./install.sh`：

```bash
# 1. 停止并禁用旧系统服务
sudo systemctl disable --now aha2.service

# 2. 卸载旧系统包（不会删除 /var/lib/aha2）
# Debian/Ubuntu：
sudo apt remove aha2
# Fedora/RHEL：
# sudo dnf remove aha2

# 3. 复制旧数据到用户级数据目录并修改归属
mkdir -p "${XDG_DATA_HOME:-$HOME/.local/share}"
sudo cp -a /var/lib/aha2 "${XDG_DATA_HOME:-$HOME/.local/share}/aha2"
sudo chown -R "$(id -un):$(id -gn)" "${XDG_DATA_HOME:-$HOME/.local/share}/aha2"
chmod 0700 "${XDG_DATA_HOME:-$HOME/.local/share}/aha2"

# 4. 运行新版用户级安装脚本（更新插件并注册 systemd --user 服务）
./install.sh
```

确认新服务健康且数据完整后，再按需备份或删除旧 `/var/lib/aha2` 与 `/etc/aha2`。

构建与校验 Linux 用户级归档：

```bash
bash scripts/test-linux-user-package.sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o dist/aha2-linux-amd64 ./cmd/aha
bash scripts/build-feishu-plugin.sh linux/amd64
bash scripts/build-linux-user-package.sh --version v0.1.0 --arch amd64 \
  --input-exe ./dist/aha2-linux-amd64 \
  --feishu-plugin ./dist/plugins/feishu/linux-amd64/aha2-channel-feishu \
  --feishu-manifest ./dist/plugins/feishu/linux-amd64/plugin.json \
  --output-dir ./dist
```

## 首次 Owner 初始化

首次启动会在所选数据目录生成 `setup-token`，用于首次创建 Owner，并在忘记密码时验证本机所有权。它是数据文件，不是程序安装目录中的文件。Windows 用户级安装默认位于：

```text
%LOCALAPPDATA%\AHA2\setup-token
```

打开登录页，选择初始化 Owner，输入：

- Setup Token
- Owner 用户名
- 至少 10 位密码

Owner 创建后公开注册自动关闭；Setup Token 只保留用于登录页的本机密码恢复。该文件等同于恢复凭据，应继续限制为当前 Windows 用户可读。

如果安装时自定义了数据目录，应以 `AHA2 User` 计划任务参数中的实际 `--data-dir` 为准。密码恢复失败时，不要使用程序安装目录中遗留的同名文件；文件被替换或恢复后，还需重启 AHA2 才会重新加载其内容。

## 数据目录

```text
%LOCALAPPDATA%\AHA2
```

默认目录属于当前 Windows 用户，写权限只需要授予该用户；不需要管理员权限，也不需要额外的 ACL 设置。

包含：

- `aha2.db`
- `secrets.json`
- `secrets.json.key`（首次保存或迁移 Codex 凭据时生成。备份或迁移数据目录时需同时保留这个文件和 `secrets.json`。）
- `setup-token`

Secret 值不会通过 API、Web、Event 或日志返回。

启动时，AHA2 会尝试加密旧版保存的明文 Codex 凭据。解不开的凭据会在模型页显示为未配置，原密文会保留。恢复原密钥后，重启即可重新读取完整的密文。

模型页的 Codex 账号导入会先做有界可用性验证。匹配到已有账号时，先检查该账号的本地凭据：本地 usage 可用就不覆盖，返回“已有账号凭据仍可用，未覆盖”；本地失效时才允许用导入凭据覆盖，且必须通过一次成功的 refresh 证明。需要强制更新已有账号时，先删除该账号或重新登录。本地已坏时接受导入会消耗导入文件里的 `refresh_token`，把会话迁到 AHA。Codex 的 `refresh_token` 是单次会话快照，导出后一旦来源端再次刷新就会失效，因此导入结果中部分条目失败（例如 `invalid_refresh_token`）属于正常结果，不代表 AHA 故障。

## Reverse proxy and embedded WebView compatibility

Origin host validation is enabled by default. Reverse proxies should preserve the browser-facing
host as the upstream `Host`; in multi-level proxy deployments, the trusted inner proxy may take the
first `X-Forwarded-Host` value supplied by the outer proxy and overwrite upstream `Host` with it.
WebSocket deployments must also forward `Upgrade` and `Connection`.

高级设置中的“校验浏览器请求 Origin”默认开启。可信反向代理确实无法保留外部 Host 时，可先从
本机地址登录，在高级设置中关闭校验；设置会持久化并立即作用于登录、注册、密码恢复、认证写入
和硬件 WebSocket。关闭校验不会关闭 Session 认证或 CSRF Token 校验，但仍应优先修复反向代理的
`Host` / `X-Forwarded-Host` 转发。

`--allow-cross-origin`（或 `AHA2_ALLOW_CROSS_ORIGIN=1`）仍可在启动时强制关闭 Origin 校验，主要用于
受控诊断。启用该启动参数时，高级设置会显示锁定状态；如需重新启用校验，必须移除参数并重启。

## Managed Process

状态：

```powershell
python C:\Users\toope\AppData\Local\AHA\aha managed-process status aha2-v1
```

停止：

```powershell
python C:\Users\toope\AppData\Local\AHA\aha managed-process stop aha2-v1
```

AHA2 的自更新不由仓库脚本负责：构建机只产出 Windows 包和 `release-manifest.json`，目标机器上的
本机安装器负责停止、备份、替换、回滚和 health 检查。仓库不再提供随包下发的部署入口，也不托管
重启自身的 Worker。AHA2 自身的 Agent API 只适合托管普通 Task 进程，不能用于安全地重启 AHA2 自身。

远程 Workspace 的 Agent API 地址由 AHA 自动选择（SSH 优先走反向隧道），通常无需配置。
仅有反向代理等无法自动推断的场景需要给出 HTTPS 基址：

```text
--agent-api-url https://<AHA2-host>
```

非 loopback 的 `http://` URL 不再支持，`--allow-insecure-agent-api` 已移除；旧服务定义中
残留的该参数会被忽略，不会阻止启动。

## 构建产物

Release 只包含标准安装包，不发布裸二进制。`aha2-sync` 是单独部署在 Linux
服务器上的同步中心，不需要安装到每台客户端：

```text
AHA2-Setup-User-x64.exe
AHA2-Windows-Package-x64.zip
AHA2-linux-amd64.tar.gz
AHA2-linux-arm64.tar.gz
AHA2-macos-amd64.tar.gz
AHA2-macos-arm64.tar.gz
aha2-sync_<version>_amd64.deb
aha2-sync_<version>_arm64.deb
aha2-sync-<version>-1.x86_64.rpm
aha2-sync-<version>-1.aarch64.rpm
SHA256SUMS
```

打包过程仍会生成临时目标平台二进制，但只作为安装包输入，不上传到 Release。

构建机交付给本机安装器的是 Windows 包，由 `scripts/build-windows-package.sh` 生成，包含
`aha2-windows-amd64.exe`、`aha2-tray-windows-amd64.exe`、飞书插件目录、`browser-host/`、
`node/` 和 `release-manifest.json`。Release 把它们和用户级安装器一起打成
`AHA2-Windows-Package-x64.zip`，形成部署脚本直接消费的 PackageDir 布局。包的构建和清单
格式见“Windows 用户级安装”。

本地仅校验安装器定义、不生成二进制：

```powershell
.\scripts\build-windows-installer.ps1 -ValidateOnly
```

仓库的全平台本地交叉构建会同时生成 Windows server 与 GUI tray；tray 使用
`-H windowsgui`，因此从登录任务启动时不会附加控制台窗口：

```bash
bash scripts/build-all.sh
```

该脚本不再产出预编译的 Agent API stdio helper：helper 是内嵌在 `aha2.exe` 里的 Node 脚本，
安装包不含 `agent-proxy/` 目录。

已有完整 Windows 包（含 `release-manifest.json`、`browser-host/`、`node/` 和飞书插件）
且安装了 Inno Setup 6 时，可构建安装包：

```powershell
.\scripts\build-windows-installer.ps1 `
  -InputExe .\dist\package\aha2-windows-amd64.exe `
  -InputTrayExe .\dist\package\aha2-tray-windows-amd64.exe `
  -InputBrowserHost .\dist\package\browser-host `
  -InputNodeExe .\dist\package\node\node.exe `
  -InputNodeLicense .\dist\package\node\LICENSE `
  -InputFeishuPlugin .\dist\package\plugins\feishu\windows-amd64\aha2-channel-feishu.exe `
  -InputFeishuManifest .\dist\package\plugins\feishu\windows-amd64\plugin.json `
  -InputManifest .\dist\package\release-manifest.json `
  -OutputDir .\dist\installer `
  -Version 0.1.0
```

`-InputManifest` 缺省为 `dist\release-manifest.json`。构建会从 git 检出读取期望
commit；源码快照没有 `.git` 时必须显式传 `-ExpectedCommit`。若清单缺失、版本/commit/
Web 版本不一致、安装输入与清单不是一一对应、或任一文件的 SHA256 不符，构建会直接失败，
不会生成安装器。该步骤需要 Node.js 执行 `scripts/verify-windows-package.mjs`。

## 当前边界

- 第一版支持单 Owner。
- Backend 优先支持 Codex，同时保留 Stub 自测 Backend。
- Remote Workspace 通过 SSH 连接目标主机，首次检测会展示并要求确认主机指纹；支持 WSL/Unix 的 `sh` 与 Windows OpenSSH 的 PowerShell 执行环境。
- 当前 WSL 首次 Host Key 使用 `accept-new`，后续严格校验已保存指纹。
- 自动合并、自动推送、多 Agent 和公网 TLS 终止不在第一版范围。
