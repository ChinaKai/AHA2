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

下表记录 v0.5.679 的接入成本。两个 Go 入口的协议判断已在 [P0-4 试点](#p0-4-试点结果)中合并。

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

## P0-4 试点结果

要让显式 `paper/responses` 同时通过 Provider 建模和默认组新建，**兼容性判断从两处减到一处**。基线 `44e5c09f` 要分别改 `resolveModelBackend` 和 `defaultModelWireAPI`。现在两者各调用一次 `domain.SupportsProviderWireAPI`，它只查函数内的 6 条组合。HTTP 的 `buildEnvGroup` 和 app 的 `createDefaultEnvGroup` 仍各自组装环境。

| 入口 | 保留的行为 |
| --- | --- |
| `POST /api/v1/providers/add-models` | `models[].wire_apis`、单值和 `model_ids` 路径都走 `normalizeWireAPI`。去空白、转小写，`chat_completions` 转 `chat`，空值和未知值转 `responses`。Web 的 `web/src/backends.ts:persistedWireValue` 也把该别名转成 `chat` |
| `resolveModelBackend` | 只规范化 Backend。空值或 `auto` 遇到 `anthropic_messages` 选 Claude，其余选 Codex。直传未知协议时 Codex 接受，DSH 拒绝 |
| `PUT /api/v1/models/{id}` | 只归一化显式非空协议。通用 `POST /api/v1/models` 只去协议两端空白，能存入 `Future`。实测随后只改名称时，Codex 的校验会放行原值，显式再传 `Future` 则存 `responses` |
| `resolveRuntimeSelection` | 先查来源、账户和模型，Provider 路径核对请求与已存 Backend。按 ID 读取或唯一复用不查协议。只有空引用且不能唯一复用时，才在读到 Provider 后校验新建组的协议 |
| `defaultModelWireAPI` | 两个参数都去空白、转小写，别名同上。Claude 空协议补 `anthropic_messages`，Codex、DSH 补 `responses`。无 `auto`，拒绝未知协议。错误留在各入口，例如拒绝同一组合时 HTTP 用 `Claude Code Backend`，app 用 `Claude Backend` |

**验证。** 回归提交 `b07dc636` 保留基线实现。`TestProviderWireCompatibility` 每次都用无环境组的模型创建草稿 Task，再调建模处理器。成功时回读模型、组和快照，失败时逐字核对两边的错误。9 个规范组合中，Codex 接受 responses、chat，Claude 只接受 anthropic_messages，DSH 接受全部三种。两入口均为 6 通过、3 拒绝。另用同一批 11 × 13 个输入（含大小写、空白、别名、auto、未知值）对比 HTTP 直调、归一化再调和 app 直调，改前改后 286 行返回值与错误逐字相同。

**隔离演练。** 先按上文原条件跑历史探针。未注入时，Provider 的 `add-models` 和 app 新建默认组仍拒绝 paper。再用独立 `go test -overlay`，只在 `internal/domain/provider_wire.go` 的临时副本增加 `{"paper", "responses"}`。测试分别调用 `checkProviderWirePair(t, "paper", "responses", "", "")` 和 `checkDefaultGroupSelection(t, "paper", "")`，另跑 PUT、auto 和原 `TestPaperDispatch`。显式添加、切换到 paper 和缺组新建回填成功，chat、anthropic_messages 仍拒绝，auto 不变。未注册执行器仍返回 `unsupported backend "paper"`。

**选组。** 有效引用照读，非空失效引用报错并保留。空引用优先选唯一精确组，没有精确组才选唯一通用组。无可复用组、多个精确组另有一个通用组、多个通用组都转新建。三种情况在注入前都因 paper 未知而保留空引用，注入后都成功回填新组。

Linux/amd64、Go 1.27.4，临时 SQLite 和假执行器。以下 30 个定向测试改前、改后分别用时 10.401、11.084 秒。历史探针分别为 12.223、7.177 秒，单条注入演练 10.753 秒，架构和领域全测 0.313 秒，五包 vet 1.840 秒。均为单次命令耗时，退出码均为 0。

```sh
tests='^Test(ProviderWire.*|ProviderDefaultGroupSelection|ResolveModelBackend|DefaultModelWireAPI|EnvModelRepairCreatesDedicatedGroupInsteadOfUsingDifferentModel|CreateTaskSelectsOfficialCodexModelFrom.*|OfficialCodexSelection.*|OfficialCodexWorkspaceSelection.*|AgyNativeRuntimeSnapshot|ClaudeNativeSelection.*|ClaudeOfficialSelection.*|UpdateAgentConfigSwitchesOfficialToLegacySyncedEnvModel|DSHSession.*|DSHTurnHasNoLiveInbox|UpdateOwnerPetSettingsCreatesEnvGroupForModelWithoutDefault|UpdateModelHandler.*|AddModelsSameWireModelAcrossBackends|AddModelsDefaultsMaxOutputTokensAndAutoCompact|SyncEnvGroupModel.*)$'
go test -p 8 -parallel 8 -count=1 -v -run "$tests" ./internal/httpapi ./internal/app
go test -p 8 -parallel 8 -count=1 -v ./internal/architecture ./internal/domain
go vet -p 8 ./internal/architecture ./internal/domain ./internal/httpapi ./internal/app ./internal/execution
```

**代价和反例。** 新增一种协议还要核对输入归一化、默认值、错误文案和环境格式。Web 清单仍可能漂移，完整 Backend 还要做探测、适配器装配和分派。迁移时只合并语义相同的判断。例如把新建校验前移到读组之前，会让原本可读的历史组失效。用同一条“未知协议一律拒绝”处理所有请求，也会让只改名称的 Codex 请求失败。

## P1-1 执行分派基线

基线 `8e88c884`，独立回归 `cdde5b52`。只考察普通 Task 已选定的 Provider 模型、显式 responses、单次答复、相同的超时与会话契约。保留现状可以省去注册 API，但每加一种带可配置命令的实现，要同步以下位置。

| 位置 | 改动及不能丢的行为 |
| --- | --- |
| `cmd/aha/main.go:543` | `runControlPlane` 把四个适配器和 Store 交给 `assembly.NewService` → `app.NewService`。只有需要新配置时才加 serveOptions、flag 和赋值 |
| `internal/execution/executor.go:21,68` | 加具体字段，扩展 `configuredAdapters` 的超时赋值、成功和失败返回元组，调用者和两个测试跟着改。每次执行读一次设置，读取失败优先于未知 ID |
| 同文件 `Execute:29` 和 `BackendBinary:53` | 两处按 ID 判断。执行只认快照原值，先加进程作用域。命令查询只去命令两端空白，不读设置，未指定或未知返回空串。`app/agent_api_proxy.go` 用它给 SSH 辅助进程找解释器 |
| 同文件 `runDSH:177` | 请求、事件、结果桥接可以复用，但参数写死了具体类型。通用请求带 Runner、工作目录、模型、工具、权限和转发。取消或报错仍要传回已有结果 |

**不能合并的差异。** Codex 工作区登录可清空默认模型，SSE 参数独立于执行超时。Claude 运行模型、配置目录和旧会话恢复各有规则，Main 可逐条保存答复。DSH 的跨模型复用须由 `backendSessionShouldRotate` 和 `dshSessionCanReuse` 核对 Provider 边界。agy 用快照模型、独立 Profile 和 ACP 代理，写入前校验目录，退出未确认时禁止账号同步。

**外层成本。** 显式建模和缺组新建还需在 `domain.SupportsProviderWireAPI` 加协议组合。HTTP 自动选择、别名、已有组复用和环境格式可保持。要在刷新后从 Web 选中，还需 `workspace.Detector.detectWithRunner` 的版本探测和 `web/src/backends.ts` 的 ID 与目录。普通运行不新增账号、会话目录或实时 stdin。`app.runTurn` 仍负责会话、事件和终态，普通成功答复由 `FinishTurnWithReply` 同事务保存 Turn、Session、用量和待写答复，`ResumePending` 恢复答复。只按源码核对恢复和 UI。

**演练。** 在 Go overlay 内提取原装配表达式，扩展上述四处，给 paper 复用 DSH 桥接。通过 `parseServeOptions` 和 `Executor.Execute` 验证，不启动控制面或真实 CLI。快照为 paper、模型记录为 dsh，收到 demo/responses。默认空闲与总时限为 600/36000 秒，同实例依次读 1020/39600、661/36001，另用临时 SQLite 从默认改为 900/43200。核对命令、两次有序回调和答复。首事件取消只收到一次回调，同时返回取消错误、部分答复、退出码 23 和会话 ID。未知 ID 无事件。只测超时传值，未等待真实超时。

Linux/amd64，Go 1.27.4，独享 TMPDIR 和 GOTMPDIR，GOMAXPROCS=2。定向 26 项和另加 `TestWiredPaper` 六个子用例的隔离版均退出 0。历史 `TestPaperDispatch` 仍拒绝未注册 ID。分别仅去掉装配、命令解析和动态空闲超时，编译通过，`default`、`binary`、`refresh` 各因目标断言退出 1。去掉 overlay 即回退。常驻基线可直接重跑。

```sh
go test -p 2 -parallel 2 -count=1 -race -run '^Test(Executor(DispatchUsesSnapshot|BackendBinary|RejectsUnregisteredBackend|SettingsErrorPrecedesDispatch)|ConfiguredAdapters.*)$' ./internal/execution
go vet -p 2 ./internal/execution
```

**试点条件。** 用实例内固定注册同时提供命令和适配器工厂，按次传入超时。只有同类新增无需再改分派、解析和超时，且上述行为保持时才保留。全局 architecture-governance v1 的入口对照和可编译的漏装反例最有用。对内联装配还需要提取同一表达式，另测错误顺序、连续读设置和取消后的部分结果。历史脚本从基线扫 200 个非合并提交，仅取上述两个 Go 文件，3 个命中都只改到 main.go。窗口外的 `54829533` 才能看到加 agy 时两处同步修改。

## P1-1 局部注册结果

实施 `090543fa`，回归 `783f761d`。对符合上述契约的新实现，除了写 `backend.Adapter`，现在只在 `cmd/aha/main.go:newExecutor` 的 `WithAdapters` 里加一个 `execution.Registration`。填 ID、命令和工厂。工厂把 `AdapterConfig` 的命令、空闲超时和总时限传给本次调用的适配器。工厂要能并发调用，不能把本次设置写回共享对象。

| 新增同类实现 | 改前 | 改后 |
| --- | --- | --- |
| 声明与装配 | 具体字段，控制面构造，扩展超时元组和两个测试 | 控制面一次注册。执行器按调用读设置，只构造选中的适配器 |
| 选择与执行 | 两个 ID 分支，另写桥接或改 DSH 参数类型 | `lookup` 同时服务执行和命令查询。新适配器与 DSH 共用 `runStandard` |
| 仍需协同 | 协议兼容、Workspace 探测、Web 目录 | 同左。单独注册不会让 Web 可选，也不会让 Provider 接受新组合 |

内置四项保留在一个分支表中，兼容零值和已有选项。额外注册复制私有映射，拒绝空 ID、首尾空白、重复和空工厂。构造成本随注册数增加，执行时多一次工厂调用。没有全局注册表、数据库迁移或新启动参数。二进制查询不调用工厂。新协议、账号、实时输入和会话身份变化仍需另行设计。

**前后对照。** 两个隔离副本用相同的假适配器和 `TestWiredPaper`，各 27 个顶层用例通过，包含该测试的 6 个子用例。改后生产侧只增加适配器和一条注册，执行器文件无须覆盖。去掉注册，默认用例因 `unsupported backend "paper"` 退出 1。另用本地子进程核对 Task、Agent 和工作目录生成的进程作用域。未做真实 CLI、SSH、Web 或整仓联验。

**复核装配。** 常规 `TestSingleReplyRegistration` 在测试内注册。要单测生产接线，在独立副本中把 `cmd/aha/executor_test.go` 的 `paperAdapter`、`paperRegistration` 和方法移到同包新文件，移去测试里的 `e.WithAdapters` 和对应错误检查，整理导入。在 `main.go` 只把 `executor.WithAdapters()` 改成 `executor.WithAdapters(paperRegistration())`。分别运行下表两个用例。撤掉这一条注册再跑，保留测试适配器。两种状态都应编译通过。

| `go test -p 2 -parallel 2 -count=1 -run` 的用例名，包为 `./cmd/aha` | 注册 | 漏装 |
| --- | --- | --- |
| `^TestSingleReplyRegistration$` | 0 | 1，未知 Backend |
| `^TestControlPlaneRejectsUnregisteredBackend$` | 1，意外收到事件 | 0 |

常规定向 43 项、架构包 3 项、竞态 18 项和 vet 均退出 0。以下各组有重叠。进入独享构建临时目录和隔离 HOME 的环境后，在仓库根执行。

```sh
export GOMAXPROCS=2
focus='ControlPlane(Executor|RejectsUnregisteredBackend)|SingleReplyRegistration|BuiltinAdapterBindings|Adapter(RegistrationIsolation|FactoryFailure)|ConcurrentAdapterConfiguration|Executor(DispatchUsesSnapshot|BackendBinary|RejectsUnregisteredBackend|SettingsErrorPrecedesDispatch)|ConfiguredAdapters.*|BackendRequest.*|AgyRejectsUnpreparedWriteTurns|AgyInplaceRejectsMismatchedTaskPath'
runtime='DeprecatedStreamInputSnapshotFieldIsInert|NewBackendRequestDropsFastForModelWithoutFastTier|Claude(GatewayRuntime.*|NativeRuntimeUsesCLIAccountAndDefaultModel|OfficialRuntimesAreNeverMarked|ProviderModelWithoutBaseURLIsStillMarked)|Codex(ArgumentsInjectConfiguredStreamRecovery|WorkspaceLoginUsesHostEnvironmentAndChecksAuth)|AgyACPReportsUnconfirmedProcessShutdown|MarkCommandOnlyTagsKillTreeCommandsAndCopiesEnv'
service='PrepareAgentAPIForTurn(PassesBackendBinary|UsesDedicatedAgyMCPProxy)|BackendSessionIdentityChangedIgnoresPerTurnSettings|DSH(Session.*|ReusesProviderSessionAcrossModelAndWireProtocolChange|TurnHasNoLiveInbox|StreamBuffersCommentaryAndDropsFinalDuplicate|ArgumentsResumeAndStdin)|DefaultModelWireAPI|ProviderWireCompatibility|ResolveModelBackend|DetectDistinguishesRepositoryAndBackendResults|DependencyBoundaries'
go test -p 2 -parallel 2 -count=1 -v -run "^Test($focus|$runtime|$service)$" ./cmd/aha ./internal/execution ./internal/app ./internal/httpapi ./internal/workspace ./internal/backend ./internal/architecture
go test -p 2 -parallel 2 -count=1 -v ./internal/architecture
go test -p 2 -parallel 2 -count=1 -v -race -run "^Test($focus)$" ./cmd/aha ./internal/execution
go vet -p 2 ./cmd/aha ./internal/execution ./internal/architecture
git diff --check 8e88c884 HEAD
```

如新增实现再次需要改分派、查询或超时分支，或内置行为和错误顺序发生变化，停止推广。回退时按逆序撤销候选文档、`783f761d` 和 `090543fa`，保留基线测试与记录，再跑基线命令。无需处理旧数据。
