package cloudread

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const (
	blocksPath = "/open-apis/docx/v1/documents/fixture-doc/blocks"
	mediasPath = "/open-apis/drive/v1/medias/"
)

func TestDocumentMediaFollowsPagesAndDownloadsOnlyListedBlocks(t *testing.T) {
	for _, link := range []Link{{"wiki", "fixture-wiki"}, {"docx", "fixture-doc"}} {
		t.Run(link.Kind, func(t *testing.T) {
			var auth, wiki, pages, downloads int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == authPath {
					auth++
					mediaFixtureToken(w)
					return
				}
				if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer fixture-access" {
					t.Error("unexpected method or credentials")
				}
				switch req.URL.Path {
				case "/open-apis/wiki/v2/spaces/get_node":
					w.Header().Set("Content-Type", "application/json")
					wiki++
					if req.URL.Query().Get("token") != "fixture-wiki" || req.URL.Query().Get("obj_type") != "wiki" {
						t.Error("unexpected wiki query")
					}
					fmt.Fprint(w, `{"code":0,"data":{"node":{"obj_type":"docx","obj_token":"fixture-doc"}}}`)
				case blocksPath:
					w.Header().Set("Content-Type", "application/json")
					pages++
					if req.URL.Query().Get("page_size") != "500" || req.URL.Query().Get("document_revision_id") != "-1" {
						t.Error("unexpected blocks query")
					}
					switch req.URL.Query().Get("page_token") {
					case "":
						fmt.Fprint(w, `{"code":0,"data":{"has_more":true,"page_token":"next+/=","items":[
							{"block_id":"text","block_type":2,"text":{"elements":[]}},
							{"block_id":"file-a","block_type":23,"file":{"token":"asset-file","name":"../reports\\report.txt"}},
							{"block_id":"image-a","block_type":27,"image":{"token":"asset-image","width":100,"height":80}}
						]}}`)
					case "next+/=":
						fmt.Fprint(w, `{"code":0,"data":{"has_more":false,"items":[
							{"block_id":"file-b","block_type":23,"file":{"token":"denied","name":"report.txt"}},
							{"block_id":"image-b","block_type":27,"image":{"token":"asset-image"}},
							{"block_id":"invalid","block_type":27,"image":{"token":"../escaped"}}
						]}}`)
					default:
						t.Error("pagination did not preserve the opaque cursor")
					}
				case mediasPath + "asset-image/download":
					downloads++
					if req.URL.RawQuery != "" || req.Header.Get("Range") != "" {
						t.Error("unexpected Drive query or byte range")
					}
					fmt.Fprint(w, "\x89PNG\r\n\x1a\n")
				case mediasPath + "denied/download":
					downloads++
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, `{"code":99991672,"msg":"upstream-detail"}`)
				default:
					t.Errorf("unexpected path %q", req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			ctx := context.Background()
			doc, err := newReader("fixture", "fixture", server.URL).OpenMediaDocument(ctx, link)
			if err != nil {
				t.Fatal(err)
			}
			want := []Media{
				{BlockID: "file-a", Kind: "file", Name: "report.txt"},
				{BlockID: "image-a", Kind: "image", Name: "image-image-a", Width: 100, Height: 80},
				{BlockID: "file-b", Kind: "file", Name: "report.txt"},
				{BlockID: "image-b", Kind: "image", Name: "image-image-b"},
				{BlockID: "invalid", Kind: "image", Name: "image-invalid"},
			}
			if doc.ID() != "fixture-doc" || !reflect.DeepEqual(doc.Items(), want) {
				t.Fatalf("items = %#v", doc.Items())
			}
			for id, code := range map[string]string{
				"text": "channel_doc_media_not_found", "asset-file": "channel_doc_media_not_found",
				"invalid": "channel_doc_media_invalid", "file-b": "channel_doc_scope_denied",
			} {
				_, _, _, err := doc.Download(ctx, id, MaxMediaBytes)
				assertReadError(t, err, code)
				if strings.Contains(err.Error(), "upstream-detail") {
					t.Fatal("error exposed upstream data")
				}
			}
			item, content, kind, err := doc.Download(ctx, "image-b", MaxMediaBytes)
			if err != nil || item.Name != "image-image-b.png" || kind != "image/png" || string(content) != "\x89PNG\r\n\x1a\n" {
				t.Fatalf("image=%#v content=%q MIME=%s err=%v", item, content, kind, err)
			}
			server.Close()
			if auth != 1 || (link.Kind == "wiki") != (wiki == 1) || pages != 2 || downloads != 2 {
				t.Fatalf("auth=%d wiki=%d pages=%d downloads=%d", auth, wiki, pages, downloads)
			}
		})
	}
}

