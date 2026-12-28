# AHA2

中文 | [English](README.en.md)

AHA2 是一个以本地项目为边界、以任务为执行核心的个人 AI 工作流系统。它作为控制面，负责项目、任务、权限、审批与知识的编排。具体的编码与推理交给 Codex、Claude、DeepSeek Harness 等 Agent harness，在本机、WSL 或 SSH 远端工作区中隔离执行。

任务不只是提示词。每个任务都可以按需挂载可调用的资源：内置浏览器、共享桌面、邮件发送，以及串口、TCP/Telnet、SSH、ADB 等硬件终端。物理设备和软件系统以工具的形式交给 harness，让 Agent 能真正完成联调、验证和操作，而不只是生成文本。

这些资源在 Web 端以同一份任务上下文呈现。owner 可以一边查看任务进展，一边接管浏览器或共享桌面、处理审批、补充输入；邮件和硬件设备也在同一处查看与管理。配置好访问方式后，可以从任何能打开 AHA2 Web 的地方远程介入，不必坐在执行任务的机器前。也可以通过飞书等渠道，在私聊里查询、确认和接管任务。

AHA2 还内置一只常驻的宠物，它是 owner 的长期搭档。它在服务端持续运行，替 owner 盯任务进展、创建和跟进任务、发起独立代码评审、整理知识与配置，并在 owner 授予的权限内使用浏览器、硬件和邮件等资源。涉及权限变更和敏感操作时，它会先向 owner 申请审批。它还有自己的工作日志和逐步成长的性格，不只是一个命令入口。

AHA2 通过知识闭环，把每次任务中经过验证的经验带回后续任务。知识以带来源和证据的 Markdown 文件保存，持续沉淀为项目的长期资产。

```text
Project → Workspace → Task → Turn → Task Memory → Knowledge → Next Turn / Task
```

## 安装

