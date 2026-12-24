package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func (s *Service) normalizeTaskMCPServers(ctx context.Context, project domain.Project, requested []string) ([]string, error) {
	servers, err := s.store.ListMCPServers(ctx)
	if err != nil {
		return nil, err
	}
	allowed := map[string]domain.MCPServer{}
	for _, server := range servers {
		allowed[server.ID] = server
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(requested)+1)
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		if _, ok := allowed[id]; !ok {
			return
		}
		seen[id] = true
		result = append(result, id)
	}
	if project.ID == petProjectID {
		add("mcp_pet")
	}
	for _, id := range requested {
		id = strings.TrimSpace(id)
		if id == "mcp_channel" || id == "mcp_mail" || id == "mcp_core" || id == knowledgeMCPName || id == workspaceMCPName || id == collabMCPName || id == browserMCPName || id == hardwareMCPName || id == desktopMCPName || (id == "mcp_pet" && project.ID != petProjectID) {
			continue
		}
		server, ok := allowed[id]
		if !ok || !server.Enabled {
			continue
		}
		add(id)
	}
	return result, nil
}

func (s *Service) MCPServers(ctx context.Context) ([]domain.MCPServer, error) {
	items, err := s.store.ListMCPServers(ctx)
	if err != nil {
		return nil, err
	}
	for index := range items {
		if items[index].ID == "mcp_pet" {
			items[index].Health = "ok"
			items[index].LastError = ""
			items[index].Tools = petMCPToolDetails()
		}
	}
	// Legacy rows could predate the reserved-namespace validation. Surface a
	// conflict instead of silently rendering two backend tables with the same
	// normalized key; runtime injection skips these entries as well.
	seenMCPNamespaces := map[string]string{}
	for index := range items {
		namespace := normalizedMCPIdentifier(items[index].ID)
		if namespace == "" {
			continue
		}
		if reservedMCPIdentifier(items[index].ID) {
			items[index].Health = "error"
			items[index].LastError = "MCP ID uses the reserved aha2_* namespace after normalization; this server is not injected"
			continue
		}
		if !items[index].Builtin && isBuiltinMCPIdentifier(items[index].ID) {
			items[index].Health = "error"
			items[index].LastError = "MCP ID conflicts with a built-in MCP namespace after normalization; this server is not injected"
			continue
		}
		if previous, ok := seenMCPNamespaces[namespace]; ok && previous != items[index].ID {
			items[index].Health = "error"
			items[index].LastError = fmt.Sprintf("MCP ID conflicts with %s after normalization; this server is not injected", previous)
			continue
		}
		seenMCPNamespaces[namespace] = items[index].ID
	}
	// The channel MCP is turn-scoped: its URL and token come from the current
	// Agent capability and it is attached only to channel-routed Turns. Keep it
	// virtual instead of persisting a server whose address would be misleading,
	// but still list it so the MCP page shows every built-in capability.
	channel := s.channelMCPDetail()
	mail := s.mailMCPDetail()
	core := s.coreMCPDetail()
	knowledge := s.knowledgeMCPDetail()
	workspace := s.workspaceMCPDetail()
	collab := s.collabMCPDetail()
	browser := s.browserMCPDetail()
	hardware := s.hardwareMCPDetail()
	desktop := s.desktopMCPDetail()
	insertAt := 0
	for index, item := range items {
		if item.Builtin {
			insertAt = index + 1
		}
	}
	combined := make([]domain.MCPServer, 0, len(items)+9)
	combined = append(combined, items[:insertAt]...)
	combined = append(combined, channel, mail, core, knowledge, workspace, collab, browser, hardware, desktop)
	combined = append(combined, items[insertAt:]...)
	return combined, nil
}

