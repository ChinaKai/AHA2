# 兼容 Backend 接入演练

沿用[依赖与状态基线](architecture-baseline.md)。假设给普通 Task 增加 `paper`，显式选择 Provider 模型，沿用 `responses`、既有环境组、权限和单次答复契约。它接受通用请求并返回事件、答复和会话 ID，支持 `--version`，无需本地会话目录、托管账户或实时 stdin。范围包括刷新 Workspace 后仍可从 Web 选择它。下表是 v0.5.679 的隔离结果。版本探测和 Web 可选性只做源码推演，未连接真实 CLI。

| 独立探针 | 观察 | 能说明什么 |
| --- | --- | --- |
| TestPaperSelection | `httpapi.resolveModelBackend("paper", "responses")` 拒绝，auto 仍选 codex | 模型入库前已有一处选择策略 |
| TestPaperTask | `app.defaultModelWireAPI` 拒绝。用 `newLiveInboxTask` 预置模型和环境组后，快照保留 paper。给模型设 responses 后再选成功，假执行器没有收到 LiveInbox，Turn 成功，Task 回到 waiting_user | 缺组修补与现成组走不同路径。复用编排不等于获得注册资格 |
| TestPaperDispatch | 假对象满足 `backend.Adapter`，用 `newBackendRequest` 直调收到事件、答复和会话 ID。`execution.Executor.Execute` 对同名快照返回 unsupported backend | 静态接口兼容与运行时分派要分开验证 |

## 当前必须改哪里

| 本例的承诺 | 现有入口（路径省略 internal/） | 可以消除的重复 |
| --- | --- | --- |
| Web 能选，探测有结果 | `web/src/backends.ts` 的 ID 联合与 `SUPPORTED_BACKENDS`，`workspace/detect.go:detectWithRunner` 的可执行文件列表。`resolveBackendOptions` 对已检测工作区只列 ready | 目录派生选择和探测清单。`web/src/types.ts` 专用字段、`ui_helpers.ts` 的徽章、`onboarding.ts` 的安装引导可以另做，未承诺自动安装 |
| 建模和修补均接受 | `httpapi/provider_handlers.go:resolveModelBackend` 与 `app/runtime_selection.go:defaultModelWireAPI`。现有 `buildEnvGroup` 和 `createDefaultEnvGroup` 都会构造 responses 所需的环境，本例可沿用 | 共用协议兼容表，保留 HTTP 的 auto 与修补时的空协议默认。若复制两份判断，正常新建可能掩盖缺组修补失败 |
| 能运行且沿用超时 | `backend/backend.go:Adapter` 的实现，`cmd/aha/main.go:542` 装配，`execution/executor.go` 的具体字段、`configuredAdapters`、`Execute` 和结果映射。可参照 `runDSH` 的通用请求桥接 | 由装配处注册适配器工厂并传超时，减少新增字段、返回元组和分派分支。新增可配置二进制路径时再接参数和 `BackendBinary`，SSH 辅助进程也会查它 |
| 能恢复，边界不扩大 | `app/service.go:runTurn` 冻结配置的读取、`store/tasks.go:FinishTurn` 及 Round 恢复可复用。失败由 `failTurn` 分类，`app/model_fallback.go:566` 的认证或限流切换只适用于符合条件的宠物或渠道 Main | 保留未知 ID 拒绝。用相同输入验证无额外权限、重复答复或意外切换，无需给普通 Task 加特殊分支 |

**反例。** DSH 的跨模型会话复用要核对 `app/agents.go:backendSessionShouldRotate` 和 `app/service.go:dshSessionCanReuse`。本地会话目录还涉及 `workspace/claude_home.go:SessionHomeFor` 和异常终止后的旧写入进程。agy 有独立账户、ACP 和 MCP 代理。新增协议、登录方式、会话身份或实时输入会改变原契约，需单独定义状态、失败恢复和权限测试，不能按改了几个文件验收。

## 第二阶段最小试点

先只提取 Provider 的“指定 Backend 能否使用这个协议”纯函数，让 HTTP 建模和 app 缺组修补都调用它。保持别名归一化、自动选择、原有错误和账户处理在各入口。暂不改分派、存储或超时逻辑。代价是多一处共享语义，Web 清单仍可能漂移。

1. 用 `TestResolveModelBackend` 和 `TestEnvModelRepairCreatesDedicatedGroupInsteadOfUsingDifferentModel` 先定基线，补同一输入表，覆盖 codex、claude、dsh 与 responses、chat、anthropic_messages 的组合，以及未知值、空值和 chat_completions 别名。只对归一化后相同的输入比较。用 `web/src/backends.ts:persistedWireValue` 对照 Web。
2. 在测试专用的兼容表中加入 paper，仅增一条兼容记录，验证两个入口都能认出它，同时 auto 不变。执行器仍拒绝未注册 ID。任何已有选择、错误、快照或权限变化都退回原判断。等判断稳定后再评估执行工厂。
3. 对其他项目也可以问同样的问题。保持输入契约不变，分别试“正常创建、缺省修补、已有数据恢复”，找出哪几处在回答同一问题。需要共享的是这个答案。同一事务内保护并发条件的多次检查要保留。导入检查无法发现两个包各写一份同样的 switch。

