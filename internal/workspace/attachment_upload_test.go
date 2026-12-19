package workspace

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
	"golang.org/x/crypto/ssh/knownhosts"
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

func TestWorkspaceAttachmentUploadRejectsWindowsSSHBeforeDial(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().(*net.TCPAddr)

	// Give a regression a valid SSH preflight so an attempted dial reaches
	// the listener instead of failing early on missing fixture credentials.
	sshHome := t.TempDir()
	sshDir := filepath.Join(sshHome, ".ssh")
	if err := os.Mkdir(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	signer, _ := newSSHKeyPair(t)
	hostKey := knownhosts.Line([]string{address.String()}, signer.PublicKey())
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(hostKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", sshHome)
	} else {
		t.Setenv("HOME", sshHome)
	}
	item := agentProxyTestWorkspace(address.IP.String(), address.Port)
	item.Platform = "windows/amd64"

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	readStarted := false
	// A slash-absolute fixture path also passes the POSIX SSH path guard
	// if the Windows gate is accidentally removed.
	err = StreamWorkspaceAttachment(ctx, item, "/fixture", "task-a", "main", "report.txt", 200<<20,
		func(_ context.Context, _ string, source io.Reader) error {
			readStarted = true
			_, err := io.Copy(io.Discard, source)
			return err
		})
	if !errors.Is(err, ErrAttachmentUploadUnsupported) || readStarted {
		t.Errorf("Windows SSH upload error=%v, reader started=%t", err, readStarted)
	}
	if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	connection, err := listener.AcceptTCP()
	if err == nil {
		connection.Close()
		t.Fatal("Windows SSH upload made a connection")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("checking for an SSH connection: %v", err)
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

func TestStreamWorkspaceAttachmentWithTimeoutHonorsCallerTimeout(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "payload.bin"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	item := domain.Workspace{Transport: "native", RootPath: root}

	// Custom timeout longer than the legacy 2-minute hard cap propagates to consume.
	err := StreamWorkspaceAttachmentWithTimeout(t.Context(), item, root, "task-a", "main", "payload.bin", 1024, 5*time.Minute,
		func(ctx context.Context, _ string, source io.Reader) error {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("expected deadline on stream context")
			}
			if remaining := time.Until(deadline); remaining < 4*time.Minute {
				t.Fatalf("expected >4m remaining deadline, got %s", remaining)
			}
			_, err := io.ReadAll(source)
			return err
		})
	if err != nil {
		t.Fatalf("long timeout stream failed: %v", err)
	}

	// Short custom timeout also propagates accurately.
	err = StreamWorkspaceAttachmentWithTimeout(t.Context(), item, root, "task-a", "main", "payload.bin", 1024, 300*time.Millisecond,
		func(ctx context.Context, _ string, source io.Reader) error {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("expected deadline on stream context")
			}
			if remaining := time.Until(deadline); remaining <= 0 || remaining > time.Second {
				t.Fatalf("expected short remaining deadline <=1s, got %s", remaining)
			}
			_, err := io.ReadAll(source)
			return err
		})
	if err != nil {
		t.Fatalf("short timeout stream failed: %v", err)
	}
}
