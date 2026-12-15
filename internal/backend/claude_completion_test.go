package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ChinaKai/AHA2/internal/workspace"
)

type claudeExitRunner func(context.Context, workspace.Command, workspace.LineHandler) (workspace.Result, error)

func (r claudeExitRunner) Run(ctx context.Context, cmd workspace.Command, line workspace.LineHandler) (workspace.Result, error) {
	if line == nil { // no transcript
		return workspace.Result{}, nil
	}
	return r(ctx, cmd, line)
}
func (claudeExitRunner) StreamsInput() bool { return true }

const (
	claudeDone       = `{"type":"result","subtype":"success","result":"done","session_id":"test","usage":{"output_tokens":4}}`
	claudeToolStart  = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool","name":"Bash"}]}}`
	claudeToolFinish = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool"}]}}`
)

func TestClaudeExitGraceNeedsSuccessfulResult(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  error
	}{
		{"silent", nil, ErrBackendIdleTimeout},
		{"partial", []string{`{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}`}, ErrBackendIdleTimeout},
		{"empty", []string{`{"type":"result","subtype":"success","result":"   "}`}, ErrBackendIdleTimeout},
		{"blocked", []string{`{"type":"result","subtype":"success","terminal_reason":"blocking_limit","result":"no"}`}, ErrBackendIdleTimeout},
		{"error", []string{`{"type":"result","subtype":"success","is_error":true,"result":"failed"}`}, ErrBackendIdleTimeout},
		{"malformed", []string{`{"type":"result","subtype":"success","isError":"true","result":"failed"}`}, ErrBackendIdleTimeout},
		{"conflicting", []string{`{"type":"result","subtype":"success","errors":["failed"],"result":"failed"}`}, ErrBackendIdleTimeout},
		{"missing tool ID", []string{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"}]}}`, claudeDone}, ErrBackendToolIdleTimeout},
		{"unfinished", []string{claudeToolStart, claudeDone}, ErrBackendToolIdleTimeout},
		{"late tool", []string{claudeDone, claudeToolStart}, ErrBackendToolIdleTimeout},
		{"finished", []string{claudeToolStart, claudeDone, claudeToolFinish}, nil},
		{"duplicate", []string{claudeDone, claudeDone}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				adapter := Claude{IdleWarning: time.Second, IdleTimeout: 15 * time.Second, ToolIdleTimeout: 20 * time.Second}
				start := time.Now()
				runner := claudeExitRunner(func(ctx context.Context, cmd workspace.Command, line workspace.LineHandler) (workspace.Result, error) {
					if !cmd.KillTree {
						t.Fatal("no tree cleanup")
					}
					for _, s := range tc.lines {
						line(s)
					}
					<-ctx.Done()
					return workspace.Result{ExitCode: -1, ProcessTreeStopped: true}, ctx.Err()
				})
				cleanups, usage, finals, stalls := 0, 0, 0, 0
				result, err := adapter.Execute(t.Context(), Request{Runner: runner}, func(event Event) {
					switch event.Type {
					case "claude_exit_grace_expired":
						cleanups++
					case "agent_usage":
						usage++
					case "agent_message":
						if event.Data["final"] == true {
							finals++
						}
					case "agent_stalled", "agent_idle_timeout":
						stalls++
					}
				})
				if !errors.Is(err, tc.want) {
					t.Fatalf("err=%v want %v", err, tc.want)
				}
				if tc.want == nil {
					if result.ExitCode != 0 || result.Reply != "done" || time.Since(start) != defaultClaudeExitGrace || cleanups != 1 || usage != 1 || finals != 1 || stalls != 0 {
						t.Fatalf("result=%+v elapsed=%v cleanup=%d usage=%d finals=%d stalls=%d", result, time.Since(start), cleanups, usage, finals, stalls)
					}
				} else if cleanups != 0 || (tc.want == ErrBackendIdleTimeout && finals != 0) {
					t.Fatalf("cleanup=%d finals=%d", cleanups, finals)
				}
			})
		})
	}
}

func TestClaudeExitGraceReplayedInputNeedsItsOwnResult(t *testing.T) {
	for _, mode := range []string{"delayed reply", "late replay", "no reply", "no replay"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				inbox := newFakeLiveInbox(LiveBatch{IDs: []string{"live"}, Text: "follow-up"})
				adapter := Claude{LivePoll: time.Second, LiveReplayGrace: 8 * time.Second, ExitGrace: 3 * time.Second, IdleTimeout: time.Minute}
				runner := claudeExitRunner(func(ctx context.Context, cmd workspace.Command, line workspace.LineHandler) (workspace.Result, error) {
					var batch fakeClaudeInput
					if json.Unmarshal([]byte(<-cmd.Input), &batch) != nil {
						t.Fatal("no input")
					}
					line(claudeDone)
					start := time.Now()
					if mode == "no replay" {
						if _, ok := <-cmd.Input; ok || time.Since(start) != adapter.LiveReplayGrace {
							t.Fatal("wrong replay window")
						}
						<-ctx.Done()
						if time.Since(start) != adapter.LiveReplayGrace+adapter.ExitGrace {
							t.Fatal("wrong exit window")
						}
					} else {
						time.Sleep(5 * time.Second)
						if mode == "late replay" {
							time.Sleep(4 * time.Second)
						}
						replay := fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":%q}`, batch.UUID)
						line(replay)
						line(replay)
						line(claudeDone) // delayed duplicate from the first step
						time.Sleep(12 * time.Second)
						if ctx.Err() != nil {
							t.Fatal("old timer cancelled a replayed step")
						}
						if mode != "no reply" {
							line(`{"type":"result","subtype":"success","uuid":"second","result":"follow-up answer"}`)
							start = time.Now()
						}
						<-ctx.Done()
						if mode != "no reply" && time.Since(start) != adapter.ExitGrace {
							t.Fatal("second answer had no exit grace")
						}
					}
					return workspace.Result{ProcessTreeStopped: true}, ctx.Err()
				})
				result, err := adapter.Execute(t.Context(), Request{Runner: runner, LiveInbox: inbox}, nil)
				_, acks := inbox.snapshot()
				if len(acks) != 1 || acks[0] != fmt.Sprintf("live=%t", mode != "no replay") {
					t.Fatalf("acks=%v", acks)
				}
				if mode == "no reply" {
					if !errors.Is(err, ErrBackendIdleTimeout) || result.Reply != "done" {
						t.Fatalf("unanswered: %+v %v", result, err)
					}
				} else if err != nil || (mode != "no replay" && result.Reply != "follow-up answer") || (mode == "no replay" && result.Reply != "done") {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			})
		})
	}
}

