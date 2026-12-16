# 兼容 Backend 接入演练

沿用[依赖与状态基线](architecture-baseline.md)。假设给普通 Task 增加 `paper`，显式选择 Provider 模型，沿用 `responses`、现有环境组格式、权限和单次答复契约。它接受通用请求并返回事件、答复和会话 ID，支持 `--version`，无需本地会话目录、托管账户或实时 stdin。范围包括刷新 Workspace 后仍可从 Web 选择它。下表是 v0.5.679 的隔离结果。版本探测和 Web 可选性只做源码推演，未连接真实 CLI。

| 独立探针 | 观察 | 能说明什么 |
| --- | --- | --- |
| TestPaperSelection | 直接调用 `httpapi.resolveModelBackend("paper", "responses")` 被拒，auto 仍选 codex | 测的是 HTTP 建模使用的选择函数，没有发 HTTP 请求 |
| TestPaperTask | 直接调用 `app.defaultModelWireAPI("paper", "responses")` 被拒。另用 `newLiveInboxTask` 预置有效引用，快照保留 paper。设 responses 后，`resolveRuntimeSelection` 按 ID 读到原组。假执行器没有收到 LiveInbox，Turn 成功，Task 回到 waiting_user | 直接校验和读取已有引用是两次独立调用，本例没有触发空引用修补 |
| TestPaperDispatch | 假对象满足 `backend.Adapter`，用 `newBackendRequest` 直调收到事件、答复和会话 ID。`execution.Executor.Execute` 对同名快照返回 unsupported backend | 静态接口兼容与运行时分派要分开验证 |

## 默认环境组引用为空时怎么选

`internal/app/runtime_selection.go:100–114` 先判断模型的 `DefaultEnvGroupID`。引用非空就按 ID 读取，目标组不存在会返回 `env group` 读取错误。只有引用为空才进入 `repairDefaultEnvGroup`。以下三个子用例各开一个临时 SQLite 库，写入同一份 paper/responses 模型，确认初始引用为空，再调用服务入口 `resolveRuntimeSelection`，最后重新读库核对回填。

| TestPaperDefaultEnvGroup | 同 Provider、同 Backend 的候选 | 服务返回与读库结果 |
| --- | --- | --- |
| exact | 一个通用组和一个匹配 `demo` 的精确组 | 选中 `b-exact`，返回模型及数据库中的引用均为 `b-exact` |
| generic | 没有精确匹配，只有一个通用组 | 选中 `a-generic`，返回模型及数据库中的引用均为 `a-generic` |
| no_reusable | 仅有一个指定其他模型的组 | 返回 `unknown model backend "paper"`，数据库引用仍为空 |

同文件第 251–300 行先按 Provider 和 Backend 筛选，再取组内去空白后的 `OPENAI_MODEL`，为空时取 `ANTHROPIC_MODEL`。与本例的 `WireModel` 相同算精确匹配，两者都为空算通用组。优先复用唯一精确组，只有零个精确组且恰有一个通用组时才复用通用组。无法唯一选定时转入 `createDefaultEnvGroup`，读到 Provider 后才调用 `defaultModelWireAPI`。多个精确组也会触发新建，即使另有一个通用组。候选冲突和非空引用指向不存在的组仅按源码核对。

## 当前必须改哪里