官方安装包仅在[本仓库的 GitHub Releases](https://github.com/ChinaKai/AHA2/releases) 发布。请从该页面下载对应安装包，并使用同一 Release 中的 `SHA256SUMS` 校验文件。

### Windows

运行 `AHA2-Setup-User-x64.exe`。这是唯一的 Windows 安装器，用户级安装，不会请求 UAC：
程序装到当前用户的 `%LOCALAPPDATA%\Programs\AHA2`，数据目录默认 `%LOCALAPPDATA%\AHA2`，
默认只监听 `127.0.0.1:8766`。安装包同时安装 `aha2.exe` 控制面与 GUI 子系统的 `aha2-tray.exe`。
安装向导可选择数据目录、监听 IP 和端口，但不再创建防火墙规则——需要局域网访问时请按自己的网络策略放行。
唯一的 `AHA2 User` 登录计划任务会以原登录用户的最低权限直接启动托盘程序，由托盘管理控制面进程，
从而继承该用户的 Git、Codex、Claude、WSL 与 SSH 环境。安装器不创建 Windows 服务，也不处理旧版
LocalSystem 服务。

旧版本曾提供机器级安装包 `AHA2-Setup-x64.exe`（安装到 `Program Files\AHA2`、需要 UAC、
可能创建防火墙规则和服务）。它已不再构建或发布；如果机器上装过，先用管理员权限卸载旧机器级
安装（旧卸载器会停止 AHA2 并删除 `AHA2 User` 登录任务），再运行用户级安装器，并在向导里
手动选回旧数据目录，否则默认会落到 `%LOCALAPPDATA%\AHA2`。安装后确认登录任务指向用户级
程序且新实例健康。不要在旧机器级安装还在时先装用户级：用户级安装器会保留已存在的旧登录
任务，看起来安装成功，实际运行的仍是旧程序。

托盘会把 `aha2.exe serve` 的 stdout/stderr 写入 `<数据目录>\logs\aha2-server.log`，并记录启动命令行、PID、退出码或启动错误；文件上限 10 MB，超出后轮转为 `aha2-server.log.1`（最多保留两份）。排查启动失败或崩溃时优先查看该文件。

在构建机上产出 Windows 包（两个 exe、飞书插件目录、`browser-host/`、固定版本的
`node/node.exe` 与 `node/LICENSE`，以及 `release-manifest.json`）：

```bash
./local_build.sh --version 0.5.23
# 等价于
bash scripts/build-windows-package.sh --version 0.5.23 --output-dir dist
```

仓库只负责构建，不停服务、不替换文件、也不回滚；安装和升级由目标机器上的本机安装器负责。
`release-manifest.json` 记录版本、commit、构建时间、生成方式和每个产物的 SHA256；安装器会把
它原样安装到程序目录，部署脚本据此逐文件校验安装结果。安装器构建会把清单与它将
复制的输入做双向比对，并核对版本、commit 和 Web 版本互相一致；不一致时不生成安装器。
Release 另提供 `AHA2-Windows-Package-x64.zip`，内含官方 PackageDir 布局（`dist/` 包与
`installer/AHA2-Setup-User-x64.exe`）。Windows 只有这一个安装器名。

### Linux（用户级安装）

下载对应架构的 `AHA2-linux-amd64.tar.gz` 或 `AHA2-linux-arm64.tar.gz`，解压后执行安装脚本（不需要 `sudo`）：

```bash
tar -xzf AHA2-linux-amd64.tar.gz
cd AHA2-linux-amd64
./install.sh
```

程序安装到 `${XDG_BIN_HOME:-$HOME/.local/bin}/aha2`，数据与内置飞书插件位于 `${XDG_DATA_HOME:-$HOME/.local/share}/aha2`（可通过 `AHA2_DATA_DIR` 或 `--data-dir` 调整），配置文件位于 `${XDG_CONFIG_HOME:-$HOME/.config}/aha2/aha2.env`，并注册 `systemd --user` 服务 `aha2.service`。升级直接重新运行新版 `./install.sh`，不会删除数据；卸载运行 `${XDG_DATA_HOME:-$HOME/.local/share}/aha2/uninstall.sh`。

### macOS（用户级安装）

下载对应架构的 `AHA2-macos-amd64.tar.gz` 或 `AHA2-macos-arm64.tar.gz`，解压后执行安装脚本（不需要 `sudo`）：

```bash
tar -xzf AHA2-macos-arm64.tar.gz
cd AHA2-macos-arm64
./install.sh
```

程序安装到 `~/.local/bin/aha2`，数据与内置飞书插件位于 `~/Library/Application Support/AHA2`，并注册用户级 LaunchAgent（`~/Library/LaunchAgents/com.aha2.controlplane.plist`）。卸载运行 `"$HOME/Library/Application Support/AHA2/uninstall.sh"`，不会删除数据。

### 首次初始化

默认打开 `http://127.0.0.1:8766`，使用安装时选择的数据目录中的 `setup-token` 创建 Owner；后续忘记密码时也使用该文件完成本机恢复。这里指的是**数据目录，不是程序安装目录**；如果替换或恢复了该文件，需要重启 AHA2 才会加载新值：

- Windows：安装时选择的数据目录，默认为 `%LOCALAPPDATA%\AHA2\setup-token`
- Linux：`cat "${XDG_DATA_HOME:-$HOME/.local/share}/aha2/setup-token"`
- macOS：`cat "$HOME/Library/Application Support/AHA2/setup-token"`

完整安装、升级和卸载说明见 [部署文档](docs/deployment.md)。

## 设置同步

先在一台 Linux 服务器安装独立的 Sync Center（不要与每台设备的 AHA2 客户端包混淆）：

```bash
sudo apt install ./aha2-sync_<version>_amd64.deb
# Fedora/RHEL：sudo dnf install ./aha2-sync-<version>-1.x86_64.rpm
```

服务默认监听 `127.0.0.1:8770`。通过 HTTPS 反向代理对外提供服务后，生成 24 小时内有效的一次性注册码：

```bash
sudo -u aha2-sync /usr/bin/aha-sync --db /var/lib/aha2-sync/sync.db \
  --generate-registration-code /var/lib/aha2-sync/registration-code
sudo cat /var/lib/aha2-sync/registration-code
sudo rm /var/lib/aha2-sync/registration-code
```

然后在每台 AHA2 设备中：

1. 打开 Web 的“同步”页面并启用同步。
2. 填写 HTTPS 中心地址、设备名称、同步间隔和一次性注册码。
3. 设置至少 12 位的加密口令；其他设备必须填写相同口令。
4. 保存设置并点击“立即同步”，随后在同一页面检查推送、删除和冲突。

知识库和 Skill 内容由 Knowledge Vault Git 同步。同步中心按依赖顺序同步项目、任务、模型和 Agent 配置，也会传播删除操作。Provider、Env Secret、AHA2 托管的 Codex、AGY 和 Claude 账号凭据，以及 SSH 和硬件凭据使用共同口令端到端加密。SSH/硬件只作为远端只读镜像，接管到本机时必须重新确认路径、串口或网络端点。每台设备的 Sync Token 始终独立且不会同步。

中心配置、升级、卸载与反向代理说明见 [Sync Center 部署](docs/sync-center.md)。

## 任务 worktree 与手工清理

worktree 隔离的 Task 完成后，收尾会先把任务分支合并回目标分支，再检查 worktree 是否干净、HEAD 是否已合入目标分支、是否被 git lock、是否包含子模块；全部满足才删除，且不会使用 `--force`。Windows 上超过 260 字符的路径会用 `\\?\` 扩展路径删除，不需要调用方手工清理。

收尾结果会返回合并方式与提交信息：`merge_strategy` 为 `fast_forward`、`merge_commit` 或 `none`，另外还有 `source_head`（任务分支合并前的 HEAD）、`target_head_before` / `target_head_after`（目标分支合并前后的 HEAD）和 `commits`。快进合并时 `target_head_after == source_head`；普通合并时 `target_head_after` 是新生成的 merge commit；没有提交可合并时策略为 `none`，且 `target_head_before == target_head_after`。worktree 脏、原工作区脏或合并冲突时函数报错并保留 worktree 和分支，返回结果不会填写未发生的 `target_head_after`。审计记录只包含合并策略、提交数和这些 SHA，不含凭据或路径。

旧版本在收尾日志报 `Filename too long` 时可能留下未删除的 `.aha2-worktrees/<task>` 目录。AHA2 不会自动清理这些历史残留；确认以下条件后可以手工删除该目录：

- `git worktree list` 已不再列出它（worktree 元数据已移除）；
- `git -C <目录> status --porcelain` 为空，或目录里已没有可用的 checkout；
- 目录 HEAD 的所有提交都已合入目标分支（`git -C <仓库> merge-base --is-ancestor <task-head> <target>`）；
- 没有被 git lock，也没有包含未推送提交的子模块。

不确定时请保留目录：它只占用磁盘空间，不影响正确性。

## 文档

[文档导航](docs/README.md) · [版本说明](docs/releases/) · [历史评审材料](docs/review/README.md)

- [核心设计](docs/core-design.md)
- [部署说明](docs/deployment.md)
- [Sync Center 部署](docs/sync-center.md)
- [Agent API](docs/agent-api.md)
- [测试与快速验证](docs/testing.md)
- [文件知识库](docs/knowledge-vault.md)
- [离线数据库压缩](docs/offline-database-compaction.md)
- [AHA1 知识库迁移](docs/aha1-knowledge-import.md)

## License

Copyright (C) 2026 AHA2 contributors

AHA2 项目代码按 GNU Affero 通用公共许可证第 3 版发布，仅适用第 3 版。SPDX 标识为 `AGPL-3.0-only`，全文见 [LICENSE](LICENSE)。随仓库提供的第三方组件适用各自的许可证。

## Trademark

代码许可不授予 AHA 或 AHA2 名称、图标、标志及其他品牌资产的使用权。品牌使用和第三方再分发的说明见 [TRADEMARK.md](TRADEMARK.md)。
