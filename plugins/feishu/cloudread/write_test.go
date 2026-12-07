package cloudread

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, handler http.HandlerFunc) Reader {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == authPath {
			mediaFixtureToken(w)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-access" {
			t.Error("wrong tenant authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return newReader("test", "test", server.URL)
}

func TestWriteDocumentListsWikiBlocksWithSiblingIndexes(t *testing.T) {
	r := writeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("list_blocks sent a mutation")
		}
		switch r.URL.Path {
		case "/open-apis/wiki/v2/spaces/get_node":
			fmt.Fprint(w, `{"code":0,"data":{"node":{"obj_type":"docx","obj_token":"fixture-doc"}}}`)
		case blocksPath:
			switch r.URL.Query().Get("page_token") {
			case "":
				fmt.Fprint(w, `{"code":0,"data":{"has_more":true,"page_token":"opaque+/=","items":[
					{"block_id":"fixture-doc","block_type":1,"children":["text","view"]},
					{"block_id":"view","parent_id":"fixture-doc","block_type":33,"children":["file"]}]}}`)
			case "opaque+/=":
				fmt.Fprintf(w, `{"code":0,"data":{"items":[
					{"block_id":"text","parent_id":"fixture-doc","block_type":2,"text":{"elements":[{"text_run":{"content":%q}}]}},
					{"block_id":"file","parent_id":"view","block_type":23,"file":{"name":"report.txt","token":"private-asset"}}]}}`,
					strings.Repeat("飞", 250))
			default:
				t.Error("wrong page token")
			}
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	result, err := r.WriteDocument(context.Background(), Link{"wiki", "fixture-wiki"}, WriteInput{Action: ListBlocks}, "", nil)
	if err != nil || result.Blocks == nil || len(*result.Blocks) != 4 {
		t.Fatalf("list = %+v, %v", result, err)
	}
	blocks := *result.Blocks
	if blocks[0].Index != nil || blocks[1].Index == nil || *blocks[1].Index != 1 ||
		blocks[2].Index == nil || *blocks[2].Index != 0 || len([]rune(blocks[2].Text)) != maxBlockSummary ||
		blocks[3].Index == nil || *blocks[3].Index != 0 || blocks[3].ParentID != "view" || blocks[3].Media == nil ||
		blocks[3].Media.Name != "report.txt" {
		t.Fatalf("wrong block summaries: %+v", blocks)
	}
	raw, _ := json.Marshal(result)
	if strings.Contains(string(raw), "private-asset") {
		t.Fatal("media token exposed")
	}
}

func TestWriteDocumentTextMutations(t *testing.T) {
	var requests []string
	r := writeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/open-apis/docx/v1/documents/blocks/convert":
			if string(body["content_type"]) != `"markdown"` || string(body["content"]) != `"# Header"` {
				t.Errorf("bad conversion request: %v", body)
			}
			fmt.Fprint(w, `{"code":0,"data":{"first_level_block_ids":["tmp"],"blocks":[
				{"block_id":"tmp","parent_id":"old","children":["cell"],"block_type":31,
				"comment_ids":["comment"],"table":{"cells":["cell"],"property":{"row_size":1,"column_size":1,"merge_info":[{}]}}},
				{"block_id":"cell","parent_id":"tmp","block_type":32,"table_cell":{}}]}}`)
		case blocksPath + "/parent/descendant":
			if string(body["children_id"]) != `["tmp"]` || string(body["index"]) != "0" ||
				!strings.Contains(string(body["descendants"]), `"children":["cell"]`) {
				t.Error("nested blocks or index lost")
			}
			for _, field := range []string{"merge_info", "cells", "parent_id", "comment_ids"} {
				if strings.Contains(string(body["descendants"]), `"`+field+`"`) {
					t.Errorf("forwarded read-only field %q", field)
				}
			}
			fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":2,"block_id_relations":[{"temporary_block_id":"tmp","block_id":"new"},{"temporary_block_id":"cell","block_id":"new-cell"}]}}`)
		case blocksPath + "/some-text":
			if string(body["update_text_elements"]) != `{"elements":[{"text_run":{"content":"Hello"}}]}` {
				t.Error("bad text replacement")
			}
			fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":3}}`)
		case blocksPath + "/fixture-doc/children/batch_delete":
			if string(body["start_index"]) != "1" || string(body["end_index"]) != "3" {
				t.Error("bad delete range")
			}
			fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":4}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx, link := context.Background(), Link{"docx", "fixture-doc"}
	index, start, end := 0, 1, 3
	markdown, text := "# Header", "Hello"
	inserted, err := r.WriteDocument(ctx, link, WriteInput{Action: InsertMarkdown, Markdown: &markdown, ParentID: "parent", Index: &index}, "", nil)
	if err != nil || inserted.Revision == nil || *inserted.Revision != 2 || !slices.Equal(inserted.BlockIDs, []string{"new", "new-cell"}) {
		t.Fatalf("insert = %+v, %v", inserted, err)
	}
	updated, err := r.WriteDocument(ctx, link, WriteInput{Action: UpdateText, Text: &text, BlockID: "some-text"}, "", nil)
	if err != nil || updated.Revision == nil || *updated.Revision != 3 || updated.BlockID != "some-text" {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	deleted, err := r.WriteDocument(ctx, link, WriteInput{Action: DeleteBlocks, Start: &start, End: &end}, "", nil)
	if err != nil || deleted.Revision == nil || *deleted.Revision != 4 {
		t.Fatalf("delete = %+v, %v", deleted, err)
	}
	if !slices.Equal(requests, []string{"POST /open-apis/docx/v1/documents/blocks/convert",
		"POST " + blocksPath + "/parent/descendant", "PATCH " + blocksPath + "/some-text",
		"DELETE " + blocksPath + "/fixture-doc/children/batch_delete"}) {
		t.Fatalf("requests = %v", requests)
	}
}

func TestWriteDocumentUploadsAndCleansUp(t *testing.T) {
	for _, test := range []struct {
		name, action, created, outer, target, failure, code string
		size                                                int
	}{
		{"wrapped file", UploadFile, `{"block_type":33,"block_id":"wrapper","children":["asset"]}`, "wrapper", "asset", "", "", 3},
		{"direct file", UploadFile, `{"block_type":23,"block_id":"asset"}`, "asset", "asset", "", "", 1},
		{"image at limit", UploadImage, `{"block_type":27,"block_id":"asset"}`, "asset", "asset", "", "", MaxMediaBytes},
		{"upload denied", UploadFile, `{"block_type":33,"block_id":"wrapper","children":["asset"]}`, "wrapper", "asset", "upload", "channel_doc_scope_denied", 3},
		{"oversized upload response", UploadFile, `{"block_type":23,"block_id":"asset"}`, "asset", "asset", "oversized", "channel_doc_upstream_error", 3},
		{"bind denied, cleanup fails", UploadImage, `{"block_type":27,"block_id":"asset"}`, "asset", "asset", "bind", "channel_doc_resource_denied", 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			image := test.action == UploadImage
			kind, blockType := "file", 23
			if image {
				kind, blockType = "image", 27
			}
			var stages []string
			r := writeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST " + blocksPath + "/fixture-doc/children":
					stages = append(stages, "create")
					var body struct {
						Children []map[string]json.RawMessage `json:"children"`
						Index    int                          `json:"index"`
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Children) != 1 || body.Index != -1 ||
						string(body.Children[0][kind]) != "{}" || string(body.Children[0]["block_type"]) != strconv.Itoa(blockType) {
						t.Error("wrong attachment block request")
					}
					fmt.Fprintf(w, `{"code":0,"data":{"document_revision_id":11,"children":[%s]}}`, test.created)
				case "POST " + mediasPath + "upload_all":
					stages = append(stages, "upload")
					if err := r.ParseMultipartForm(MaxMediaBytes + 1024); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					defer r.MultipartForm.RemoveAll()
					file, metadata, err := r.FormFile("file")
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					defer file.Close()
					n, err := io.Copy(io.Discard, file)
					if err != nil || n != int64(test.size) || metadata.Filename != "report.txt" ||
						r.FormValue("file_name") != "report.txt" || r.FormValue("size") != strconv.Itoa(test.size) ||
						r.FormValue("parent_type") != "docx_"+kind || r.FormValue("parent_node") != test.target {
						t.Error("wrong media upload")
					}
					if test.failure == "upload" {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":99991672,"msg":"private-upstream-detail"}`)
						return
					}
					if test.failure == "oversized" {
						fmt.Fprint(w, strings.Repeat(" ", maxUploadResponseBytes))
					}
					fmt.Fprint(w, `{"code":0,"data":{"file_token":"private-file-token"}}`)
				case "PATCH " + blocksPath + "/" + test.target:
					stages = append(stages, "bind")
					var body map[string]json.RawMessage
					if json.NewDecoder(r.Body).Decode(&body) != nil ||
						string(body["replace_"+kind]) != `{"token":"private-file-token"}` || len(body) != 1 {
						t.Error("wrong media binding")
					}
					if test.failure == "bind" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":12}}`)
				case "GET " + blocksPath + "/fixture-doc":
					stages = append(stages, "lookup for rollback")
					if r.URL.Query().Get("document_revision_id") != "11" {
						t.Error("rollback did not use the creation revision")
					}
					fmt.Fprintf(w, `{"code":0,"data":{"block":{"children":["adjacent",%q]}}}`, test.outer)
				case "DELETE " + blocksPath + "/fixture-doc/children/batch_delete":
					stages = append(stages, "rollback")
					var body map[string]int
					if r.URL.Query().Get("document_revision_id") != "11" ||
						json.NewDecoder(r.Body).Decode(&body) != nil || body["start_index"] != 1 || body["end_index"] != 2 {
						t.Error("rollback could delete a sibling or use a stale position")
					}
					if test.failure == "bind" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					fmt.Fprint(w, `{"code":0,"data":{"document_revision_id":12}}`)
				default:
					t.Errorf("unexpected path %q", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			result, err := r.WriteDocument(context.Background(), Link{"docx", "fixture-doc"}, WriteInput{Action: test.action}, "../report.txt", make([]byte, test.size))
			want := []string{"create", "upload"}
			if test.failure == "" || test.failure == "bind" {
				want = append(want, "bind")
			}
			if test.code != "" {
				assertReadError(t, err, test.code)
				if strings.Contains(err.Error(), "private-") ||
					test.failure == "upload" && !strings.Contains(err.Error(), "cloud_docs_write") ||
					test.failure == "bind" && !strings.Contains(err.Error(), "编辑权限") {
					t.Fatalf("unsafe or unactionable error: %v", err)
				}
				want = append(want, "lookup for rollback", "rollback")
			} else if err != nil || result.BlockID != test.target || result.Revision == nil || *result.Revision != 12 ||
				(test.outer != test.target && result.ContainerID != test.outer) {
				t.Fatalf("upload = %+v, %v", result, err)
			}
			if !slices.Equal(stages, want) {
				t.Fatalf("stages = %v, want %v", stages, want)
			}
		})
	}
}

func TestWriteDocumentRejectsOversizeBeforeNetwork(t *testing.T) {
	for _, size := range []int{0, MaxMediaBytes + 1} {
		_, err := (Reader{}).WriteDocument(context.Background(), Link{"docx", "fixture-doc"},
			WriteInput{Action: UploadFile}, "test.txt", make([]byte, size))
		assertReadError(t, err, "channel_doc_attachment_too_large")
	}
}

func TestWriteDocumentListContinuesBeyondPageLimit(t *testing.T) {
	r := writeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case blocksPath:
			page, _ := strconv.Atoi(r.URL.Query().Get("page_token"))
			if page < writeBlockMaxPages {
				fmt.Fprintf(w, `{"code":0,"data":{"has_more":true,"page_token":"%d","items":[{"block_id":"block-%d","parent_id":"fixture-doc","block_type":2}]}}`, page+1, page)
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{"items":[{"block_id":"block-5","parent_id":"fixture-doc","block_type":2}]}}`)
		case blocksPath + "/fixture-doc":
			fmt.Fprint(w, `{"code":0,"data":{"block":{"children":["block-0","block-1","block-2","block-3","block-4","block-5"]}}}`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx, link := context.Background(), Link{"docx", "fixture-doc"}
	first, err := r.WriteDocument(ctx, link, WriteInput{Action: ListBlocks}, "", nil)
	if err != nil || first.Blocks == nil || len(*first.Blocks) != writeBlockMaxPages ||
		!first.Truncated || first.NextCursor != "5" {
		t.Fatalf("first window = %+v, err=%v", first, err)
	}
	last, err := r.WriteDocument(ctx, link, WriteInput{Action: ListBlocks, Cursor: first.NextCursor}, "", nil)
	if err != nil || last.Blocks == nil || len(*last.Blocks) != 1 || last.Truncated || last.NextCursor != "" {
		t.Fatalf("second window = %+v, err=%v", last, err)
	}
	block := (*last.Blocks)[0]
	if block.ID != "block-5" || block.Index == nil || *block.Index != 5 {
		t.Fatalf("expected exact sibling index across pages: %+v", block)
	}
}
