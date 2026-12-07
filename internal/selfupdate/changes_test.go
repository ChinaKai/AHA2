package selfupdate

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReleaseNotesCoverAllVersionsAfterInstalledVersion(t *testing.T) {
	const current = "0.5.87"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/repos"+repository || r.URL.Query().Get("per_page") != "30" {
			http.NotFound(w, r)
			return
		}
		var items []release
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("Link", `<https://api.github.com/next>; rel="next"`)
			items = []release{{Tag: "v0.5.101"}, {Tag: newTag}, {Tag: oldTag, Notes: "## 中文\n已改进安装\n\n## English\nImproved installation"}}
		case "2":
			items = []release{{Tag: "v0.5.95", Notes: "Migrated settings"}, {Tag: "v" + current}, {Tag: "v0.5.80"}, {Tag: "v0.5.98", Draft: true}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(server.Close)
	service, err := New(Config{Version: current, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	service.source = github{api: server.URL, web: server.URL}
	service.release = release{Tag: newTag, Notes: "Updated Web setup", URL: server.URL + repository + "/tag/" + newTag}
	for range 2 {
		result, err := service.ReleaseChanges(t.Context())
		versions := make([]string, 0, len(result.Releases))
		for _, note := range result.Releases {
			versions = append(versions, note.Version)
		}
		if err != nil || !result.Complete || result.From != "v"+current || !slices.Equal(versions, []string{newTag, oldTag, "v0.5.95"}) {
			t.Fatalf("release history = %+v %v", result, err)
		}
		if !strings.Contains(result.Releases[1].Body, "已改进安装") || !strings.Contains(result.Releases[1].Body, "Improved installation") {
			t.Fatal(result.Releases[1].Body)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("release history calls=%d", calls.Load())
	}
}

func TestReleaseNotesWebFallback(t *testing.T) {
	for _, limited := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(limited), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos" + repository:
					w.WriteHeader(limited)
				case repository:
					if r.URL.Query().Get("page") == "1" {
						fmt.Fprintf(w, `<section data-release-anchor="release-%s">
						<div class="markdown-body"><h2>中文</h2><p>升级页面</p><h2>English</h2><p>Update page</p>
						<pre>diff --git code diff</pre></div></section><a href="%s?page=2">Next</a>`, newTag, repository)
					} else {
						fmt.Fprintf(w, `<section data-release-anchor="release-%s"></section>`, oldTag)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			g := github{api: server.URL, web: server.URL}
			result := g.releaseHistory(t.Context(), oldTag, release{Tag: newTag})
			if !result.Complete || len(result.Releases) != 1 {
				t.Fatal(result)
			}
			body := result.Releases[0].Body
			if !strings.Contains(body, "## 中文") || !strings.Contains(body, "Update page") || strings.Contains(body, "code diff") {
				t.Fatal(body)
			}
		})
	}
}
