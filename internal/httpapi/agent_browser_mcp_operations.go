package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/ChinaKai/AHA2/internal/browser"
)

func (s *Server) browserMCPOperations() []agentMCPOperation {
	op := func(name, description, method string, handler http.HandlerFunc, tab, write bool, fields map[string]any, required ...string) agentMCPOperation {
		properties := map[string]any{"grant_id": mcpString()}
		path := map[string]string{"grant_id": "grant"}
		keys := []string{"grant_id"}
		if tab {
			properties["tab_id"] = mcpString()
			path["tab_id"] = "tab"
			keys = append(keys, "tab_id")
		}
		for key, value := range fields {
			properties[key] = value
		}
		return agentMCPOperation{Tool: mcpTool{Name: name, Description: description, InputSchema: mcpObject(properties, append(keys, required...)...)}, Method: method, Handler: handler, PathFields: path, Write: write}
	}
	items := []agentMCPOperation{
		{
			Tool: mcpTool{
				Name:        "browser_open",
				Description: "Open/reuse Task browser (optional url). Prefer snapshot_after:true for initial snapshot.",
				InputSchema: mcpObject(map[string]any{
					"url":            browserMCPCompactString(),
					"snapshot_after": browserMCPCompactBool(),
				}),
			},
			Method:  http.MethodPost,
			Handler: s.agentBrowserOpen,
			Write:   true,
		},
		op("browser_tab_open", "Open a tab in a grant.", http.MethodPost, s.agentBrowserOpenTab, false, true, map[string]any{"url": mcpString()}),
		op("browser_tab_bind_current", "Bind current tab to a grant.", http.MethodPost, s.agentBrowserBindCurrent, false, true, nil),
		op("browser_tab_activate", "Activate a granted tab.", http.MethodPost, s.agentBrowserActivate, true, true, nil),
		op("browser_tab_close", "Close a granted tab.", http.MethodDelete, s.agentBrowserCloseTab, true, true, nil),
		{
			Tool: mcpTool{
				Name:        "browser_navigate",
				Description: "Navigate tab. Prefer wait_for + snapshot_after:true (or frame_after:true) to cut turns.",
				InputSchema: mcpObject(map[string]any{
					"grant_id":       browserMCPCompactString(),
					"tab_id":         browserMCPCompactString(),
					"url":            browserMCPCompactString(),
					"wait_for":       browserMCPWaitForSchema(),
					"snapshot_after": browserMCPCompactBool(),
					"frame_after":    browserMCPCompactBool(),
				}, "grant_id", "tab_id", "url"),
			},
			Method:     http.MethodPost,
			Handler:    s.agentBrowserNavigate,
			PathFields: map[string]string{"grant_id": "grant", "tab_id": "tab"},
			Write:      true,
		},
		{
			Tool: mcpTool{
				Name:        "browser_action",
				Description: "Act in tab (kind or 1-8 actions). Prefer actions + wait_for + snapshot_after:true to cut turns; wait_for_download waits ms for new downloads.",
				InputSchema: mcpObject(map[string]any{
					"grant_id":          browserMCPCompactString(),
					"tab_id":            browserMCPCompactString(),
					"kind":              mcpEnum("click", "double_click", "type", "key", "scroll", "hover"),
					"ref":               browserMCPCompactString(),
					"x":                 browserMCPCompactInt(),
					"y":                 browserMCPCompactInt(),
					"text":              browserMCPCompactString(),
					"keys":              map[string]any{"type": "array", "items": browserMCPCompactString()},
					"delta_x":           browserMCPCompactInt(),
					"delta_y":           browserMCPCompactInt(),
					"wait_ms":           browserMCPCompactInt(),
					"actions":           map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "1-8 step objects using the action fields above (kind required) + optional wait_for."},
					"wait_for":          browserMCPCompactWaitForSchema(),
					"wait_for_download": browserMCPCompactInt(),
					"snapshot_after":    browserMCPCompactBool(),
					"frame_after":       browserMCPCompactBool(),
				}, "grant_id", "tab_id"),
			},
			Method:     http.MethodPost,
			Handler:    s.agentBrowserAction,
			PathFields: map[string]string{"grant_id": "grant", "tab_id": "tab"},
			Write:      true,
		},
		op("browser_upload", "Upload bounded bytes to a granted tab.", http.MethodPost, s.agentBrowserUpload, true, true, map[string]any{
			"ref": mcpString(), "x": mcpInteger(0, 100000), "y": mcpInteger(0, 100000), "files": map[string]any{"type": "array", "minItems": 1, "maxItems": 5, "items": mcpObject(map[string]any{"name": mcpString(), "content_base64": map[string]any{"type": "string", "maxLength": 524288}}, "name", "content_base64")}}, "files"),
		op("browser_upload_file", "Stream 1-5 workspace/scratch files by path to a tab.", http.MethodPost, s.agentBrowserUploadFile, true, true, map[string]any{
			"ref": mcpString(), "x": mcpInteger(0, 100000), "y": mcpInteger(0, 100000), "paths": map[string]any{"type": "array", "minItems": 1, "maxItems": 5, "items": mcpString()}}, "paths"),
		op("browser_frame", "Read one authorized frame as image and viewport metadata.", http.MethodGet, s.agentBrowserFrame, true, false, nil),
		op("browser_downloads_list", "List this grant's downloads.", http.MethodGet, s.agentBrowserDownloads, false, false, nil),
		op("browser_download_get", "Read a grant's bounded download.", http.MethodGet, s.agentBrowserDownload, false, false, map[string]any{"download_id": mcpString()}, "download_id"),
		op("browser_download_materialize", "Stream a grant's download into Agent scratch.", http.MethodPost, s.agentBrowserDownloadMaterialize, false, false, map[string]any{"download_id": mcpString()}, "download_id"),
		op("browser_bookmarks_list", "List grant bookmarks.", http.MethodGet, s.agentBrowserBookmarks, false, false, nil),
		op("browser_cookie_metadata", "Read cookie metadata only (no values).", http.MethodGet, s.browserMCPCookieMetadata, false, false, map[string]any{"url": mcpString(), "domain": mcpString()}),
		op("browser_release", "Revoke this Task's browser grant.", http.MethodDelete, s.agentBrowserRelease, false, true, nil),
	}
	for index := range items {
		if items[index].Tool.Name == "browser_frame" || items[index].Tool.Name == "browser_download_get" {
			items[index].Binary = true
		}
		if items[index].Tool.Name == "browser_cookie_metadata" {
			items[index].QueryFields = []string{"url", "domain"}
		}
		if items[index].Tool.Name == "browser_download_get" || items[index].Tool.Name == "browser_download_materialize" {
			items[index].PathFields["download_id"] = "download"
		}
	}
	return items
}