// coreMCPDetail describes the built-in core Task API MCP without claiming a
// static URL. The endpoint is injected per Turn by mcpRuntimeForTurn and uses
// the same short-lived Turn capability as every other Agent endpoint.
func (s *Service) coreMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	descriptions := map[string]string{
		"app_list":               "查看 owner 共享给本 Task 的应用。",
		"app_open":               "按需启动并打开获共享的应用，返回画面。同一实例仅限一个 Task，忙时不排队。",
		"app_observe":            "读取共享应用的当前画面。",
		"app_action":             "给获共享的应用发送一次键鼠或文本操作。",
		"app_status":             "查看共享应用状态和本轮连接。",
		"app_close":              "关闭本轮应用视图，保留应用、授权和数据。",
		"inbox_wait":             "读取并认领当前 Turn 的 live inbox 消息（只读工具）。",
		"task_get":               "读取当前 Task 或同 Project 的另一个 Task 摘要；不跨 Project。",
		"task_list":              "列出当前 Project 内最近的 Task 摘要。",
		"capabilities":           "读取当前 Turn 的 Agent 能力清单。",
		"memory_update":          "更新当前 Task 的状态卡（现在到哪了、下一步、约束、待决定事项、按 ID 合并的分线），可同时变更目标；Main 专用。",
		"progress":               "上报一条进度消息；Main 专用。",
		"task_message":           "Main 向同 Project 的另一个可写 Task 发送消息和本 Task 的附件，返回目标附件 ID，来源标记为 peer task。",
		"attachment_bind":        "把当前 Task 已上传且未绑定的附件 ID 绑定到一条附件消息；Main 专用。",
		"attachment_upload":      "可写 Main Turn（含宠物）按相对路径流式上传工作区文件，返回附件 ID。",
		"attachment_materialize": "把本 Task 附件流式保存到当前 Agent 的 scratch，只返回路径、字节数、SHA-256 和媒体类型。",
	}
	tools := make([]domain.MCPTool, 0, len(coreMCPReadToolNames)+len(coreMCPWriteToolNames))
	for _, name := range coreMCPToolNames(true) {
		tools = append(tools, domain.MCPTool{Name: name, Description: descriptions[name]})
	}
	return domain.MCPServer{
		ID: "mcp_core", Name: "核心 Agent API（内置）",
		Description: "每个普通 Turn 自动注入；Main 获得读写工具，其他 Agent 只获得只读工具。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: tools, CreatedAt: now, UpdatedAt: now,
	}
}

// mailMCPDetail describes the built-in mail MCP without claiming a static URL.
// The endpoint is injected per Turn when the Task has at least one enabled mail
// binding.
func (s *Service) mailMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	tools := make([]domain.MCPTool, 0, len(mailMCPToolNames))
	descriptions := map[string]string{
		"mail_list_accounts":   "列出当前 Task 可用的邮件账号（不含凭据）。",
		"mail_list_templates":  "列出当前 Task/Project 可见的活动模板及 mode/description/version 元数据。",
		"mail_template_detail": "返回模板完整示例主题、正文、填写说明与模式；guide 模式由调用方自行撰写最终内容。",
		"mail_preview":         "按账号、模板（或直接主题/正文）、收件人与受控附件渲染预览并校验。",
		"mail_send":            "按模板或直接主题/正文创建待 Owner 审批的邮件；固定返回 pending_approval。",
		"mail_get_status":      "查询当前 Task 邮件的审批与投递状态。",
	}
	for _, name := range mailMCPToolNames {
		tools = append(tools, domain.MCPTool{Name: name, Description: descriptions[name]})
	}
	return domain.MCPServer{
		ID: "mcp_mail", Name: "邮件（内置）",
		Description: "Task 绑定邮件账号后自动注入；提供账号、模板、预览、发送与状态工具。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: tools, CreatedAt: now, UpdatedAt: now,
	}
}

