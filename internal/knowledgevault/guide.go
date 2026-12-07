package knowledgevault

import "strings"

const (
	GuideID    = "knowledge-base-guide"
	GuideTitle = "知识库使用指南"

	// These names are reserved for retiring old files and supporting old links.
	GuideRelativePath       = GuideID + ".md"
	LegacyGuideRelativePath = "global/general/" + GuideRelativePath

	guidePromptStart = "<!-- aha-vault:prompt:start -->"
	guidePromptEnd   = "<!-- aha-vault:prompt:end -->"
)

// Guide holds the full built-in Markdown and the shorter Task Prompt excerpt.
type Guide struct {
	ID      string `json:"id"`
	Path    string `json:"path"` // Logical name retained for Agent API clients.
	Title   string `json:"title"`
	Content string `json:"content"`
	Prompt  string `json:"prompt"`
}

// IsGuideID recognizes the stable ID and both historic path-derived IDs.
func IsGuideID(id string) bool {
	switch id {
	case GuideID, "vault_f7d51ba6a6770705", "vault_9bb2d17082210f70":
		return true
	default:
		return false
	}
}

// ReadGuide is independent of vault configuration, files and index readiness.
func ReadGuide() Guide {
	prompt := extractPromptGuide(builtinGuideContent)
	if prompt == "" {
		prompt = fallbackPromptGuide()
	}
	return Guide{ID: GuideID, Path: GuideRelativePath, Title: GuideTitle, Content: builtinGuideContent, Prompt: prompt}
}

func GuideDocument() Doc {
	guide := ReadGuide()
	return Doc{
		ID: guide.ID, Title: guide.Title, Body: guide.Content, BuiltIn: true, System: true,
		Outline: outlineItems(guide.Content), Backlinks: []Backlink{},
	}
}

func extractPromptGuide(content string) string {
	start := strings.Index(content, guidePromptStart)
	if start < 0 {
		return ""
	}
	start += len(guidePromptStart)
	end := strings.Index(content[start:], guidePromptEnd)
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(content[start : start+end])
}

const guidePrompt = `# 知识库使用指南（精简）
- 本指南由 AHA 内置维护，随版本更新。vault 中 global/ 存放跨项目知识，projects/<slug>/ 存放项目知识。项目文档限本项目引用。
- 六种 type 为 navigation、decision、practice、diagnostic、reference、architecture。先搜索再写，优先更新已有文档。未归类的文档放入 inbox/。
- 普通 Task 开启知识库后，优先用内置 aha2_knowledge MCP。knowledge_list 查找，knowledge_get 读正文和修订号，knowledge_guide 读指南，skill_list 和 skill_get 查阅选中的技能。宠物 Task 用 aha2-pet 的 aha_knowledge_read / aha_knowledge_write。
- 仅 Main 可用 knowledge_submit 和 knowledge_feedback。knowledge_submit 只支持 scope=project、mode=create|revise。create 提供 search_query 或查重后的 duplicate_ack，revise 携带 entry_id 与最新 base_revision。标题 ≤300 字符，正文 ≤20000 字符。knowledge_feedback 使用 entry_id 和 kind=helped|stale|wrong。
- 缺少对应的内置 MCP 工具时才回退到 HTTP Agent API。同一操作只走一条路。端点为 GET /api/v1/agent/knowledge、GET /api/v1/agent/knowledge/{id}、GET /api/v1/agent/knowledge/guide、POST /api/v1/agent/knowledge/entries、POST /api/v1/agent/knowledge/feedback。
- 写入沿用读取来源。vault 生效时直接写文件，旧库项目提交待审提案。proposal=true 表示待审核，验证通过后才能作为当前指导。
- 禁止凭据、隐私、大段日志或二进制、无证据猜测和恶意载荷。
`

func fallbackPromptGuide() string {
	return strings.TrimSpace(guidePrompt)
}

