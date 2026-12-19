package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
)

const (
	maxScratchSubdirBytes   = 128
	maxScratchFilenameBytes = 180
	maxScratchStreamTimeout = 10 * time.Minute
)

type ScratchStreamRequest struct {
	Subdirs      []string
	Filename     string
	ExpectedSize int64 // >= 0 enforces exact byte count; -1 allows unknown length up to Limit
	Limit        int64
	// Timeout bounds the whole transfer; 0 keeps scratchAttachmentTimeout.
	// Values above maxScratchStreamTimeout are capped.
	Timeout time.Duration
}

type ScratchStreamResult struct {
	ScratchAttachment
	MediaType string `json:"media_type"`
}

// SanitizeScratchSegment strips unsafe characters and returns a single safe
// path segment suitable for scratch subdirectories (e.g., download IDs).
func SanitizeScratchSegment(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	var out strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' {
			out.WriteRune(r)
		}
	}
	cleaned := out.String()
	if cleaned == "" || len(cleaned) > maxScratchSubdirBytes {
		return "", false
	}
	return cleaned, true
}

// SanitizeScratchFilename extracts a safe single leaf filename with no path
// separators, traversal segments, leading dots, control characters, or Windows
// reserved names. Falls back to fallback (or "download.bin") when empty.
func SanitizeScratchFilename(raw, fallback string) string {
	if strings.TrimSpace(fallback) == "" {
		fallback = "download.bin"
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasSuffix(trimmed, "/") || strings.HasSuffix(trimmed, "\\") {
		return fallback
	}
	parts := strings.FieldsFunc(trimmed, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 {
		return fallback
	}
	name := strings.TrimSpace(parts[len(parts)-1])
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return -1
		}
		return r
	}, name)
	name = strings.TrimLeft(name, ". ")
	name = strings.TrimRight(name, ". ")
	if name == "" || name == "." || name == ".." {
		return fallback
	}
	if isWindowsReservedFilename(name) {
		name = "download_" + name
	}
	name = truncateFilenameUTF8(name, maxScratchFilenameBytes)
	name = strings.TrimLeft(name, ". ")
	name = strings.TrimRight(name, ". ")
	if name == "" || name == "." || name == ".." {
		return fallback
	}
	return name
}