func TestDocumentMediaStopsOnDocumentAndPaginationErrors(t *testing.T) {
	for _, tc := range []struct {
		name, response, code string
		status, pages        int
	}{
		{"document scope", `{"code":99991672}`, "channel_doc_scope_denied", 403, 1},
		{"no document access", `{"code":1770032}`, "channel_doc_resource_denied", 200, 1},
		{"missing document", `{"code":1770002}`, "channel_doc_not_found", 404, 1},
		{"missing cursor", `{"code":0,"data":{"has_more":true}}`, "channel_doc_upstream_error", 200, 1},
		{"repeated cursor", `{"code":0,"data":{"has_more":true,"page_token":"repeat"}}`, "channel_doc_upstream_error", 200, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case authPath:
					mediaFixtureToken(w)
				case blocksPath:
					pages++
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.response)
				default:
					t.Errorf("unexpected path %q", req.URL.Path)
				}
			}))
			defer server.Close()
			doc, err := newReader("fixture", "fixture", server.URL).OpenMediaDocument(context.Background(), Link{"docx", "fixture-doc"})
			assertReadError(t, err, tc.code)
			server.Close()
			if len(doc.Items()) != 0 || pages != tc.pages {
				t.Fatalf("items=%v pages=%d", doc.Items(), pages)
			}
		})
	}
}

func TestDocumentMediaDownloadLimitsAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		send       func(http.ResponseWriter)
	}{
		{"at limit", "", func(w http.ResponseWriter) { fmt.Fprint(w, "12345678") }},
		{"oversize header", "channel_doc_media_too_large", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", strconv.Itoa(MaxMediaBytes+1))
			w.WriteHeader(http.StatusOK)
		}},
		{"oversize stream", "channel_doc_media_too_large", func(w http.ResponseWriter) {
			w.(http.Flusher).Flush()
			fmt.Fprint(w, "123456789")
		}},
		{"short body", "channel_doc_upstream_error", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "8")
			fmt.Fprint(w, "short")
		}},
		{"empty body", "channel_doc_media_empty", func(http.ResponseWriter) {}},
		{"partial body", "channel_doc_upstream_error", func(w http.ResponseWriter) { w.WriteHeader(206) }},
		{"asset denied", "channel_doc_resource_denied", func(w http.ResponseWriter) { w.WriteHeader(403) }},
		{"asset gone", "channel_doc_media_not_found", func(w http.ResponseWriter) { w.WriteHeader(404) }},
		{"redirect", "channel_doc_upstream_error", func(w http.ResponseWriter) {
			w.Header().Set("Location", "/unexpected")
			w.WriteHeader(302)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case authPath:
					mediaFixtureToken(w)
				case blocksPath:
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"code":0,"data":{"items":[{"block_id":"a","block_type":23,"file":{"token":"asset","name":"report.txt"}}]}}`)
				case mediasPath + "asset/download":
					tc.send(w)
				default:
					t.Errorf("unexpected path %q", req.URL.Path)
				}
			}))
			defer server.Close()
			ctx := context.Background()
			doc, err := newReader("fixture", "fixture", server.URL).OpenMediaDocument(ctx, Link{"docx", "fixture-doc"})
			if err != nil {
				t.Fatal(err)
			}
			_, content, _, err := doc.Download(ctx, "a", 8)
			if tc.code != "" {
				assertReadError(t, err, tc.code)
				if content != nil {
					t.Fatal("failed download returned bytes")
				}
			} else if err != nil || string(content) != "12345678" {
				t.Fatalf("exact limit download = %q, %v", content, err)
			}
		})
	}
}

func TestSafeMediaName(t *testing.T) {
	for input, want := range map[string]string{
		"../a/../x.txt": "x.txt", `C:\fake\file?.txt`: "file_.txt", "LPT1.txt": "_LPT1.txt",
		"\x01A\u202eB .": "AB", "../..": "", strings.Repeat("🙂", 100): strings.Repeat("🙂", 45),
	} {
		if got := safeMediaName(input); got != want {
			t.Errorf("safeMediaName(%q) = %q, want %q", input, got, want)
		}
	}
}

func mediaFixtureToken(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"code":0,"tenant_access_token":"fixture-access","expire":7200}`)
}
