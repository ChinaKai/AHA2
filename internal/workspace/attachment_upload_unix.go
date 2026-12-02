//go:build unix

package workspace

import (
	"context"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func streamLocalAttachment(ctx context.Context, workDir string, parts []string, limit int64, out io.Writer) error {
	if !filepath.IsAbs(workDir) {
		return ErrAttachmentUploadSource
	}
	const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	parent, err := unix.Open(filepath.Clean(workDir), dirFlags, 0)
	if err != nil {
		return ErrAttachmentUploadSource
	}
	defer func() { _ = unix.Close(parent) }()
	for _, part := range parts[:len(parts)-1] {
		child, err := unix.Openat(parent, part, dirFlags, 0)
		if err != nil {
			return ErrAttachmentUploadSource
		}
		_ = unix.Close(parent)
		parent = child
	}

	name := parts[len(parts)-1]
	var before unix.Stat_t
	if err := unix.Fstatat(parent, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil ||
		before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 {
		return ErrAttachmentUploadSource
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return ErrAttachmentUploadSource
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil || opened.Dev != before.Dev || opened.Ino != before.Ino ||
		opened.Mode&unix.S_IFMT != unix.S_IFREG || opened.Nlink != 1 {
		return ErrAttachmentUploadSource
	}
	return copyLocalAttachment(ctx, file, opened.Size, limit, out)
}