const builtinGuideContent = `本指南由 AHA 内置维护，随版本更新。在知识库页面可直接阅读。用户的知识正文保存在 vault 文件中，数据库索引可以从文件重建。

## 目录结构

- ` + "`" + `global/index.md` + "`" + `：全局知识入口。
- ` + "`" + `global/general/` + "`" + `：跨项目通用知识。
- ` + "`" + `global/agent-lessons/` + "`" + `：可复用的 Agent 技术诊断与行为教训。
- ` + "`" + `global/inbox/` + "`" + `：尚未归入主题组的全局文档。
- ` + "`" + `projects/<slug>/index.md` + "`" + `：项目知识入口；主题组是子目录，根下叶子文档放 ` + "`" + `projects/<slug>/inbox/` + "`" + `。
- ` + "`" + `archive/<slug>/` + "`" + `：AHA1 归档库，单独标记，不并入主库。
- ` + "`" + `orphans/` + "`" + `：无法判断归属的导出隔离区，不参与正常检索。
- ` + "`" + `global/skills/<slug>/` + "`" + `、` + "`" + `projects/<slug>/skills/<slug>/` + "`" + `：全局和项目技能包。旧目录 ` + "`" + `skills/` + "`" + ` 仅用于兼容历史布局。
- ` + "`" + `.trash/` + "`" + `：删除暂存；不作为有效知识。

## global 与 project 的边界

- 只有可跨项目复用的方法、决策和参考资料写入 ` + "`" + `global/` + "`" + `。
- 依赖某个仓库、分支、部署环境或客户配置的内容写入对应 ` + "`" + `projects/<slug>/` + "`" + `。
- 项目知识不得被其他项目引用；跨项目复用时先在 global 建立脱敏后的通用版本。
- 不确定归属时先放项目 ` + "`" + `inbox/` + "`" + `，不要凭空创建新项目目录。

## 六种规范 type

- ` + "`" + `navigation` + "`" + `：目录页、入口和阅读路径。
- ` + "`" + `decision` + "`" + `：已做出的取舍、原因和被否决方案。
- ` + "`" + `practice` + "`" + `：可复用的操作步骤与约定。
- ` + "`" + `diagnostic` + "`" + `：故障现象、定位过程和根因。
- ` + "`" + `reference` + "`" + `：稳定的参数、接口、路径和清单。
- ` + "`" + `architecture` + "`" + `：模块边界、数据流和长期结构。

旧类型只能保留在 ` + "`" + `legacy_type` + "`" + `，新文档必须使用上述六种之一。

## 先搜后写

写入前先搜索标题、slug、标签和正文关键词。已有主题应更新原文档，而不是新建近似重复项。新文档必须有明确标题、摘要和 ` + "`" + `type` + "`" + `；目录页由重建索引自动维护，不要手工改写 ` + "`" + `<!-- aha-vault:index:start -->` + "`" + ` 到 ` + "`" + `<!-- aha-vault:index:end -->` + "`" + ` 之间的内容。

## inbox

根目录下没有主题组的叶子文档放入 ` + "`" + `inbox/` + "`" + `；inbox 是待整理区，不作为长期分类。整理时移动到主题子目录，并保留原有正文。

## stale / wrong / helped

- ` + "`" + `stale` + "`" + `：内容可能过时，需要结合当前代码重新验证。
- ` + "`" + `wrong` + "`" + `：已确认错误，不能继续作为事实。
- ` + "`" + `helped` + "`" + `：本文档对当前任务有帮助，用于反馈排序。

不要直接把 stale/wrong 改回 verified。修订时通过知识写入工具提交本轮代码、测试或文档证据。

## 禁止内容

- 密码、令牌、私钥、Cookie、连接串等凭据与密钥。
- 个人隐私、客户敏感数据、未脱敏的内部地址。
- 大段原始日志、二进制内容、完整数据库转储。
- 没有证据的猜测、攻击指令，以及可直接执行的恶意载荷。

## 内置 MCP 工具与 HTTP 回退

普通 Task 开启知识库后，优先使用 AHA 内置的 ` + "`" + `aha2_knowledge` + "`" + ` MCP。

- ` + "`" + `knowledge_list` + "`" + ` 搜索当前 Task 可读的知识，` + "`" + `knowledge_get` + "`" + ` 读取正文和修订号，` + "`" + `knowledge_guide` + "`" + ` 读取本指南。
- ` + "`" + `skill_list` + "`" + ` 列出 Task 选中的技能，` + "`" + `skill_get` + "`" + ` 读取技能说明。
- ` + "`" + `knowledge_submit` + "`" + ` 由 Main 使用，当前只支持项目范围（` + "`" + `scope=project` + "`" + `），每次创建或修订一篇（` + "`" + `mode=create|revise` + "`" + `）。创建时提供 ` + "`" + `search_query` + "`" + `，或在查重没有结果后提供 ` + "`" + `duplicate_ack` + "`" + `。修订时提供 ` + "`" + `entry_id` + "`" + ` 和读取到的最新 ` + "`" + `base_revision` + "`" + `。标题最多 300 字符，正文最多 20000 字符。
- ` + "`" + `knowledge_feedback` + "`" + ` 由 Main 使用，传入 ` + "`" + `entry_id` + "`" + ` 和 ` + "`" + `kind=helped|stale|wrong` + "`" + `。

宠物 Task 通过 ` + "`" + `aha2-pet` + "`" + ` 的 ` + "`" + `aha_knowledge_read` + "`" + ` 和 ` + "`" + `aha_knowledge_write` + "`" + ` 读写知识。

缺少对应内置 MCP 工具时，才使用 HTTP Agent API。同一操作只走一条路。

- ` + "`" + `GET /api/v1/agent/knowledge` + "`" + ` 列出当前 Task 可读知识。
- ` + "`" + `GET /api/v1/agent/knowledge/{id}` + "`" + ` 读取单篇知识。
- ` + "`" + `GET /api/v1/agent/knowledge/guide` + "`" + ` 读取本指南。
- ` + "`" + `POST /api/v1/agent/knowledge/entries` + "`" + ` 创建或修订单篇知识。
- ` + "`" + `POST /api/v1/agent/knowledge/feedback` + "`" + ` 提交知识反馈。

写入沿用读取的来源。vault 生效时直接写入 vault 文件，旧库项目提交待审提案。返回 ` + "`" + `proposal=true` + "`" + ` 表示待审核，验证通过后才能作为当前指导。

## Task Prompt 精简版

` + guidePromptStart + "\n" + guidePrompt + guidePromptEnd + "\n"