| 本例的承诺 | 现有入口（路径省略 internal/） | 可以消除的重复 |
| --- | --- | --- |
| Web 能选，探测有结果 | `web/src/backends.ts` 的 ID 联合与 `SUPPORTED_BACKENDS`，`workspace/detect.go:detectWithRunner` 的可执行文件列表。`resolveBackendOptions` 对已检测工作区只列 ready | 目录派生选择和探测清单。`web/src/types.ts` 专用字段、`ui_helpers.ts` 的徽章、`onboarding.ts` 的安装引导可以另做，未承诺自动安装 |
| 建模和新建默认组均支持 paper | `httpapi/provider_handlers.go:resolveModelBackend` 和 `app/runtime_selection.go:defaultModelWireAPI` 需要接受该组合。`buildEnvGroup` 和 `createDefaultEnvGroup` 可沿用现有 responses 环境格式 | 共用协议兼容表，保留 HTTP 的 auto 和新建默认组时的空协议默认值。只测已有引用或可复用组会漏掉新建失败 |
| 能运行且沿用超时 | `backend/backend.go:Adapter` 的实现，`cmd/aha/main.go:542` 装配，`execution/executor.go` 的具体字段、`configuredAdapters`、`Execute` 和结果映射。可参照 `runDSH` 的通用请求桥接 | 由装配处注册适配器工厂并传超时，减少新增字段、返回元组和分派分支。新增可配置二进制路径时再接参数和 `BackendBinary`，SSH 辅助进程也会查它 |
| 能恢复，边界不扩大 | `app/service.go:runTurn` 冻结配置的读取、`store/tasks.go:FinishTurn` 及 Round 恢复可复用。失败由 `failTurn` 分类，`app/model_fallback.go:566` 的认证或限流切换只适用于符合条件的宠物或渠道 Main | 执行器继续拒绝未注册的 ID。用相同输入验证无额外权限、重复答复或意外切换，无需给普通 Task 加特殊分支 |

**反例。** DSH 的跨模型会话复用要核对 `app/agents.go:backendSessionShouldRotate` 和 `app/service.go:dshSessionCanReuse`。本地会话目录还涉及 `workspace/claude_home.go:SessionHomeFor` 和异常终止后的旧写入进程。agy 有独立账户、ACP 和 MCP 代理。新增协议、登录方式、会话身份或实时输入会改变原契约，需单独定义状态、失败恢复和权限测试，不能按改了几个文件验收。

## 第二阶段最小试点

先只提取 Provider 的“指定 Backend 能否使用这个协议”纯函数，由 HTTP 建模和 app 新建默认环境组时调用。保留各入口的别名归一化、自动选择、错误和账户处理。按 ID 读取、复用候选和回填都维持原逻辑。暂不改分派、存储或超时逻辑。代价是多一处共享语义，Web 清单仍可能漂移。

1. 用 `TestResolveModelBackend` 和 `TestEnvModelRepairCreatesDedicatedGroupInsteadOfUsingDifferentModel` 先定基线，补同一输入表，覆盖 codex、claude、dsh 与 responses、chat、anthropic_messages 的组合，以及未知值、空值和 chat_completions 别名。只对归一化后相同的输入比较。用 `web/src/backends.ts:persistedWireValue` 对照 Web。
2. 在测试专用的兼容表中只加一条 paper/responses 记录，验证 HTTP 显式建模能选中 paper，且无可复用组时能新建并回填。对照本次基线，auto 选择不变，原有精确组和通用组仍按原顺序复用，非空失效引用仍报读取错误，执行器仍拒绝未注册 ID。任何已有选择、错误、快照或权限意外变化都退回原判断。
3. 迁移到其他项目时，分别测正常创建、引用有效、引用失效、引用为空但可复用、必须新建。先确认哪些路径实际做了相同的判断，再决定共享范围。同一事务内保护并发条件的多次检查要保留。导入检查无法发现两个包各写一份同样的 switch。

<details>
<summary>重跑原三个探针和新增的环境组选取测试（仅用于本基线）</summary>

在仓库根运行，`TMPDIR` 和 `GOTMPDIR` 指向本轮同一个独享目录。下面将三个 Go 片段临时覆盖到对应包，只加载测试。进程退出后只清理本次创建的目录。

在 Linux/amd64、Go 1.27.4 上按下方命令实测，退出 0，用时 7.092 秒。原三个探针均通过，新增的 `TestPaperDefaultEnvGroup` 下三个子用例均通过。`no_reusable` 同时核对拒绝原因和空引用。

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
go test -p 8 -parallel 8 -count=1 -v -overlay "$paper/overlay.json" -run '^TestPaper(Selection|Task|Dispatch|DefaultEnvGroup)$' ./internal/httpapi ./internal/app ./internal/execution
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
	"path/filepath"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
)