<details>
<summary>重跑三组探针（仅用于本基线）</summary>

在仓库根运行，`TMPDIR` 和 `GOTMPDIR` 指向本轮独享目录。下面将三个 Go 片段临时覆盖到相应包的测试文件。结束后清理本次创建的目录。

```sh
paper=$(mktemp -d "${TMPDIR:?}/backend-probe.XXXXXXXX") || exit 1
python3 -B - "$paper" <<'PY'
import json, pathlib, re, sys
work = pathlib.Path(sys.argv[1])
doc = pathlib.Path("docs/architecture-backend.md").read_text(encoding="utf-8")
files = {}
for src in re.findall(r"^```go\n(.*?)^```$", doc, re.M | re.S):
    pkg = src.split()[1]
    dest = work / (pkg + ".go")
    dest.write_text(src, encoding="utf-8")
    files[str(pathlib.Path.cwd() / "internal" / pkg / "paper_probe_test.go")] = str(dest)
assert len(files) == 3
(work / "overlay.json").write_text(json.dumps({"Replace":files}), encoding="utf-8")
PY
go test -p 8 -parallel 8 -count=1 -v -overlay "$paper/overlay.json" -run '^TestPaper(Selection|Task|Dispatch)$' ./internal/httpapi ./internal/app ./internal/execution
```

```go
package httpapi

import "testing"

func TestPaperSelection(t *testing.T) {
	if _, err := resolveModelBackend("paper", "responses"); err == nil || err.Error() != `unknown model backend "paper"` {
		t.Fatal("unexpected selection", err)
	}
	if v, err := resolveModelBackend("auto", "responses"); err != nil || v != "codex" {
		t.Fatal(v, err)
	}
	t.Log("paper refused, auto still codex")
}
```

```go
package app

import (
	"github.com/ChinaKai/AHA2/internal/domain"
	"testing"
	"time"
)

func TestPaperTask(t *testing.T) {
	if _, err := defaultModelWireAPI("paper", "responses"); err == nil || err.Error() != `unknown model backend "paper"` {
		t.Fatal("unexpected repair", err)
	}
	ex := &inboxProbeExecutor{hadInbox: make(chan bool, 4)}
	svc, db, task := newLiveInboxTask(t, "paper", ex)
	ctx := t.Context()
	snapshot, err := db.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	if err != nil || snapshot.Backend != "paper" {
		t.Fatal("snapshot", err)
	}
	m, err := db.Model(ctx, snapshot.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	m.WireAPI = "responses"
	if err := db.UpsertModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	selected, group, _, err := svc.resolveRuntimeSelection(ctx, runtimeSelectionInput{ModelID: m.ID, Backend: "paper"})
	if err != nil || selected.WireAPI != "responses" || group.Backend != "paper" {
		t.Fatal("selection", err)
	}
	turn, err := svc.SubmitMessage(ctx, task.ID, "probe")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case live := <-ex.hadInbox:
		if live {
			t.Fatal("unexpected live inbox")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no execution")
	}
	waitForTask(t, db, task.ID, domain.TaskWaitingUser)
	final, err := db.Turn(ctx, turn.ID)
	if err != nil || final.Status != domain.TurnSucceeded || final.Result != "done" {
		t.Fatal("turn", err)
	}
	t.Log("repair refused, existing group selects paper, stub succeeded, live inbox absent")
}
```

```go
package execution

import (
	"context"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/backend"
	"testing"
)

type paper struct{}

func (paper) Execute(_ context.Context, r backend.Request, emit func(backend.Event)) (backend.Result, error) {
	emit(backend.Event{Type: "synthetic"})
	return backend.Result{Reply: r.Model + " " + r.WireAPI, ProviderSessionID: "fake"}, nil
}

func TestPaperDispatch(t *testing.T) {
	var adapter backend.Adapter = paper{}
	var req app.ExecutionRequest
	req.Model.WireAPI = "responses"
	req.Model.WireModel = "demo"
	req.Snapshot.Backend = "paper"
	events := 0
	got, err := adapter.Execute(t.Context(), newBackendRequest(req, req.Model.WireModel, nil), func(e backend.Event) { events++ })
	if err != nil || got.Reply != "demo responses" || got.ProviderSessionID != "fake" || events != 1 {
		t.Fatal("adapter", err)
	}
	if _, err := (Executor{}).Execute(t.Context(), req, func(app.ExecutionEvent) {}); err == nil || err.Error() != `unsupported backend "paper"` {
		t.Fatal("unexpected dispatch", err)
	}
	t.Log("direct Adapter success, Executor rejected unknown ID")
}
```

</details>