func isWindowsReservedFilename(name string) bool {
	stem := name
	if dot := strings.IndexByte(stem, '.'); dot >= 0 {
		stem = stem[:dot]
	}
	switch strings.ToUpper(stem) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func truncateFilenameUTF8(name string, maxBytes int) string {
	if len(name) <= maxBytes {
		return name
	}
	ext := path.Ext(name)
	if len(ext) > 32 || len(ext) >= maxBytes {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	budget := maxBytes - len(ext)
	for len(stem) > budget && len(stem) > 0 {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	stem = strings.TrimRight(stem, ". ")
	if stem == "" {
		return "download" + ext
	}
	return stem + ext
}

func validScratchSubdir(segment string) bool {
	if segment == "" || len(segment) > maxScratchSubdirBytes || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") {
		return false
	}
	for _, r := range segment {
		if r == '/' || r == '\\' || r == ':' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validScratchFilename(name string) bool {
	if name == "" || len(name) > maxScratchFilenameBytes || name == "." || name == ".." ||
		strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") ||
		strings.HasPrefix(name, " ") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return false
		}
	}
	return true
}

// MaterializeScratchStream streams source into
// scratch/<agent-id>/<Subdirs...>/<Filename> on the execution host (native,
// SSH POSIX, or WSL) without buffering the full payload in memory. It computes
// SHA-256 and byte length on the fly, enforces Limit (and ExpectedSize when
// >= 0), refuses symlinks and unsafe paths, and cleans up partial files and
// newly created empty subdirectories on any failure.
func MaterializeScratchStream(ctx context.Context, item domain.Workspace, workDir, taskID, agentID string, source io.Reader, req ScratchStreamRequest) (ScratchStreamResult, error) {
	if req.Limit <= 0 || req.Limit > MaxScratchAttachmentBytes {
		return ScratchStreamResult{}, ErrScratchAttachmentTooLarge
	}
	if req.ExpectedSize > req.Limit {
		return ScratchStreamResult{ScratchAttachment: ScratchAttachment{Size: req.ExpectedSize}}, ErrScratchAttachmentTooLarge
	}
	if req.ExpectedSize < -1 {
		return ScratchStreamResult{}, ErrScratchAttachmentIntegrity
	}
	for _, sub := range req.Subdirs {
		if !validScratchSubdir(sub) {
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
	}
	if !validScratchFilename(req.Filename) {
		return ScratchStreamResult{}, ErrScratchAttachmentDestination
	}
	directory, err := AgentScratchDir(item, workDir, taskID, agentID)
	if err != nil {
		return ScratchStreamResult{}, ErrScratchAttachmentDestination
	}
	if source == nil {
		source = bytes.NewReader(nil)
	}
	baseSegments := []string{ahaContextDirectoryName, taskID, scratchDirectoryName, agentID}
	timeout := scratchAttachmentTimeout
	if req.Timeout > 0 {
		timeout = min(req.Timeout, maxScratchStreamTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	copyContent := func(destination io.Writer) (ScratchStreamResult, error) {
		return copyScratchStream(ctx, destination, source, req.Filename, req.ExpectedSize, req.Limit)
	}
	switch runner := RunnerFor(item).(type) {
	case LocalRunner:
		if !filepath.IsAbs(workDir) {
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
		return writeLocalScratchStream(ctx, workDir, baseSegments, req.Subdirs, req.Filename, copyContent)
	case *SSHRunner:
		if IsWindowsWorkspace(item) {
			return ScratchStreamResult{}, ErrScratchAttachmentUnsupported
		}
		if !path.IsAbs(workDir) {
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
		return writeRemoteScratchStream(copyContent, directory, workDir, baseSegments, req.Subdirs, req.Filename, req.ExpectedSize, req.Limit, func(input io.Reader, args []string) error {
			result, err := runner.runScriptWithStdin(ctx, `exec python3 -I -c "$@"`, append([]string{"aha-scratch-stream"}, args...), input, timeout, 1024)
			if err != nil {
				return err
			}
			if result.ExitCode == 127 {
				return ErrScratchAttachmentUnsupported
			}
			if result.ExitCode != 0 {
				return ErrScratchAttachmentDestination
			}
			return nil
		})
	case WSLRunner:
		if !path.IsAbs(workDir) {
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
		return writeRemoteScratchStream(copyContent, directory, workDir, baseSegments, req.Subdirs, req.Filename, req.ExpectedSize, req.Limit, func(input io.Reader, args []string) error {
			process := exec.CommandContext(ctx, findWSLExecutable(), append([]string{"-d", runner.Distro, "-e", "python3", "-I", "-c"}, args...)...)
			process.Env = wslHostEnvironment()
			process.Stdin = input
			err := process.Run()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var exitErr *exec.ExitError
			if errors.Is(err, exec.ErrNotFound) || errors.As(err, &exitErr) && exitErr.ExitCode() == 127 {
				return ErrScratchAttachmentUnsupported
			}
			return err
		})
	default:
		return ScratchStreamResult{}, ErrScratchAttachmentUnsupported
	}
}

type prefixSniffer struct {
	buf [512]byte
	n   int
}

func (s *prefixSniffer) Write(p []byte) (int, error) {
	if s.n < len(s.buf) {
		s.n += copy(s.buf[s.n:], p)
	}
	return len(p), nil
}

func detectScratchMediaType(filename string, sniff []byte) string {
	if ext := strings.ToLower(path.Ext(filename)); ext != "" {
		if detected := mime.TypeByExtension(ext); detected != "" {
			if parsed, _, err := mime.ParseMediaType(detected); err == nil && parsed != "" {
				return parsed
			}
		}
	}
	if len(sniff) > 0 {
		return http.DetectContentType(sniff)
	}
	return "application/octet-stream"
}

func copyScratchStream(ctx context.Context, destination io.Writer, source io.Reader, filename string, expectedSize, limit int64) (ScratchStreamResult, error) {
	hash := sha256.New()
	var sniffer prefixSniffer
	reader := scratchAttachmentReader{ctx: ctx, source: source}
	maxCopy := limit
	if expectedSize >= 0 && expectedSize < maxCopy {
		maxCopy = expectedSize
	}
	count, err := io.CopyBuffer(io.MultiWriter(destination, hash, &sniffer), io.LimitReader(reader, maxCopy), make([]byte, 32<<10))
	result := ScratchStreamResult{ScratchAttachment: ScratchAttachment{Size: count}}
	if err != nil {
		return result, err
	}
	if count == maxCopy {
		var extra [1]byte
		if _, err := io.ReadFull(reader, extra[:]); err == nil {
			if count == limit {
				return result, ErrScratchAttachmentTooLarge
			}
			return result, ErrScratchAttachmentIntegrity
		} else if err != io.EOF {
			return result, err
		}
	}
	if expectedSize >= 0 && count != expectedSize {
		return result, ErrScratchAttachmentIntegrity
	}
	result.SHA256 = hex.EncodeToString(hash.Sum(nil))
	result.MediaType = detectScratchMediaType(filename, sniffer.buf[:sniffer.n])
	return result, ctx.Err()
}

type createdSubdir struct {
	parent  *os.Root
	segment string
	created bool
}

func writeLocalScratchStream(ctx context.Context, workDir string, baseSegments, subdirs []string, filename string, copyContent func(io.Writer) (ScratchStreamResult, error)) (ScratchStreamResult, error) {
	root, err := openAgentScratchRoot(workDir, baseSegments)
	if err != nil {
		return ScratchStreamResult{}, err
	}
	opened := make([]createdSubdir, 0, len(subdirs))
	committed := false
	defer func() {
		if root != nil {
			_ = root.Close()
		}
		for i := len(opened) - 1; i >= 0; i-- {
			if !committed && opened[i].created {
				_ = opened[i].parent.Remove(opened[i].segment)
			}
			_ = opened[i].parent.Close()
		}
	}()

	for _, segment := range subdirs {
		created := false
		if err := root.Mkdir(segment, 0o700); err == nil {
			created = true
		} else if !errors.Is(err, os.ErrExist) {
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
		info, err := root.Lstat(segment)
		if err != nil || !info.IsDir() {
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
		child, err := root.OpenRoot(segment)
		if err != nil {
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
		stat, err := child.Stat(".")
		if err != nil || !os.SameFile(info, stat) || (runtime.GOOS != "windows" && stat.Mode().Perm()&0o077 != 0) {
			_ = child.Close()
			return ScratchStreamResult{}, ErrScratchAttachmentDestination
		}
		opened = append(opened, createdSubdir{parent: root, segment: segment, created: created})
		root = child
	}

	partial := "." + domain.NewID("dl") + ".partial"
	file, err := root.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ScratchStreamResult{}, ErrScratchAttachmentDestination
	}
	defer func() { _ = root.Remove(partial) }()

	result, copyErr := copyContent(file)
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr, ctx.Err()); err != nil {
		return result, err
	}
	if err := root.Link(partial, filename); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return result, ErrScratchAttachmentDestination
		}
		existing, statErr := root.Lstat(filename)
		if statErr != nil || !existing.Mode().IsRegular() {
			return result, ErrScratchAttachmentDestination
		}
		if renameErr := root.Rename(partial, filename); renameErr != nil {
			return result, ErrScratchAttachmentDestination
		}
	}
	committed = true
	result.Path = filepath.Join(root.Name(), filename)
	return result, nil
}

type framedScratchWriter struct {
	w io.Writer
}

func (f framedScratchWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > 32<<10 {
			chunk = p[:32<<10]
		}
		var header [4]byte
		binary.BigEndian.PutUint32(header[:], uint32(len(chunk)))
		if _, err := f.w.Write(header[:]); err != nil {
			return total, err
		}
		n, err := f.w.Write(chunk)
		total += n
		if err != nil {
			return total, err
		}
		p = p[len(chunk):]
	}
	return total, nil
}

func writeRemoteScratchStream(copyContent func(io.Writer) (ScratchStreamResult, error), directory, workDir string, baseSegments, subdirs []string, filename string, expectedSize, limit int64, run func(io.Reader, []string) error) (ScratchStreamResult, error) {
	reader, writer := io.Pipe()
	done := make(chan struct{})
	var result ScratchStreamResult
	var copyErr error
	go func() {
		defer close(done)
		result, copyErr = copyContent(framedScratchWriter{w: writer})
		if copyErr == nil {
			var commit [4]byte
			_, copyErr = writer.Write(commit[:])
		}
		writer.CloseWithError(copyErr)
	}()
	partial := "." + domain.NewID("dl") + ".partial"
	args := []string{
		scratchStreamPython,
		workDir,
		filename,
		partial,
		strconv.FormatInt(expectedSize, 10),
		strconv.FormatInt(limit, 10),
		strconv.Itoa(len(baseSegments)),
	}
	args = append(args, baseSegments...)
	args = append(args, subdirs...)
	runErr := run(reader, args)
	reader.Close()
	<-done
	if copyErr != nil && !errors.Is(copyErr, io.ErrClosedPipe) {
		return result, copyErr
	}
	if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, ErrScratchAttachmentUnsupported) {
		return result, runErr
	}
	if runErr != nil || copyErr != nil {
		return result, ErrScratchAttachmentDestination
	}
	parts := append([]string{directory}, subdirs...)
	parts = append(parts, filename)
	result.Path = strings.Join(parts, "/")
	return result, nil
}

const scratchStreamPython = `
import os, signal, stat, struct, sys

def interrupted(signum, frame):
    sys.exit(1)

for signum in (signal.SIGHUP, signal.SIGTERM):
    signal.signal(signum, interrupted)

def read_exact(n):
    buf = bytearray()
    while len(buf) < n:
        chunk = sys.stdin.buffer.read(n - len(buf))
        if not chunk:
            return None
        buf.extend(chunk)
    return bytes(buf)

workdir, name, partial, expected_raw, limit_raw, base_count_raw, *all_segments = sys.argv[1:]
expected = int(expected_raw)
limit = int(limit_raw)
base_count = int(base_count_raw)
base_segments = all_segments[:base_count]
sub_segments = all_segments[base_count:]

flags = os.O_RDONLY | os.O_DIRECTORY
directory = os.open(workdir, flags)
for segment in base_segments:
    child = os.open(segment, flags | os.O_NOFOLLOW, dir_fd=directory)
    os.close(directory)
    directory = child
if os.fstat(directory).st_mode & 0o077:
    sys.exit(1)

created_dirs = []
for segment in sub_segments:
    created = False
    try:
        os.mkdir(segment, 0o700, dir_fd=directory)
        created = True
    except FileExistsError:
        pass
    child = os.open(segment, flags | os.O_NOFOLLOW, dir_fd=directory)
    if os.fstat(child).st_mode & 0o077:
        os.close(child)
        sys.exit(1)
    created_dirs.append((directory, segment, created))
    directory = child

file_fd = os.open(partial, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=directory)
committed = False
try:
    written = 0
    with os.fdopen(file_fd, 'wb') as output:
        while True:
            header = read_exact(4)
            if header is None:
                sys.exit(1)
            (length,) = struct.unpack('>I', header)
            if length == 0:
                if expected >= 0 and written != expected:
                    sys.exit(1)
                if sys.stdin.buffer.read(1):
                    sys.exit(1)
                break
            if length > 1048576 or written + length > limit:
                sys.exit(1)
            remaining = length
            while remaining:
                chunk = sys.stdin.buffer.read(min(32768, remaining))
                if not chunk:
                    sys.exit(1)
                output.write(chunk)
                remaining -= len(chunk)
                written += len(chunk)
    try:
        os.link(partial, name, src_dir_fd=directory, dst_dir_fd=directory, follow_symlinks=False)
        committed = True
    except FileExistsError:
        st = os.lstat(name, dir_fd=directory)
        if not stat.S_ISREG(st.st_mode):
            sys.exit(1)
        os.replace(partial, name, src_dir_fd=directory, dst_dir_fd=directory)
        committed = True
finally:
    try:
        os.unlink(partial, dir_fd=directory)
    except FileNotFoundError:
        pass
    os.close(directory)
    for parent_fd, seg, created in reversed(created_dirs):
        if not committed and created:
            try:
                os.rmdir(seg, dir_fd=parent_fd)
            except OSError:
                pass
        os.close(parent_fd)
`