// channelMCPDetail describes the built-in channel MCP without claiming a
// static URL. The actual endpoint is injected per Turn.
func (s *Service) channelMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	return domain.MCPServer{
		ID: "mcp_channel", Name: "渠道（内置）",
		Description: "渠道 Turn 可回复原消息。Owner 在 Web 明确要求发送时，Main 可向 Task 已绑定的某个群发消息和附件，多群时须指定 conversation_id。飞书话题支持撤销免 @ 唤醒。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: []domain.MCPTool{
			{Name: "channel_reply", Description: "回复触发本 Turn 的渠道消息；立即送达，只在最终答复时调用一次。群聊里自动 @ 发送者，可另外 @ 联系人。"},
			{Name: "channel_reply_decision", Description: "结案一条飞书路由消息。理由显示在 AHA Web 状态卡。"},
			{Name: "channel_request_permission", Description: "为非 Owner 群成员的敏感操作申请权限。申请会一直等待 Owner 批准或拒绝，批准后才能执行。"},
			{Name: "channel_contacts", Description: "列出本 Task 某个群里可以 @ 的联系人及其 ID，供渠道回复或主动发送使用。多群时按 conversation_id 指定群。"},
			{Name: "channel_outreach", Description: "仅当 Owner 在本轮 Web 对话明确要求时，向 Task 已绑定的一个群发送消息和附件。Task 绑定多个群时必须传 conversation_id，不会自动选群。指定已有话题时，传入该话题的入站回执 ID。"},
			{Name: "channel_revoke_topic_wake", Description: "问题处理完后，撤销当前飞书群话题的免 @ 唤醒。再次 @ 机器人可恢复。"},
			{Name: ChannelDocumentToolName, Description: "读取飞书 wiki 和 docx 正文。工具按 Turn 动态注入，读取需要可用的飞书实例。"},
			{Name: ChannelDocumentMediaToolName, Description: "列举或下载飞书 wiki 和 docx 的文件和图片。工具按 Turn 动态注入，下载需要 Task 写权限。"},
			{Name: ChannelDocumentWriteToolName, Description: "列举飞书文档块、编辑内容并上传文件和图片。写入需要可写 Turn，非 Owner 渠道请求须经 Owner 批准。"},
		},
		CreatedAt: now, UpdatedAt: now,
	}
}

// knowledgeMCPDetail describes the built-in knowledge domain MCP. The endpoint
// is injected per Turn with the Turn capability; it claims no static URL.
func (s *Service) knowledgeMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	descriptions := map[string]string{
		"knowledge_list":     "列出当前 Project 与全局知识的元数据；支持查询、类型和分页，不返回正文或其他 Project。",
		"knowledge_get":      "读取当前可读范围内一条知识的正文并标明 vault/legacy 来源；跨 Project ID 按未找到处理。",
		"knowledge_guide":    "读取知识库静态指南；不暴露内部路径或凭据。",
		"skill_list":         "列出当前 Task 已选 Skill 的元数据；不包含打包文件、vault key 或内部路径。",
		"skill_get":          "只读读取当前 Task 已选 Skill 的说明；不包含打包文件、vault key 或内部路径。",
		"knowledge_submit":   "仅限可写 Main Turn。提交当前 Project 的知识候选，或创建主题、移动 inbox 条目和归档知识。候选按项目规则审核。",
		"knowledge_feedback": "为当前可读范围内的一条知识记录 helped/stale/wrong；Main 专用。",
	}
	tools := make([]domain.MCPTool, 0, len(knowledgeMCPReadToolNames)+len(knowledgeMCPWriteToolNames))
	for _, name := range knowledgeMCPToolNames(true) {
		tools = append(tools, domain.MCPTool{Name: name, Description: descriptions[name]})
	}
	return domain.MCPServer{
		ID: knowledgeMCPName, Name: "知识库（内置）",
		Description: "当前 Task 开启知识时自动注入；读取工具对所有 Agent 开放，写入工具仅限可写 Main。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: tools, CreatedAt: now, UpdatedAt: now,
	}
}