func TestPaperTask(t *testing.T) {
	if _, err := defaultModelWireAPI("paper", "responses"); err == nil || err.Error() != `unknown model backend "paper"` {
		t.Fatal("unexpected direct wire check", err)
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
	if m.DefaultEnvGroupID == "" || m.DefaultEnvGroupID != snapshot.EnvGroupID {
		t.Fatal("expected an existing default group reference")
	}
	m.WireAPI = "responses"
	if err := db.UpsertModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	selected, group, _, err := svc.resolveRuntimeSelection(ctx, runtimeSelectionInput{ModelID: m.ID, Backend: "paper"})
	if err != nil || selected.WireAPI != "responses" || group.Backend != "paper" || group.ID != m.DefaultEnvGroupID {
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
	t.Log("direct wire check refused paper, referenced group selected, stub succeeded, live inbox absent")
}

func TestPaperDefaultEnvGroup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		groups map[string]string // existing group ID -> configured model, empty for generic
		wantID string
	}{
		{"exact", map[string]string{"a-generic": "", "b-exact": "demo"}, "b-exact"},
		{"generic", map[string]string{"a-generic": ""}, "a-generic"},
		{"no_reusable", map[string]string{"other": "different-model"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.Open(ctx, filepath.Join(t.TempDir(), "paper.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			now := time.Now().UTC()
			p := domain.Provider{ID: "probe", Name: "Probe", BaseURL: "https://probe.invalid", CreatedAt: now, UpdatedAt: now}
			if err := db.UpsertProvider(ctx, p); err != nil {
				t.Fatal(err)
			}
			for id, wire := range tc.groups {
				env := map[string]string{}
				if wire != "" {
					env["OPENAI_MODEL"] = wire
				}
				if err := db.UpsertEnvGroup(ctx, domain.EnvGroup{
					ID: id, Name: id, ProviderID: p.ID, Backend: "paper", Revision: 1,
					Environment: env, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			m := domain.Model{
				ID: "probe-model", DisplayName: "Probe", ProviderID: p.ID, Backend: "paper",
				WireModel: "demo", WireAPI: "responses", DefaultEnvGroupID: "", CreatedAt: now, UpdatedAt: now,
			}
			if err := db.UpsertModel(ctx, m); err != nil {
				t.Fatal(err)
			}
			before, err := db.Model(ctx, m.ID)
			if err != nil || before.DefaultEnvGroupID != "" || before.Backend != "paper" || before.WireAPI != "responses" {
				t.Fatalf("invalid fixture: backend=%q wire=%q group=%q err=%v", before.Backend, before.WireAPI, before.DefaultEnvGroupID, err)
			}
			svc := NewService(db, nil, nil)
			selected, group, _, selectionErr := svc.resolveRuntimeSelection(ctx, runtimeSelectionInput{
				ModelSource: domain.ModelSourceProvider, ModelID: m.ID, Backend: "paper",
			})
			saved, err := db.Model(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("selected=%q persisted=%q err=%v", group.ID, saved.DefaultEnvGroupID, selectionErr)
			if saved.DefaultEnvGroupID != tc.wantID {
				t.Fatalf("persisted group=%q, want %q", saved.DefaultEnvGroupID, tc.wantID)
			}
			if tc.wantID == "" {
				if selectionErr == nil || selectionErr.Error() != `unknown model backend "paper"` {
					t.Fatalf("expected paper rejection, got %v", selectionErr)
				}
				return
			}
			if selectionErr != nil || group.ID != tc.wantID || selected.DefaultEnvGroupID != tc.wantID {
				t.Fatalf("selected group=%q model reference=%q, want %q, err=%v", group.ID, selected.DefaultEnvGroupID, tc.wantID, selectionErr)
			}
		})
	}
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
