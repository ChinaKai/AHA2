package httpapi

import (
	"context"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
)

// Every terminal history/replay surface uses this boundary, including retained
// records written before stream sanitization was installed. Secret values are
// resolved internally and never become tool inputs or response fields.
// Internal record source markers are mapped to their public names after
// redaction has used them.
func (s *Server) hardwareHistoryPage(ctx context.Context, group domain.HardwareGroup, transport string, after int64, limit int) (domain.HardwareIOPage, error) {
	page, err := s.store.HardwareIOPage(ctx, group.TaskID, group.ID, transport, after, limit)
	if err != nil {
		return page, err
	}
	return s.redactHardwareHistory(group, page), nil
}

// redactHardwareHistory masks the stored credential in a window of retained
// rows and maps internal record sources to their public names.
func (s *Server) redactHardwareHistory(group domain.HardwareGroup, page domain.HardwareIOPage) domain.HardwareIOPage {
	if group.CredentialRef != "" && s.secrets != nil {
		if secret, ok := s.secrets.Get(group.CredentialRef); ok {
			page = hardware.RedactHistory(page, secret)
		}
	}
	for index := range page.Items {
		page.Items[index].Source = hardware.PublicIOSource(page.Items[index].Source)
	}
	return page
}

// hardwareLatestSequence is the current terminal cursor: the newest stored
// row of the stream, or 0 when nothing is stored. A caller that reads with
// after=next_after sees exactly the rows written after this call.
func (s *Server) hardwareLatestSequence(ctx context.Context, group domain.HardwareGroup, transport string) int64 {
	page, err := s.store.HardwareIOPage(ctx, group.TaskID, group.ID, transport, 0, 1)
	if err != nil {
		return 0
	}
	return page.LatestSequence
}
