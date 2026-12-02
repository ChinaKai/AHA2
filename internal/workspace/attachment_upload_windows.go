package workspace

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func streamLocalAttachment(ctx context.Context, workDir string, parts []string, limit int64, out io.Writer) error {
	if !filepath.IsAbs(workDir) {
		return ErrAttachmentUploadSource
	}
	root, err := windows.UTF16PtrFromString(filepath.Clean(workDir))
	if err != nil {
		return ErrAttachmentUploadSource
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	parent, err := windows.CreateFile(root, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES, share, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return ErrAttachmentUploadSource
	}
	defer func() {
		if parent != windows.InvalidHandle {
			_ = windows.CloseHandle(parent)
		}
	}()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(parent, &info); err != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != windows.FILE_ATTRIBUTE_DIRECTORY {
		return ErrAttachmentUploadSource
	}

	for index, part := range parts {
		last := index == len(parts)-1
		access, options := uint32(windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE), uint32(windows.FILE_DIRECTORY_FILE)
		if last {
			access, options = windows.FILE_GENERIC_READ, windows.FILE_NON_DIRECTORY_FILE
		}
		name, err := windows.NewNTUnicodeString(part)
		if err != nil {
			return ErrAttachmentUploadSource
		}
		attributes := windows.OBJECT_ATTRIBUTES{RootDirectory: parent, ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE}
		attributes.Length = uint32(unsafe.Sizeof(attributes))
		var child windows.Handle
		var status windows.IO_STATUS_BLOCK
		err = windows.NtCreateFile(&child, access, &attributes, &status, nil, 0, share, windows.FILE_OPEN,
			options|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
		if err != nil {
			return ErrAttachmentUploadSource
		}
		_ = windows.CloseHandle(parent)
		parent = child
		if err := windows.GetFileInformationByHandle(parent, &info); err != nil ||
			info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !attachmentNameMatchesHandle(parent, part) {
			return ErrAttachmentUploadSource
		}
	}
	if kind, err := windows.GetFileType(parent); err != nil || kind != windows.FILE_TYPE_DISK || info.NumberOfLinks != 1 {
		return ErrAttachmentUploadSource
	}
	file := os.NewFile(uintptr(parent), parts[len(parts)-1])
	parent = windows.InvalidHandle // The final handle now belongs to file.
	defer file.Close()
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	return copyLocalAttachment(ctx, file, size, limit, out)
}

// Reject DOS aliases so a short name cannot bypass the context path policy.
func attachmentNameMatchesHandle(handle windows.Handle, part string) bool {
	buffer := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil || n == 0 {
			return false
		}
		if n < uint32(len(buffer)) {
			return strings.EqualFold(part, filepath.Base(windows.UTF16ToString(buffer[:n])))
		}
		buffer = make([]uint16, n+1)
	}
}
