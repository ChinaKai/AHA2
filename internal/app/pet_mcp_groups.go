package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/ChinaKai/AHA2/internal/gateway"
)

type petMCPAction struct {
	action string
	tool   string
}

type petMCPGroup struct {
	name        string
	description string
	actions     []petMCPAction
}

// The action table only selects a handler. In particular, it does not
// carry permissions or rewrite operation input, so those checks remain in the
// same path for both names. The MCP discovery schema is derived from that table.
var petMCPGroups = []petMCPGroup{
	{"pet_presence", "Animate the Web pet. Move coordinates are viewport fractions.", []petMCPAction{
		{"play", "pet_play"}, {"move_to", "pet_move_to"}, {"mood", "pet_mood"},
		{"thinking", "pet_thinking"}, {"sleep", "pet_sleep"}, {"wake", "pet_wake"},
	}},
	{"aha_knowledge_sync", "Acknowledge sync notices or resume auto-sync after repair without clearing notices. Neither runs Git.", []petMCPAction{
		{"acknowledge", "aha_ack_knowledge_sync_notification"}, {"recover", "aha_recover_knowledge_sync"},
	}},
	{"aha_knowledge_read", "List/search knowledge or get one by ID or slug (relative .md link ok).", []petMCPAction{
		{"list", "aha_list_knowledge"}, {"get", "aha_knowledge_detail"},
	}},
	{"aha_knowledge_write", "Write knowledge.", []petMCPAction{
		{"submit", "aha_submit_knowledge"}, {"request_delete", "aha_delete_knowledge"},
		{"move", petKnowledgeMove}, {"archive", petKnowledgeArchive}, {"create_topic", petKnowledgeCreateTopic},
	}},
	{"aha_skill_read", "List Skills or read a Skill with optional files.", []petMCPAction{
		{"list", "aha_list_skills"}, {"get", "aha_skill_detail"},
	}},
	{"aha_skill_write", "Write Skills. Supplied files replace the package and require SKILL.md. Owner approves deletion.", []petMCPAction{
		{"create", "aha_create_skill"}, {"update", "aha_update_skill"}, {"request_delete", "aha_delete_skill"},
	}},
	{"aha_prompt_template", "List, read, or request an owner-approved edit. Protected templates are read-only.", []petMCPAction{
		{"list", "aha_list_prompt_templates"}, {"get", "aha_prompt_template_detail"}, {"request_update", "aha_update_prompt_template"},
	}},
	{"aha_channels", "Read-only channel data. No credentials.", []petMCPAction{
		{"list", "aha_list_channels"}, {"get", "aha_channel_detail"},
		{"destinations", "aha_list_channel_destinations"}, {"contacts", "aha_channel_contacts"},
	}},
	{"aha_channel_dead_letters", "manage_channels only. List oldest first (cursor, limit 1-100). Request owner approval for 1-200 explicit IDs in one conversation. Execute only that approved list within 24h. Never resend.", []petMCPAction{
		{"list", petListDeadLetters}, {"request_skip", petRequestDeadLetterSkip}, {"execute_skip", petExecuteDeadLetterSkip},
	}},
	{"aha_channel_admin", "Channel admin requires owner approval. Reset bindings or permanently purge archived channels.", []petMCPAction{
		{"set_enabled", "aha_set_channel_enabled"}, {"request_reset", "aha_reset_channel_binding"},
		{"request_archive", "aha_archive_channel"}, {"request_purge", "aha_purge_channel"},
	}},
	{"aha_task_channel", "Task channel routes.", []petMCPAction{
		{"get", "aha_task_channel_route"}, {"bind", "aha_bind_task_channel"}, {"unbind", "aha_unbind_task_channel"},
	}},
	{"aha_provider", "Manage model providers. Credential changes need a reason. Deletion needs approval and no model references. No keys returned.", []petMCPAction{
		{"create", "aha_create_provider"}, {"update", "aha_update_provider"},
		{"request_delete", "aha_delete_provider"}, {"detect_models", "aha_detect_models"},
	}},
	{"aha_model", "Manage models. Owner approves deletion. Atomic batch deletion: 1-100 IDs. Catalog adds Codex/Agy summaries with manage_models. No credentials.", []petMCPAction{
		{"catalog", "aha_model_catalog"}, {"create", "aha_create_model"},
		{"update", "aha_update_model"}, {"request_delete", "aha_delete_models"},
		{"request_delete_one", "aha_delete_model"},
	}},
	{"aha_env_group", "Manage env groups. New values replace old, keeping one rollback version. No values returned. Deletion needs approval.", []petMCPAction{
		{"create", "aha_create_env_group"}, {"update", "aha_update_env_group"}, {"request_delete", "aha_delete_env_group"},
	}},
	{"aha_project", "Manage projects and list Workspaces. Deletion requests include local Tasks and Workspaces.", []petMCPAction{
		{"list", "aha_list_projects"}, {"create", "aha_create_project"},
		{"update", "aha_update_project"}, {"request_delete", "aha_delete_project"},
	}},
	{"aha_workspace", "Manage Workspaces and check health. Native paths must exist. Owner approves deletion with local Tasks.", []petMCPAction{
		{"create", "aha_create_workspace"}, {"update", "aha_update_workspace"},
		{"detect", "aha_detect_workspace"}, {"request_delete", "aha_delete_workspace"},
	}},
	{"aha_remote_workspace", "Take over a read-only Workspace mirror with an explicit local target, or retire it.", []petMCPAction{
		{"takeover", "aha_takeover_remote_workspace"}, {"retire", "aha_retire_remote_workspace_mirror"},
	}},
	{"aha_remote_task", "List remote read-only Task mirrors or retire one.", []petMCPAction{
		{"list", "aha_list_remote_tasks"}, {"retire", "aha_retire_remote_task_mirror"},
	}},
	{"aha_task_lifecycle", "Manage Task state and watches. Owner holds apply and approves deletion.", []petMCPAction{
		{"start", "aha_start_task"}, {"reopen", "aha_reopen_task"},
		{"interrupt", "aha_interrupt_task"}, {"request_delete", "aha_delete_task"},
		{"watch", "pet_watch_task"}, {"unwatch", "pet_unwatch_task"},
		{"hand_back", "pet_hand_back_task"}, {"reclaim", "pet_reclaim_task"}, {"recheck", "pet_recheck_work"},
		{"cancel_draft", petTaskCancelDraft},
	}},
	{"aha_task_session", "Reset the Main Agent session with optional compaction.", []petMCPAction{
		{"compact", "aha_compact_task_session"}, {"reset", "aha_reset_task_session"},
	}},
	{"aha_task_config", "Update Task/Skills or runtime. Idle sub: omit filesystem/approval. Provider: model_id; official: wire_model/catalog ID.", []petMCPAction{
		{"update_task", "aha_update_task"}, {"update_agent", "aha_update_task_agent"},
	}},
	{"aha_task_attachment", "List metadata, upload base64, delete drafts or copy to a new unbound ID. Resend with the copy after a failed or interrupted Turn.", []petMCPAction{
		{"list", "aha_list_task_attachments"}, {"upload", "aha_upload_task_attachment"},
		{"delete", "aha_delete_task_attachment"}, {"copy", "aha_copy_task_attachment"},
	}},
	{"aha_hardware_resource", "Manage hardware. Owner sets credentials in Web. No credentials accepted or returned.", []petMCPAction{
		{"list", "aha_hardware_resources"}, {"create", "aha_create_hardware_resource"},
		{"update", "aha_update_hardware_resource"}, {"request_delete", "aha_delete_hardware_resource"},
	}},
	{"aha_task_hardware_config", "Read or fully replace Task hardware bindings.", []petMCPAction{
		{"get", "aha_task_hardware"}, {"replace", "aha_update_task_hardware"},
	}},
	{"aha_mail_account", "Manage mail accounts. No credentials accepted or returned. Existing credentials lock SMTP target, TLS and sender.", []petMCPAction{
		{"create", "aha_create_mail_account"}, {"update", "aha_update_mail_account"},
	}},
	{"aha_mail_template", "Write immutable mail template versions. Updates keep scope and project.", []petMCPAction{
		{"create", "aha_create_mail_template"}, {"update", "aha_update_mail_template"},
	}},
	{"aha_mail_binding", "Manage mail bindings. upsert_task creates or updates an explicit Task binding. Sends always require approval.", []petMCPAction{
		{"create", "aha_create_mail_binding"}, {"update", "aha_update_mail_binding"},
		{"upsert_task", "aha_update_task_mail"},
	}},
	{"aha_mail_catalog", "Read mail resources and effective Task bindings. Owner approves resource deletion. No credentials.", []petMCPAction{
		{"list", "aha_mail_resources"}, {"task", "aha_task_mail"}, {"request_delete", "aha_delete_mail_resource"},
	}},
	{"aha_mcp_discovery", "List MCP servers or probe connectivity and tools/list. Credential keys only. Errors are redacted.", []petMCPAction{
		{"list", "aha_list_mcp_servers"}, {"test", "aha_test_mcp_server"},
	}},
	{"aha_mcp_server", "External MCP changes need owner approval. Env/header keys only; owner sets values. No shell wrappers. Verify source: servers run as the AHA service user.", []petMCPAction{
		{"request_create", "aha_request_mcp_server_create"}, {"request_update", "aha_request_mcp_server_update"},
		{"request_delete", "aha_request_mcp_server_delete"},
	}},
	{"aha_task_mcp", "Read Task MCP bindings or set enabled, non-auto-injected servers. Owner approves changes to other Tasks.", []petMCPAction{
		{"list", "aha_list_task_mcp_servers"}, {"set", "aha_set_task_mcp_servers"},
	}},
	{"aha_system", "Read redacted security and proxy settings. Owner approves security changes.", []petMCPAction{
		{"get", "aha_system_settings"}, {"request_security_update", "aha_update_security_settings"},
	}},
}

