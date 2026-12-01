package cloudread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseLink(t *testing.T) {
	for _, tc := range []struct {
		url, kind, token string
		want             Link
	}{
		{url: "https://team.feishu.cn/wiki/wiki-token?q=1#heading", want: Link{"wiki", "wiki-token"}},
		{url: "https://team.larksuite.com/docx/Doc_42", want: Link{"docx", "Doc_42"}},
		{url: "https://larkoffice.com/docx/Doc_42", want: Link{"docx", "Doc_42"}},
		{kind: "docx", token: "Doc_42", want: Link{"docx", "Doc_42"}},
		{url: "https://feishu.cn.attacker.test/wiki/token"},
		{url: "https://notfeishu.cn/wiki/token"},
		{url: "http://127.0.0.1/wiki/token"},
		{url: "//team.feishu.cn/wiki/token"},
		{url: "https://user@team.feishu.cn/wiki/token"},
		{url: "https://team.feishu.cn:443/wiki/token"},
		{url: "https://bad..feishu.cn/wiki/token"},
		{url: "https://team.feishu.cn/wiki/token/extra"},
		{url: "https://team.feishu.cn/wiki/token%2Fextra"},
		{url: "https://team.feishu.cn/sheets/token"},
		{url: "https://team.feishu.cn/base/token"},
		{url: "https://team.feishu.cn/doc/token"},
		{url: "https://team.feishu.cn/wiki/token", kind: "wiki", token: "token"},
		{kind: "docx", token: "../token"},
	} {
		t.Run(tc.url+tc.kind, func(t *testing.T) {
			got, ok := ParseLink(tc.url, tc.kind, tc.token)
			if ok != (tc.want != (Link{})) || (ok && got != tc.want) {
				t.Fatalf("ParseLink = %#v, %v, want %#v", got, ok, tc.want)
			}
		})
	}
}

const authPath = "/open-apis/auth/v3/tenant_access_token/internal"

func TestReadDocument(t *testing.T) {
	for _, kind := range []string{"wiki", "docx"} {
		t.Run(kind, func(t *testing.T) {
			wantText := strings.Repeat("文", MaxRunes) + "🙂"
			var authCalls, nodeCalls, rawCalls, titleCalls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if req.URL.Path == authPath {
					authCalls++
					var body map[string]string
					_ = json.NewDecoder(req.Body).Decode(&body)
					if req.Method != http.MethodPost || body["app_id"] != "mock-id" || body["app_secret"] != "mock-secret" {
						t.Error("token exchange used unexpected credentials or method")
					}
					fmt.Fprint(w, `{"code":0,"tenant_access_token":"mock-access","expire":7200}`)
					return
				}
				if req.Header.Get("Authorization") != "Bearer mock-access" || req.Method != http.MethodGet {
					t.Error("document endpoint used unexpected authorization or method")
				}
				switch req.URL.Path {
				case "/open-apis/wiki/v2/spaces/get_node":
					nodeCalls++
					if req.URL.Query().Get("token") != "wiki-token" || req.URL.Query().Get("obj_type") != "wiki" {
						t.Error("unexpected wiki lookup")
					}
					fmt.Fprint(w, `{"code":0,"data":{"node":{"obj_type":"docx","obj_token":"document-id","title":"测试文档"}}}`)
				case "/open-apis/docx/v1/documents/document-id/raw_content":
					rawCalls++
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"content": wantText}})
				case "/open-apis/docx/v1/documents/document-id":
					titleCalls++
					fmt.Fprint(w, `{"code":0,"data":{"document":{"title":"测试文档"}}}`)
				default:
					t.Errorf("unexpected path %q", req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			token := "wiki-token"
			wantNodeCalls, wantTitleCalls := 1, 0
			if kind == "docx" {
				token = "document-id"
				wantNodeCalls, wantTitleCalls = 0, 1
			}
			link, _ := ParseLink("https://example.feishu.cn/"+kind+"/"+token+"?ignore=1", "", "")
			document, err := newReader("mock-id", "mock-secret", server.URL).ReadDocument(context.Background(), link)
			if err != nil {
				t.Fatal(err)
			}
			if document.Title != "测试文档" || document.Type != "docx" || document.Characters != MaxRunes ||
				!document.Truncated || document.Text != strings.Repeat("文", MaxRunes) {
				t.Fatalf("unexpected metadata or truncation: type=%q title=%q char_count=%d truncated=%v", document.Type, document.Title, document.Characters, document.Truncated)
			}
			server.Close()
			if authCalls != 1 || nodeCalls != wantNodeCalls || rawCalls != 1 || titleCalls != wantTitleCalls {
				t.Fatalf("unexpected call counts: auth=%d wiki=%d content=%d title=%d", authCalls, nodeCalls, rawCalls, titleCalls)
			}
		})
	}
}