// workspaceMCPDetail describes the built-in workspace domain MCP. The endpoint
// is injected per Turn and claims no static URL. Process writes require a
// writable Main snapshot; shell/file/forwarding remain dedicated Agent APIs.
func (s *Service) workspaceMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	descriptions := map[string]string{
		"workspace_process_start": "在当前Task的可写Workspace里启动托管进程；Main和实时权限检查。",
		"workspace_process_stop":  "停止当前Task的托管进程；不允许寻址其他Task进程。",
		"workspace_list":          "读取当前 Task 绑定 Workspace 的非敏感元数据；不含根路径、SSH 凭据或内部地址。",
		"workspace_process_list":  "列出当前 Task 管理的进程状态摘要；不含命令行、环境变量、工作目录或输出。",
		"workspace_process_get":   "按名称读取当前 Task 的一个进程状态摘要；跨 Task 名称按未找到处理。",
		"workspace_runtime_list":  "列出当前 Project 可用的运行配置字段与非密钥值；不含 token、密钥、环境变量或内网地址。",
	}
	tools := make([]domain.MCPTool, 0, len(WorkspaceMCPToolNames()))
	for _, name := range WorkspaceMCPToolNames() {
		tools = append(tools, domain.MCPTool{Name: name, Description: descriptions[name]})
	}
	return domain.MCPServer{
		ID: workspaceMCPName, Name: "工作区（内置）",
		Description: "Task 绑定 Workspace 后自动注入；提供元数据、进程状态和运行配置，可写 Main 可在当前 Task 范围内启停托管进程。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: tools, CreatedAt: now, UpdatedAt: now,
	}
}

// collabMCPDetail describes the built-in collaboration domain MCP. The endpoint
// is injected per Turn for a Main agent in auto collaboration mode; it claims
// no static URL. It offers batch submit and wait, sub-agent model edits and the
// read-only runtime options those two choose from.
func (s *Service) collabMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	descriptions := map[string]string{
		"collab_batch_submit":    "向当前 Task 的子 Agent 提交一个协作批次，可为每个子 Agent 指定模型和托管账号；仅自动协作模式的 Main 可用，沿用现有数量上限与去重校验。",
		"collab_batch_wait":      "按批次读取子 Agent 结果和完成状态。Main 也可以用 inbox_wait 领取终态结果，两个入口各用自己的游标。",
		"collab_agent_config":    "仅 Main 可修改当前 Task 内已有且空闲的子 Agent 的模型和推理设置。",
		"collab_runtime_options": "只读：列出当前 Task 各 Agent 的运行配置、可选模型，以及 Codex / Agy / Claude 托管账号的 ID、显示名、状态和配额摘要，不含任何凭据。",
		"collab_message":         "仅 Main：向本轮仍在执行的子 Agent 发送中途纠偏或补充，经其实时 Inbox 投递；不新建批次或 Turn，子 Agent 收尾或结束后拒绝。",
	}
	tools := make([]domain.MCPTool, 0, len(collabMCPToolNames))
	for _, name := range collabMCPToolNames {
		tools = append(tools, domain.MCPTool{Name: name, Description: descriptions[name]})
	}
	return domain.MCPServer{
		ID: collabMCPName, Name: "协作（内置）",
		Description: "Task 为自动协作模式且当前由 Main 执行时注入，不看消息来自 Web 还是渠道；提供批次提交与等待、中途消息、子 Agent 选模型和账号，只读 Agent 与单 Agent 模式均不注入。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: tools, CreatedAt: now, UpdatedAt: now,
	}
}