func TestClaudeExitGracePreservesFailuresAndCancellation(t *testing.T) {
	for _, mode := range []string{"normal", "nonzero", "error result", "empty result", "transport", "cancel first", "cancel during cleanup", "cleanup error", "joined failure", "late failure", "concurrent nonzero"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				runner := claudeExitRunner(func(run context.Context, cmd workspace.Command, line workspace.LineHandler) (workspace.Result, error) {
					line(claudeDone)
					switch mode {
					case "nonzero":
						return workspace.Result{ExitCode: 7, Stderr: "failed"}, nil
					case "error result":
						line(`{"type":"result","subtype":"error_during_execution","errors":["later error"]}`)
					case "empty result":
						line(`{"type":"result","subtype":"success","result":" "}`)
					case "transport":
						return workspace.Result{}, errors.New("disconnected")
					case "cancel first":
						cancel()
					case "cancel during cleanup":
						<-run.Done()
						cancel()
						return workspace.Result{}, run.Err()
					case "joined failure":
						<-run.Done()
						return workspace.Result{}, errors.Join(run.Err(), errors.New("failed"))
					case "late failure":
						<-run.Done()
						line(`{"type":"result","subtype":"error_during_execution","errors":["late failure"]}`)
						return workspace.Result{}, run.Err()
					case "concurrent nonzero":
						<-run.Done()
						return workspace.Result{ExitCode: 7, ProcessTreeStopped: true}, run.Err()
					case "cleanup error":
						<-run.Done()
						return workspace.Result{}, errors.New("cleanup unavailable")
					}
					return workspace.Result{}, nil
				})
				result, err := (Claude{}).Execute(ctx, Request{Runner: runner}, nil)
				if result.Reply != "done" || (mode == "normal") != (err == nil) || strings.HasPrefix(mode, "cancel") != errors.Is(err, context.Canceled) {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			})
		})
	}
}

func TestClaudeResultIdentityAcrossReplay(t *testing.T) {
	const first = `{"type":"result","subtype":"success","session_id":"s","result":"same","duration":1,"duration_api_ms":10,"usage":{"output_tokens":3}}`
	const again = `{"type":"result","subtype":"success","session_id":"s","result":"same","duration":2,"duration_api_ms":30,"usage":{"output_tokens":3}}`
	const assistant = `{"type":"assistant","message":{"id":"msg1","content":[{"type":"text","text":"same"}]}}`
	const failure = `{"type":"result","subtype":"error_during_execution","errors":["later failure"]}`
	for _, tc := range []struct {
		name, initial, echo, result, wantErr string
		want                                 int
	}{
		{"old frame", first, "", again, "replayed input", 1},
		{"repeated assistant", first, assistant, again, "replayed input", 1},
		{"new assistant", first, strings.Replace(assistant, "msg1", "msg2", 1), again, "", 2},
		{"unnumbered assistant", first, `{"type":"assistant","message":{"content":[{"type":"text","text":"same"}]}}`, again, "", 2},
		{"different step", first, "", strings.Replace(again, `"duration":2`, `"num_turns":2`, 1), "", 2},
		{"different UUIDs", strings.Replace(first, `"duration":1`, `"uuid":"a"`, 1), "", strings.Replace(again, `"duration":2`, `"uuid":"b"`, 1), "", 2},
		{"same UUID", strings.Replace(first, `"duration":1`, `"uuid":"a"`, 1), strings.Replace(assistant, "msg1", "msg2", 1), strings.Replace(again, `"duration":2`, `"uuid":"a"`, 1), "replayed input", 1},
		{"real failure", first, "", failure, "later failure", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbox := newFakeLiveInbox(LiveBatch{IDs: []string{"live"}, Text: "question"})
			runner := claudeExitRunner(func(ctx context.Context, cmd workspace.Command, line workspace.LineHandler) (workspace.Result, error) {
				var input fakeClaudeInput
				if err := json.Unmarshal([]byte(<-cmd.Input), &input); err != nil {
					t.Fatal(err)
				}
				line(assistant)
				line(tc.initial)
				line(fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":%q}`, input.UUID))
				if tc.echo != "" {
					line(tc.echo)
				}
				line(tc.result)
				line(tc.result)
				return workspace.Result{}, nil
			})
			var usages, finals int
			res, err := (Claude{LivePoll: time.Millisecond}).Execute(t.Context(), Request{Runner: runner, LiveInbox: inbox}, func(e Event) {
				if e.Type == "agent_usage" {
					usages++
				}
				if e.Type == "agent_message" && e.Data["final"] == true {
					finals++
				}
			})
			if (tc.wantErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.wantErr) || res.Reply != "same" || finals != tc.want || usages != tc.want {
				t.Fatalf("reply=%q err=%v finals=%d usage=%d", res.Reply, err, finals, usages)
			}
		})
	}
}