func TestReadDocumentErrors(t *testing.T) {
	for _, tc := range []struct {
		name, kind, body, code string
		status                 int
	}{
		{"missing scope", "docx", `{"code":99991672,"msg":"upstream-secret"}`, "channel_doc_scope_denied", http.StatusForbidden},
		{"wiki authorization", "wiki", `{"code":131006,"msg":"upstream-secret"}`, "channel_doc_resource_denied", http.StatusBadRequest},
		{"docx authorization", "docx", `{"code":1770032}`, "channel_doc_resource_denied", http.StatusOK},
		{"concealed resource", "docx", "upstream-secret", "channel_doc_resource_denied", http.StatusNotFound},
		{"deleted docx", "docx", `{"code":1770003}`, "channel_doc_not_found", http.StatusBadRequest},
		{"known missing resource", "docx", `{"code":1770002}`, "channel_doc_not_found", http.StatusNotFound},
		{"missing wiki node", "wiki", `{"code":131005}`, "channel_doc_not_found", http.StatusBadRequest},
		{"wiki spreadsheet", "wiki", `{"code":0,"data":{"node":{"obj_type":"sheet","obj_token":"sheet-id"}}}`, "channel_doc_unsupported_type", http.StatusOK},
		{"wiki bitable", "wiki", `{"code":0,"data":{"node":{"obj_type":"bitable","obj_token":"base-id"}}}`, "channel_doc_unsupported_type", http.StatusOK},
		{"wiki legacy doc", "wiki", `{"code":0,"data":{"node":{"obj_type":"doc","obj_token":"old-id"}}}`, "channel_doc_unsupported_type", http.StatusOK},
		{"upstream", "docx", "upstream-secret", "channel_doc_upstream_error", http.StatusBadGateway},
		{"gateway timeout", "docx", "upstream-secret", "channel_doc_timeout", http.StatusGatewayTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if req.URL.Path == authPath {
					fmt.Fprint(w, `{"code":0,"tenant_access_token":"upstream-secret","expire":7200}`)
					return
				}
				if tc.kind == "wiki" && req.URL.Path != "/open-apis/wiki/v2/spaces/get_node" {
					t.Errorf("wiki failure unexpectedly called %q", req.URL.Path)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			_, err := newReader("mock-id", "mock-secret", server.URL).ReadDocument(context.Background(), Link{tc.kind, "mock-token"})
			assertReadError(t, err, tc.code)
			if strings.Contains(err.Error(), "upstream-secret") {
				t.Fatal("error exposed upstream data")
			}
		})
	}
}

func TestReadDocumentDeadlineAndRedirect(t *testing.T) {
	t.Run("deadline covers the wiki and docx calls", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch req.URL.Path {
			case authPath:
				fmt.Fprint(w, `{"code":0,"tenant_access_token":"mock-access","expire":7200}`)
			case "/open-apis/wiki/v2/spaces/get_node":
				fmt.Fprint(w, `{"code":0,"data":{"node":{"obj_type":"docx","obj_token":"doc-token"}}}`)
			default:
				<-req.Context().Done()
			}
		}))
		defer server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		_, err := newReader("mock-id", "mock-secret", server.URL).ReadDocument(ctx, Link{"wiki", "wiki-token"})
		assertReadError(t, err, "channel_doc_timeout")
	})
	t.Run("credential exchange never follows a redirect", func(t *testing.T) {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			t.Error("redirect reached a second origin")
		}))
		defer target.Close()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, target.URL, http.StatusTemporaryRedirect)
		}))
		defer server.Close()
		_, err := newReader("mock-id", "mock-secret", server.URL).ReadDocument(context.Background(), Link{"docx", "doc-token"})
		assertReadError(t, err, "channel_doc_upstream_error")
	})
}

func assertReadError(t *testing.T, err error, want string) {
	t.Helper()
	var coded Error
	if !errors.As(err, &coded) || coded.ResultCode() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}