// browserMCPDetail describes the built-in shared-browser domain MCP. The
// endpoint is injected per Turn only while the Task holds an active browser
// grant; actions and tab lifecycle retain service capabilities, Main/write
// boundaries and per-call grant checks. Cookie values stay on secure owner flows.
func (s *Service) browserMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	descriptions := map[string]string{
		"browser_status":               "读取当前 Task 浏览器租约状态、授权 ID、能力列表、标签页数量与按需开启标志；不含 Profile 路径、Cookie 或凭据。",
		"browser_tabs_list":            "列出当前授权下的标签页 ID、标题、站点与去掉 query/fragment 的网址；不含页面内容。",
		"browser_snapshot":             "读取当前标签页的可读文本与最多 200 个元素（ref/role/name/bounds）；不含输入值、HTML、Cookie 或可执行动作。",
		"browser_open":                 "按 owner 为当前 Task 绑定的 Profile 按需打开或幂等复用共享浏览器（支持分窗时自动分窗），可选传入 url 打开标签页并传 snapshot_after 直接返回首屏快照；不接受 profile_id。",
		"browser_navigate":             "在已授权标签页跳转网址，支持 wait_for 条件等待与 snapshot_after / frame_after 后置采样以减少往返轮次。",
		"browser_action":               "在已授权标签页执行单步动作或 1–8 步 actions 短序列批处理，支持 wait_for 条件等待、wait_for_download 下载回执与 snapshot_after / frame_after 后置采样。",
		"browser_download_materialize": "将当前授权下的浏览器下载流式落盘到当前 Agent 的 scratch 目录，仅返回路径、文件名、字节数、SHA-256 和媒体类型；支持大于 2 MiB 的大文件，不经模型上下文且不自动解压。",
		"browser_upload_file":          "按当前 Task 工作区相对路径或当前 Agent 隔离 scratch 路径流式上传 1–5 个文件到已授权标签页；支持大文件，仅可写 Main 且非渠道托管 Turn 可用。",
	}
	tools := make([]domain.MCPTool, 0, len(BrowserMCPToolNames()))
	for _, name := range BrowserMCPToolNames() {
		description := descriptions[name]
		if description == "" {
			description = "在当前 Task 已有授权和能力范围内执行 " + name + "；每次调用重查授权，敏感 Cookie 值不返回模型。"
		}
		tools = append(tools, domain.MCPTool{Name: name, Description: description})
	}
	return domain.MCPServer{
		ID: browserMCPName, Name: "共享浏览器（内置）",
		Description: "Task 持有活跃浏览器授权，或开启按需共享浏览器开关并绑定有效 Profile 时自动注入；提供状态、按需打开、页面、帧、下载、书签和 Cookie 元数据，Main 在当前权限允许时可打开、管理标签、导航、动作、上传和释放授权。凭据和绑定目标仍由 owner 管理。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: tools, CreatedAt: now, UpdatedAt: now,
	}
}

// hardwareMCPDetail describes the built-in Task hardware domain MCP. Its
// injection trigger (a bound hardware group) is independent from the browser
// domain. Device I/O reuses the existing Agent hardware API and is only
// advertised to authorized writable Main Turns. Configuration is owner-managed.
func (s *Service) hardwareMCPDetail() domain.MCPServer {
	now := s.now().UTC()
	descriptions := map[string]string{
		"hardware_connect":          "连接当前 Task 已绑定的设备；支持 login=true 一步自动登录并返回最终状态与 next_after；保留资源权限与 host key 检查，不接收或返回凭据。",
		"hardware_disconnect":       "断开已绑定设备连接。",
		"hardware_send":             "向已绑定、可读写的连接发送数据；返回 before_after/next_after，带 wait_ms 或 expect 时直接返回窗口内新输出。",
		"hardware_login":            "用服务端已保存的凭据登录设备。不接收密码。可用 force 重登。",
		"hardware_adb_exec":         "执行设备范围的 ADB 命令；不允许 host 管理或配对。encoding 默认 auto，文本输出直接返回 stdout。",
		"hardware_exec":             "在串口/Telnet/SSH 设备上执行单条或批量（1-10 条）shell 命令；支持 auto_connect 自动起手、stop_on_error 与服务端 grep/tail_lines 裁剪。",
		"hardware_file_materialize": "把 ADB 拉取/ADB 命令输出/SSH 拉取的设备文件流式落到自己的 scratch，只返回路径、字节数、SHA-256 和媒体类型。",
		"hardware_file_push":        "把当前 Task 工作区或自己 scratch 内的普通文件受控推送到可写 ADB/SSH 设备（上限 64 MiB），返回字节数、SHA-256 与目标确认状态。",
		"hardware_list":             "列出当前 Task 绑定的硬件资源 ID、名称、说明（如有）、模式、权限、连接方式、协议、登录状态与健康状态；不含密码、凭据引用、串口设备或网络配置。",
		"hardware_terminal_read":    "只读已绑定设备的终端记录，单次响应上限 64 KiB。支持 wait_for/wait_regex 零写入等待关键字；text 默认合并分片并去 ANSI，可按方向/grep/tail_lines 过滤；base64/hex 读取原始接收字节。",
	}
	tools := make([]domain.MCPTool, 0, len(HardwareMCPToolNames()))
	for _, name := range HardwareMCPToolNames() {
		tools = append(tools, domain.MCPTool{Name: name, Description: descriptions[name]})
	}
	return domain.MCPServer{
		ID: hardwareMCPName, Name: "Task 硬件（内置）",
		Description: "Task 绑定硬件资源后自动注入；提供元数据、有界终端读取和设备文件落盘 scratch，Main 在当前权限允许时可连接、断开、发送、登录、执行命令和执行 ADB；凭据与信任仍由 owner 管理。",
		Transport:   "builtin", Enabled: true, Builtin: true, AutoInject: true, Health: "ok",
		Tools: tools, CreatedAt: now, UpdatedAt: now,
	}
}

