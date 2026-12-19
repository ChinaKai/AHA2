package hardware

import (
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// TextHistory decodes received bytes for text clients. A UTF-8 character
// split across records in the page appears when its final byte arrives.
func TextHistory(page domain.HardwareIOPage) domain.HardwareIOPage {
	var decoder streamDecoder
	last := -1
	for i := range page.Items {
		item := &page.Items[i]
		if item.Direction == "rx" {
			item.Data, _ = decoder.Decode([]byte(item.Data))
			last = i
		}
	}
	if last >= 0 && len(decoder.pending) > 0 {
		page.Items[last].Data += string(utf8.RuneError)
	}
	return page
}

// RedactHistory is a defense for retained records from older versions and for
// stored credentials typed as separate keystroke events. Newly received output
// is already sanitized before persistence and broadcast. A page is only a window
// of each direction's stream, so both ends are treated as unknown context: a
// trailing credential prefix is masked (Finish) and a leading fragment that
// could finish an earlier credential is masked (possibleContinuation). Paging
// with any cursor or limit therefore cannot reassemble a credential. Event
// identity/cursors stay unchanged, including an event emptied by prefix hold.
//
// Receive records marked sourcePromptReleased were sanitized at ingest with
// the authenticated-prompt exemption. They are kept as stored: replaying them
// through a context-free filter would mask the released prompt again. Any
// credential prefix held before such a record is masked onto the previous
// record of the same stream, and the filter restarts after it.
func RedactHistory(page domain.HardwareIOPage, secret string) domain.HardwareIOPage {
	if secret == "" {
		return page
	}
	page.Items = append([]domain.HardwareIOEvent(nil), page.Items...)
	// Only a stream's first segment, before its first released record, can
	// continue a credential from an earlier page; the filter restarts after a
	// released record, so later bytes must not feed heads or totals.
	heads := map[string][]byte{}
	totals := map[string]int{}
	segmentEnded := map[string]bool{}
	for _, item := range page.Items {
		key := item.Transport + "\x00" + item.Direction
		if promptReleasedRecord(item) {
			segmentEnded[key] = true
			continue
		}
		if segmentEnded[key] {
			continue
		}
		totals[key] += len(item.Data)
		if room := len(secret) - len(heads[key]); room > 0 {
			heads[key] = append(heads[key], item.Data[:min(room, len(item.Data))]...)
		}
	}
	filters := map[string]*secretStream{}
	restarted := map[string]bool{}
	last := map[string]int{}
	for index := range page.Items {
		item := &page.Items[index]
		key := item.Transport + "\x00" + item.Direction
		if promptReleasedRecord(*item) {
			if filter := filters[key]; filter != nil {
				if tail := filter.Finish(); len(tail) > 0 {
					page.Items[last[key]].Data += string(tail)
				}
				delete(filters, key)
			}
			restarted[key] = true
			continue
		}
		filter := filters[key]
		if filter == nil {
			filter = newSecretStream(secret)
			if !restarted[key] {
				filter.forced = possibleContinuation(filter.secret, heads[key], totals[key])
			}
			filters[key] = filter
		}
		item.Data = string(filter.Feed([]byte(item.Data)))
		last[key] = index
	}
	for key, filter := range filters {
		if tail := filter.Finish(); len(tail) > 0 {
			page.Items[last[key]].Data += string(tail)
		}
	}
	return page
}

func promptReleasedRecord(item domain.HardwareIOEvent) bool {
	return item.Direction == "rx" && item.Source == sourcePromptReleased
}
