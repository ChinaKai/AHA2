package hostedapp

import (
	"archive/tar"
	"bytes"
	"context"
	"embed"
	"encoding/binary"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

//go:embed image/Dockerfile image/session.sh image/stream.py
var files embed.FS

const label = "io.aha2.hosted-app"

type Docker struct{}

func (Docker) Location() string {
	if runtime.GOOS == "windows" {
		return "wsl"
	}
	return "linux"
}

// Do not inherit DOCKER_HOST, a remote context, or WSLENV. No shell, workspace
// directory, user-supplied arguments or host mounts enter the guest.
func command(ctx context.Context, args ...string) *exec.Cmd {
	args = append([]string{"--host=unix:///var/run/docker.sock"}, args...)
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		root := os.Getenv("SystemRoot")
		cmd = exec.CommandContext(ctx, filepath.Join(root, "System32", "wsl.exe"), append([]string{"--cd", "/", "--exec", "/usr/bin/docker"}, args...)...)
		cmd.Env = []string{"SystemRoot=" + root}
	} else {
		cmd = exec.CommandContext(ctx, "docker", args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func output(ctx context.Context, in io.Reader, args ...string) (string, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return "", ErrDocker
	}
	cmd := command(ctx, args...)
	cmd.Stdin = in
	// Never forward stderr, container logs or CLI diagnostics to the browser.
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if err != nil {
		return "", ErrDocker
	}
	return strings.TrimSpace(string(out)), nil
}

func short(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return output(ctx, nil, args...)
}

func name(i Instance) string     { return "aha2-app-" + i.ID }
func volume(i Instance) string   { return name(i) + "-home" }
func network(i Instance) string  { return name(i) + "-net" }
func identity(i Instance) string { return i.ID + "." + i.Template }
func tag(i Instance) string      { return label + "=" + identity(i) }

var containerID = regexp.MustCompile("^[a-f0-9]{64}$")

// Resolve names to immutable IDs, verify the instance labels and actual mount
// before doing anything to a container. A name collision never grants control.
func container(ctx context.Context, i Instance) (string, bool, error) {
	id, err := short(ctx, "container", "ls", "--all", "--no-trunc", "--quiet", "--filter", "name=^/"+name(i)+"$")
	if err != nil || id == "" {
		return "", false, err
	}
	if !containerID.MatchString(id) {
		return "", false, ErrConflict
	}
	info, err := short(ctx, "container", "inspect", "--format", `{{index .Config.Labels "io.aha2.hosted-app"}} {{.State.Running}} {{len .Mounts}} {{range .Mounts}}{{.Type}} {{.Name}} {{.Destination}}{{end}}`, id)
	if err != nil {
		return "", false, err
	}
	fields := strings.Fields(info)
	if len(fields) != 6 || fields[0] != identity(i) || fields[2] != "1" || fields[3] != "volume" || fields[4] != volume(i) || fields[5] != "/home/app" {
		return "", false, ErrConflict
	}
	return id, fields[1] == "true", nil
}

func (Docker) Running(ctx context.Context, i Instance) (bool, error) {
	_, running, err := container(ctx, i)
	return running, err
}

func (Docker) Prepare(ctx context.Context, i Instance, prepared bool) error {
	arch, err := short(ctx, "version", "--format", "{{.Server.Os}}/{{.Server.Arch}}")
	if err != nil {
		return err
	}
	if arch != "linux/amd64" && !(i.Template == "editor" && arch == "linux/arm64") {
		return ErrArch
	}
	if !prepared {
		if _, err = short(ctx, "volume", "create", "--label", tag(i), volume(i)); err != nil {
			return err
		}
	}
	// The persistent marker prevents a changed WSL distro, lost volume or wrong
	// daemon from silently replacing an existing home with an empty one.
	metadata, err := short(ctx, "volume", "inspect", "--format", `{{index .Labels "io.aha2.hosted-app"}} {{.Driver}} {{if .Options}}1{{else}}0{{end}}`, volume(i))
	if err != nil || metadata != identity(i)+" local 0" {
		return ErrConflict
	}
	if i.Template == "wechat" {
		existing, err := short(ctx, "network", "ls", "--filter", "name=^"+network(i)+"$", "--format", "{{.Name}}")
		if err != nil {
			return err
		}
		if existing == "" {
			if _, err = short(ctx, "network", "create", "--driver", "bridge", "--label", tag(i), network(i)); err != nil {
				return err
			}
		}
		owner, err := short(ctx, "network", "inspect", "--format", `{{index .Labels "io.aha2.hosted-app"}} {{.Driver}}`, network(i))
		if err != nil || owner != identity(i)+" bridge" {
			return ErrConflict
		}
	}
	return nil
}

func buildContext() (*bytes.Buffer, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, path := range []string{"Dockerfile", "session.sh", "stream.py"} {
		data, err := files.ReadFile("image/" + path)
		if err != nil {
			return nil, err
		}
		if err = tw.WriteHeader(&tar.Header{Name: path, Size: int64(len(data)), Mode: 0644}); err != nil {
			return nil, err
		}
		if _, err = tw.Write(data); err != nil {
			return nil, err
		}
	}
	return &buf, tw.Close()
}

func runArgs(i Instance, image string) []string {
	net := "none"
	if i.Template == "wechat" {
		net = network(i)
	}
	return []string{"run", "--detach", "--pull=never", "--init", "--name", name(i), "--label", tag(i),
		"--user", "1000:1000", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--network", net, "--cpus", "2", "--memory", "2g", "--pids-limit", "512", "--shm-size", "256m",
		"--log-driver", "none", "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777",
		"--mount", "type=volume,source=" + volume(i) + ",target=/home/app", image}
}

func (Docker) Start(ctx context.Context, i Instance) error {
	id, running, err := container(ctx, i)
	if err != nil || running {
		return err
	}
	if id == "" {
		archive, err := buildContext()
		if err != nil {
			return ErrBuild
		}
		image, err := output(ctx, archive, "build", "--quiet", "--target", i.Template, "-")
		if err != nil || !strings.HasPrefix(image, "sha256:") || !containerID.MatchString(strings.TrimPrefix(image, "sha256:")) {
			return ErrBuild
		}
		id, err = output(ctx, nil, runArgs(i, image)...)
		if err != nil || !containerID.MatchString(id) {
			return ErrLaunch
		}
	} else if _, err = short(ctx, "start", id); err != nil {
		return ErrLaunch
	}
	// X startup is asynchronous. Wait for a mapped application window, not
	// just a running PID. The probe prints no window titles or user data.
	ready, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	if _, err = output(ready, nil, "exec", id, "python3", "-I", "-B", "/opt/aha/stream.py", "--ready"); err != nil {
		return ErrLaunch
	}
	return nil
}

func (Docker) Stop(ctx context.Context, i Instance) error {
	id, running, err := container(ctx, i)
	if err != nil || !running {
		return err
	}
	_, err = output(ctx, nil, "stop", "--time", "8", id)
	return err
}

type process struct {
	cmd *exec.Cmd
	io.ReadCloser
	io.WriteCloser
}

func (p *process) Close() error {
	p.WriteCloser.Close()
	return p.ReadCloser.Close()
}

func (p *process) Wait() error { return p.cmd.Wait() }

func (Docker) Connect(ctx context.Context, i Instance) (Pipe, error) {
	id, running, err := container(ctx, i)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, ErrStopped
	}
	cmd := command(ctx, "exec", "-i", id, "python3", "-I", "-B", "/opt/aha/stream.py")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, ErrStream
	}
	// Give the guest EOF so it can release held keys. WaitDelay still bounds
	// shutdown if the CLI or WSL fails to propagate the disconnect.
	cmd.Cancel = in.Close
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, ErrStream
	}
	if cmd.Start() != nil {
		in.Close()
		out.Close()
		return nil, ErrStream
	}
	return &process{cmd, out, in}, nil
}

// ReadFrame accepts only dimension-limited JPEG data from the untrusted guest.
func ReadFrame(r io.Reader) ([]byte, error) {
	var size uint32
	if binary.Read(r, binary.BigEndian, &size) != nil || size == 0 || size > 4<<20 {
		return nil, ErrStream
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, ErrStream
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 1280 || cfg.Height != 800 {
		return nil, ErrStream
	}
	return data, nil
}