// normalizedMCPIdentifier mirrors the namespace normalization applied by an
// MCP backend that has to express a server name as a TOML key: case is folded
// and hyphen/dot separators become underscores. It is used only for collision
// and reserved-namespace checks; stored and rendered names are never rewritten.
func normalizedMCPIdentifier(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, "-", "_")
	value = strings.ReplaceAll(value, ".", "_")
	return value
}

func isBuiltinMCPIdentifier(value string) bool {
	switch normalizedMCPIdentifier(value) {
	case "mcp_pet", "mcp_channel", "mcp_mail", "mcp_core":
		return true
	}
	return false
}

// reservedMCPIdentifier reports whether a server ID or display name falls in
// the aha2_* namespace reserved for built-in, Turn-scoped MCP servers. A user
// server must never shadow a built-in tool namespace, including a hyphen, dot
// or case variant that a backend would normalize onto the same key. Catalog
// diagnostics and runtime injection both use this helper so a legacy row
// cannot be diagnosed yet still injected.
func reservedMCPIdentifier(value string) bool {
	return strings.HasPrefix(normalizedMCPIdentifier(value), "aha2_")
}

func (s *Service) SaveMCPServer(ctx context.Context, item domain.MCPServer) (domain.MCPServer, error) {
	item.ID = strings.TrimSpace(item.ID)
	if isBuiltinMCPIdentifier(item.ID) {
		return domain.MCPServer{}, fmt.Errorf("builtin MCP cannot be modified")
	}
	item.Name = strings.TrimSpace(item.Name)
	if reservedMCPIdentifier(item.ID) || reservedMCPIdentifier(item.Name) {
		return domain.MCPServer{}, fmt.Errorf("MCP ID or name uses the reserved aha2_* namespace after normalization")
	}
	item.URL = strings.TrimSpace(item.URL)
	item.Transport = strings.TrimSpace(strings.ToLower(item.Transport))
	if item.Transport == "" {
		item.Transport = "http"
	}
	if item.Transport != "http" && item.Transport != "stdio" {
		return domain.MCPServer{}, fmt.Errorf("unsupported MCP transport")
	}
	if item.Name == "" {
		return domain.MCPServer{}, fmt.Errorf("MCP name is required")
	}
	if item.Transport == "http" && !strings.HasPrefix(item.URL, "http://") && !strings.HasPrefix(item.URL, "https://") {
		return domain.MCPServer{}, fmt.Errorf("HTTP MCP URL is required")
	}
	if item.Transport == "stdio" && strings.TrimSpace(item.Command) == "" {
		return domain.MCPServer{}, fmt.Errorf("stdio MCP command is required")
	}
	existing, err := s.store.ListMCPServers(ctx)
	if err != nil {
		return domain.MCPServer{}, fmt.Errorf("list MCP servers: %w", err)
	}
	normalizedID := normalizedMCPIdentifier(item.ID)
	for _, server := range existing {
		if server.Builtin && normalizedMCPIdentifier(server.ID) == normalizedID {
			return domain.MCPServer{}, fmt.Errorf("builtin MCP cannot be modified")
		}
		if item.ID != "" && server.ID != item.ID && normalizedMCPIdentifier(server.ID) == normalizedID {
			return domain.MCPServer{}, fmt.Errorf("MCP ID conflicts with existing server %q after normalization", server.ID)
		}
	}
	if item.ID == "" {
		item.ID = domain.NewID("mcp")
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = s.now().UTC()
	}
	item.UpdatedAt = s.now().UTC()
	item.Builtin = false
	item.Health = "unknown"
	item.LastError = ""
	item.LastCheckedAt = time.Time{}
	if err := s.store.UpsertMCPServer(ctx, item); err != nil {
		return domain.MCPServer{}, err
	}
	return item, nil
}

