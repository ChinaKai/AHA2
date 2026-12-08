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
	{"aha_knowledge_sync", "Acknowledge notifications or resume paused auto-sync after repair. Resume does not clear notices. Neither runs Git.", []petMCPAction{
		{"acknowledge", "aha_ack_knowledge_sync_notification"}, {"recover", "aha_recover_knowledge_sync"},
	}},
	{"aha_knowledge_read", "List knowledge metadata or read one entry.", []petMCPAction{
		{"list", "aha_list_knowledge"}, {"get", "aha_knowledge_detail"},
	}},
	{"aha_knowledge_write", "Write knowledge.", []petMCPAction{
		{"submit", "aha_submit_knowledge"}, {"request_delete", "aha_delete_knowledge"},
		{"move", petKnowledgeMove}, {"archive", petKnowledgeArchive}, {"create_topic", petKnowledgeCreateTopic},
	}},
	{"aha_skill_read", "List Skills or read one Skill, optionally including its files.", []petMCPAction{
		{"list", "aha_list_skills"}, {"get", "aha_skill_detail"},
	}},
	{"aha_skill_write", "Create or update a Skill. Supplied files replace the package and include SKILL.md. Deletion needs owner approval.", []petMCPAction{
		{"create", "aha_create_skill"}, {"update", "aha_update_skill"}, {"request_delete", "aha_delete_skill"},
	}},
	{"aha_prompt_template", "List, read, or request an owner-approved edit. Protected templates are read-only.", []petMCPAction{
		{"list", "aha_list_prompt_templates"}, {"get", "aha_prompt_template_detail"}, {"request_update", "aha_update_prompt_template"},
	}},
	{"aha_channels", "Read channel instances, endpoints, destinations, or conversation contacts. No credentials.", []petMCPAction{
		{"list", "aha_list_channels"}, {"get", "aha_channel_detail"},
		{"destinations", "aha_list_channel_destinations"}, {"contacts", "aha_channel_contacts"},
	}},
	{"aha_channel_admin", "Enable, reset bindings, archive, or permanently purge an archived channel. Requires owner approval.", []petMCPAction{
		{"set_enabled", "aha_set_channel_enabled"}, {"request_reset", "aha_reset_channel_binding"},
		{"request_archive", "aha_archive_channel"}, {"request_purge", "aha_purge_channel"},
	}},
	{"aha_task_channel", "Read, bind or unbind a Task channel route.", []petMCPAction{
		{"get", "aha_task_channel_route"}, {"bind", "aha_bind_task_channel"}, {"unbind", "aha_unbind_task_channel"},
	}},
	{"aha_provider", "Manage model providers. Credential changes need a reason. Deletion needs approval and no model references. No keys returned.", []petMCPAction{
		{"create", "aha_create_provider"}, {"update", "aha_update_provider"},
		{"request_delete", "aha_delete_provider"}, {"detect_models", "aha_detect_models"},
	}},
	{"aha_model", "Read or manage models. Deletion requires owner approval. Batch deletion is atomic (1-100 IDs). Catalog includes managed Claude account IDs. No credentials.", []petMCPAction{
		{"catalog", "aha_model_catalog"}, {"create", "aha_create_model"},
		{"update", "aha_update_model"}, {"request_delete", "aha_delete_models"},
		{"request_delete_one", "aha_delete_model"},
	}},
	{"aha_env_group", "Manage env groups. Environment replaces prior values, retaining one rollback version. No values returned. Deletion needs approval.", []petMCPAction{
		{"create", "aha_create_env_group"}, {"update", "aha_update_env_group"}, {"request_delete", "aha_delete_env_group"},
	}},
	{"aha_project", "List projects and Workspaces, create or patch a project, or request deletion of it and local children.", []petMCPAction{
		{"list", "aha_list_projects"}, {"create", "aha_create_project"},
		{"update", "aha_update_project"}, {"request_delete", "aha_delete_project"},
	}},
	{"aha_workspace", "Create or patch a Workspace, detect health, or request owner-approved deletion with its local Tasks. Native paths must exist.", []petMCPAction{
		{"create", "aha_create_workspace"}, {"update", "aha_update_workspace"},
		{"detect", "aha_detect_workspace"}, {"request_delete", "aha_delete_workspace"},
	}},
	{"aha_remote_workspace", "Take over a remote read-only Workspace with an explicit local target, or retire the mirror.", []petMCPAction{
		{"takeover", "aha_takeover_remote_workspace"}, {"retire", "aha_retire_remote_workspace_mirror"},
	}},
	{"aha_remote_task", "List remote read-only Task mirrors or retire one.", []petMCPAction{
		{"list", "aha_list_remote_tasks"}, {"retire", "aha_retire_remote_task_mirror"},
	}},
	{"aha_task_lifecycle", "Start, reopen, interrupt, follow or unfollow a Task. Deletion requires owner approval. Owner holds apply.", []petMCPAction{
		{"start", "aha_start_task"}, {"reopen", "aha_reopen_task"},
		{"interrupt", "aha_interrupt_task"}, {"request_delete", "aha_delete_task"},
		{"watch", "pet_watch_task"}, {"unwatch", "pet_unwatch_task"},
	}},
	{"aha_task_session", "Compact and reset, or reset without compaction, the Main Agent session.", []petMCPAction{
		{"compact", "aha_compact_task_session"}, {"reset", "aha_reset_task_session"},
	}},
	{"aha_task_config", "Update Task, Skills or future Main runtime. Provider uses model_id. Official uses wire_model or catalog ID. agy_native accepts default.", []petMCPAction{
		{"update_task", "aha_update_task"}, {"update_agent", "aha_update_task_agent"},
	}},
	{"aha_task_attachment", "List metadata, upload base64, delete a draft, or copy to a new unbound ID. After a failed or interrupted Turn, copy the original and send the new ID.", []petMCPAction{
		{"list", "aha_list_task_attachments"}, {"upload", "aha_upload_task_attachment"},
		{"delete", "aha_delete_task_attachment"}, {"copy", "aha_copy_task_attachment"},
	}},
	{"aha_hardware_resource", "List, create, patch or request deletion of hardware. Owner sets credentials in Web. No credentials accepted or returned.", []petMCPAction{
		{"list", "aha_hardware_resources"}, {"create", "aha_create_hardware_resource"},
		{"update", "aha_update_hardware_resource"}, {"request_delete", "aha_delete_hardware_resource"},
	}},
	{"aha_task_hardware_config", "Read a Task's hardware bindings or replace the full set.", []petMCPAction{
		{"get", "aha_task_hardware"}, {"replace", "aha_update_task_hardware"},
	}},
	{"aha_mail_account", "Create or patch a mail account. No credentials accepted or returned. Existing credentials lock SMTP target, TLS and sender.", []petMCPAction{
		{"create", "aha_create_mail_account"}, {"update", "aha_update_mail_account"},
	}},
	{"aha_mail_template", "Create or patch a mail template. Each write creates an immutable version. Updates keep scope and project.", []petMCPAction{
		{"create", "aha_create_mail_template"}, {"update", "aha_update_mail_template"},
	}},
	{"aha_mail_binding", "Create or patch a binding. Use upsert_task only for the explicit Task-scoped create-or-update operation. Approval is always required to send.", []petMCPAction{
		{"create", "aha_create_mail_binding"}, {"update", "aha_update_mail_binding"},
		{"upsert_task", "aha_update_task_mail"},
	}},
	{"aha_mail_catalog", "Read mail resources and effective Task bindings, or request owner approval to delete a resource. No credentials.", []petMCPAction{
		{"list", "aha_mail_resources"}, {"task", "aha_task_mail"}, {"request_delete", "aha_delete_mail_resource"},
	}},
	{"aha_mcp_discovery", "List MCP servers or probe connectivity and tools/list. Credential keys only. Errors are redacted.", []petMCPAction{
		{"list", "aha_list_mcp_servers"}, {"test", "aha_test_mcp_server"},
	}},
	{"aha_mcp_server", "Request owner approval for external MCP changes. No secret values or shell wrappers. Verify the source: it runs as the AHA service user.", []petMCPAction{
		{"request_create", "aha_request_mcp_server_create"}, {"request_update", "aha_request_mcp_server_update"},
		{"request_delete", "aha_request_mcp_server_delete"},
	}},
	{"aha_task_mcp", "Read or set Task MCP bindings. Only enabled, non-auto-injected servers. Changes for another Task require owner approval.", []petMCPAction{
		{"list", "aha_list_task_mcp_servers"}, {"set", "aha_set_task_mcp_servers"},
	}},
	{"aha_system", "Read redacted security and proxy settings, or ask the owner to approve a security change.", []petMCPAction{
		{"get", "aha_system_settings"}, {"request_security_update", "aha_update_security_settings"},
	}},
}

const (
	petKnowledgeMove        = "knowledge_move"
	petKnowledgeArchive     = "knowledge_archive"
	petKnowledgeCreateTopic = "knowledge_create_topic"
)

// These handlers have no standalone MCP name or legacy alias.
var petMCPGroupedInputs = map[string]map[string]any{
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
	requirements := make([]string, 0, len(group.actions))
	properties := map[string]any{}
	for _, action := range group.actions {
		actions = append(actions, action.action)
		schema := legacy[action.tool].Parameters
		if schema == nil {
			schema = petMCPGroupedInputs[action.tool]
		}
		if required, _ := schema["required"].([]string); len(required) > 0 {
			requirements = append(requirements, action.action+"("+strings.Join(required, ",")+")")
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
	description := group.description
	if len(requirements) > 0 {
		description += " Required input: " + strings.Join(requirements, " ") + "."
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
