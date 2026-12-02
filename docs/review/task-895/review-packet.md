# task-895 Windows 发布包 CRLF 修复评审

## L1 范围与结论

- 基线是 `e8745f4b72001d786e477a1e25a442746811de47`，也是 `main` 和 `v0.5.606` 指向的提交。修复候选是 `cd79fe57cf1cae11c99b1662003ca1cc4eef93e2`，在 `aha/task_a8c5ef5306e99b45b139` 本地分支。候选之后的文档提交仅保存本评审材料。
- 两处 Bash staging 每次读到文件名后只移除一个行尾 `\r`。LF 不受影响，路径里的空格照常保留。Windows 仍用 `[[ -f ... ]]` 拒绝缺失文件，Unix 仍由 `install` 在缺失时退出。Node 的 ZIP 和 EXE 哈希、Authenticode 验证、Playwright 安装与发布 manifest 校验沿用原代码。
- 以同一份 Git 转换出的 CRLF 清单跑完整 Windows 打包。基线通过 Node 校验后，在 `host.mjs\r` 退出 1。候选在 Linux 上交叉构建 Windows amd64 包，Web 构建测试 102 项全过，Feishu 插件测试和 vet 通过，独立 verifier 校验了 manifest 中的 461 个文件。
- GitHub run `46932579573` 的 Windows job `143645244165` 在 `Build Windows package` 退出 1，`Build Windows Setup` 为 skipped。公开日志接口返回 HTTP 403，无法确认历史 job 的首条错误及清单实际字节。CRLF 是已复现的缺陷，也是该 CI 失败的可能原因。 [GitHub job 注释](https://github.com/ChinaKai/AHA2/actions/runs/46932579573/job/143645244165) · [公开 job 步骤数据](https://api.github.com/repos/ChinaKai/AHA2/actions/jobs/143645244165)

## L2 调用链与清单消费者

`.github/workflows/release.yml` 在 `windows-latest` 先执行 `actions/checkout@v5`，再在 `shell: bash` 中调用 `bash scripts/build-windows-package.sh`。GitHub 的 Windows Bash 来自 Git for Windows。Checkout v5 调用 Git checkout，工作流未指定行尾策略，基线无已跟踪的 `.gitattributes`。当使用 `core.autocrlf=true` 时，Git 会把该文本清单检出为 CRLF。Bash 的 `read -r` 以 LF 分隔，`IFS=` 保留剩余字节，所以输入若是 CRLF，`\r` 会进入文件名。打包脚本先用 tar 把源码复制到临时构建目录，再从那里调用 `stage-windows-runtime.sh`，这一步读取的清单字节就是复制过来的输入。 [Windows Bash 的来源](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#jobsjob_idstepsshell) · [Checkout v5 源码](https://github.com/actions/checkout/blob/v5/src/git-source-provider.ts) · [Git 行尾配置](https://git-scm.com/docs/git-config#Documentation/git-config.txt-coreautocrlf) · [Bash read](https://www.gnu.org/software/bash/manual/bash.html#Bash-Builtins)

| 消费者 | 核对结果 |
| --- | --- |
| `scripts/stage-windows-runtime.sh` | 调用 `cp -a` 前检查源文件。修复只处理 `read` 留下的行尾 CR。 |
| `scripts/stage-unix-browser-runtime.sh` | Linux/macOS 共用。调用 `install -m 0644` 前处理同一个行尾 CR。 |
| `scripts/test-windows-installer.ps1` | `Get-Content -LiteralPath` 按行读文本，直接检查清单项。 |
| `internal/browser/hostmanager_test.go` | `strings.Fields` 将 CR、LF 等视作空白。本轮保留它的分词规则。 |

在两个读入点各加一行，适用于 Git 工作树和从源代码归档提取的清单。没有引入仓库级 Git 规则，也没有修改 workflow、安装器或清单内容。

```bash
git diff e8745f4 cd79fe5 -- scripts/
git grep -n 'runtime-files\.txt' e8745f4
git grep -n 'stage-unix-browser-runtime.sh\|stage-windows-runtime.sh' e8745f4
```

## 实跑与复核

构建机是 Linux x86_64，Git 2.53.0、Bash 5.3.9、Go 1.27.4、Node 24.21.0、npm 11.19.0、osslsigncode 2.13。所有输入和输出都放在 scratch。对比用的两个输入都来自 Git 归档，只替换 CRLF 组的清单。每份清单有 10 项，LF 组有 0 个 CRLF，CRLF 组有 10 个。

```bash
base=e8745f4b72001d786e477a1e25a442746811de47
fix=cd79fe57cf1cae11c99b1662003ca1cc4eef93e2
root=$(mktemp -d "$AHA2_SCRATCH_DIR/task-895-review.XXXXXX")
mkdir -p "$root/tmp" "$root/cache"
export TMPDIR="$root/tmp" npm_config_cache="$root/npm-cache"
export AHA2_NODE_RUNTIME_CACHE="$root/cache"
export AHA2_NODE_SIGNATURE_POLICY=require
# Linux 上预先提供 osslsigncode 和 openssl，本轮使用 scratch 内的 osslsigncode。
export AHA2_OSSLSIGNCODE="$(command -v osslsigncode)"

for revision in "$base" "$fix"; do
  for eol in lf crlf; do
    src="$root/$revision-$eol"
    mkdir -p "$src"
    git archive "$revision" | tar -xf - -C "$src"
  done
  git -c core.autocrlf=true cat-file --filters --path=browser-host/runtime-files.txt \
    "$revision:browser-host/runtime-files.txt" > "$root/$revision-crlf/browser-host/runtime-files.txt"
done
cmp "$root/$base-crlf/browser-host/runtime-files.txt" "$root/$fix-crlf/browser-host/runtime-files.txt"
```

### staging 与打包

| 命令入口 | 基线 LF | 基线 CRLF | 候选 LF | 候选 CRLF |
| --- | --- | --- | --- | --- |
| `bash scripts/stage-windows-runtime.sh --output-dir "$out"` | 退出 0 | 完整打包中该脚本在 `host.mjs\r` 退出 1 | 退出 0 | 退出 0 |
| `bash scripts/stage-unix-browser-runtime.sh linux amd64 "$out"` | 退出 0 | `install` 无法读取 `host.mjs\r`，退出 1 | 退出 0 | 退出 0 |

成功的三个 Windows staging 输出均有 457 个文件，三个 Linux staging 输出均有 458 个文件。各平台的三份目录分别用 `diff -qr` 比对，无差异。Windows staging 使用官方 Node 22.23.5，打开 `AHA2_NODE_SIGNATURE_POLICY=require`，并安装实际 Playwright 1.49.0。Linux staging 使用官方 Node 与 npm tarball，并检查脚本中的 SHA-256。下面从前一段创建的各输入目录执行。

```bash
for input in "$base-lf" "$fix-lf" "$fix-crlf"; do
  bash "$root/$input/scripts/stage-windows-runtime.sh" --output-dir "$root/$input-windows"
done
for input in "$base-lf" "$base-crlf" "$fix-lf" "$fix-crlf"; do
  bash "$root/$input/scripts/stage-unix-browser-runtime.sh" linux amd64 "$root/$input-unix"
done
for target in windows unix; do
  diff -qr "$root/$base-lf-$target" "$root/$fix-lf-$target"
  diff -qr "$root/$fix-lf-$target" "$root/$fix-crlf-$target"
done

# 基线预期退出 1，候选预期退出 0。两次都执行完整构建入口。
for revision in "$base" "$fix"; do
  GO_BIN=go bash "$root/$revision-crlf/scripts/build-windows-package.sh" \
    --version v0.5.606 --commit "$revision" --output-dir "$root/$revision-package"
done
pkg="$root/$fix-package"
node scripts/verify-windows-package.mjs --manifest "$pkg/release-manifest.json" \
  --root "$pkg" --version 0.5.606 --expected-commit "$fix" \
  --feishu-plugin "$pkg/plugins/feishu/windows-amd64/aha2-channel-feishu.exe" \
  --feishu-manifest "$pkg/plugins/feishu/windows-amd64/plugin.json"
```

候选包用 `0.5.606` 作为本地测试输入，manifest commit 为 `cd79fe57cf1cae11c99b1662003ca1cc4eef93e2`。完整构建校验了官方 Node ZIP 的 SHA-256 `4a191082e9706866830379d577d2cc8a50c776fcd9436a8d061b063ed0d9a0e3`、`node.exe` 的 SHA-256 `247e9693d316da9857e44990e5e11709f596f18112251b8026ec6eed80bdf38a` 和 OpenJS Foundation Authenticode 签名。构建与 verifier 都退出 0。

### 回归与静态检查

`TestStageWindowsRuntimeManifestLineEndings` 从 Linux 上调用正式 staging 完整入口，使用本地 ZIP、真实 SHA-256 和解包工具，以本地替身提供下载响应与 npm 结果。将该测试文件单独复制到基线源码后，LF 通过，CRLF 正例和缺失文件用例都因首项 `host.mjs\r` 失败。候选三项全过，缺少第二个源文件时会报告该文件并返回非零。

```bash
cp scripts/stage_windows_runtime_test.go "$root/$base-crlf/scripts/"
(cd "$root/$base-crlf" && go test -count=1 -v ./scripts -run '^TestStageWindowsRuntimeManifestLineEndings$')
go test -count=1 -v ./scripts -run '^TestStageWindowsRuntimeManifestLineEndings$'
AHA2_TEST_OFFICIAL_NODE_EXE="$pkg/node/node.exe" go test -count=1 ./scripts
go vet ./scripts
bash -n scripts/stage-windows-runtime.sh
bash -n scripts/stage-unix-browser-runtime.sh
git diff --check "$base" HEAD
```

最后一次 `go test ./scripts` 提供真实 `node.exe`，现有回归将其改动一个字节并确认被打包脚本拒绝。两条 Bash 语法检查、脚本测试包和 vet 均通过。

## 发布续办边界

待确认项包括 GitHub 原始 runner 日志、Windows 原生 Git Bash 下的完整 checkout 和打包、PowerShell 与 Inno Setup 生成及安装 Setup、macOS 原生打包，以及 Release 上传和发布。当前证据覆盖 Linux 上隔离清单行尾后的 Windows 交叉打包，以及 Linux runtime staging。修复提交和这份评审材料已留在本地任务分支，测试用包和依赖缓存均属于 scratch。