func (s *Server) agentBrowserOpen(writer http.ResponseWriter, request *http.Request) {
	service := s.browserServiceOrError(writer)
	if service == nil {
		return
	}
	claims, ok := agentClaimsFromContext(request.Context())
	if !ok || claims.TaskID == "" {
		writeError(writer, http.StatusUnauthorized, "agent_capability_invalid")
		return
	}
	call, err := s.app.AgentDomainCallContext(request.Context(), claims, "browser", true)
	if err != nil {
		writeAgentControlError(writer, err)
		return
	}
	if !s.app.AgentBrowserMCPWriteAllowed(request.Context(), call) || s.app.AgentBrowserMCPChannelBound(request.Context(), call) {
		writeError(writer, http.StatusForbidden, "agent_operation_forbidden")
		return
	}
	var payload struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(request, &payload); err != nil {
		writeErrorDetail(writer, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	targetURL := strings.TrimSpace(payload.URL)
	if targetURL != "" {
		validatedURL, urlErr := browser.ValidateTargetURL(targetURL)
		if urlErr != nil {
			writeBrowserFailure(writer, urlErr)
			return
		}
		targetURL = validatedURL
	}
	actor := browserActor(request)
	grant, reused, err := service.AutoOpenGrant(request.Context(), actor, call.Task.ID)
	if err != nil {
		writeBrowserFailure(writer, err)
		return
	}
	result := map[string]any{
		"ok":            true,
		"grant_id":      grant.ID,
		"reused":        reused,
		"shared_window": grant.SharedWindow,
		"capabilities":  grant.Capabilities,
	}
	if targetURL != "" {
		tab, openErr := service.OpenTab(request.Context(), actor, grant.ID, targetURL)
		if openErr != nil {
			if !reused {
				_, _ = service.RevokeGrant(context.WithoutCancel(request.Context()), actor, grant.ID)
			}
			writeBrowserFailure(writer, openErr)
			return
		}
		safeURL, site := sanitizeBrowserMCPURL(tab.URL)
		result["tab"] = agentBrowserMCPTab{
			ID: tab.ID, Title: tab.Title, Site: site, URL: safeURL,
			Active: tab.Active, Focused: tab.Focused,
		}
		if refreshed, tabErr := service.Tabs(request.Context(), grant.ID); tabErr == nil {
			grant.Tabs = refreshed
		}
	}
	if !reused {
		s.publishTaskSharingEvent(request.Context(), call.Task.ID, "browser_grant_changed")
	}
	tabs := make([]agentBrowserMCPTab, 0, len(grant.Tabs))
	for _, tab := range grant.Tabs {
		safeURL, site := sanitizeBrowserMCPURL(tab.URL)
		tabs = append(tabs, agentBrowserMCPTab{
			ID: tab.ID, Title: tab.Title, Site: site, URL: safeURL,
			Active: tab.Active, Focused: tab.Focused,
		})
	}
	result["tabs"] = tabs
	writeJSON(writer, http.StatusOK, result)
}

func (s *Server) browserMCPCookieMetadata(writer http.ResponseWriter, request *http.Request) {
	service, grant, ok := s.agentBrowserGrantTarget(writer, request)
	if !ok {
		return
	}
	items, truncated, err := service.ExportCookies(request.Context(), browserActor(request), grant.ID, request.URL.Query().Get("url"), request.URL.Query().Get("domain"))
	if err != nil {
		writeBrowserFailure(writer, err)
		return
	}
	metadata := make([]map[string]any, 0, len(items))
	for _, item := range items {
		metadata = append(metadata, map[string]any{"name": item.Name, "domain": item.Domain, "path": item.Path, "expires": item.Expires, "http_only": item.HTTPOnly, "secure": item.Secure, "same_site": item.SameSite})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true, "cookies": metadata, "truncated": truncated})
}

// Mutation results expose only the identifiers needed for the next operation.
// Host/session/profile handles and URL credentials never leave this adapter.
func browserMCPSafeResult(name string, result map[string]any) map[string]any {
	view := map[string]any{"ok": result["ok"]}
	switch name {
	case "browser_open":
		view["grant_id"] = result["grant_id"]
		view["reused"] = result["reused"]
		view["shared_window"] = result["shared_window"]
		if caps, ok := result["capabilities"]; ok {
			view["capabilities"] = caps
		}
		if tabs, ok := result["tabs"]; ok {
			view["tabs"] = tabs
		}
		if tab, ok := result["tab"]; ok {
			view["tab"] = tab
		}
	case "browser_tab_open", "browser_tab_bind_current", "browser_tab_activate", "browser_navigate":
		if tab, ok := result["tab"].(map[string]any); ok {
			url, _ := tab["url"].(string)
			safe, site := sanitizeBrowserMCPURL(url)
			view["tab"] = map[string]any{"id": tab["id"], "title": tab["title"], "url": safe, "site": site, "active": tab["active"], "focused": tab["focused"]}
		}
	case "browser_bookmarks_list":
		items := []map[string]any{}
		if bookmarks, ok := result["bookmarks"].([]any); ok {
			for _, raw := range bookmarks {
				if item, ok := raw.(map[string]any); ok {
					url, _ := item["url"].(string)
					safe, _ := sanitizeBrowserMCPURL(url)
					items = append(items, map[string]any{"title": item["title"], "url": safe, "folder": item["folder"]})
				}
			}
		}
		view["bookmarks"] = items
	case "browser_downloads_list":
		view["downloads"] = result["downloads"]
		if inProgress, ok := result["in_progress"]; ok {
			view["in_progress"] = inProgress
		} else {
			view["in_progress"] = []any{}
		}
		if count, ok := result["in_progress_count"]; ok {
			view["in_progress_count"] = count
		} else {
			view["in_progress_count"] = 0
		}
	case "browser_upload_file":
		if upload, ok := result["upload"]; ok {
			view["upload"] = upload
		}
	case "browser_download_materialize":
		view["path"] = result["path"]
		view["filename"] = result["filename"]
		view["size"] = result["size"]
		view["sha256"] = result["sha256"]
		view["media_type"] = result["media_type"]
	case "browser_cookie_metadata":
		view["cookies"] = result["cookies"]
	case "browser_frame", "browser_download_get":
		return result
	}
	return view
}

func (s *Server) browserMCPToolsFor(write bool) []mcpTool {
	tools := agentBrowserMCPTools()
	for _, operation := range s.browserMCPOperations() {
		if !operation.Write || write {
			tools = append(tools, operation.Tool)
		}
	}
	return tools
}
