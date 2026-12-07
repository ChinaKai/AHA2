package app

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

/* Records page: the Owner's corrections ---------------------------------- */

const petCorrectionHistoryLimit = 50

// Correction states on the records page.
const (
	// PetCorrectionOpen: the pet has not turned it into a principle yet and
	// it is still inside the seven days it is shown to the pet.
	PetCorrectionOpen = "open"
	// PetCorrectionAbsorbed: the pet updated principles.md, which closes
	// every open correction (event status "absorbed").
	PetCorrectionAbsorbed = "absorbed"
	// PetCorrectionExpired: still open but older than seven days; the pet no
	// longer sees it.
	PetCorrectionExpired = "expired"
)

// PetCorrectionRecord is one Owner correction with its state.
type PetCorrectionRecord struct {
	At         time.Time `json:"at"`
	ApprovalID string    `json:"approval_id,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	Title      string    `json:"title"`
	OwnerNote  string    `json:"owner_note"`
	State      string    `json:"state"`
}

// PetCorrectionHistory returns the newest corrections in every state. It is
// a records-page read, so it is served by the insights request that only
// runs once the page is opened.
func (s *Service) PetCorrectionHistory(ctx context.Context) ([]PetCorrectionRecord, error) {
	events, err := s.store.ListPetEventsByKind(ctx, petCorrectionEventKind, petCorrectionHistoryLimit)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().UTC().Add(-petCorrectionMaxAge)
	records := make([]PetCorrectionRecord, 0, len(events))
	for _, event := range events {
		var payload struct {
			ApprovalID string `json:"approval_id"`
			Kind       string `json:"kind"`
			Title      string `json:"title"`
			OwnerNote  string `json:"owner_note"`
		}
		// Same rule as the pet's open list: a correction is the Owner's
		// written reason, so a row without one is not shown.
		if json.Unmarshal([]byte(event.Detail), &payload) != nil || strings.TrimSpace(payload.OwnerNote) == "" {
			continue
		}
		record := PetCorrectionRecord{
			At: event.At, ApprovalID: payload.ApprovalID, Kind: payload.Kind,
			Title: payload.Title, OwnerNote: payload.OwnerNote,
		}
		switch {
		case event.Status == "open" && !event.At.Before(cutoff):
			record.State = PetCorrectionOpen
		case event.Status == "open":
			record.State = PetCorrectionExpired
		default:
			// "absorbed" is the only other status the server writes.
			record.State = PetCorrectionAbsorbed
		}
		records = append(records, record)
	}
	return records, nil
}

/* Records page: what the pet promised ------------------------------------- */

// PetLedgerCounts is the number of entries per status in one ledger file.
type PetLedgerCounts struct {
	Name   string         `json:"name"`
	Counts map[string]int `json:"counts"`
	Total  int            `json:"total"`
}

// PetLedgerStatusCounts counts core/loops.md and core/agenda.md entries by
// status with the shared ledger parser. loops.md is counted outside its
// closed sections, the same part the desk and the core digest read.
func (s *Service) PetLedgerStatusCounts(ctx context.Context) []PetLedgerCounts {
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	result := []PetLedgerCounts{}
	for _, source := range []struct {
		name, content string
	}{
		{"loops.md", activePetLoops(petReadCoreFile(root, petCoreLoopsPath))},
		{"agenda.md", petReadCoreFile(root, petCoreAgendaPath)},
	} {
		counts := PetLedgerCounts{Name: source.name, Counts: map[string]int{}}
		for _, entry := range parsePetLedger(source.content) {
			counts.Counts[entry.Status]++
			counts.Total++
		}
		result = append(result, counts)
	}
	return result
}
