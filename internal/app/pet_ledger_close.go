package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PetLedgerSource ties a list of physical document lines to one file snapshot.
// For the desk, Lines are parallel to the displayed rows; for a document,
// Lines are the set of actionable lines in the full text.
type PetLedgerSource struct {
	Hash  string `json:"hash"`
	Lines []int  `json:"lines"`
}

func petLedgerHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func (entry petLedgerEntry) title() string {
	if _, dated := petDeskLedgerSince(entry.Column(0)); dated {
		return entry.Column(1)
	}
	return entry.Column(0)
}

func (entry petLedgerEntry) actionable() bool {
	return !entry.Archived && !isPetClosedStatus(entry.Status) && entry.title() != ""
}

func petLedgerSource(content string) *PetLedgerSource {
	source := &PetLedgerSource{Hash: petLedgerHash(content), Lines: []int{}}
	for _, entry := range parsePetLedger(content) {
		if entry.actionable() {
			source.Lines = append(source.Lines, entry.Line)
		}
	}
	return source
}

func petDeskLedgerRows(content string, limit int, agenda bool) ([]string, int, *PetLedgerSource) {
	rows := []string{}
	source := &PetLedgerSource{Hash: petLedgerHash(content), Lines: []int{}}
	total := 0
	for _, entry := range parsePetLedger(content) {
		if agenda {
			if entry.Status != "next" && entry.Status != "waiting" {
				continue
			}
		} else if entry.Archived || isPetClosedStatus(entry.Status) {
			continue
		}
		total++
		if len(rows) < limit {
			rows = append(rows, truncateAssistantText(entry.Body, petDeskLedgerRunes))
			line := 0
			if entry.actionable() {
				line = entry.Line
			}
			source.Lines = append(source.Lines, line)
		}
	}
	return rows, total, source
}

var ErrPetLedgerChanged = errors.New("清单已变化，请重新读取")

// ClosePetLedgerEntry moves one owner-selected line to the archive. Both pet
// and owner document saves use the same lock as the hash check and write.
func (s *Service) ClosePetLedgerEntry(ctx context.Context, name, hash string, line int, status string) error {
	if name != "loops.md" && name != "agenda.md" {
		return fmt.Errorf("文件必须是 loops.md 或 agenda.md")
	}
	label := "已解决"
	switch status {
	case "done":
	case "cancelled":
		label = "不做了"
	default:
		return fmt.Errorf("状态必须是 done 或 cancelled")
	}
	root := strings.TrimSpace(s.petWorkspaceRoot(ctx))
	if root == "" {
		return fmt.Errorf("宠物工作区不可用")
	}
	s.petWorkbenchFilesMu.Lock()
	defer s.petWorkbenchFilesMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	core := filepath.Join(root, "core")
	content, err := os.ReadFile(filepath.Join(core, name))
	if err != nil {
		return err
	}
	original := string(content)
	if hash != petLedgerHash(original) {
		return ErrPetLedgerChanged
	}
	var selected petLedgerEntry
	for _, entry := range parsePetLedger(original) {
		if entry.Line == line && entry.actionable() {
			selected = entry
			break
		}
	}
	if selected.Line == 0 {
		return fmt.Errorf("找不到可结掉的清单条目")
	}
	worklog := filepath.Join(root, "worklog")
	date := s.now().UTC().Format("2006-01-02") + ".md"
	notes, err := os.ReadFile(filepath.Join(worklog, date))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	nextNotes := string(notes)
	if nextNotes != "" && !strings.HasSuffix(nextNotes, "\n") {
		nextNotes += "\n"
	}
	nextNotes += fmt.Sprintf("- owner 在工作台把「%s」标为%s\n", selected.title(), label)
	if err := writePetWorkbenchFile(core, name, archivePetLedgerLine(original, line, status)); err != nil {
		return err
	}
	if err := writePetWorkbenchFile(worklog, date, nextNotes); err != nil {
		return errors.Join(err, writePetWorkbenchFile(core, name, original))
	}
	return nil
}

func archivePetLedgerLine(content string, line int, status string) string {
	lines := strings.SplitAfter(content, "\n")
	target := lines[line-1]
	// Preserve the bullet, all field separators and whitespace around the status.
	firstField, rest, _ := strings.Cut(target[2:], "|")
	left := len(firstField) - len(strings.TrimLeft(firstField, " \t"))
	right := len(strings.TrimRight(firstField, " \t"))
	replacement := target[:2] + firstField[:left] + status + firstField[right:] + "|" + rest
	lines = append(lines[:line-1], lines[line:]...)
	eol := "\n"
	if strings.Contains(content, "\r\n") {
		eol = "\r\n"
	}
	for i, candidate := range lines {
		if level, title := petMarkdownHeading(candidate); level == 2 && isPetClosedLoopsHeading(title) {
			headingEnd := ""
			if !strings.HasSuffix(candidate, "\n") {
				headingEnd = eol
			}
			if !strings.HasSuffix(replacement, "\n") && i+1 < len(lines) && lines[i+1] != "" {
				replacement += eol
			}
			return strings.Join(lines[:i+1], "") + headingEnd + replacement + strings.Join(lines[i+1:], "")
		}
	}
	remaining := strings.Join(lines, "")
	if remaining != "" && !strings.HasSuffix(remaining, "\n") {
		remaining += eol
	}
	return remaining + eol + "## 已关闭" + eol + replacement
}
