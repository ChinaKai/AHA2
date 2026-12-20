package prompt

import (
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// Project data into the existing card slots. Historical actions have no place
// in these slots. Unconfirmed work is retained as dated notes, outside the
// next steps, questions and active lines.
func applyMemoryCard(data *templateData, input BuildInput) {
	if data.Identity != identityTaskAgent {
		return
	}
	m := input.Memory
	if m.View == nil {
		m = m.Project(input.Task, input.Turns, domain.MemoryFacts{})
	}
	v := m.View
	zh := domain.NormalizeLanguage(input.Language) == domain.LanguageSimplified
	label := func(en, cn string) string {
		if zh {
			return cn
		}
		return en
	}
	date := func(at time.Time) string {
		if at.IsZero() {
			return ""
		}
		return " " + at.UTC().Format("2006-01-02 15:04Z")
	}
	source := func(w *domain.MemoryWrite) string {
		if w == nil {
			return label("unknown date", "时间不明")
		}
		if w.Sequence > 0 {
			return fmt.Sprintf("T%d%s", w.Sequence, date(w.At))
		}
		return strings.TrimSpace(date(w.At))
	}
	var notes []string
	add := func(s string) { notes = append(notes, s) }
	check := label("Needs review", "待复核")
	data.MemoryStale = v.Stale
	if v.Status != domain.MemoryHistory && m.Status != "" {
		status := strings.TrimSpace(m.Status)
		if v.Status != domain.MemoryCurrent {
			status = "[" + check + "] " + status
		}
		add(status + " [Agent " + source(m.Writes.Status) + "]")
	}
	if v.TaskStatus != "" && (len(notes) > 0 || v.LastMain != nil || m.Epoch != 0 || v.Review != nil || v.Merge != nil || v.TaskStatus.Terminal() || m.Writes.Last != nil) {
		fact := label("System ", "系统 ") + string(v.TaskStatus) + date(v.TaskAt)
		if t := v.LastMain; t != nil {
			fact += fmt.Sprintf(" · Main T%d %s%s", t.Sequence, t.Status, date(t.FinishedAt))
		}
		add(fact)
	}
	if v.ReviewDecision != "" {
		add(strings.TrimSpace(label("Review policy ", "结项评审方式 ") + v.ReviewDecision + " " + v.ReviewTaskID + date(v.ReviewDecidedAt)))
	}
	if r := v.Review; r != nil {
		id := r.Code
		if id == "" {
			id = r.TaskID
		} else if r.TaskID != "" {
			id += " (" + r.TaskID + ")"
		}
		head := r.Head
		if head == "" {
			head = label("commit unknown", "提交未确认")
		}
		add(strings.TrimSpace(label("Review ", "评审 ") + id + " " + string(r.Status) + " " + r.Verdict + " " + head + date(r.At)))
	}
	if a := v.Merge; a != nil {
		add(fmt.Sprintf("%s %s → %s (%s, %d)%s", label("Merge audit", "合入审计"), a.SourceHead, a.TargetHead, a.Strategy, a.Commits, date(a.At)))
	}
	if v.Review != nil && v.Merge != nil && v.Review.Head != "" && v.Review.Head != v.Merge.SourceHead {
		add(label("Different review and merge source commits", "评审和合入的源提交不同"))
	}
	if m.Epoch != 0 && v.TaskStatus != domain.TaskCompleted && v.TaskStatus != domain.TaskCancelled {
		add(label("Prior closure · old actions archived", "曾关闭 · 原待办已归档"))
	}
	list := func(items []string, state, name string, w *domain.MemoryWrite) []string {
		if state == domain.MemoryHistory || state == domain.MemoryMissing {
			return nil
		}
		if len(items) == 0 && w != nil {
			add(name + " · " + label("cleared", "已清空") + " · " + source(w))
			return nil
		}
		if state != domain.MemoryCurrent {
			add(fmt.Sprintf("[%s · %s · %s] %s", check, name, source(w), strings.Join(items, " · ")))
			return nil
		}
		out := append([]string(nil), items...)
		if len(out) > 0 {
			out[0] = "[" + source(w) + "] " + out[0]
		}
		return out
	}
	if v.Status != domain.MemoryHistory && m.Status == "" && m.Writes.Status != nil {
		add(label("Status cleared", "进展已清空") + " · " + source(m.Writes.Status))
	}
	data.MemoryNextSteps = list(m.NextSteps, v.NextSteps, label("old steps", "原下一步"), m.Writes.NextSteps)
	data.MemoryOpenQuestions = list(m.OpenQuestions, v.OpenQuestions, label("questions", "待决定"), m.Writes.OpenQuestions)
	for _, line := range m.Lines {
		state := v.Lines[line.ID]
		if state == domain.MemoryHistory || line.State == domain.TaskLineClosed {
			continue
		}
		if state != domain.MemoryCurrent {
			parts := []string{"[" + check + date(line.UpdatedAt) + "] " + line.ID, line.Title, line.Owner, line.Who, line.State, line.Step, line.Blocker, line.Plan}
			var full []string
			for _, p := range parts {
				if p != "" {
					full = append(full, p)
				}
			}
			add(strings.Join(full, " · "))
			continue
		}
		// The templates expose the existing line text but not UpdatedAt.
		// Attach provenance to the final populated field on this copy only.
		last := &line.Title
		for _, field := range []*string{&line.Step, &line.Blocker, &line.Plan} {
			if *field != "" {
				last = field
			}
		}
		*last += " [Agent " + source(&domain.MemoryWrite{At: line.UpdatedAt, Sequence: line.TurnSequence}) + "]"
		data.MemoryLines = append(data.MemoryLines, line)
	}
	for _, note := range m.Constraints {
		if text := strings.TrimSpace(note.Text); text != "" {
			if !note.CreatedAt.IsZero() {
				text += " [Agent" + date(note.CreatedAt) + "]"
			} else {
				text += " [" + label("unknown date", "时间不明") + "]"
			}
			data.MemoryConstraints = append(data.MemoryConstraints, text)
		}
	}
	data.MemoryStatus = strings.Join(notes, "\n  ")
	data.MemoryCard = data.MemoryStatus != "" || len(data.MemoryNextSteps)+len(data.MemoryConstraints)+len(data.MemoryOpenQuestions)+len(data.MemoryLines) > 0 || data.MemoryStale
}