func (s *Service) MCPServerByID(ctx context.Context, id string) (domain.MCPServer, error) {
	if strings.TrimSpace(id) == "mcp_channel" {
		return s.channelMCPDetail(), nil
	}
	if strings.TrimSpace(id) == "mcp_mail" {
		return s.mailMCPDetail(), nil
	}
	if strings.TrimSpace(id) == "mcp_core" {
		return s.coreMCPDetail(), nil
	}
	if strings.TrimSpace(id) == knowledgeMCPName {
		return s.knowledgeMCPDetail(), nil
	}
	if strings.TrimSpace(id) == workspaceMCPName {
		return s.workspaceMCPDetail(), nil
	}
	if strings.TrimSpace(id) == collabMCPName {
		return s.collabMCPDetail(), nil
	}
	if strings.TrimSpace(id) == browserMCPName {
		return s.browserMCPDetail(), nil
	}
	if strings.TrimSpace(id) == desktopMCPName {
		return s.desktopMCPDetail(), nil
	}
	if strings.TrimSpace(id) == hardwareMCPName {
		return s.hardwareMCPDetail(), nil
	}
	items, err := s.store.ListMCPServers(ctx)
	if err != nil {
		return domain.MCPServer{}, err
	}
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return domain.MCPServer{}, fmt.Errorf("MCP not found")
}

func (s *Service) DeleteMCPServer(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "mcp_pet" || strings.TrimSpace(id) == "mcp_channel" || strings.TrimSpace(id) == "mcp_mail" || strings.TrimSpace(id) == "mcp_core" || strings.TrimSpace(id) == knowledgeMCPName || strings.TrimSpace(id) == workspaceMCPName || strings.TrimSpace(id) == collabMCPName || strings.TrimSpace(id) == browserMCPName || strings.TrimSpace(id) == hardwareMCPName || strings.TrimSpace(id) == desktopMCPName {
		return fmt.Errorf("builtin MCP cannot be deleted")
	}
	return s.store.DeleteMCPServer(ctx, id)
}

func (s *Service) SetTaskMCPServers(ctx context.Context, taskID string, ids []string) (domain.Task, error) {
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		return domain.Task{}, err
	}
	project, err := s.store.Project(ctx, task.ProjectID)
	if err != nil {
		return domain.Task{}, err
	}
	normalized, err := s.normalizeTaskMCPServers(ctx, project, ids)
	if err != nil {
		return domain.Task{}, err
	}
	if err := s.store.UpdateTaskMCPServers(ctx, taskID, normalized); err != nil {
		return domain.Task{}, err
	}
	return s.store.Task(ctx, taskID)
}