const (
	petKnowledgeMove        = "knowledge_move"
	petKnowledgeArchive     = "knowledge_archive"
	petKnowledgeCreateTopic = "knowledge_create_topic"
	petTaskCancelDraft      = "task_cancel_draft"
)

// These handlers have no standalone MCP name or legacy alias.
var petMCPGroupedInputs = map[string]map[string]any{
	petListDeadLetters: {"required": []string{"instance_id"}, "properties": map[string]any{
		"instance_id": map[string]any{"type": "string"}, "conversation_id": map[string]any{"type": "string"}, "cursor": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer"},
	}},
	petRequestDeadLetterSkip: {"required": []string{"instance_id", "conversation_id", "delivery_ids", "reason"}, "properties": map[string]any{
		"instance_id": map[string]any{"type": "string"}, "conversation_id": map[string]any{"type": "string"}, "delivery_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "reason": map[string]any{"type": "string", "description": "At least 8 characters."},
	}},
	petExecuteDeadLetterSkip: {"required": []string{"instance_id", "approval_id"}, "properties": map[string]any{
		"instance_id": map[string]any{"type": "string"}, "approval_id": map[string]any{"type": "string"},
	}},
	petKnowledgeCreateTopic: {
		"required": []string{"project_id", "slug", "title"},
		"properties": map[string]any{
			"project_id": map[string]any{"type": "string"},
			"slug":       map[string]any{"type": "string"},
			"title":      map[string]any{"type": "string"},
			"parent_id":  map[string]any{"type": "string"},
		},
	},
	petKnowledgeMove: {
		"required": []string{"knowledge_id", "parent_id"},
		"properties": map[string]any{
			"knowledge_id": map[string]any{"type": "string"},
			"parent_id":    map[string]any{"type": "string", "description": "Same-library topic index ID."},
			"slug":         map[string]any{"type": "string"},
			"reason":       map[string]any{"type": "string"},
		},
	},
	petKnowledgeArchive: {
		"required": []string{"knowledge_id", "reason"},
		"properties": map[string]any{
			"knowledge_id": map[string]any{"type": "string"},
			"reason":       map[string]any{"type": "string"},
		},
	},
	petTaskCancelDraft: {
		"required": []string{"task_id"},
		"properties": map[string]any{
			"task_id": map[string]any{"type": "string"},
			"reason":  map[string]any{"type": "string"},
		},
	},
}

