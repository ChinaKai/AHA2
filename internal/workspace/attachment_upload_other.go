//go:build !unix && !windows

package workspace

import (
	"context"
	"io"
)

func streamLocalAttachment(context.Context, string, []string, int64, io.Writer) error {
	return ErrAttachmentUploadUnsupported
}
