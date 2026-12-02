package workspace

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestWorkspaceAttachmentUpload(t *testing.T) {
	for _, transport := range []string{"native", "ssh"} {
		t.Run(transport, func(t *testing.T) {
			item := domain.Workspace{Transport: transport}
			if transport == "ssh" {
				if runtime.GOOS == "windows" {
					t.Skip("SSH fixture requires a POSIX shell")
				}
				if _, err := exec.LookPath("python3"); err != nil {
					t.Skip("SSH fixture requires Python 3")
				}
				host, port := startExecSSHServer(t)
				item = agentProxyTestWorkspace(host, port)
			}
			root, outside := t.TempDir(), t.TempDir()
			subdir := filepath.Join(root, "results")
			scratch := filepath.Join(root, ".aha2-context", "task-a", "scratch", "main")
			for _, dir := range []string{subdir, scratch} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			name := "数据 $(false) 'result'.bin"
			data := bytes.Repeat([]byte{0, 1, 10, 255}, 20000)
			for file, content := range map[string][]byte{
				filepath.Join(subdir, name):           data,
				filepath.Join(scratch, "deliverable"): data,
				filepath.Join(root, "empty"):          nil,
				filepath.Join(outside, "outside.bin"): data,
			} {
				if err := os.WriteFile(file, content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			read := func(path string, limit int64) (string, []byte, error) {
				var name string
				var data []byte
				err := StreamWorkspaceAttachment(t.Context(), item, root, "task-a", "main", path, limit,
					func(_ context.Context, base string, source io.Reader) error {
						name = base
						var err error
						data, err = io.ReadAll(source)
						return err
					})
				return name, data, err
			}
			for _, rel := range []string{"results/" + name, ".aha2-context/task-a/scratch/main/deliverable"} {
				base, content, err := read(rel, int64(len(data)))
				if err != nil || base != filepath.Base(rel) || !bytes.Equal(content, data) {
					t.Fatalf("read %q: name=%q bytes=%d err=%v", rel, base, len(content), err)
				}
			}
			for _, rel := range []string{"", "/etc/hosts", "../outside", "results/../empty", "results//file",
				"C:/file", `results\file`, "file\x00", ".aha2-context/runtime/config",
				".aha2-context/task-a/scratch/other/file", ".git/config", ".aha2-worktrees/other/file", strings.Repeat("x", MaxAttachmentUploadPath+1)} {
				if _, _, err := read(rel, int64(len(data))); !errors.Is(err, ErrAttachmentUploadPath) {
					t.Errorf("invalid path %q: %v", rel, err)
				}
			}
			for _, rel := range []string{"results/" + name, "empty"} {
				if _, data, err := read(rel, 8); !errors.Is(err, ErrAttachmentUploadSize) || len(data) != 0 {
					t.Errorf("invalid size for %q: %d bytes; err=%v", rel, len(data), err)
				}
			}
			unsafe := []string{"results", "missing"}
			for link, target := range map[string]string{
				"outside-file": filepath.Join(outside, "outside.bin"),
				"outside-dir":  outside,
				"inside-file":  filepath.Join(subdir, name),
			} {
				if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
					if runtime.GOOS == "windows" {
						t.Log("symlinks require Windows developer mode or elevated privileges")
						continue
					}
					t.Fatal(err)
				}
				if link == "outside-dir" {
					link += "/outside.bin"
				}
				unsafe = append(unsafe, link)
			}
			if err := os.Link(filepath.Join(outside, "outside.bin"), filepath.Join(root, "hardlink")); err != nil {
				t.Fatal(err)
			}
			unsafe = append(unsafe, "hardlink")
			if runtime.GOOS != "windows" {
				if err := exec.Command("mkfifo", filepath.Join(root, "fifo")).Run(); err != nil {
					t.Fatal(err)
				}
				unsafe = append(unsafe, "fifo")
			}
			for _, rel := range unsafe {
				if _, data, err := read(rel, 1<<20); !errors.Is(err, ErrAttachmentUploadSource) || len(data) != 0 {
					t.Errorf("unsafe source %q: %d bytes; err=%v", rel, len(data), err)
				}
			}
			want := errors.New("consumer stopped")
			err := StreamWorkspaceAttachment(t.Context(), item, root, "task-a", "main", "results/"+name, int64(len(data)),
				func(context.Context, string, io.Reader) error { return want })
			if err != want {
				t.Fatalf("early consumer return: %v", err)
			}
		})
	}
}

func TestSSHAttachmentUploadRequiresSuccessfulExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SSH fixture requires a POSIX shell")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\nprintf 'partial-stream'\nexit 67\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	host, port := startExecSSHServer(t)
	err := StreamWorkspaceAttachment(t.Context(), agentProxyTestWorkspace(host, port), t.TempDir(), "task-a", "main", "report.bin", 1<<20,
		func(_ context.Context, _ string, source io.Reader) error {
			payload, err := io.ReadAll(source)
			if string(payload) != "partial-stream" {
				t.Errorf("transfer produced %d bytes", len(payload))
			}
			return err
		})
	if !errors.Is(err, ErrAttachmentUploadInterrupted) {
		t.Fatalf("unsuccessful remote exit became a successful copy: %v", err)
	}
}
