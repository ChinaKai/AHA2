package workspace

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ChinaKai/AHA2/internal/domain"
	"golang.org/x/crypto/ssh"
)

const MaxAttachmentUploadPath = 4096

var (
	ErrAttachmentUploadPath        = errors.New("invalid workspace attachment path")
	ErrAttachmentUploadSource      = errors.New("workspace attachment source is unavailable or unsafe")
	ErrAttachmentUploadSize        = errors.New("invalid workspace attachment size")
	ErrAttachmentUploadInterrupted = errors.New("workspace attachment stream interrupted")
	ErrAttachmentUploadUnsupported = errors.New("workspace attachment upload is unsupported")
)

// StreamWorkspaceAttachment resolves a Task-relative path on the execution
// host with the default two-minute stream timeout. The reader only reaches EOF
// after the producer confirms success.
func StreamWorkspaceAttachment(ctx context.Context, item domain.Workspace, workDir, taskID, agentID, relativePath string, limit int64, consume func(context.Context, string, io.Reader) error) error {
	return StreamWorkspaceAttachmentWithTimeout(ctx, item, workDir, taskID, agentID, relativePath, limit, 2*time.Minute, consume)
}

// StreamWorkspaceAttachmentWithTimeout resolves a Task-relative path on the
// execution host using timeout (defaulting to two minutes when <= 0).
func StreamWorkspaceAttachmentWithTimeout(ctx context.Context, item domain.Workspace, workDir, taskID, agentID, relativePath string, limit int64, timeout time.Duration, consume func(context.Context, string, io.Reader) error) error {
	parts, err := attachmentUploadPath(relativePath, taskID, agentID)
	if err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var produce func(io.Writer) error
	switch runner := RunnerFor(item).(type) {
	case LocalRunner:
		produce = func(out io.Writer) error {
			return streamLocalAttachment(ctx, workDir, parts, limit, out)
		}
	case *SSHRunner:
		if IsWindowsWorkspace(item) {
			return ErrAttachmentUploadUnsupported
		}
		if !path.IsAbs(workDir) {
			return ErrAttachmentUploadSource
		}
		args := attachmentUploadArgs(workDir, limit, parts)
		produce = func(out io.Writer) error {
			return runner.streamAttachment(ctx, args, out)
		}
	case WSLRunner:
		if !path.IsAbs(workDir) {
			return ErrAttachmentUploadSource
		}
		args := attachmentUploadArgs(workDir, limit, parts)
		produce = func(out io.Writer) error {
			command := exec.CommandContext(ctx, findWSLExecutable(), append([]string{"-d", runner.Distro, "-e", "python3"}, args...)...)
			command.Env = wslHostEnvironment()
			command.Stdout = out
			err := command.Run()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return attachmentUploadExit(ctx, exit.ExitCode())
			}
			if errors.Is(err, exec.ErrNotFound) {
				return ErrAttachmentUploadUnsupported
			}
			return attachmentUploadProcessError(ctx, err)
		}
	default:
		return ErrAttachmentUploadUnsupported
	}

	reader, writer := io.Pipe()
	stop := context.AfterFunc(ctx, func() { _ = writer.CloseWithError(ctx.Err()) })
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = writer.CloseWithError(produce(writer))
	}()
	err = consume(ctx, parts[len(parts)-1], reader)
	_ = reader.Close()
	cancel()
	<-done
	return err
}

func attachmentUploadPath(value, taskID, agentID string) ([]string, error) {
	if value == "" || len(value) > MaxAttachmentUploadPath || strings.ContainsAny(value, `\:`) ||
		strings.ContainsFunc(value, unicode.IsControl) {
		return nil, ErrAttachmentUploadPath
	}
	parts := strings.Split(value, "/")
	for index, part := range parts {
		if part == "" || part == "." || part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") ||
			strings.EqualFold(part, ".git") || strings.EqualFold(part, ".aha2-worktrees") ||
			(index != 0 && strings.EqualFold(part, ahaContextDirectoryName)) {
			return nil, ErrAttachmentUploadPath
		}
	}
	// Runtime state can contain credentials. The only uploadable context files
	// are deliverables placed in this Agent's scratch.
	if strings.EqualFold(parts[0], ahaContextDirectoryName) &&
		(len(parts) < 5 || parts[1] != taskID || parts[2] != scratchDirectoryName || parts[3] != agentID) {
		return nil, ErrAttachmentUploadPath
	}
	return parts, nil
}

func attachmentUploadArgs(workDir string, limit int64, parts []string) []string {
	return append([]string{"-I", "-c", attachmentUploadPython, workDir, strconv.FormatInt(limit, 10)}, parts...)
}

func (runner *SSHRunner) streamAttachment(ctx context.Context, args []string, out io.Writer) error {
	client, err := runner.dial(ctx)
	if err != nil {
		return attachmentUploadProcessError(ctx, err)
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	session, err := client.NewSession()
	if err != nil {
		return attachmentUploadProcessError(ctx, err)
	}
	defer session.Close()
	session.Stdout = out
	command := "exec python3"
	for _, arg := range args {
		command += " " + shellQuote(arg)
	}
	err = session.Run(command)
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return attachmentUploadExit(ctx, exit.ExitStatus())
	}
	return attachmentUploadProcessError(ctx, err)
}

func attachmentUploadProcessError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ErrAttachmentUploadInterrupted
	}
	return nil
}

func attachmentUploadExit(ctx context.Context, code int) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch code {
	case 65:
		return ErrAttachmentUploadSource
	case 66:
		return ErrAttachmentUploadSize
	case 127:
		return ErrAttachmentUploadUnsupported
	default:
		return ErrAttachmentUploadInterrupted
	}
}

func copyLocalAttachment(ctx context.Context, file *os.File, size, limit int64, out io.Writer) error {
	if size < 1 || size > limit {
		return ErrAttachmentUploadSize
	}
	source := scratchAttachmentReader{ctx: ctx, source: file}
	if _, err := io.CopyN(out, source, size); err != nil {
		return attachmentUploadProcessError(ctx, err)
	}
	var extra [1]byte
	if _, err := io.ReadFull(source, extra[:]); err != io.EOF {
		if err == nil && size == limit {
			return ErrAttachmentUploadSize
		}
		return attachmentUploadProcessError(ctx, ErrAttachmentUploadInterrupted)
	}
	return ctx.Err()
}

const attachmentUploadPython = `
import os, stat, sys

root, limit, *parts = sys.argv[1:]
limit = int(limit)
directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
try:
    directory = os.open(root.rstrip('/') or '/', directory_flags)
    for part in parts[:-1]:
        child = os.open(part, directory_flags, dir_fd=directory)
        os.close(directory)
        directory = child
    name = parts[-1]
    before = os.stat(name, dir_fd=directory, follow_symlinks=False)
    if not stat.S_ISREG(before.st_mode) or before.st_nlink != 1:
        sys.exit(65)
    handle = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_NOCTTY, dir_fd=directory)
    opened = os.fstat(handle)
    if not os.path.samestat(before, opened) or not stat.S_ISREG(opened.st_mode) or opened.st_nlink != 1:
        sys.exit(65)
except OSError:
    sys.exit(65)

size = opened.st_size
if not 0 < size <= limit:
    sys.exit(66)
with os.fdopen(handle, 'rb') as source:
    remaining = size
    while remaining:
        chunk = source.read(min(32768, remaining))
        if not chunk:
            sys.exit(67)
        sys.stdout.buffer.write(chunk)
        remaining -= len(chunk)
    if source.read(1):
        sys.exit(66 if size == limit else 67)
`
