package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const releasePageSize = 30
const maxReleasePages = 25

type ReleaseNote struct {
	Version     string     `json:"version"`
	URL         string     `json:"release_url"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	Body        string     `json:"body,omitempty"`
}

type Changes struct {
	From     string        `json:"from_version"`
	To       string        `json:"target_version"`
	Releases []ReleaseNote `json:"releases"`
	Complete bool          `json:"complete"`
}

func (s *Service) ReleaseChanges(ctx context.Context) (Changes, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s.changesMu.Lock()
	defer s.changesMu.Unlock()
	s.mu.Lock()
	target, checkedAt := s.release, s.checkedAt
	s.mu.Unlock()
	if target.Tag == "" {
		return Changes{}, nil
	}
	if _, ok := compareVersions(target.Tag, s.config.Version); !ok {
		// A developer build has no published baseline.
		return Changes{To: target.Tag, Releases: []ReleaseNote{target.note()}, Complete: true}, nil
	}
	if order, _ := compareVersions(target.Tag, s.config.Version); order <= 0 {
		return Changes{}, nil
	}
	if s.changesCheckedAt.Equal(checkedAt) && s.changes.Complete {
		return s.changes, nil
	}
	result := s.source.releaseHistory(ctx, s.config.Version, target)
	if result.Complete {
		s.changes, s.changesCheckedAt = result, checkedAt
	}
	return result, nil
}

func (r release) note() ReleaseNote {
	return ReleaseNote{Version: r.Tag, URL: r.URL, PublishedAt: r.PublishedAt, Body: boundNotes(r.Notes)}
}

func (g github) releaseHistory(ctx context.Context, from string, target release) Changes {
	if strings.HasPrefix(target.Tag, "v") && !strings.HasPrefix(from, "v") {
		from = "v" + from
	}
	result := Changes{From: from, To: target.Tag, Releases: []ReleaseNote{target.note()}}
	apiCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	apiResult, apiErr := g.releaseHistoryPages(apiCtx, result, true)
	cancel()
	if apiErr == nil && apiResult.Complete {
		return apiResult
	}
	webResult, _ := g.releaseHistoryPages(ctx, result, false)
	if webResult.Complete {
		return webResult
	}
	seen := make(map[string]ReleaseNote)
	for _, note := range append(webResult.Releases, apiResult.Releases...) {
		seen[note.Version] = note
	}
	result.Releases = orderedNotes(seen)
	return result
}

func (g github) releaseHistoryPages(ctx context.Context, result Changes, api bool) (Changes, error) {
	origin, endpointPath, accept := g.web, repository, "text/html"
	if api {
		origin, endpointPath, accept = g.api, "/repos"+repository, "application/vnd.github+json"
	}
	client, err := g.requestClient(ctx, 15*time.Second, func(u *url.URL) bool {
		return sameOrigin(u, origin) && u.Path == endpointPath
	})
	if err != nil {
		return result, err
	}
	defer client.CloseIdleConnections()
	target := result.Releases[0]
	seen := map[string]ReleaseNote{target.Version: target}
	for page := 1; page <= maxReleasePages; page++ {
		query := fmt.Sprintf("?page=%d", page)
		if api {
			query += fmt.Sprintf("&per_page=%d", releasePageSize)
		}
		resp, err := get(ctx, client, origin+endpointPath+query, accept)
		if err != nil {
			result.Releases = orderedNotes(seen)
			return result, err
		}
		body, err := readBounded(resp.Body, metadataLimit)
		resp.Body.Close()
		if err != nil {
			result.Releases = orderedNotes(seen)
			return result, err
		}
		var items []release
		var last bool
		if api {
			if err := json.Unmarshal(body, &items); err != nil {
				result.Releases = orderedNotes(seen)
				return result, errors.New("GitHub Release 历史数据无效")
			}
			last = len(items) < releasePageSize && !strings.Contains(resp.Header.Get("Link"), `rel="next"`)
		} else {
			items, last = g.webHistory(body, page)
			if len(items) == 0 && page == 1 {
				result.Releases = orderedNotes(seen)
				return result, errors.New("GitHub Release 历史页面缺少版本记录")
			}
		}
		for _, item := range items {
			if !validTag(item.Tag) || item.Draft {
				continue
			}
			order, _ := compareVersions(item.Tag, result.From)
			if order == 0 {
				result.Complete = true
			}
			upper, _ := compareVersions(item.Tag, result.To)
			if order > 0 && upper <= 0 {
				item.URL = g.web + repository + "/tag/" + url.PathEscape(item.Tag)
				if existing, ok := seen[item.Tag]; !ok || existing.Body == "" {
					seen[item.Tag] = item.note()
				}
			}
		}
		if result.Complete || last {
			result.Complete = true
			break
		}
	}
	result.Releases = orderedNotes(seen)
	return result, nil
}

func orderedNotes(versions map[string]ReleaseNote) []ReleaseNote {
	notes := make([]ReleaseNote, 0, len(versions))
	for _, note := range versions {
		notes = append(notes, note)
	}
	slices.SortFunc(notes, func(a, b ReleaseNote) int {
		if order, _ := compareVersions(a.Version, b.Version); order != 0 {
			return -order
		}
		return strings.Compare(a.Version, b.Version)
	})
	return notes
}

func (g github) webHistory(body []byte, page int) ([]release, bool) {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil, true
	}
	var items []release
	next := false
	for node := range doc.Descendants() {
		if node.Type != html.ElementNode {
			continue
		}
		if node.Data == "a" {
			link, err := url.Parse(htmlAttr(node, "href"))
			if err == nil && link.Path == repository && link.Query().Get("page") == fmt.Sprint(page+1) {
				next = true
			}
		}
		if node.Data != "section" {
			continue
		}
		tag, ok := strings.CutPrefix(htmlAttr(node, "data-release-anchor"), "release-")
		if !ok || !validTag(tag) {
			continue
		}
		item := release{Tag: tag, Notes: notesFromHTML(node)}
		for child := range node.Descendants() {
			if child.Data == "relative-time" {
				if published, err := time.Parse(time.RFC3339, htmlAttr(child, "datetime")); err == nil {
					item.PublishedAt = &published
					break
				}
			}
		}
		items = append(items, item)
	}
	return items, !next
}

func htmlAttr(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

func notesFromHTML(root *html.Node) string {
	for node := range root.Descendants() {
		if node.Type != html.ElementNode || node.Data != "div" {
			continue
		}
		for class := range strings.FieldsSeq(htmlAttr(node, "class")) {
			if class == "markdown-body" {
				var notes strings.Builder
				writeNoteText(&notes, node)
				return boundNotes(notes.String())
			}
		}
	}
	return ""
}

func writeNoteText(notes *strings.Builder, node *html.Node) {
	if node.Type == html.TextNode {
		notes.WriteString(node.Data)
		return
	}
	switch node.Data {
	case "pre", "script", "style":
		return
	case "h1", "h2", "h3", "h4", "h5", "h6":
		notes.WriteString("\n\n" + strings.Repeat("#", int(node.Data[1]-'0')) + " ")
	case "li":
		notes.WriteString("\n- ")
	case "br":
		notes.WriteByte('\n')
	case "a":
		// The release page's generated comparison link is not a release note.
		link, err := url.Parse(htmlAttr(node, "href"))
		if err == nil && strings.HasPrefix(link.Path, "/ChinaKai/AHA2/compare/") {
			return
		}
	}
	for child := range node.ChildNodes() {
		writeNoteText(notes, child)
	}
	switch node.Data {
	case "h1", "h2", "h3", "h4", "h5", "h6", "p", "ul", "ol":
		notes.WriteString("\n\n")
	}
}
