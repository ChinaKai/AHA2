# Sync Center 部署

Sync Center 是多台 AHA2 设备之间的同步服务，只需要部署一份。Release 为 Linux amd64/arm64 提供独立的 DEB 和 RPM，不发布裸二进制。

## 安装

Debian / Ubuntu：

```bash
sudo apt install ./aha2-sync_<version>_amd64.deb
# ARM64 使用 aha2-sync_<version>_arm64.deb
```

Fedora / RHEL：

```bash
sudo dnf install ./aha2-sync-<version>-1.x86_64.rpm
# ARM64 使用 aha2-sync-<version>-1.aarch64.rpm
```

安装包会创建 `aha2-sync` 系统账号，注册并启动 `aha2-sync.service`。默认配置为：

```text
监听：127.0.0.1:8770
配置：/etc/aha2-sync/aha2-sync.env
数据库：/var/lib/aha2-sync/sync.db
```

可用 `systemctl status aha2-sync.service` 检查服务。修改配置后执行：

```bash
sudo systemctl restart aha2-sync.service
```

## HTTPS

远程 AHA2 客户端只接受 HTTPS 的 Sync Center 地址。保持 Sync Center 监听 loopback，并使用 Nginx、Caddy 或其他反向代理将 HTTPS 请求转发到 `http://127.0.0.1:8770`。TLS 证书和公网或局域网防火墙由服务器管理员配置。

## 注册设备

在服务器上生成一次性注册码。注册码默认 24 小时有效，生成新码会使此前未使用的注册码失效：

```bash
sudo -u aha2-sync /usr/bin/aha-sync --db /var/lib/aha2-sync/sync.db \
  --generate-registration-code /var/lib/aha2-sync/registration-code
sudo cat /var/lib/aha2-sync/registration-code
sudo rm /var/lib/aha2-sync/registration-code
```

不要把注册码写入日志、脚本或版本库。在 AHA2 Web 的“同步”页面填写：

1. Sync Center 的 HTTPS 地址和设备名称。
2. 尚未注册时填写一次性注册码。
3. 至少 12 位的加密口令；所有设备必须使用同一口令。

保存后点击“立即同步”。注册码只用于首次换取设备凭据。每台设备独立保管自己的 Sync Token。Provider、Env Secret、AHA2 托管的 Codex、AGY 和 Claude 账号凭据，以及 SSH 和硬件凭据使用共同口令端到端加密。SSH 和硬件只作为远端只读镜像，必须显式接管并重新绑定本机路径、串口或网络端点后才能使用。

- 知识库和 Skill 内容由 Knowledge Vault Git 同步。同步中心跳过旧条目、提案、库绑定、Skill 包及其删除事件。本机挂载偏好留在本机，Task 的技能选择和知识策略随 Task 保留。
- 两端都升级并设置相同口令后，托管的 AGY 和 Claude 账号会出现在另一端的账号列表中。本机 CLI 登录、运行会话、用量缓存和路径不会随账号复制。Claude 访问凭据过期时仍需先在来源设备续期。
- AGY 首次上传或接收时如果访问凭据已过期，AHA2 会用独立的临时配置调用 AGY 续期，核对邮箱和有效期后再保存。无需切换本机 CLI 登录或先运行任务。升级后首次同步会补查旧版已跳过的加密包。
- 若同步页提示某个 AGY 账号未同步，在 AGY 托管账号列表按 ID 尾号核对账号，确认主机可运行 AGY，等占用该账号的任务结束后再同步。仍失败时在来源设备重新授权并同步。其他账号可继续同步。
- 原生账号各自使用独立的加密包。接收端保留已匹配账号的本地 ID。删除通过加密的明确删除记录传播，历史包不能恢复已删除的账号。旧版凭据包缺少这些账号时，本机账号保持原样。
- 旧版客户端可能把新包列为冲突。升级并填好正确口令后再次同步，系统会自动重试仍未解决的原生账号冲突。账号正被任务使用时，请等本轮执行结束后再同步。

如果来源设备已经永久停用或数据被清空，它遗留的只读 Task 可以在任务列表或详情页选择“移除孤立任务”。该操作需要再次确认，会按原来源设备和 Task 身份生成持久化删除标记、移除本机镜像及其硬件凭据，并立即尝试同步。其他设备会在下一次同步时移除同一镜像；新设备全量回放也不会将其复活。不要用此操作删除仍在使用的来源设备数据，否则来源设备再次同步时可能重新发布该 Task。

## 升级与卸载

直接用新版本包升级即可，安装脚本会重启服务。管理员修改过的配置会保留，数据库不会被覆盖。

```bash
sudo apt remove aha2-sync
# 或 sudo dnf remove aha2-sync
```

卸载会停止并禁用服务，但保留 `/var/lib/aha2-sync` 和系统账号。确认不再需要同步数据后，由管理员备份并手动删除数据目录。
