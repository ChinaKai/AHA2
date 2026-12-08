package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

func TestTurnRecoveryStopsPriorWorktreeProcessBeforeExecutor(t *testing.T) {
	const taskTitle = "恢复进程清理"
	staleExited := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	executor := workspaceLoginTestExecutor(func(turnCtx context.Context, request ExecutionRequest) (ExecutionResult, error) {
		if request.Task.Title != taskTitle {
			return ExecutionResult{Reply: "no action"}, nil
		}
		if request.Turn.Sequence > 1 {
			select {
			case <-staleExited:
				return ExecutionResult{Reply: "recovered"}, nil
			case <-time.After(time.Second):
				return ExecutionResult{}, errors.New("prior backend still owns the workdir")
			}
		}
		dir := request.Task.TaskWorkspacePath
		if dir == "" {
			dir = request.Workspace.RootPath
		}
		started := make(chan struct{}, 1)
		staleCtx := workspacepkg.WithTurnProcessScope(ctx, request.Task.ID, request.Turn.AgentID, dir)
		go func() {
			defer close(staleExited)
			_, _ = (workspacepkg.LocalRunner{}).Run(staleCtx, workspacepkg.Command{
				Executable: "sh", Args: []string{"-c", "echo ready; exec sleep 30"},
				Dir: dir, KillTree: true,
			}, func(string) { started <- struct{}{} })
		}()
		select {
		case <-started:
			return ExecutionResult{}, errors.New("backend transport disconnected")
		case <-staleExited:
			return ExecutionResult{}, errors.New("test backend did not start")
		case <-turnCtx.Done():
			return ExecutionResult{}, turnCtx.Err()
		}
	})
	fixture := newPetTaskFixtureWithExecutor(t, executor)
	task := setupPetAttachmentTask(t, fixture, taskTitle)
	first, err := fixture.service.PetSendTaskMessage(fixture.ctx, PetSendTaskMessageInput{TaskID: task.ID, Content: "start"})
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, fixture.database, first.ID, domain.TurnFailed)
	waitForRoundSettled(t, fixture.database, first.RoundID)
	select {
	case <-staleExited:
		t.Fatal("the failed Turn did not leave a process to recover")
	default:
	}
	recovery, err := fixture.service.PetSendTaskMessage(fixture.ctx, PetSendTaskMessageInput{TaskID: task.ID, Content: "resume"})
	if err != nil {
		t.Fatal(err)
	}
	waitForTurn(t, fixture.database, recovery.ID, domain.TurnSucceeded)
}