func advertisedPetMCPTools() []gateway.ChatTool {
	legacy := allPetMCPTools()
	byName := make(map[string]gateway.ChatTool, len(legacy))
	for _, tool := range legacy {
		byName[tool.Name] = tool
	}
	// Permission lookup is part of aha_capabilities; the old name still calls
	// its original handler and preserves the unwrapped response.
	grouped := map[string]bool{"aha_pet_permissions": true}
	tools := make([]gateway.ChatTool, 0, len(legacy))
	for _, group := range petMCPGroups {
		tools = append(tools, group.schema(byName))
		for _, action := range group.actions {
			grouped[action.tool] = true
		}
	}
	for _, tool := range legacy {
		if !grouped[tool.Name] {
			tools = append(tools, tool)
		}
	}
	return tools
}

func (group petMCPGroup) schema(legacy map[string]gateway.ChatTool) gateway.ChatTool {
	actions := make([]string, 0, len(group.actions))
	// Actions with the same required fields share one entry, e.g.
	// "start/reopen(task_id)", in the order they first appear.
	var requiredOrder []string
	requiredBy := map[string][]string{}
	properties := map[string]any{}
	for _, action := range group.actions {
		actions = append(actions, action.action)
		schema := legacy[action.tool].Parameters
		if schema == nil {
			schema = petMCPGroupedInputs[action.tool]
		}
		if required, _ := schema["required"].([]string); len(required) > 0 {
			fields := strings.Join(required, ",")
			if requiredBy[fields] == nil {
				requiredOrder = append(requiredOrder, fields)
			}
			requiredBy[fields] = append(requiredBy[fields], action.action)
		}
		fields, _ := schema["properties"].(map[string]any)
		for name, field := range fields {
			previous, _ := properties[name].(map[string]any)
			// Fields shared by actions have the same validation shape. Prefer
			// the version with prose when it is only documented in one action.
			if previous["description"] == nil {
				properties[name] = field
			}
		}
	}
	requirements := make([]string, 0, len(requiredOrder))
	for _, fields := range requiredOrder {
		requirements = append(requirements, strings.Join(requiredBy[fields], "/")+"("+fields+")")
	}
	description := group.description
	if len(requirements) > 0 {
		description += " Required: " + strings.Join(requirements, " ") + "."
	}
	return gateway.ChatTool{
		Name: group.name, Description: description,
		Parameters: map[string]any{
			"type": "object", "required": []string{"action"}, "additionalProperties": false,
			"properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": actions},
				"input":  map[string]any{"type": "object", "properties": properties},
			},
		},
	}
}

func resolvePetMCPCall(name string, args json.RawMessage) (string, json.RawMessage, error) {
	group := petMCPGroupNamed(name)
	if group == nil {
		if _, groupedOnly := petMCPGroupedInputs[name]; groupedOnly {
			return "", nil, fmt.Errorf("unknown pet MCP tool %q", name)
		}
		return name, args, nil
	}
	var input struct {
		Action string          `json:"action"`
		Input  json.RawMessage `json:"input"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return "", nil, fmt.Errorf("%s requires an action and an optional input object", name)
	}
	for _, action := range group.actions {
		if input.Action == action.action {
			raw := bytes.TrimSpace(input.Input)
			if len(raw) == 0 {
				raw = json.RawMessage(`{}`)
			}
			if raw[0] != '{' {
				return "", nil, fmt.Errorf("%s input must be an object", name)
			}
			return action.tool, raw, nil
		}
	}
	return "", nil, fmt.Errorf("%s requires a valid action", name)
}

func petMCPGroupNamed(name string) *petMCPGroup {
	for i := range petMCPGroups {
		if petMCPGroups[i].name == name {
			return &petMCPGroups[i]
		}
	}
	return nil
}
