package knowledgevault

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

func isLegacyGuidePath(relative string) bool {
	return strings.EqualFold(relative, GuideRelativePath) || strings.EqualFold(relative, LegacyGuideRelativePath)
}

// This filter also protects readers when a previously built index cannot be
// refreshed yet. A successful rebuild removes the old rows and generated links.
const legacyGuideIndexFilter = `lower(path) IN ('` + GuideRelativePath + `','` + LegacyGuideRelativePath + `')`

// Fingerprints cover the entire generated Markdown except the two timestamps.
// The releases and repair variant are recorded in testdata/legacy-guides.
func isGeneratedLegacyGuide(raw string) bool {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	header, body, ok := strings.Cut(raw, "\n---\n")
	if !ok {
		return false
	}
	lines := strings.Split(header, "\n")
	if len(lines) < 3 {
		return false
	}
	dates := lines[len(lines)-2:]
	for index, name := range []string{"created", "updated"} {
		value, ok := strings.CutPrefix(dates[index], name+`: "`)
		if !ok || !strings.HasSuffix(value, `"`) {
			return false
		}
		if _, err := time.Parse(time.RFC3339, strings.TrimSuffix(value, `"`)); err != nil {
			return false
		}
	}
	normalized := strings.Join(lines[:len(lines)-2], "\n") + "\n---\n" + body
	switch fmt.Sprintf("%x", sha256.Sum256([]byte(normalized))) {
	case "7d6d0a70509fce74631ddf2b863a5976637ca6e05cc0f302b8b05dcde5d38c62", // 2026-11-14 initial
		"4e91b57266f8b5ce330929628c22fc885adf86d914d87d5db19a706c0ca92e1d", // initial, repaired endpoints
		"13d8a49c8ea967e74c81c201e8501a29c6be9ffd39389df6fad25e3557757a27", // 2026-11-15 legacy path
		"7963b3ca76260f10fa60a1f45565dda45388184158678b8b9a454f116b6aef48": // 2026-11-16 vault root
		return true
	default:
		return false
	}
}
