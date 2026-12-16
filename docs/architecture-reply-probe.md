# 成功 Turn 的最终答复能否在重启后补回

[状态矩阵](architecture-baseline.md) 的单点实验。v0.5.679 上，正常组和故障组在重启后都只有一个 Turn，状态为 succeeded，结果仍在，Task 为 waiting_user。下表按同一 turn_id 查询。

| 条件 | messages 中的 assistant | conversation_items 中的 turn_result |
| --- | ---: | ---: |
| 正常 | 1 | 1 |
| 只阻止写入 assistant，重启前撤销故障 | 0 | 0 |

`app/service.go:2434–2469` 先提交 `FinishTurn`，后调 `FinalizeTurnReply`，后者失败只记日志并停发这条答复。`app/agents.go:ResumePending` 会收口和恢复待处理工作。这里没有恢复已结束 Turn 的对话记录。实验只查数据库，没测浏览器是否另有展示途径，也不能据此推算线上发生率。

## 隔离重跑

在仓库根用 Bash，先将 `TMPDIR` 和 `GOTMPDIR` 指向本次独享的临时目录，路径使用不含双引号和反斜杠的绝对路径。下面的覆盖文件只加入测试，复用 `internal/app` 的假执行器、临时 SQLite 和重启夹具，不需要 CLI 或外部服务。测试结束清理自己创建的临时目录。

```sh
probe=$(mktemp -d "${TMPDIR:?}/reply-probe.XXXXXXXX") || exit 1
awk '/^```go$/{inside=1;next} /^```$/{inside=0} inside' docs/architecture-reply-probe.md > "$probe/reply_test.go"
printf '{"Replace":{"%s/internal/app/architecture_gap_test.go":"%s/reply_test.go"}}\n' "$PWD" "$probe" > "$probe/overlay.json"
go test -p 8 -parallel 8 -count=1 -v -overlay "$probe/overlay.json" -run '^TestArchitectureReplyWindow$' ./internal/app
```

基线预期退出 1。必须同时看到 normal 通过、日志含 `probe denied assistant insert`、blocked 的计数为 0/0 且失败原因为 `persisted reply missing after restart`。编译失败或等待超时都不能算复现。若将来变更为合并事务，应改用新的提交边界注入故障。

```go
package app

import (
	"github.com/ChinaKai/AHA2/internal/domain"
	"testing"
	"time"
)

func TestArchitectureReplyWindow(t *testing.T) {
	for _, fault := range []bool{false, true} {
		t.Run(map[bool]string{true: "blocked", false: "normal"}[fault], func(t *testing.T) {
			f, ex := newPetWorkPollFixture(t)
			task := f.task("reply-gap", domain.TaskWaitingUser, time.Hour)
			db := petWorkRaw(t, f)
			if fault {
				if _, err := db.Exec("CREATE TRIGGER deny_reply BEFORE INSERT ON messages WHEN NEW.task_id='reply-gap' AND NEW.role='assistant' BEGIN SELECT RAISE(ABORT,'probe denied assistant insert'); END"); err != nil {
					t.Fatal(err)
				}
			}
			ex.next.Store(&petWorkTestReply{text: "synthetic reply"})
			turn, err := f.service.SubmitOwnerWebMessageWithAttachments(f.ctx, task.ID, "main", "synthetic request", nil)
			if err != nil {
				t.Fatal(err)
			}
			waitRoundReceipt(t, "settled", func() bool {
				it, err := f.database.Task(f.ctx, task.ID)
				return err == nil && it.Status == domain.TaskWaitingUser
			})
			if fault {
				if _, err := db.Exec("DROP TRIGGER deny_reply"); err != nil {
					t.Fatal(err)
				}
			}
			db.Close()
			restartRoundService(t, f, ex)
			checkRoundSettled(t, f, task.ID, domain.TaskWaitingUser, 1)
			got, err := f.database.Turn(f.ctx, turn.ID)
			if err != nil || got.Status != domain.TurnSucceeded || got.Result != "synthetic reply" {
				t.Fatalf("turn status=%s err=%v", got.Status, err)
			}
			db = petWorkRaw(t, f)
			var msg, final int
			if err := db.QueryRow("SELECT (SELECT count(*) FROM messages WHERE turn_id=? AND role='assistant'),(SELECT count(*) FROM conversation_items WHERE turn_id=? AND route_kind='turn_result')", turn.ID, turn.ID).Scan(&msg, &final); err != nil {
				t.Fatal(err)
			}
			t.Logf("after restart: task=waiting_user turn=%s result=present assistant=%d turn_result=%d", got.Status, msg, final)
			if msg != 1 || final != 1 {
				t.Error("persisted reply missing after restart")
			}
		})
	}
}
```
