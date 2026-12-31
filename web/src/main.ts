import type {ProjectTaskSource} from "./project_list.js";
import {bindAgyAccounts, loadAgyAccounts, renderAgyAccounts} from "./agy_accounts.js";
import {api, setAPIRequestObserver, workspaceViewerEndpoints} from "./api.js";
import {bindWorkspaceLinks} from "./workspace_entry.js";
import type {APIRequestSample} from "./api.js";
import type {OnboardingChecklist} from "./onboarding.js";
import {assistantTaskID, handlePetStreamEvent, mountAssistant, showPetSettings, notifyPetTaskIdle, notifyPetTaskReply, notifyPetTaskThinking, resumePetNavigation, setAssistantVisible} from "./assistant.js";
import {backendSelectOptionsHTML, backendsPanelHTML, modelBackendBadge, modelWireOptions, persistedWireValue, resolveBackendOptions} from "./backends.js";
import {createPetWorkbenchLoader, createPetWorkbenchPageKeeper, mapPetWorkbenchTab, petRecordGroupFor, petWorkbenchHash, petWorkbenchIntentTab, PET_APPROVAL_MAX_LIMIT, PET_WORKBENCH_TIMEOUT_MS, petApprovalMatches, petApprovalPage, renderPetApprovalLoadMore, renderPetWorkbenchLoadError, swapPetWorkbenchPage} from "./pet_workbench.js";
import type {PetRecordGroup, PetWorkbenchIntent, PetWorkbenchPageBinding} from "./pet_workbench.js";
import {applyPetSilentInspectionUpdate, conversationItemKeys, conversationRenderableItems, conversationWindow, isPetSilentInspection, renderConversationList} from "./conversation_ui.js";
import type {ConversationWindow, ConversationWindowOptions} from "./conversation_ui.js";
import type {TaskChannelPanelData} from "./task_channel_panel.js";
import {chunkErrorHTML, chunkLoadingHTML, createLazyPage, retryLazyPage} from "./lazy_page.js";
import type {LazyPage} from "./lazy_page.js";
import {icon} from "./icons.js";
import {createPetApprovalCounter, petApprovalFilterCount, petPendingApprovalBadge, petApprovalOptions, petApprovalRecommendation, renderPetApprovalDetail, renderPetApprovalFilters, selectedPetApprovalOption} from "./pet_approvals.js";
import {applyLocale, normalizeLanguagePreference, startUITranslationObserver, t, tr, translateUI} from "./i18n.js";
import {isSettingsView, recoveryFile, settingsLayout, settingsSections, type SettingsView} from "./settings_nav.js";
import {settingsButtonTitle, startUpdateBadge, stopUpdateBadge, updateBadgeButtonClass, updateBadgeMarkup} from "./update_badge.js";
import {bindHardwarePanel, refreshHardwarePanel, stopHardwarePanel} from "./hardware_panel.js";
import {loadStylesheet} from "./terminal_assets.js";
import type {ResourcesTab} from "./resources.js";
import type {MailResourcesData} from "./mail_resources.js";
import type {BrowserResourcesData} from "./browser_resources.js";
import {formatDateTime} from "./date_time.js";
import {markdownSummary, renderMarkdown} from "./markdown.js";
import {forgetAllModelHealth as clearAllModelHealth, forgetModelHealth as clearModelHealth, runModelHealthCheck, runModelHealthChecks} from "./model_health.js";
import type {ModelAddDialog} from "./model_add_dialog.js";
import type {ModelHealthState} from "./model_health.js";
import {MODEL_PAGE_SIZE, buildModelPage, modelBatchBarHTML, modelSelectionIndicator, modelSelectionState, pruneModelSelection, selectModelIDs, toggleModelSelection} from "./model_selection.js";
import type {DataRetentionViewState} from "./data_retention.js";
import {bindRuntimeFields, modelEditEffortOptions, proxyEnabledFrom, proxyOptionsHTML, runtimeAccountPayload, runtimeBackendChoices, runtimeEffortChoices, runtimeFieldsHTML, runtimeWorkspaceLoginSource, setAgyOfficialCatalog, setClaudeOfficialCatalog, setCodexWorkspaceCatalog, setRuntimeBackends, setRuntimeWorkspaceDetection, syncRuntimeFields} from "./runtime_picker.js";
import type {ClaudeOfficialCatalog} from "./runtime_picker.js";
import {createCommandItem, createCommandPaletteController, createDebouncer, isPetWorkbenchShortcut, paletteShortcutLabel, petWorkbenchShortcutLabel, safeLocalStorage} from "./command_palette.js";
import type {CommandItem} from "./command_palette.js";
import {renderComposerAgentOptions, renderComposerTools, renderConversationFilter, TASK_ATTACHMENT_MAX_COUNT, taskAttachmentLimitHint, taskAttachmentValidationError} from "./task_composer.js";
import {DEFAULT_TASK_SCOPE_LABEL, DEFAULT_TASK_STATUS_FILTERS, LOCAL_TASK_DEVICE_FILTER, TASK_STATUS_GROUP_LABELS, formatCompactTokenCount, formatTaskFilterSummary, hiddenTaskStatusGroups, hiddenTaskStatusText, isDefaultTaskFilterSelection, isPetSystemTask, taskDeviceFilterOptions, taskInDefaultTaskScope, taskListActivityTimestamp, taskMatchesFilters, taskSearchStatuses, taskStatusGroupCounts} from "./task_filters.js";
import {TaskDeleteSelection, type TaskDeleteScope, type TaskStatusGroup} from "./task_filters.js";
import {createTaskDeleteJobPanel} from "./task_delete_job.js";
import type {TaskDeleteJob} from "./task_filters.js";
import {TASK_DRAFT_SEPARATOR, clearTaskDraft, loadTaskDraftStore, readTaskDraft, saveTaskDraftStore, taskDraftKey, writeTaskDraft} from "./task_drafts.js";
import {TASK_TOOL_DEFAULT_WIDTH, hasActiveSharedControlTarget, isTaskHardwareActive, isTaskMailActive, normalizePinnedTaskTool, normalizeTaskToolWidth, renderTaskToolButtons, renderTaskToolContent, renderTaskToolPanel, shouldRefreshSharedControlOnFallback, syncTaskToolConnected, syncTaskToolConnectedButton, taskToolShortLabel} from "./task_tools.js";
import type {SharedControlProbe, TaskTool} from "./task_tools.js";
import {TASK_SLASH_COMMANDS, anchorViewportDialog, bindMessageBubbleControls, captureInteractiveRegion, clearNavigationSnapshot, composerEnterSubmits, createLatestRequest, createListRefreshScheduler, createResourceLoader, copyText, createStatusAnnouncer, eventRefreshesTaskList, taskStatusNeedsAnnouncement, exactSlashCommand, executeAgentSessionAction, installDialogEntryFocus, layoutPixels, layoutRect, layoutViewportHeight, layoutViewportWidth, loadNavigationSnapshot, matchingSlashCommands, paginateItems, paginationHTML, planKeyedNodes, pointerEnvironment, stableTextSignature, readPerfPanelPreference, renderModelHealthCell, replaceInteractiveRegion, resizeGrowingTextarea, restoreInteractiveRegion, setMessageExpanded, saveNavigationSnapshot, staleViewHashTarget, textMatchesQuery, viewLinkClickHash, writePerfPanelPreference} from "./ui_helpers.js";
import type {InteractiveRegionState, ModelHealthView} from "./ui_helpers.js";
import {
  compactNumber,
  contextPercent,
  filterTaskSkillOptions,
  formatDuration,
  formatTaskHeaderAgents,
  hasTurnConflict,
  isActiveTurn,
  latestAgentTurns,
  agentConfigChanged,
  agentConfigSnapshot,
  agentSkillPatch,
  agentConfigSummary,
  renderAgentConfigDialog,
  renderAgentConfigForm,
  renderAgentTurnCard,
  renderMCPOptions,
  renderTaskSkills,
  renderTaskReviewDecision, renderReviewEvidence,
  renderTaskModelSlot,
  renderContextMetrics,
  renderTaskUsage,
  renderLiveInbox,
  usageNumber,
  validateAgentConfigInput,
} from "./task_agents.js";
import type {
  AgentAPISettings,
	BackendSettings,
  Attachment,
  AuthStatus,
  CodexAccount,
  AgyAccount,
  ClaudeAccount,
  AgyLocalLogin,
  ChannelDestination,
  ChannelInstance,
  ChannelPlugin,
  TaskChannelRouteView,
  ConversationCategory,
  ConversationItem,
  ConversationPurgeResult,
  DataBackupPreview,
  DataInventory,
  DatabaseCategory,
  DatabasePurgeProgress,
  EnvGroup,
  GeneralSettings,
  HardwareResource,
  HardwareIOPurgeResult,
  BrowserProfile,
  BrowserHostView,
  Knowledge,
  KnowledgeLibrary,
  NetworkSettings,
  KnowledgeProposal,
  KnowledgeReviewSettings,
  MailAccount,
  MailMessage,
  MailTemplate,
  TaskMailOptions,
  Model,
  PetApproval,
  PetInsights,
  PetWatchState,
  MCPServer,
  Project,
  Provider,
  ProxySettings,
  ManagedProxyView,
  SecuritySettings,
  SyncConflict,
	SyncRunProgress,
  SyncSettings,
  SyncState,
  Skill,
  SystemInfo,
  Task,
  TaskContextDetail,
  TaskDetail,
  TaskFacetCounts,
  TaskPermissionRequest,
  Workspace,
} from "./types.js";
type View = "projects" | "channels" | "models" | "resources" | "tasks" | "knowledge" | SettingsView | "pet-settings" | "pet-workbench";
// The key list is the single source of truth: resourceStates is built from it
// and ResourceKey is derived from it, so a new key can never exist in one place
// and be missing from the state map (which used to crash the Resources render).
const RESOURCE_KEYS = [
  "projects", "workspaces", "tasks", "system", "providers", "models", "env", "accounts", "agy-accounts", "claude-accounts", "skills",
  "channels", "hardware", "browser", "mail-accounts", "mail-templates", "mail-messages",
  "knowledge", "proxy", "advanced", "sync", "prompts", "mcp", "data",
] as const;
type ResourceKey = typeof RESOURCE_KEYS[number];
type TaskFilterKind = "project" | "status" | "device";
interface ResourceState {loading: boolean; loaded: boolean; error: string; updatedAt: number}
type TaskChannelState = TaskChannelPanelData;
interface State extends ModelHealthState {
  auth: AuthStatus | null;
  view: View;
  loading: boolean;
  hydrating: boolean;
  error: string;
  notice: string;
  renderPending: boolean;
  system: SystemInfo;
  proxySettings: ProxySettings;
  managedProxy: ManagedProxyView;
  securitySettings: SecuritySettings;
  networkSettings: NetworkSettings;
  agentAPISettings: AgentAPISettings;
	backendSettings: BackendSettings;
  generalSettings: GeneralSettings;
  dataInventory: DataInventory | null;
  dataInventoryLoading: boolean;
  dataLogsBusy: boolean;
  dataInventoryError: string;
  dataBackupPreview: DataBackupPreview | null;
  dataBackupDialogOpen: boolean;
  dataBackupBusy: boolean;
  dataBackupError: string;
  dataRetention: DataRetentionViewState;
  syncSettings: SyncSettings;
  syncSettingsReady: boolean;
  syncState: SyncState;
  syncPending: number;
  syncConflicts: SyncConflict[];
	syncNextRunAt: string;
	syncRun: SyncRunProgress;
  projects: Project[];
  workspaces: Workspace[];
  providers: Provider[];
  channelProviders: ChannelPlugin[];
  channelInstances: ChannelInstance[];
  envGroups: EnvGroup[];
  codexAccounts: CodexAccount[];
  agyAccounts: AgyAccount[];
  claudeAccounts: ClaudeAccount[];
  agyLocalLogin: AgyLocalLogin | null;
  models: Model[];
  modelPage: number;
  modelSearch: string;
  modelProviderFilter: string;
  modelSelected: Set<string>;
  providerPage: number;
  codexAccountPage: number;
  hardwareResources: HardwareResource[];
  browserProfiles: BrowserProfile[];
  browserHost: BrowserHostView | null;
  browserResourcesLoading: boolean;
  browserResourcesError: string;
  resourcesTab: ResourcesTab;
  mailSubTab: "accounts" | "templates" | "sent";
  mailAccounts: MailAccount[];
  mailTemplates: MailTemplate[];
  mailMessages: MailMessage[];
  mailFilterStatus: string;
  mailFilterAccount: string;
  mailShowArchived: boolean;
  mailResourcesLoading: boolean;
  mailResourcesError: string;
  taskMailOptions: TaskMailOptions | null;
  taskMailLoading: boolean;
  taskMailError: string;
  taskSharedControlActive: boolean;
  tasks: Task[];
  knowledge: Knowledge[];
  knowledgeLibraries: KnowledgeLibrary[];
  knowledgeProposals: KnowledgeProposal[];
  knowledgeReviewSettings: KnowledgeReviewSettings;
  // Full package fallback when the task picker chunk cannot load.
  skills: Skill[];
  // The task picker uses the catalog's runtime gates and effective preferences.
  vaultSkills: Skill[];
  vaultSkillsOn: boolean;
  vaultSkillsRead: boolean;
  vaultSkillsIndex: boolean;
  vaultSkillsBound: string[];
  mcpServers: MCPServer[];
  selectedTask: TaskDetail | null;
  taskConversation: ConversationItem[];
  taskConversationHasMore: boolean;
  taskConversationBefore: number;
  taskConversationLatest: number;
  taskEventCursor: number;
  taskCategories: Record<ConversationCategory, boolean>;
  taskContext: TaskContextDetail | null;
  taskRealtimeState: "connecting" | "live" | "fallback";
  taskDraft: string;
  // Keyed by taskDraftKey(task.id, agent_id); see task_drafts.ts.
  taskDraftStore: Record<string, {text: string; attachments: Attachment[]}>;
  taskBandCollapsed: boolean;
  taskBandNarrowOpen: boolean;
  taskChannelDestination: ChannelDestination | null | undefined;
  taskChannelState: TaskChannelState | null;
  taskChannelLoading: boolean;
  taskChannelMemberQuery: string;
  // Group whose contacts/members/topics the channel panel shows.
  taskChannelSelected: string;
  taskPermissionHistory: boolean;
  selectedTaskAgent: string;
  selectedProject: Project | null;
  dialogProjectID: string;
  taskTool: TaskTool | "";
  taskToolPinned: TaskTool | "";
  taskToolWidth: number;
  taskDetailLoading: boolean;
  taskProjectFilters: Set<string>;
  taskStatusFilters: Set<string>;
  // Server totals behind the filter popovers; null until the first list load.
  taskFacetCounts: TaskFacetCounts | null;
  taskDeviceFilters: Set<string>;
  taskOpenFilter: TaskFilterKind | "";
  sidebarWidth: number;
  sidebarMemoItems: SidebarMemoItem[];
  sidebarMemoCollapsed: boolean;
  sidebarMemoColor: string;
}

interface SidebarMemoItem {
  id: string;
  text: string;
  done: boolean;
}

/* Route-level page chunks ------------------------------------------------ */

// Heavy, low-frequency pages are fetched on first entry. The wrappers keep the
// existing call sites and return one shared loading card (or a retryable error)
// until the chunk arrives. createLazyPage dedupes concurrent loads, so repeated
// renders and re-entering the same page never start a second request.
function lazyPageState<T>(page: LazyPage<T>): string {
  return page.status() === "failed"
    ? chunkErrorHTML(page.key, t("chunk.error"), page.error(), t("common.retry"))
    : chunkLoadingHTML(t("chunk.loading"));
}

const systemUpdatePage = createLazyPage("system-update", () => import("./system_update.js"), {onChange: () => render()});
const claudeAccountsPage = createLazyPage("claude-accounts", () => import("./claude_accounts.js"), {onChange: () => render()});
const modelAddPage = createLazyPage("model-add", () => import("./model_add_dialog.js"));
const projectListPage = createLazyPage("project-list", () => import("./project_list.js"), {onChange: () => render()});
const taskAttachmentDropPage = createLazyPage("task-attachment-drop", () => import("./task_attachment_drop.js"));
// The workbench overview (desk, last 7 days) and records renderers load with
// the workbench. The mounted page survives same-view renders, so a plain
// render() would not repaint it; the bound page repaints its own tab instead.
type PetDeskModule = typeof import("./pet_desk.js");
const petDeskPage = createLazyPage<PetDeskModule>("pet-desk", () => import("./pet_desk.js"), {
  onChange: () => petWorkbenchPageKeeper.binding?.repaint?.(),
});
// The viewer's rules live in workspace-viewer.css (scripts/build-web.mjs), so
// the page counts as loaded only once both arrive and never paints unstyled.
const workspaceViewerPage = createLazyPage("workspace-viewer", () => Promise.all([import("./workspace_viewer.js"), loadStylesheet("/workspace-viewer.css")]).then(([module]) => module), {onChange: () => render()});
const workspaceTerminalPage = createLazyPage("workspace-terminal-settings", () => import("./workspace_terminal.js"), {onChange: () => render()});

type KnowledgePageModule = typeof import("./knowledge_workspace.js");
const knowledgePage = createLazyPage<KnowledgePageModule>("knowledge", () => import("./knowledge_workspace.js"), {onChange: () => render()});

function renderKnowledgeWorkspace(...args: Parameters<KnowledgePageModule["renderKnowledgeWorkspace"]>): string {
  const module = knowledgePage.loaded();
  if (!module) { void knowledgePage.load(); return lazyPageState(knowledgePage); }
  return module.renderKnowledgeWorkspace(...args);
}

function bindKnowledgeWorkspace(...args: Parameters<KnowledgePageModule["bindKnowledgeWorkspace"]>): void {
  const module = knowledgePage.loaded();
  if (module) module.bindKnowledgeWorkspace(...args);
  else void knowledgePage.load();
}

function knowledgeEntryListVisible(...args: Parameters<KnowledgePageModule["knowledgeEntryListVisible"]>): boolean {
  const module = knowledgePage.loaded();
  if (module) return module.knowledgeEntryListVisible(...args);
  void knowledgePage.load();
  return false;
}

type KnowledgeVaultPageModule = typeof import("./knowledge_vault.js");
const knowledgeVaultPage = createLazyPage<KnowledgeVaultPageModule>("knowledge-vault", () => import("./knowledge_vault.js"), {onChange: () => render()});

function renderKnowledgeVaultPage(...args: Parameters<KnowledgeVaultPageModule["renderKnowledgeVaultPage"]>): string {
  const module = knowledgeVaultPage.loaded();
  if (!module) { void knowledgeVaultPage.load(); return lazyPageState(knowledgeVaultPage); }
  return module.renderKnowledgeVaultPage(...args);
}

function bindKnowledgeVaultPage(...args: Parameters<KnowledgeVaultPageModule["bindKnowledgeVaultPage"]>): void {
  const module = knowledgeVaultPage.loaded();
  if (module) module.bindKnowledgeVaultPage(...args);
  else void knowledgeVaultPage.load();
}

type KnowledgeVaultSettingsModule = typeof import("./knowledge_vault_settings.js");
const knowledgeVaultSettingsPage = createLazyPage<KnowledgeVaultSettingsModule>("knowledge-vault-settings", () => import("./knowledge_vault_settings.js"), {onChange: () => render()});

function knowledgeVaultSettingsContext(): Parameters<KnowledgeVaultSettingsModule["renderKnowledgeVaultSettingsPanel"]>[0] {
  return {render, setMessage, onSettingsApplied: resetVaultData};
}

function renderKnowledgeVaultSettingsPanel(): string {
  const module = knowledgeVaultSettingsPage.loaded();
  if (!module) { void knowledgeVaultSettingsPage.load(); return lazyPageState(knowledgeVaultSettingsPage); }
  return module.renderKnowledgeVaultSettingsPanel(knowledgeVaultSettingsContext());
}

function bindKnowledgeVaultSettingsPanel(): void {
  const module = knowledgeVaultSettingsPage.loaded();
  if (module) module.bindKnowledgeVaultSettingsPanel(knowledgeVaultSettingsContext());
  else void knowledgeVaultSettingsPage.load();
}

function refreshKnowledgeVaultSettings(): Promise<void> {
  const module = knowledgeVaultSettingsPage.loaded();
  return module ? module.refreshKnowledgeVaultSettingsPanel(knowledgeVaultSettingsContext()) : Promise.resolve();
}

type CodexPageModule = typeof import("./codex_accounts.js");
const codexPage = createLazyPage<CodexPageModule>("codex", () => import("./codex_accounts.js"), {onChange: () => render()});

function renderCodexAccounts(...args: Parameters<CodexPageModule["renderCodexAccounts"]>): string {
  const module = codexPage.loaded();
  if (!module) { void codexPage.load(); return lazyPageState(codexPage); }
  return module.renderCodexAccounts(...args);
}

function bindCodexAccounts(...args: Parameters<CodexPageModule["bindCodexAccounts"]>): void {
  const module = codexPage.loaded();
  if (module) module.bindCodexAccounts(...args);
  else void codexPage.load();
}

type ChannelsPageModule = typeof import("./channels.js");
const channelsPage = createLazyPage<ChannelsPageModule>("channels", () => import("./channels.js"), {onChange: () => render()});

function renderChannels(...args: Parameters<ChannelsPageModule["renderChannels"]>): string {
  const module = channelsPage.loaded();
  if (!module) { void channelsPage.load(); return lazyPageState(channelsPage); }
  return module.renderChannels(...args);
}

function bindChannels(...args: Parameters<ChannelsPageModule["bindChannels"]>): void {
  const module = channelsPage.loaded();
  if (module) module.bindChannels(...args);
  else void channelsPage.load();
}

// The retired-instance actions are only reachable from an already-rendered
// channels page, but await the chunk anyway so a fast click during the first
// render cannot run against an unloaded module.
async function purgeRetiredChannelInstance(...args: Parameters<ChannelsPageModule["purgeRetiredChannelInstance"]>): ReturnType<ChannelsPageModule["purgeRetiredChannelInstance"]> {
  const module = channelsPage.loaded() ?? await channelsPage.load();
  if (!module) throw new Error(t("chunk.error"));
  return module.purgeRetiredChannelInstance(...args);
}

async function exportRetiredChannelInstance(...args: Parameters<ChannelsPageModule["exportRetiredChannelInstance"]>): Promise<void> {
  const module = channelsPage.loaded() ?? await channelsPage.load();
  if (!module) throw new Error(t("chunk.error"));
  return module.exportRetiredChannelInstance(...args);
}

type ResourcesPageModule = typeof import("./resources.js");
const resourcesPage = createLazyPage<ResourcesPageModule>("resources", () => import("./resources.js"), {onChange: () => render()});

function renderResourcesPage(...args: Parameters<ResourcesPageModule["renderResourcesPage"]>): string {
  const module = resourcesPage.loaded();
  if (!module) { void resourcesPage.load(); return lazyPageState(resourcesPage); }
  return module.renderResourcesPage(...args);
}

function bindResourcesPage(...args: Parameters<ResourcesPageModule["bindResourcesPage"]>): void {
  const module = resourcesPage.loaded();
  if (module) module.bindResourcesPage(...args);
  else void resourcesPage.load();
}

const desktopTaskPage = createLazyPage("desktop-task", () => import("./desktop_panel.js"), {onChange: () => render()});

function desktopTaskContent(): string | typeof import("./desktop_panel.js")["renderDesktopPanel"] {
  if (state.taskTool !== "browser") return "";
  const module = desktopTaskPage.loaded();
  if (module) return module.renderDesktopPanel;
  void desktopTaskPage.load();
  return lazyPageState(desktopTaskPage);
}

type MailTaskPageModule = typeof import("./mail_task.js");
const mailTaskPage = createLazyPage<MailTaskPageModule>("mail-task", () => import("./mail_task.js"), {onChange: () => render()});

function renderTaskMailPanel(...args: Parameters<MailTaskPageModule["renderTaskMailPanel"]>): string {
  const module = mailTaskPage.loaded();
  if (!module) { void mailTaskPage.load(); return lazyPageState(mailTaskPage); }
  return module.renderTaskMailPanel(...args);
}

function bindTaskMailPanel(...args: Parameters<MailTaskPageModule["bindTaskMailPanel"]>): void {
  const module = mailTaskPage.loaded();
  if (module) module.bindTaskMailPanel(...args);
  else void mailTaskPage.load();
}

type TaskChannelPanelModule = typeof import("./task_channel_panel.js");
const taskChannelPanelPage = createLazyPage<TaskChannelPanelModule>("task-channel", () => import("./task_channel_panel.js"), {onChange: () => render()});
type TaskChannelHandoffModule = typeof import("./task_channel_handoff.js");
const taskChannelHandoffPage = createLazyPage<TaskChannelHandoffModule>("task-channel-handoff", () => import("./task_channel_handoff.js"));

type MCPPageModule = typeof import("./mcp_page.js");
const mcpPage = createLazyPage<MCPPageModule>("mcp", () => import("./mcp_page.js"), {onChange: () => render()});

function renderMCPPage(...args: Parameters<MCPPageModule["renderMCPPage"]>): string {
  const module = mcpPage.loaded();
  if (!module) { void mcpPage.load(); return lazyPageState(mcpPage); }
  return module.renderMCPPage(...args);
}

function bindMCPPage(...args: Parameters<MCPPageModule["bindMCPPage"]>): void {
  const module = mcpPage.loaded();
  if (module) module.bindMCPPage(...args);
  else void mcpPage.load();
}

type PromptPageModule = typeof import("./prompt_admin.js");
const promptPage = createLazyPage<PromptPageModule>("prompts", () => import("./prompt_admin.js"), {onChange: () => render()});

function renderPromptAdmin(): string {
  const module = promptPage.loaded();
  if (!module) { void promptPage.load(); return lazyPageState(promptPage); }
  return module.renderPromptAdmin();
}

function bindPromptAdmin(...args: Parameters<PromptPageModule["bindPromptAdmin"]>): void {
  const module = promptPage.loaded();
  if (module) module.bindPromptAdmin(...args);
  else void promptPage.load();
}

async function loadPromptCatalog(isCurrent: () => boolean): Promise<void> {
  const module = promptPage.loaded() ?? await promptPage.load();
  if (isCurrent()) await module?.loadPromptCatalog(isCurrent);
}

type ProxyPageModule = typeof import("./proxy_settings.js");
const proxyPage = createLazyPage<ProxyPageModule>("proxy", () => import("./proxy_settings.js"), {onChange: () => render()});

function renderProxySettings(...args: Parameters<ProxyPageModule["renderProxySettings"]>): string {
  const module = proxyPage.loaded();
  if (!module) { void proxyPage.load(); return lazyPageState(proxyPage); }
  return module.renderProxySettings(...args);
}

function bindProxySettings(...args: Parameters<ProxyPageModule["bindProxySettings"]>): void {
  const module = proxyPage.loaded();
  if (module) module.bindProxySettings(...args);
  else void proxyPage.load();
}

type SyncPageModule = typeof import("./sync_settings.js");
const syncPage = createLazyPage<SyncPageModule>("sync", () => import("./sync_settings.js"), {onChange: () => render()});

function renderSyncSettings(...args: Parameters<SyncPageModule["renderSyncSettings"]>): string {
  const module = syncPage.loaded();
  if (!module) { void syncPage.load(); return lazyPageState(syncPage); }
  return module.renderSyncSettings(...args);
}

function bindSyncSettings(...args: Parameters<SyncPageModule["bindSyncSettings"]>): void {
  const module = syncPage.loaded();
  if (module) module.bindSyncSettings(...args);
  else void syncPage.load();
}

function isSyncSettingsFormEditing(...args: Parameters<SyncPageModule["isSyncSettingsFormEditing"]>): boolean {
  const module = syncPage.loaded();
  if (module) return module.isSyncSettingsFormEditing(...args);
  void syncPage.load();
  return false;
}

type DataRetentionPageModule = typeof import("./data_retention.js");
const dataRetentionPage = createLazyPage<DataRetentionPageModule>("data-retention", () => import("./data_retention.js"), {onChange: () => render()});

function renderDatabasePanel(...args: Parameters<DataRetentionPageModule["renderDatabasePanel"]>): string {
  const module = dataRetentionPage.loaded();
  if (!module) { void dataRetentionPage.load(); return lazyPageState(dataRetentionPage); }
  return module.renderDatabasePanel(...args);
}

function categoryDialogBody(...args: Parameters<DataRetentionPageModule["categoryDialogBody"]>): string {
  const module = dataRetentionPage.loaded();
  if (module) return module.categoryDialogBody(...args);
  void dataRetentionPage.load();
  return "";
}

function offlineCompactionDialogBody(...args: Parameters<DataRetentionPageModule["offlineCompactionDialogBody"]>): string {
  const module = dataRetentionPage.loaded();
  if (module) return module.offlineCompactionDialogBody(...args);
  void dataRetentionPage.load();
  return "";
}

function formatBytes(...args: Parameters<DataRetentionPageModule["formatBytes"]>): string {
  const module = dataRetentionPage.loaded();
  if (module) return module.formatBytes(...args);
  void dataRetentionPage.load();
  return `${args[0]} B`;
}

function retentionFormError(...args: Parameters<DataRetentionPageModule["retentionFormError"]>): string {
  const module = dataRetentionPage.loaded();
  if (module) return module.retentionFormError(...args);
  void dataRetentionPage.load();
  return "";
}

function purgeEnabled(...args: Parameters<DataRetentionPageModule["purgeEnabled"]>): boolean {
  const module = dataRetentionPage.loaded();
  if (module) return module.purgeEnabled(...args);
  void dataRetentionPage.load();
  return false;
}

function conversationFormError(...args: Parameters<DataRetentionPageModule["conversationFormError"]>): string {
  const module = dataRetentionPage.loaded();
  if (module) return module.conversationFormError(...args);
  void dataRetentionPage.load();
  return "";
}

function conversationPurgeEnabled(...args: Parameters<DataRetentionPageModule["conversationPurgeEnabled"]>): boolean {
  const module = dataRetentionPage.loaded();
  if (module) return module.conversationPurgeEnabled(...args);
  void dataRetentionPage.load();
  return false;
}

function skipReasonText(...args: Parameters<DataRetentionPageModule["skipReasonText"]>): string {
  const module = dataRetentionPage.loaded();
  if (module) return module.skipReasonText(...args);
  void dataRetentionPage.load();
  return String(args[0] ?? "");
}

const taskToolLayoutKey = "aha2.task-tool-layout";
const sidebarLayoutKey = "aha2.sidebar-layout";
const sidebarMemoKey = "aha2.sidebar-memo";
const SIDEBAR_DEFAULT_WIDTH = 228;
const SIDEBAR_MIN_WIDTH = 180;
const SIDEBAR_MAX_WIDTH = 360;
const SIDEBAR_MEMO_MAX_LENGTH = 20000;
const SIDEBAR_MEMO_COLORS: Record<string, {label: string; surface: string; input: string; border: string; text: string; placeholder: string}> = {
  graphite: {label: "石墨", surface: "#272c33", input: "#20242a", border: "#424953", text: "#eef1f5", placeholder: "#7f8996"},
  yellow: {label: "浅黄", surface: "#fff8dc", input: "#fffdf1", border: "#e6dca8", text: "#3e3a2e", placeholder: "#8e8259"},
  blue: {label: "浅蓝", surface: "#e8f3ff", input: "#f7fbff", border: "#bcd8f6", text: "#24384c", placeholder: "#6d849c"},
  green: {label: "浅绿", surface: "#e9f7ee", input: "#f7fcf8", border: "#b9ddc4", text: "#244433", placeholder: "#6c9077"},
  lavender: {label: "浅紫", surface: "#f2edff", input: "#fbfaff", border: "#d5c9f4", text: "#3b3150", placeholder: "#84759d"},
};

function normalizeSidebarMemoColor(value: unknown): string {
  const color = String(value || "");
  return SIDEBAR_MEMO_COLORS[color] ? color : "graphite";
}

function normalizeSidebarWidth(value: unknown): number {
  const width = Number(value);
  if (!Number.isFinite(width)) return SIDEBAR_DEFAULT_WIDTH;
  return Math.round(Math.min(SIDEBAR_MAX_WIDTH, Math.max(SIDEBAR_MIN_WIDTH, width)));
}

function newSidebarMemoItem(text = "", done = false): SidebarMemoItem {
  const randomID = globalThis.crypto?.randomUUID?.();
  return {id: randomID || `memo-${Date.now()}-${Math.random().toString(36).slice(2)}`, text, done};
}

function loadSidebarMemoItems(): SidebarMemoItem[] {
  const raw = localStorage.getItem(sidebarMemoKey) || "";
  try {
    const parsed = JSON.parse(raw);
    if (Array.isArray(parsed)) {
      const items = parsed
        .filter(item => item && typeof item === "object")
        .map(item => ({
          id: String(item.id || newSidebarMemoItem().id),
          text: String(item.text || "").slice(0, SIDEBAR_MEMO_MAX_LENGTH),
          done: item.done === true,
        }));
      if (items.length) return items;
    }
  } catch {
    // Older versions stored plain text; migrate it line-by-line below.
  }
  const lines = raw.split(/\r?\n/).map(text => text.slice(0, SIDEBAR_MEMO_MAX_LENGTH));
  return (lines.length ? lines : [""]).map(text => newSidebarMemoItem(text));
}

function loadSidebarSettings(): {width: number; memoItems: SidebarMemoItem[]; memoCollapsed: boolean; memoColor: string} {
  try {
    const layout = JSON.parse(localStorage.getItem(sidebarLayoutKey) || "{}") as {width?: unknown; memoCollapsed?: unknown; memoColor?: unknown};
    return {
      width: normalizeSidebarWidth(layout.width),
      memoItems: loadSidebarMemoItems(),
      memoCollapsed: layout.memoCollapsed === true,
      memoColor: normalizeSidebarMemoColor(layout.memoColor),
    };
  } catch {
    return {width: SIDEBAR_DEFAULT_WIDTH, memoItems: [newSidebarMemoItem()], memoCollapsed: false, memoColor: "graphite"};
  }
}

function loadTaskToolLayout(): {width: number; pinnedTool: TaskTool | ""} {
  try {
    const saved = JSON.parse(localStorage.getItem(taskToolLayoutKey) || "{}") as {mode?: unknown; width?: unknown; pinnedTool?: unknown};
    // Legacy layouts may contain `mode: "fullscreen"`; drawer-level panel
    // fullscreen has been removed, so ignore `saved.mode` without failing.
    return {width: normalizeTaskToolWidth(saved.width), pinnedTool: normalizePinnedTaskTool(saved.pinnedTool)};
  } catch {
    return {width: TASK_TOOL_DEFAULT_WIDTH, pinnedTool: ""};
  }
}

const savedTaskToolLayout = loadTaskToolLayout();
const savedSidebarSettings = loadSidebarSettings();

const taskBandCollapsedKey = "aha2.task-band-collapsed";
// The band is wider than the icon rail and the detail pane needs the space
// first. Below this width the band automatically becomes the rail; widening
// the window restores whatever preference the owner last saved.
const TASK_BAND_AUTO_COLLAPSE_WIDTH = 1100;
function taskBandNarrow(): boolean {
  return layoutViewportWidth() <= TASK_BAND_AUTO_COLLAPSE_WIDTH;
}
function loadTaskBandCollapsed(): boolean {
  try {
    return localStorage.getItem(taskBandCollapsedKey) === "collapsed";
  } catch {
    return false;
  }
}
function persistTaskBandCollapsed(collapsed: boolean): void {
  try {
    localStorage.setItem(taskBandCollapsedKey, collapsed ? "collapsed" : "expanded");
  } catch {
    // Preference persistence is best-effort in restricted WebViews.
  }
}
function taskBandExpanded(): boolean {
  return taskBandNarrow() ? state.taskBandNarrowOpen : !state.taskBandCollapsed;
}

const savedTaskDraftStore = loadTaskDraftStore();
let taskDraftSaveTimer = 0;
function persistTaskDrafts(): void {
  if (taskDraftSaveTimer) {
    window.clearTimeout(taskDraftSaveTimer);
    taskDraftSaveTimer = 0;
  }
  saveTaskDraftStore(state.taskDraftStore);
}
function scheduleTaskDraftsPersist(): void {
  if (taskDraftSaveTimer) window.clearTimeout(taskDraftSaveTimer);
  taskDraftSaveTimer = window.setTimeout(() => {
    taskDraftSaveTimer = 0;
    saveTaskDraftStore(state.taskDraftStore);
  }, 200);
}


const state: State = {
  auth: null,
  view: "projects",
  loading: true,
  hydrating: false,
  error: "",
  notice: "",
  renderPending: false,
  system: {os: "windows", arch: "", wsl_available: false, wsl_distros: [], version: "dev", web_version: "", started_at: ""},
  proxySettings: {mode: "off", http_proxy: "http://127.0.0.1:7897", https_proxy: "http://127.0.0.1:7897", no_proxy: "localhost,127.0.0.1,::1", managed_refresh_interval_minutes: 1440},
  managedProxy: {configured: false, profiles: [], url_configured: false, nodes: [], unsupported_count: 0, unsupported_types: [], status: "idle"},
  securitySettings: {validate_origin: true, access_scope: "lan", startup_override: false},
  networkSettings: {listen_address: "", startup_listen_address: "", restart_required: false},
  agentAPISettings: {url: "", effective_url: "http://127.0.0.1:8766"},
	backendSettings: {idle_timeout_seconds: 10 * 60, turn_timeout_seconds: 10 * 60 * 60},
  generalSettings: {language: "auto"},
  dataInventory: null,
  dataInventoryLoading: false,
  dataLogsBusy: false,
  dataInventoryError: "",
  dataBackupPreview: null,
  dataBackupDialogOpen: false,
  dataBackupBusy: false,
  dataBackupError: "",
  dataRetention: {
    database: null, loading: false, error: "", plan: null, result: null, busy: "",
    actionError: "", progress: null,
    conversationPlan: null, conversationResult: null, conversationBusy: "",
    conversationActionError: "", conversationProgress: null,
    offlineCompaction: null, offlineCompactionLoading: false, offlineCompactionError: "", openDialog: "",
  },
  syncSettings: {scope:"default",enabled:false,endpoint:"",device_id:"",device_name:"",interval_seconds:300,token_configured:false,passphrase_configured:false},
  syncSettingsReady: false,
  syncState: {scope:"default",cursor:"",last_error:""},
  syncPending: 0,
  syncConflicts: [],
	syncNextRunAt: "",
	syncRun: {running: false, phase: "", completed: 0, total: 0},
  projects: [],
  workspaces: [],
  providers: [],
  channelProviders: [],
  channelInstances: [],
  envGroups: [],
  codexAccounts: [],
  agyAccounts: [],
  claudeAccounts: [],
  agyLocalLogin: null,
  models: [],
  modelPage: 1,
  modelSearch: "",
  modelProviderFilter: "",
  modelSelected: new Set<string>(),
  modelHealth: {} as Record<string, ModelHealthView>,
  modelHealthSeq: {} as Record<string, number>,
  providerPage: 1,
  codexAccountPage: 1,
  hardwareResources: [],
  browserProfiles: [],
  browserHost: null,
  browserResourcesLoading: false,
  browserResourcesError: "",
  resourcesTab: "hardware",
  mailSubTab: "accounts",
  mailAccounts: [],
  mailTemplates: [],
  mailMessages: [],
  mailFilterStatus: "",
  mailFilterAccount: "",
  mailShowArchived: false,
  mailResourcesLoading: false,
  mailResourcesError: "",
  taskMailOptions: null,
  taskMailLoading: false,
  taskMailError: "",
  taskSharedControlActive: false,
  tasks: [],
  knowledge: [],
  knowledgeLibraries: [],
  knowledgeProposals: [],
  knowledgeReviewSettings: {auto_approve: false},
  skills: [],
  vaultSkills: [],
  vaultSkillsOn: false,
  vaultSkillsRead: false,
  vaultSkillsIndex: false,
  vaultSkillsBound: [],
  mcpServers: [],
  selectedTask: null,
  taskConversation: [],
  taskConversationHasMore: false,
  taskConversationBefore: 0,
  taskConversationLatest: 0,
  taskEventCursor: 0,
  taskCategories: {chat: true, update: true, thinking: false, tool: false, error: true},
  taskContext: null,
  taskRealtimeState: "connecting",
  taskDraft: "",
  taskDraftStore: savedTaskDraftStore,
  taskBandCollapsed: loadTaskBandCollapsed(),
  taskBandNarrowOpen: false,
  taskChannelDestination: undefined,
  taskChannelState: null,
  taskChannelLoading: false,
  taskChannelMemberQuery: "",
  taskChannelSelected: "",
  taskPermissionHistory: false,
  selectedTaskAgent: "main",
  selectedProject: null,
  dialogProjectID: "",
  taskTool: "",
  taskToolPinned: savedTaskToolLayout.pinnedTool,
  taskToolWidth: savedTaskToolLayout.width,
  taskDetailLoading: false,
  taskProjectFilters: new Set(),
  taskStatusFilters: new Set<string>(DEFAULT_TASK_STATUS_FILTERS),
  taskDeviceFilters: new Set([LOCAL_TASK_DEVICE_FILTER]),
  taskFacetCounts: null,
  taskOpenFilter: "",
  sidebarWidth: savedSidebarSettings.width,
  sidebarMemoItems: savedSidebarSettings.memoItems,
  sidebarMemoCollapsed: savedSidebarSettings.memoCollapsed,
  sidebarMemoColor: savedSidebarSettings.memoColor,
};

applyLocale("auto");
const app = document.querySelector<HTMLDivElement>("#app");
const isWorkspaceViewer = window.location.pathname === "/workspace-viewer";
let onboarding: OnboardingChecklist | null = null;
let loadingOnboarding: Promise<OnboardingChecklist> | null = null;

function loadOnboarding(): Promise<OnboardingChecklist> {
  if (onboarding) return Promise.resolve(onboarding);
  // The guide's stylesheet loads only when the dialog is about to show, so an
  // owner who finished or dismissed it never downloads onboarding.css.
  return loadingOnboarding ??= import("./onboarding.js").then(({OnboardingChecklist}) => {
    onboarding = new OnboardingChecklist({
      loadStyles: () => loadStylesheet("/onboarding.css"),
      open: target => {
        if (target === "browser" || target === "hardware" || target === "mail") {
          state.resourcesTab = target;
          switchView("resources");
        } else switchView(target);
      },
      openTask: id => { void openTask(id); },
      statusLabel: status => tr(statusLabel(status)),
      updateCatalog: async () => {
        await loadCoreData(true);
        render();
      },
      // render() waits while a dialog is open; drop the bar right away.
      returnChanged: () => {
        if (!onboarding?.showReturn) document.querySelector(".onboarding-return-bar")?.remove();
        render();
      },
    });
    onboarding.mount(app?.querySelector<HTMLElement>("[data-onboarding-host]") ?? null);
    return onboarding;
  }).finally(() => { loadingOnboarding = null; });
}

async function refreshOnboarding(): Promise<void> {
  if (!state.auth?.authenticated) return;
  try {
    // A guide hidden behind its return bar ("Hide for now") follows the owner
    // to every page, also after a reload, and a new tab after a closed one;
    // so does the way back to a guide Task's first Turn, guide done or not.
    if (state.view !== "tasks" && state.view !== "projects" && !sessionStorage.getItem("aha2.onboarding.parked") && !localStorage.getItem("aha2.onboarding.resume") && !localStorage.getItem("aha2.onboarding.task-start")) return;
    const guide = await loadOnboarding();
    if (state.auth?.authenticated) await guide.refresh();
  } catch {
    // A failed setup chunk must leave the project and task pages usable.
  }
}
// render() replaces #app wholesale, so the live region that speaks for the page
// lives beside it and survives. Only explicit events write here; an ordinary
// render, a poll, or an unchanged list patch never does.
const appStatus = document.querySelector<HTMLElement>("#app-status");
const statusAnnouncer = createStatusAnnouncer();

function announceStatus(text: string, detail = ""): void {
  const message = detail ? `${text} ${detail}` : text;
  if (!appStatus || !statusAnnouncer.claim(message)) return;
  // Emptying first makes a genuine repeat after the dedup window a new change
  // inside the polite region instead of an ignored identical write.
  appStatus.textContent = "";
  setTimeout(() => {
    if (appStatus) appStatus.textContent = message;
  }, 30);
}

const petApprovalCounter = createPetApprovalCounter(() => api.petPendingApprovalCount(), updatePetPendingApprovalIndicators);
// The first count is the baseline; only a later increase means a new approval.
let seenPendingApprovals: number | null = null;
let petPendingApprovalTimer = 0;
let petWorkbenchTab = "overview";
// Set by an entry that means "handle pending approvals": the next overview
// paint moves focus to the "for you" list (and brings it into view).
let petWorkbenchFocusNeeds = false;
// The live workbench page's overview refresher (at most one is mounted).
type PetDeskRefresher = ReturnType<PetDeskModule["createPetDeskRefresher"]>;
const petDeskRefreshers = new Set<PetDeskRefresher>();
function notifyPetDesk(kind: "event" | "wake"): void {
  petDeskRefreshers.forEach(refresher => kind === "event" ? refresher.notify() : refresher.wake());
}
// Records table of contents: wide screens start open, phones start folded. The
// choice lives here, not in the rendered node, so switching tabs (which
// replaces the body) keeps it for the rest of the session.
let petRecordsGroup: PetRecordGroup = "tasks";
// The workbench binds against a node that render() replaces wholesale. The
// keeper lets the mounted page survive same-view renders so an unrelated
// render cannot abort and restart its request; leaving the view releases it.
const petWorkbenchPageKeeper = createPetWorkbenchPageKeeper();
const petWorkbenchSnapshots: Partial<Record<"overview" | "records", {view: Awaited<ReturnType<typeof api.petWorkbench>>; at: number}>> = {};
let petApprovalFilter: "all" | "idea" | "decision" = "all";
// The approval history (records tab) shows every status by default: the
// pending queue is the overview's "for you" list now.
let petApprovalStatusFilter: "all" | "pending" | "approved" | "rejected" | "cancelled" = "all";
// Mobile folds the approval detail and filters into full-screen dialogs. They
// live outside #app so a background refresh cannot detach them mid-decision.
let petWorkbenchDialog: HTMLDialogElement | null = null;
let events: EventSource | null = null;
// A direct #resources/#hardware link is an explicit navigation request; it must
// not be overridden by a restored Task from the previous session.
let initialHashRoute = false;
let taskRefreshTimer: number | null = null;
let taskRefreshDeadline = 0;
let taskRefreshVersion = 0;
let taskRefreshPending = false;
let taskRefreshQueued = false;
let taskOpenError = "";
let taskRefreshFailures = 0;
let taskRetryTimer: number | null = null;
let conversationVersion = 0;
let conversationLoading = false;
let taskLivePending = false;
let taskCheckTimer: number | null = null;
let taskClockFrame: number | null = null;
let taskClockSecond = -1;
let taskMonitorTimer: number | null = null;
let taskFallbackTimer: number | null = null;
let taskLastSignalAt = 0;
let scrollConversationToBottom = false;
let conversationBottomPinVersion = 0;
let conversationAutoScrollBlockedUntil = 0;
// Whether new content should keep the view at the bottom. A position test alone
// cannot answer this: the bottom test carries an 80px tolerance, so while a
// reader is inside that band every render snaps them back to the exact bottom and
// they never accumulate enough upward movement to leave it. On a phone that is
// terminal, because touches arrive as one gesture rather than a stream of wheel
// events. So the reader's intent is recorded when they scroll up during a
// gesture, and only a return to the bottom clears it.
let conversationFollowBottom = true;
let composingConversationTouch = false;
// A wheel has no end event, so it cannot be tracked as a gesture the way a drag
// can: a flag set by a wheel is never cleared, and every later render would
// decline to follow. Wheel input opens a short window instead, refreshed by each
// event, during which a scroll is attributed to the reader.
const conversationUserScrollWindowMs = 1200;
let conversationUserScrollUntil = 0;
let composerFocusWasAtBottom = false;
const conversationRenderedHTML = new WeakMap<HTMLElement, string>();
// Virtual conversation state. Message heights vary (code blocks, tool output,
// images), so each row is measured after it renders and the cache feeds the
// spacer offsets. The cache and per-row UI state are scoped to the open Task
// and Agent: switching either one starts from fresh measurements.
const conversationHeights = new Map<string, number>();
const conversationMessageUI = new Map<string, {expanded: boolean; details: boolean[]}>();
let conversationHeaderHeight = 0;
let conversationPaddingTop = 0;
let conversationWindowFrame = 0;
let conversationMeasureFrame = 0;
let conversationResizeObserver: ResizeObserver | null = null;
let conversationUnreadMessages = 0;
const conversationVirtualOverscanPx = 600;
// Measured average row (including margins) on the 1000-message fixture. Rows
// outside the window use this until the reader brings them on screen.
const conversationVirtualEstimatePx = 80;
let loadingOlderConversation = false;
let taskListPointerActive = false;
let appPointerActive = false;
let openingTaskID = "";
// Set only when a Task was opened from its list card, so returning to the list
// can put focus back on that card instead of the top of the page.
let taskCardFocusReturnID = "";

// Any exit from the Task detail other than the back button drops the return
// target: the row may be gone, and a later open from another entry point must
// not steal focus back to an old card.
function clearTaskCardFocusReturn(): void {
  taskCardFocusReturnID = "";
}

// After the detail closes, focus belongs on the card that opened it. When that
// row is already gone (filtered out, or removed by a list refresh) focus must
// still land on the visible list instead of being dropped onto BODY.
function focusTaskListReturnTarget(taskID: string): void {
  const card = taskID
    ? document.querySelector<HTMLElement>(`.task-card[data-task="${CSS.escape(taskID)}"] [data-task-open]`)
    : null;
  const target = card || document.querySelector<HTMLElement>(".task-list");
  target?.focus({preventScroll: true});
}
let listRefreshInFlight = false;
// Startup prefetch never chains other views. It runs at most once, on idle, and
// only while the user has not interacted or opened a Task.
let secondaryPrefetchHandle: number | null = null;
let secondaryPrefetchTimer = 0;
let secondaryPrefetchDone = false;
let userInteracted = false;
// Bumped while a prefetch is issuing loadResource() calls so those requests can
// be counted without treating the first-screen loads as prefetch.
let prefetchRequestTracking = 0;

// Lightweight, UI-free metrics for real-browser checks. The performance panel is
// opt-in; production stays silent and the counters are readable from
// `window.__ahaPerf`.
interface APISlowRequestGroup {
  method: string;
  path: string;
  status: number;
  count: number;
  maxMs: number;
  totalMs: number;
}

interface AhaPerfMetrics {
  firstScreenMs: number;
  prefetchRuns: number;
  prefetchRequests: number;
  listRefreshRequests: number;
  listRefreshLastMs: number;
  listRefreshTotalMs: number;
  taskOpenCount: number;
  taskOpenLastMs: number;
  taskOpenTotalMs: number;
  apiRequestCount: number;
  apiSlowest: APIRequestSample | null;
  // Null unless `?perf=1`: a normal visit never allocates a sample buffer.
  apiSamples: APIRequestSample[] | null;
}
const initialSearchParams = new URLSearchParams(window.location.search);
const perfRequestedByURL = initialSearchParams.get("perf") === "1";
// `?perf=1` is a shortcut that turns the persistent preference on, so a refresh
// without the query parameter still shows the panel. The preference stays in
// localStorage; it is never sent to the server.
if (perfRequestedByURL) writePerfPanelPreference(true);
const perfEnabled = perfRequestedByURL || readPerfPanelPreference();
// Drop only the perf parameter so other query parameters and the hash navigate
// exactly as before; the stored preference now carries the panel across loads.
if (initialSearchParams.has("perf")) {
  const url = new URL(window.location.href);
  url.searchParams.delete("perf");
  window.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`);
}
const apiSampleLimit = 200;
const perfMetrics: AhaPerfMetrics = {
  firstScreenMs: 0,
  prefetchRuns: 0,
  prefetchRequests: 0,
  listRefreshRequests: 0,
  listRefreshLastMs: 0,
  listRefreshTotalMs: 0,
  taskOpenCount: 0,
  taskOpenLastMs: 0,
  taskOpenTotalMs: 0,
  apiRequestCount: 0,
  apiSlowest: null,
  apiSamples: perfEnabled ? [] : null,
};
(window as unknown as {__ahaPerf: AhaPerfMetrics}).__ahaPerf = perfMetrics;
const bootStartedAt = performance.now();

function recordAPIRequest(sample: APIRequestSample): void {
  perfMetrics.apiRequestCount++;
  const recorded = {...sample, durationMs: Math.round(sample.durationMs)};
  if (!perfMetrics.apiSlowest || recorded.durationMs > perfMetrics.apiSlowest.durationMs) {
    perfMetrics.apiSlowest = recorded;
  }
  const samples = perfMetrics.apiSamples;
  if (!samples) return;
  samples.push(recorded);
  // Keep only the most recent attempts bounded; the lifetime total and slowest
  // request stay accurate even after older samples are evicted.
  if (samples.length > apiSampleLimit) samples.splice(0, samples.length - apiSampleLimit);
}
if (perfEnabled) setAPIRequestObserver(recordAPIRequest);

function topSlowAPIRequests(limit = 5): APISlowRequestGroup[] {
  const samples = perfMetrics.apiSamples;
  if (!samples || samples.length === 0) return [];
  const groups = new Map<string, APISlowRequestGroup>();
  for (const sample of samples) {
    const key = `${sample.method} ${sample.path} ${sample.status}`;
    const group = groups.get(key);
    if (group) {
      group.count++;
      group.maxMs = Math.max(group.maxMs, sample.durationMs);
      group.totalMs += sample.durationMs;
    } else {
      groups.set(key, {method: sample.method, path: sample.path, status: sample.status, count: 1, maxMs: sample.durationMs, totalMs: sample.durationMs});
    }
  }
  return [...groups.values()].sort((left, right) => right.maxMs - left.maxMs || right.totalMs - left.totalMs).slice(0, limit);
}

// The panel owns one refresh timer and one copy-feedback timer. Keeping them at
// module scope lets the close button and the advanced-settings switch stop them
// through the same path.
let perfPanelTimer: number | undefined;
let perfPanelFeedbackTimer: number | undefined;

// The stored preference is the normal source of truth, but storage can be
// unavailable while `?perf=1` still shows the panel for this load. Fall back to
// the rendered panel so the settings switch never claims "off" for a visible
// panel.
function isPerfPanelOn(): boolean {
  return Boolean(document.getElementById("perf-panel")) || readPerfPanelPreference();
}

// Keep the advanced-settings control truthful when the same preference changes
// from somewhere else, such as the panel's own close button.
function syncPerfPanelSettingsUI(enabled: boolean): void {
  const toggle = document.querySelector<HTMLInputElement>("#perf-panel-setting");
  if (toggle) toggle.checked = enabled;
  const status = document.querySelector<HTMLElement>("#perf-panel-status");
  if (status) status.textContent = enabled ? "已开启" : "已关闭";
}

// Enabling at runtime is cheap: the observer is one function reference and the
// panel owns its timer. Reusing this path avoids a reload, so the Owner keeps the
// page state they are diagnosing.
function enablePerfPanel(): void {
  writePerfPanelPreference(true);
  if (!perfMetrics.apiSamples) perfMetrics.apiSamples = [];
  setAPIRequestObserver(recordAPIRequest);
  startPerfPanel();
  syncPerfPanelSettingsUI(true);
}

// Closing the panel is also an opt-out. Clearing the preference, the observer,
// and the sample buffer together keeps a disabled visit at zero overhead.
function disablePerfPanel(): void {
  writePerfPanelPreference(false);
  setAPIRequestObserver(null);
  perfMetrics.apiSamples = null;
  if (perfPanelTimer !== undefined) {
    window.clearInterval(perfPanelTimer);
    perfPanelTimer = undefined;
  }
  if (perfPanelFeedbackTimer !== undefined) {
    window.clearTimeout(perfPanelFeedbackTimer);
    perfPanelFeedbackTimer = undefined;
  }
  document.getElementById("perf-panel")?.remove();
  syncPerfPanelSettingsUI(false);
}

// A normal visit never reaches this function, so no panel DOM and no shared
// sample buffer are allocated unless the preference or `?perf=1` turned it on.
function startPerfPanel(): void {
  if (!perfMetrics.apiSamples || document.getElementById("perf-panel")) return;

  const panel = document.createElement("section");
  panel.id = "perf-panel";
  panel.className = "perf-panel";
  panel.setAttribute("role", "status");
  panel.setAttribute("aria-live", "off");

  const head = document.createElement("div");
  head.className = "perf-panel-head";
  const title = document.createElement("strong");
  title.textContent = "性能";
  const hideButton = document.createElement("button");
  hideButton.type = "button";
  hideButton.id = "perf-hide";
  hideButton.className = "perf-panel-action";
  hideButton.textContent = "关闭性能面板";
  hideButton.title = "关闭性能面板并清除偏好";
  hideButton.setAttribute("aria-label", "关闭性能面板");
  head.append(title, hideButton);

  const rows = document.createElement("dl");
  rows.className = "perf-panel-rows";
  const addRow = (label: string): HTMLElement => {
    const term = document.createElement("dt");
    term.textContent = label;
    const value = document.createElement("dd");
    rows.append(term, value);
    return value;
  };
  const firstScreenValue = addRow("首屏");
  const prefetchValue = addRow("预取");
  const listRefreshValue = addRow("列表刷新");
  const taskOpenValue = addRow("任务打开");
  const apiCountValue = addRow("API 请求");
  const apiSlowestValue = addRow("最慢请求");

  const slowSection = document.createElement("div");
  slowSection.className = "perf-slow-requests";
  const slowTitle = document.createElement("strong");
  slowTitle.textContent = "慢请求 Top 5";
  const slowTotal = document.createElement("div");
  slowTotal.className = "perf-slow-total";
  const slowSlowest = document.createElement("div");
  slowSlowest.className = "perf-slow-slowest";
  const slowTop = document.createElement("ol");
  slowTop.className = "perf-slow-top";
  slowSection.append(slowTitle, slowTotal, slowSlowest, slowTop);

  const copyButton = document.createElement("button");
  copyButton.type = "button";
  copyButton.id = "perf-copy";
  copyButton.className = "perf-panel-action";
  copyButton.textContent = "复制";

  const snapshot = () => {
    const listRefreshAvgMs = perfMetrics.listRefreshRequests > 0 ? Math.round(perfMetrics.listRefreshTotalMs / perfMetrics.listRefreshRequests) : 0;
    const taskOpenAvgMs = perfMetrics.taskOpenCount > 0 ? Math.round(perfMetrics.taskOpenTotalMs / perfMetrics.taskOpenCount) : 0;
    // 0 means "not measured yet" in `perfMetrics`, so show a placeholder instead
    // of a 0ms that looks like a real measurement.
    const firstScreen = perfMetrics.firstScreenMs > 0 ? `${perfMetrics.firstScreenMs}ms` : "—";
    const slowest = perfMetrics.apiSlowest;
    const slowestText = slowest ? `${slowest.method} ${slowest.path} ${slowest.status} ${slowest.durationMs}ms` : "—";
    const slowTopLines = topSlowAPIRequests().map(item => `${item.method} ${item.path} ${item.status} ${item.maxMs}ms ×${item.count}`);
    return {
      firstScreen,
      prefetch: `${perfMetrics.prefetchRuns} 次 / ${perfMetrics.prefetchRequests} 请求`,
      listRefresh: `${perfMetrics.listRefreshRequests} 次 / 最近 ${perfMetrics.listRefreshLastMs}ms / 平均 ${listRefreshAvgMs}ms`,
      taskOpen: `${perfMetrics.taskOpenCount} 次 / 最近 ${perfMetrics.taskOpenLastMs}ms / 平均 ${taskOpenAvgMs}ms`,
      apiCount: `${perfMetrics.apiRequestCount} 次`,
      slowest: slowestText,
      slowTop: slowTopLines,
      text: [
        `首屏: ${firstScreen}`,
        `预取: ${perfMetrics.prefetchRuns} 次 / ${perfMetrics.prefetchRequests} 请求`,
        `列表刷新: ${perfMetrics.listRefreshRequests} 次 / 最近 ${perfMetrics.listRefreshLastMs}ms / 平均 ${listRefreshAvgMs}ms`,
        `任务打开: ${perfMetrics.taskOpenCount} 次 / 最近 ${perfMetrics.taskOpenLastMs}ms / 平均 ${taskOpenAvgMs}ms`,
        `API 请求: ${perfMetrics.apiRequestCount} 次`,
        `最慢请求: ${slowestText}`,
        `慢请求 Top 5:${slowTopLines.length ? `\n${slowTopLines.map((line, index) => `${index + 1}. ${line}`).join("\n")}` : " —"}`,
      ].join("\n"),
    };
  };
  let latestText = "";
  const renderValues = () => {
    const values = snapshot();
    firstScreenValue.textContent = values.firstScreen;
    prefetchValue.textContent = values.prefetch;
    listRefreshValue.textContent = values.listRefresh;
    taskOpenValue.textContent = values.taskOpen;
    apiCountValue.textContent = values.apiCount;
    apiSlowestValue.textContent = values.slowest;
    slowTotal.textContent = `共 ${perfMetrics.apiRequestCount} 次`;
    slowSlowest.textContent = `最慢: ${values.slowest}`;
    slowTop.replaceChildren(...values.slowTop.map(line => {
      const item = document.createElement("li");
      item.textContent = line;
      return item;
    }));
    latestText = values.text;
  };

  const showCopyFeedback = (label: string) => {
    // An async clipboard result may arrive after the panel was hidden; touching
    // a detached button would only arm a timer nobody can see.
    if (!panel.isConnected) return;
    // Rapid clicks must replace the pending reset instead of stacking timers.
    if (perfPanelFeedbackTimer !== undefined) window.clearTimeout(perfPanelFeedbackTimer);
    copyButton.textContent = label;
    perfPanelFeedbackTimer = window.setTimeout(() => {
      perfPanelFeedbackTimer = undefined;
      copyButton.textContent = "复制";
    }, 1200);
  };
  const fallbackCopy = (text: string) => {
    // The clipboard promise may reject only after the panel was hidden. In that
    // case selecting the panel rows would wipe the user's current page
    // selection, so bail out before touching the selection or feedback timer.
    if (!panel.isConnected) return;
    console.warn(`[aha-perf] clipboard unavailable, metrics text:\n${text}`);
    const selection = window.getSelection();
    if (!selection) {
      // Without a selection API the fallback cannot highlight anything; still
      // answer the click instead of leaving the button silent.
      showCopyFeedback("复制失败");
      return;
    }
    const range = document.createRange();
    range.selectNodeContents(rows);
    selection.removeAllRanges();
    selection.addRange(range);
    showCopyFeedback("已选中");
  };
  copyButton.addEventListener("click", () => {
    const text = latestText || snapshot().text;
    const clipboard = navigator.clipboard;
    if (!clipboard || typeof clipboard.writeText !== "function") {
      fallbackCopy(text);
      return;
    }
    try {
      void clipboard.writeText(text).then(() => {
        showCopyFeedback("已复制");
      }, () => fallbackCopy(text));
    } catch {
      fallbackCopy(text);
    }
  });

  panel.append(head, rows, slowSection, copyButton);
  document.body.append(panel);
  renderValues();
  perfPanelTimer = window.setInterval(() => {
    if (!panel.isConnected) {
      if (perfPanelTimer !== undefined) window.clearInterval(perfPanelTimer);
      perfPanelTimer = undefined;
      return;
    }
    renderValues();
  }, 1000);
  // Closing is a real opt-out, not just a hidden panel: the same path clears the
  // stored preference and the observer, so the next visit stays lean.
  hideButton.addEventListener("click", () => disablePerfPanel());
}

const listRefreshScheduler = createListRefreshScheduler({
  debounceMs: 350,
  maxWaitMs: 1000,
  now: () => Date.now(),
  schedule: (callback, delay) => window.setTimeout(callback, delay),
  cancel: handle => window.clearTimeout(handle),
  // A Task detail still needs the list data: the task band reads state.tasks.
  // The refresh therefore runs while a detail is open too, but it only patches
  // the band (performListRefresh) instead of replacing the list behind it.
  canRefresh: () => Boolean(state.auth?.authenticated) && !document.hidden && !openingTaskID,
  isInFlight: () => listRefreshInFlight,
  refresh: performListRefresh,
});
let authRecoveryOpen = false;
let messageSubmitPending = false;
// Changing agent on the same Task keeps the page UI scope, so the generic
// interactive-region restore would otherwise put the previous agent's typed
// text back into the textarea. The switch marks this and render re-applies the
// stored draft after the restore.
let composerDraftSyncPending = false;
let navigationRestoring = true;
let taskOpenVersion = 0;
let taskChannelLoadVersion = 0;
let sidebarMemoSaveTimer = 0;
let sidebarMemoResizeObserver: ResizeObserver | null = null;

document.addEventListener("click", event => {
  const target = event.target;
  if (target instanceof Element && target.closest("[data-task-filter]")) return;
  state.taskOpenFilter = "";
  document.querySelectorAll<HTMLDetailsElement>("[data-task-filter][open]").forEach(details => {
    details.open = false;
  });
});

document.addEventListener("keydown", event => {
  if (event.key !== "Escape" || !state.taskOpenFilter) return;
  state.taskOpenFilter = "";
  document.querySelectorAll<HTMLDetailsElement>("[data-task-filter][open]").forEach(details => {
    details.open = false;
  });
});

const resourceStates = Object.fromEntries(
  RESOURCE_KEYS.map(key => [key, {loading: false, loaded: false, error: "", updatedAt: 0}]),
) as Record<ResourceKey, ResourceState>;
const resourceRequests = new Map<ResourceKey, Promise<void>>();
const listPages: Record<"projects" | "tasks" | "knowledge", {cursor: string; hasMore: boolean; loadingMore: boolean}> = {
  projects: {cursor: "", hasMore: false, loadingMore: false},
  tasks: {cursor: "", hasMore: false, loadingMore: false},
  knowledge: {cursor: "", hasMore: false, loadingMore: false},
};
const initialListPageSize = 50;
// Matches the server's maxListPageSize.
const maxListPageSize = 200;
// Kept as a plain DOM list, not virtualized. Measured 2026-11 on a 200-Task
// fixture: 33 rows rendered on first load under the default status filters, 133
// after every load-more (the other Tasks were completed and hidden), with two
// row heights (98px / 74px). That is far below the ~500-row point where keeping
// every row mounted stops being reasonable; 200 is also the server's cap. The
// approval list uses the same 200 cap and measured 190 rows of one fixed 56px
// height, so it stays a plain DOM list too. Re-measure before raising either cap.
// Set when "加载更多" brought in tasks but none of them pass the current filters,
// so the unchanged list does not read as a broken page.
let taskLoadMoreNoMatch = false;
let projectActiveTaskCount: number | undefined;
let projectKnowledgeCount: number | undefined;
let taskSearchQuery = "";
let taskSearchItems: Task[] = [];
let taskSearchPage = {cursor: "", hasMore: false, loadingMore: false};
let taskSearchError = false;
let taskSearchSilent = false;
let taskSearchVersion = 0;
const scheduleTaskSearch = createDebouncer(180, () => void refreshTaskSearch());

// Keep the filtered cursor separate from the global palette and task band.
let taskScope: Awaited<ReturnType<typeof api.tasks>>["scope"];
function scopedTasks(): boolean {
  // Even with all filters cleared, the temporary list keeps its own cursor.
  return Boolean(projectTaskVisit?.restoreFilters || taskSearchQuery.trim() || state.taskProjectFilters.size || state.taskDeviceFilters.size || state.taskStatusFilters.size);
}

function resetTaskSearch(): void {
  taskBatch = undefined;
  taskSearchVersion++;
  taskSearchSilent = false;
  taskLoadMoreNoMatch = false;
  taskSearchError = false;
  taskScope = undefined;
  taskSearchItems = [];
  taskSearchPage = {cursor: "", hasMore: false, loadingMore: scopedTasks()};
}

async function refreshTaskSearch(append = false, silent = false): Promise<void> {
  if (!scopedTasks() || (append && !taskSearchPage.cursor)) return;
  if ((append || silent) && taskSearchPage.loadingMore && !taskSearchSilent) return;
  const version = ++taskSearchVersion;
  const search = taskSearchQuery.trim();
  taskSearchSilent = silent;
  taskSearchPage.loadingMore = true;
  taskSearchError = false;
  taskLoadMoreNoMatch = false;
  if (append) patchTaskList();
  try {
    const target = append ? taskSearchItems.length + initialListPageSize : Math.max(initialListPageSize, taskSearchItems.length);
    let items = append ? taskSearchItems : [];
    let cursor = append ? taskSearchPage.cursor : "";
    // Live refresh can span multiple server pages. Only publish a complete
    // replacement and its own continuation, even if a filter changes mid-read.
    for (;;) {
      const result = await api.tasks("", {
        search, order: taskListOrder,
        searchProjects: state.taskProjectFilters,
        searchWorkspace: projectTaskVisit?.workspaceFilterID,
        searchStatuses: taskSearchStatuses(state.taskProjectFilters, state.taskStatusFilters, state.taskDeviceFilters),
        searchDevices: state.taskDeviceFilters,
        limit: Math.min(target - items.length, maxListPageSize), cursor: cursor || undefined,
      });
      if (version !== taskSearchVersion) return;
      const next = result.has_more ? result.next_cursor || "" : "";
      const before = items.length;
      items = mergeByID(items, result.tasks || []);
      if (!next || next === cursor || items.length === before || items.length >= target || append) {
        const visibleBefore = append ? new Set(filteredTasks().map(task => task.id)) : undefined;
        taskSearchItems = items;
        taskScope = result.scope;
        if (result.counts) state.taskFacetCounts = result.counts;
        taskLoadMoreNoMatch = Boolean(visibleBefore && !result.scope && !filteredTasks().some(task => !visibleBefore.has(task.id)));
        taskSearchPage.cursor = next;
        taskSearchPage.hasMore = Boolean(next && next !== cursor && (!taskScope || items.length < taskScope.matched));
        break;
      }
      cursor = next;
    }
  } catch (error) {
    if (version !== taskSearchVersion) return;
    if (append && (error as {code?: string}).code === "invalid_cursor") return refreshTaskSearch();
    taskSearchError = true;
    taskScope = undefined;
  } finally {
    if (version === taskSearchVersion) {
      taskSearchPage.loadingMore = false;
      if (state.view === "tasks" && !state.selectedTask && !hasActiveTextEditor()) patchTaskList();
    }
  }
}

function taskListItems(): Task[] {
  return scopedTasks() ? taskSearchItems : state.tasks;
}

function updateTaskFilters(): void {
  // The drawer remains the return destination. Only a new visit may reapply
  // its workspace once the user has broadened or changed the project filter.
  const visit = projectTaskVisit;
  if (visit?.workspaceFilterID && (state.taskProjectFilters.size !== 1 || !state.taskProjectFilters.has(visit.source.project.id))) {
    visit.workspaceFilterID = undefined;
  }
  resetTaskSearch();
  void refreshTaskSearch();
  render();
}

// The task page asks for unfinished and failed Tasks ahead of completed ones,
// so the first page shows the work that needs the owner even when completed
// Tasks are the majority. Every task list request must use the same order,
// because a cursor only continues the order that minted it.
const taskListOrder = "attention" as const;

// Live refreshes re-read as many tasks as are already loaded, so pages the owner
// pulled in with "加载更多" do not collapse back to the first page.
function taskRefreshLimit(): number {
  return Math.min(Math.max(initialListPageSize, state.tasks.length), maxListPageSize);
}

function projectRefreshLimit(): number {
  return Math.min(Math.max(initialListPageSize, state.projects.length), maxListPageSize);
}

function mergeByID<T extends {id: string}>(current: T[], incoming: T[]): T[] {
  const merged = new Map(current.map(item => [item.id, item]));
  for (const item of incoming) merged.set(item.id, item);
  return [...merged.values()];
}

function resourcesForView(view: View): ResourceKey[] {
  switch (view) {
    case "projects": return ["projects", "workspaces", "tasks"];
    case "tasks": return ["projects", "workspaces", "tasks", "models", "accounts", "agy-accounts", "claude-accounts", "skills"];
    case "channels": return ["channels", "projects", "workspaces", "models", "accounts"];
    case "models": return ["providers", "models", "env", "accounts", "agy-accounts", "claude-accounts"];
    case "resources": return ["hardware", "browser", "mail-accounts", "mail-templates", "mail-messages"];
    case "knowledge": return ["projects", "workspaces", "knowledge"];
    case "prompts": return ["prompts"];
    case "proxy": return ["proxy"];
    case "sync": return ["sync"];
    case "advanced": return ["advanced"];
    case "data": return [];
    case "mcp": return [];
    case "vault": return [];
    case "runtime":
    case "other": return ["advanced"];
    case "pet-settings": return ["advanced"];
    case "pet-workbench": return ["advanced"];
  }
}

const loadResource = createResourceLoader({
  states: resourceStates,
  requests: resourceRequests,
  onStart: () => {
    // Counted after the cache/in-flight early returns, so this reflects requests
    // actually issued during an idle prefetch.
    if (prefetchRequestTracking > 0) perfMetrics.prefetchRequests++;
    window.queueMicrotask(() => {
      if (state.auth?.authenticated) render();
    });
  },
  onFinish: () => {
    if (state.auth?.authenticated) render();
  },
});

function escapeHTML(value: unknown): string {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#039;");
}

function statusClass(status: string): string {
  if (["ready", "healthy", "completed", "succeeded", "verified", "waiting_user"].includes(status)) return "good";
  if (["failed", "error", "unavailable", "cancelled"].includes(status)) return "bad";
  if (["active", "running", "starting", "preparing", "queued"].includes(status)) return "info";
  return "warn";
}

function statusLabel(status: string): string {
  const labels: Record<string, string> = {
    active: "执行中",
    waiting_user: "等待输入",
    completed: "已完成",
    failed: "失败",
    blocked: "受阻",
    cancelled: "已取消",
    preparing: "准备中",
    draft: "草稿",
    queued: "排队",
    starting: "启动中",
    running: "执行中",
    waiting: "等待 Agent",
    succeeded: "成功",
    interrupted: "已中断",
    candidate: "Candidate",
    verified: "Verified",
    stale: "Stale",
    ready: "Ready",
    unknown: "未检测",
    degraded: "部分可用",
    error: "不可访问",
  };
  return labels[status] || status;
}

function projectTypeLabel(type?: string): string {
  return type === "git" ? "Git 仓库" : type === "channel" ? "渠道宿主" : type === "system" ? "系统托管" : "普通文件夹";
}

function isSystemProject(project: Project): boolean {
  return project.project_type === "system" || project.project_type === "channel";
}

function formatTokenCount(value: number): string {
  const number = Number(value || 0);
  return new Intl.NumberFormat("en-US").format(Number.isFinite(number) && number > 0 ? Math.round(number) : 0);
}

function syncProjectTypeFields(): void {
  const select = document.querySelector<HTMLSelectElement>("#project-type");
  const gitFields = document.querySelector<HTMLElement>(".git-fields");
  if (!select || !gitFields) return;
  gitFields.style.display = select.value === "git" ? "" : "none";
}

function workspaceTransportOptions(locality: string): Array<[string, string]> {
  if (locality === "remote") return [["ssh", "SSH"]];
  const options: Array<[string, string]> = [["native", "Native"]];
  if (state.system?.os === "windows" && state.system?.wsl_available) {
    options.push(["wsl", "WSL"]);
  }
  return options;
}

function populateWSLDistros(): void {
  const select = document.querySelector<HTMLSelectElement>("#ws-distro");
  if (!select) return;
  const distros = state.system?.wsl_distros || [];
  if (!distros.length) {
    select.innerHTML = `<option value="">未检测到 WSL 发行版</option>`;
    return;
  }
  const current = select.value;
  if (!distros.includes(current)) {
    select.innerHTML = distros.map(name => `<option value="${escapeHTML(name)}">${escapeHTML(name)}</option>`).join("");
    select.value = distros[0];
  }
}

function openWorkspaceDialog(ws: Workspace | null): void {
  const dialog = document.querySelector<HTMLDialogElement>("#workspace-dialog");
  if (!dialog) return;
  const form = dialog.querySelector("form");
  const editId = dialog.querySelector<HTMLInputElement>("#ws-edit-id");
  const nameInput = dialog.querySelector<HTMLInputElement>("#ws-name");
  const localitySelect = dialog.querySelector<HTMLSelectElement>("#ws-locality");
  const projectSelect = dialog.querySelector<HTMLSelectElement>('[name="project_id"]');
  const rootInput = dialog.querySelector<HTMLInputElement>("#ws-root-path");
  const sshHost = dialog.querySelector<HTMLInputElement>('[name="ssh_host"]');
  const sshUser = dialog.querySelector<HTMLInputElement>('[name="ssh_user"]');
  const sshPort = dialog.querySelector<HTMLInputElement>('[name="ssh_port"]');
  const sshAuth = dialog.querySelector<HTMLSelectElement>('[name="ssh_auth"]');
  const sshPassword = dialog.querySelector<HTMLInputElement>('[name="ssh_password"]');
  const clearSSHPassword = dialog.querySelector<HTMLInputElement>('[name="clear_ssh_password"]');
  const agentAPIStatus = dialog.querySelector<HTMLElement>(".workspace-agent-api-status");
  if (editId) editId.value = ws ? ws.id : "";
  if (projectSelect && (ws || state.dialogProjectID)) projectSelect.value = ws?.project_id || state.dialogProjectID;
  if (nameInput) nameInput.value = ws ? ws.name : "本地开发";
  if (localitySelect) localitySelect.value = ws ? (ws.locality || "local") : "local";
  syncWorkspaceFields();
  const transportSelect = dialog.querySelector<HTMLSelectElement>("#ws-transport");
  const distroSelect = dialog.querySelector<HTMLSelectElement>("#ws-distro");
  if (transportSelect) transportSelect.value = ws ? (ws.transport || "native") : "native";
  if (ws?.distro && distroSelect && [...distroSelect.options].some(option => option.value === ws.distro)) {
    distroSelect.value = ws.distro;
  }
  if (rootInput) rootInput.value = ws ? ws.root_path : "";
  if (sshHost) sshHost.value = ws?.ssh_host || "";
  if (sshUser) sshUser.value = ws?.ssh_user || "";
  if (sshPort) sshPort.value = String(ws?.ssh_port || 22);
  if (sshAuth) sshAuth.value = ws?.ssh_auth || "auto";
  if (sshPassword) {
    sshPassword.value = "";
    sshPassword.dataset.configured = ws?.ssh_password_configured ? "true" : "false";
    sshPassword.placeholder = ws?.ssh_password_configured ? "已配置，留空保持不变" : "可选";
  }
  if (clearSSHPassword) {
    clearSSHPassword.checked = false;
    clearSSHPassword.disabled = !ws?.ssh_password_configured;
  }
  if (agentAPIStatus) {
    agentAPIStatus.textContent = workspaceAgentAPIStatusText(ws);
  }
  syncWorkspaceFields();
  const folders = dialog.querySelector<HTMLDetailsElement>("#ws-folders details");
  if (folders) folders.open = false;
  const title = dialog.querySelector(".dialog-head h2");
  if (title) title.textContent = ws ? "编辑 Workspace" : "添加 Workspace";
  dialog.showModal();
}

function setModelFormFieldError(input: HTMLInputElement | null, message: string): void {
  if (!input) return;
  const error = document.getElementById(`${input.id}-error`);
  if (message) input.setAttribute("aria-invalid", "true");
  else input.removeAttribute("aria-invalid");
  if (error) {
    error.textContent = message;
    error.hidden = !message;
  }
}

function openProviderDialog(provider: Provider | null): void {
  const dialog = document.querySelector<HTMLDialogElement>("#provider-dialog");
  if (!dialog) return;
  const editId = dialog.querySelector<HTMLInputElement>("#provider-edit-id");
  const nameInput = dialog.querySelector<HTMLInputElement>("#provider-name");
  const baseInput = dialog.querySelector<HTMLInputElement>("#provider-base-url");
  const anthropicInput = dialog.querySelector<HTMLInputElement>("#provider-anthropic-url");
  const keyInput = dialog.querySelector<HTMLInputElement>("#provider-api-key");
  if (editId) editId.value = provider ? provider.id : "";
  const saveAndAdd = dialog.querySelector<HTMLButtonElement>("#save-provider-and-add");
  if (saveAndAdd) saveAndAdd.hidden = Boolean(provider);
  dialog.querySelector("#save-provider")?.classList.toggle("primary", Boolean(provider));
  if (keyInput) {
    keyInput.value = "";
    keyInput.placeholder = tr(provider ? "留空则保持不变" : "输入 API Key");
  }
  modelDialogMessage("provider-form-error", "");
  if (!provider) {
    if (nameInput) nameInput.value = "";
    if (baseInput) baseInput.value = "";
    if (anthropicInput) anthropicInput.value = "";
  } else {
    if (nameInput) nameInput.value = provider.name;
    if (baseInput) baseInput.value = provider.base_url;
    if (anthropicInput) anthropicInput.value = provider.anthropic_base_url || "";
  }
  setModelFormFieldError(nameInput, "");
  setModelFormFieldError(baseInput, "");
  const title = dialog.querySelector(".dialog-head h2");
  if (title) title.textContent = provider ? "编辑 Provider" : "添加 Provider";
  dialog.showModal();
}

function saveProviderFromDialog(button: HTMLButtonElement): void {
  const dialog = button.closest("dialog");
  if (!dialog || dialog.dataset.modelSaving) return;
  const editID = dialog.querySelector<HTMLInputElement>("#provider-edit-id")!.value;
  const nameInput = dialog.querySelector<HTMLInputElement>("#provider-name")!;
  const baseURLInput = dialog.querySelector<HTMLInputElement>("#provider-base-url")!;
  const name = nameInput.value.trim();
  const baseURL = baseURLInput.value.trim();
  const add = button.id === "save-provider-and-add";
  modelDialogMessage("provider-form-error", "");
  setModelFormFieldError(nameInput, name ? "" : tr("请填写 Provider 名称"));
  setModelFormFieldError(baseURLInput, baseURL ? "" : tr("请填写 API Base URL"));
  if (!name || !baseURL) {
    (name ? baseURLInput : nameInput).focus();
    return;
  }
  const body = {
    name, base_url: baseURL, auth_style: "auto",
    anthropic_base_url: dialog.querySelector<HTMLInputElement>("#provider-anthropic-url")!.value.trim(),
    api_key: dialog.querySelector<HTMLInputElement>("#provider-api-key")!.value.trim(),
  };
  const other = dialog.querySelector<HTMLButtonElement>(add ? "#save-provider" : "#save-provider-and-add");
  void runWithFeedback(button, tr("保存中"), async () => {
    dialog.dataset.modelSaving = "true";
    if (other) other.disabled = true;
    try {
      const {provider} = editID ? await api.updateProvider(editID, body) : await api.createProvider(body);
      if (editID && state.modelProviderFilter === editID) state.modelProviderFilter = provider.id;
      const replaced = state.providers.some(item => item.id === (editID || provider.id));
      state.providers = replaced
        ? state.providers.map(item => item.id === (editID || provider.id) ? provider : item)
        : [provider, ...state.providers];
      if (replaced) forgetAllModelHealth();
      dialog.querySelector<HTMLInputElement>("#provider-api-key")!.value = "";
      dialog.close();
      setMessage("notice", "Provider 已保存");
      if (add) openModelDialog(provider.id);
      if (editID) await ensureViewData("models", true);
    } finally {
      delete dialog.dataset.modelSaving;
      if (other) other.disabled = false;
    }
  }, message => modelDialogMessage("provider-form-error", message));
}

// backendOptionsForWorkspace derives the task's allowed backends from the
// selected workspace's detection results. Falls back to the backends that have
// configured models when the workspace has not been detected yet.
function hasManagedAgyForWorkspace(ws?: Workspace): boolean {
  return Boolean(ws?.capabilities?.agy?.version && state.agyAccounts.some(account => account.credential_configured));
}

function backendOptionsForWorkspace(ws?: Workspace): string[] {
  const options = resolveBackendOptions({
    capabilities: ws ? ((ws.capabilities || {}) as Record<string, {status?: string}>) : undefined,
    detected: Boolean(ws && ws.health !== "unknown"),
    presentBackends: state.models.map(item => item.backend),
    hasCodexAccount: state.codexAccounts.length > 0,
  });
  if (hasManagedAgyForWorkspace(ws) && !options.includes("agy")) options.push("agy");
  if (ws && ws.capabilities?.claude?.status !== "not_installed" &&
      state.claudeAccounts.some(account => account.credential_configured && account.status === "ready") &&
      !options.includes("claude")) options.push("claude");
  return options;
}

function claudeOfficialCatalog(workspace?: Workspace): ClaudeOfficialCatalog {
  const probe = workspace?.capabilities?.claude;
  if (probe && probe.status !== "ready") {
    return {availability: "unavailable", models: [], message: "暂不可用：当前 Workspace 未检测到 Claude Code CLI。"};
  }
  if (probe?.auth_status === "not_logged_in") {
    return {availability: "not_logged_in", models: [], message: "暂不可用：当前 Workspace 尚未登录 Claude Code，请先执行 claude auth login。"};
  }
  if (probe?.auth_status !== "logged_in") {
    const reason = typeof probe?.auth_error === "string" ? probe.auth_error.trim() : "";
    return {
      availability: "unknown",
      models: [],
      message: reason
        ? `暂不可用：Claude Code 登录状态检测失败（${reason}）。`
        : "暂不可用：尚未完成 Claude Code 登录状态检测。",
    };
  }
  const models = Array.isArray(probe.models) ? probe.models : [];
  if (models.length > 0) {
    return {availability: "ready", models, message: `已检测到 ${models.length} 个官方模型。`};
  }
  return {
    availability: "unavailable",
    models: [],
    message: probe.models_error ? `暂不可用：${probe.models_error}` : "暂不可用：未能获取官方模型列表。",
  };
}

function syncRuntimeWorkspaceCatalogs(prefix: string, workspace?: Workspace): void {
  setClaudeOfficialCatalog(prefix, claudeOfficialCatalog(workspace));
  setAgyOfficialCatalog(prefix, workspace?.capabilities?.agy);
  setCodexWorkspaceCatalog(prefix, workspace?.capabilities?.codex);
}

function syncTaskBackend(preserveSelection = false): void {
  const wsID = String((document.querySelector<HTMLSelectElement>("#task-workspace"))?.value || "");
  const ws = state.workspaces.find(item => item.id === wsID);
  setRuntimeBackends("task", backendOptionsForWorkspace(ws), preserveSelection);
  syncRuntimeWorkspaceCatalogs("task", ws);
  // Create Task always starts at high; a model default must not replace it.
  syncRuntimeFields("task", state.models, state.codexAccounts, false);
}

function syncTakeoverTaskBackend(preserveSelection = false): void {
  const wsID = String(document.querySelector<HTMLSelectElement>("#takeover-task-workspace")?.value || "");
  const workspace = state.workspaces.find(item => item.id === wsID);
  setRuntimeBackends("takeover-task", backendOptionsForWorkspace(workspace), preserveSelection);
  syncRuntimeWorkspaceCatalogs("takeover-task", workspace);
  syncRuntimeFields("takeover-task", state.models, state.codexAccounts, !preserveSelection);
}

function assertClaudeOfficialReady(prefix: string): void {
  const source = document.querySelector<HTMLSelectElement>(`#${prefix}-model-source`);
  const model = document.querySelector<HTMLSelectElement>(`#${prefix}-claude-native-model`);
  if (source?.value !== "claude_native" || model?.dataset.ready === "true" || source.dataset.initialOfficial === "true") return;
  const help = document.querySelector<HTMLElement>(`#${prefix}-claude-native-help`)?.textContent || "Claude Code Official 暂不可用。";
  throw new Error(help);
}

function assertCodexWorkspaceReady(prefix: string): void {
  const backend = document.querySelector<HTMLSelectElement>(`#${prefix}-backend`);
  const source = document.querySelector<HTMLSelectElement>(`#${prefix}-model-source`);
  const account = document.querySelector<HTMLSelectElement>(`#${prefix}-account`);
  const wireModel = document.querySelector<HTMLSelectElement>(`#${prefix}-wire-model`);
  if (backend?.disabled || source?.disabled || account?.disabled) return;
  if (backend?.value !== "codex" || source?.value !== "official" || account?.value !== "workspace") return;
  if (wireModel?.dataset.workspaceReady === "true") return;
  const status = document.querySelector<HTMLElement>(`#${prefix}-codex-workspace-status`)?.textContent?.trim();
  throw new Error(status || t("task.workspaceDetection.codexUnknown"));
}

async function detectWorkspaceWithHostKeyTrust(id: string, isCurrent = () => true): Promise<{workspace: Workspace} | null> {
  try {
    return await api.detectWorkspace(id);
  } catch (error) {
    const apiError = error as Error & {code?: string};
    if (apiError.code !== "ssh_host_key_unknown") throw error;
    if (!isCurrent()) return null;
    const {host_key: hostKey} = await api.workspaceHostKey(id);
    if (!isCurrent()) return null;
    const confirmed = window.confirm(`首次连接 SSH Workspace：${hostKey.endpoint}\n算法：${hostKey.algorithm}\nSHA256 指纹：${hostKey.fingerprint}\n\n请与目标机器或可信渠道提供的指纹核对。确认信任并重新检测？`);
    if (!confirmed) return null;
    await api.trustWorkspaceHostKey(id, hostKey.fingerprint);
    return api.detectWorkspace(id);
  }
}

function bindRuntimeWorkspaceDetection(
  prefix: string,
  refresh: (preserveSelection: boolean) => void,
  fixedWorkspaceID?: () => string | undefined,
): void {
  const account = document.querySelector<HTMLSelectElement>(`#${prefix}-account`);
  const dialog = account?.closest("dialog");
  const workspace = document.querySelector<HTMLSelectElement>(`#${prefix}-workspace`);
  if (!account || !dialog) return;
  const workspaceID = () => fixedWorkspaceID ? fixedWorkspaceID() : workspace?.value;
  const triggers = new Set([`${prefix}-backend`, `${prefix}-model-source`, account.id, workspace?.id, "task-project"]);
  let version = 0;
  dialog.addEventListener("close", () => {
    version++;
    if (dialog.isConnected) setRuntimeWorkspaceDetection(prefix, "");
  });
  // The dialog sees the change after the field handlers have synchronized the
  // effective account and model source.
  dialog.addEventListener("change", async event => {
    const field = event.target;
    if (field instanceof HTMLInputElement && field.name === "inherit_main") {
      version++;
      setRuntimeWorkspaceDetection(prefix, "");
      return;
    }
    if (!(field instanceof HTMLSelectElement) || !triggers.has(field.id) || !dialog.open) return;
    const requestVersion = ++version;
    const id = workspaceID();
    const source = runtimeWorkspaceLoginSource(prefix);
    if (!id || !source) {
      setRuntimeWorkspaceDetection(prefix, "");
      return;
    }
    const isCurrent = () => requestVersion === version && dialog.isConnected && dialog.open &&
      workspaceID() === id && runtimeWorkspaceLoginSource(prefix) === source;
    setRuntimeWorkspaceDetection(prefix, t("task.workspaceDetection.pending"));
    try {
      const result = await detectWorkspaceWithHostKeyTrust(id, isCurrent);
      if (!isCurrent()) return;
      if (result) {
        state.workspaces = state.workspaces.map(item => item.id === id ? result.workspace : item);
        // Keep the active picker visible even if its CLI probe is unavailable.
        refresh(true);
      }
      setRuntimeWorkspaceDetection(prefix, "");
    } catch (error) {
      if (!isCurrent()) return;
      setRuntimeWorkspaceDetection(prefix, error instanceof Error && error.message
        ? t("task.workspaceDetection.failedReason", {reason: error.message})
        : t("task.workspaceDetection.failed"));
    }
  });
}

function syncWorkspaceTakeoverFields(): void {
  const dialog = document.querySelector<HTMLDialogElement>("#workspace-takeover-dialog");
  const transport = dialog?.querySelector<HTMLSelectElement>('[name="transport"]')?.value || "native";
  const ssh = dialog?.querySelector<HTMLElement>(".workspace-takeover-ssh");
  const wsl = dialog?.querySelector<HTMLElement>(".workspace-takeover-wsl");
  if (ssh) ssh.hidden = transport !== "ssh";
  if (wsl) wsl.hidden = transport !== "wsl";
  dialog?.querySelectorAll<HTMLInputElement>('[name="ssh_host"], [name="ssh_user"]').forEach(input => {
    input.required = transport === "ssh";
  });
}

function openWorkspaceTakeoverDialog(workspace: Workspace): void {
  const dialog = document.querySelector<HTMLDialogElement>("#workspace-takeover-dialog");
  if (!dialog) return;
  const set = (name: string, value: string) => {
    const input = dialog.querySelector<HTMLInputElement | HTMLSelectElement>(`[name="${name}"]`);
    if (input) input.value = value;
  };
  set("source_id", workspace.id);
  set("name", `${workspace.name} (本机)`);
  set("transport", workspace.transport || "native");
  set("root_path", "");
  set("ssh_host", workspace.ssh_host || "");
  set("ssh_user", workspace.ssh_user || "");
  set("ssh_port", String(workspace.ssh_port || 22));
  set("ssh_auth", workspace.ssh_auth || "auto");
  set("distro", workspace.distro || "");
  set("ssh_password", "");
  const reuse = dialog.querySelector<HTMLInputElement>('[name="reuse_remote_credential"]');
  if (reuse) {
    reuse.checked = Boolean(workspace.ssh_password_configured);
    reuse.closest<HTMLElement>("label")!.hidden = !workspace.ssh_password_configured;
  }
  syncWorkspaceTakeoverFields();
  dialog.showModal();
}

function defaultTaskWorktreeDir(workspace: Workspace | undefined): string {
  const root = String(workspace?.root_path || "").replace(/[\\/]+$/, "");
  if (!root) return "";
  const separator = root.includes("\\") && !root.includes("/") ? "\\" : "/";
  const lastSeparator = Math.max(root.lastIndexOf("/"), root.lastIndexOf("\\"));
  const parent = lastSeparator >= 0 ? root.slice(0, lastSeparator) : root;
  return `${parent}${separator}.aha2-worktrees`;
}

function syncTaskGitIsolation(): void {
  const projectID = String((document.querySelector("#task-project") as HTMLSelectElement)?.value || "");
  const project = state.projects.find(item => item.id === projectID);
  const workspaceID = String((document.querySelector("#task-workspace") as HTMLSelectElement)?.value || "");
  const workspace = state.workspaces.find(item => item.id === workspaceID);
  const section = document.querySelector<HTMLElement>("#task-git-isolation");
  const isolation = document.querySelector<HTMLSelectElement>("#task-isolation");
  const worktreeSettings = document.querySelector<HTMLElement>("#task-worktree-settings");
  const worktreeDir = document.querySelector<HTMLInputElement>("#task-worktree-dir");
  const branches = document.querySelector<HTMLElement>("#task-branches");
  if (!section || !isolation || !worktreeSettings || !worktreeDir || !branches) return;
  const isGit = project?.project_type === "git";
  section.style.display = isGit ? "" : "none";
  if (!isGit) isolation.value = "inplace";
  const useWorktree = isGit && isolation.value === "worktree";
  worktreeSettings.style.display = useWorktree ? "" : "none";
  branches.style.display = useWorktree ? "" : "none";
  if (useWorktree && !worktreeDir.value) worktreeDir.value = defaultTaskWorktreeDir(workspace);
  if (!useWorktree) worktreeDir.value = "";
}

function syncTaskWorkspaces(preserveSelection = false, preferred = ""): void {
  const projectID = String((document.querySelector("#task-project") as HTMLSelectElement)?.value || "");
  const wsSelect = document.querySelector<HTMLSelectElement>("#task-workspace");
  if (!wsSelect) return;
  const items = state.workspaces.filter(item => item.project_id === projectID && !item.read_only);
  const current = preferred || wsSelect.value;
  wsSelect.innerHTML = items.length
    ? items.map(item => `<option value="${item.id}">${escapeHTML(item.name)}</option>`).join("")
    : `<option value="">该项目下暂无 Workspace</option>`;
  if (items.some(item => item.id === current)) wsSelect.value = current;
  else if (items.length) wsSelect.value = items[0].id;
  else wsSelect.value = "";
  const isolation = document.querySelector<HTMLSelectElement>("#task-isolation");
  if (isolation) isolation.value = "inplace";
  const worktreeDir = document.querySelector<HTMLInputElement>("#task-worktree-dir");
  if (worktreeDir) worktreeDir.value = "";
  syncTaskSkills();
  syncTaskBackend(preserveSelection && Boolean(wsSelect.value));
  syncTaskGitIsolation();
}

let taskSkillsDirty = false;

// The Agent config dialog compares the live form with the snapshot taken when
// it opened. Saving or discarding resets the baseline, so only edits that have
// not been written prompt on close.
let agentConfigBaseline = "";
let agentConfigIntent = 0;
let taskSkillsGeneration = 0;
const agentConfigSessions = new WeakMap<HTMLFormElement, {
  current: () => boolean;
  boundSkills: string[];
}>();

function agentConfigFormSnapshot(form: HTMLFormElement): string {
  const values: Record<string, unknown> = {};
  for (const [key, value] of new FormData(form).entries()) {
    const existing = values[key];
    if (existing === undefined) values[key] = String(value);
    else if (Array.isArray(existing)) existing.push(String(value));
    else values[key] = [String(existing), String(value)];
  }
  return agentConfigSnapshot(values);
}

function agentConfigDirty(dialog: HTMLDialogElement): boolean {
  const form = dialog.querySelector<HTMLFormElement>("#agent-config-form");
  if (!form || !agentConfigBaseline) return false;
  return agentConfigChanged(agentConfigBaseline, agentConfigFormSnapshot(form));
}

function confirmAgentConfigClose(dialog: HTMLDialogElement): boolean {
  if (!agentConfigDirty(dialog)) return true;
  return window.confirm("Agent 配置尚未保存，关闭将丢弃这些修改。确定关闭？");
}

let vaultTaskSkillsModule: typeof import("./task_vault_skills.js") | null = null;

function availableVaultTaskSkills(projectID: string, includeIDs: string[] = []): Skill[] {
  return vaultTaskSkillsModule
    ? vaultTaskSkillsModule.vaultTaskSkillsForProject(state.vaultSkills, state.vaultSkillsRead, state.vaultSkillsIndex, state.vaultSkillsBound, projectID, includeIDs)
    : [];
}

function vaultTaskSkillSourceActive(projectID: string): boolean {
  return vaultTaskSkillsModule
    ? vaultTaskSkillsModule.vaultTaskSkillSourceActive(state.vaultSkillsOn, state.vaultSkillsRead, state.vaultSkillsIndex, state.vaultSkillsBound, projectID)
    : false;
}

function autoTaskSkillIDs(projectID: string): string[] {
  const items = availableTaskSkills(projectID);
  return vaultTaskSkillsModule
    ? vaultTaskSkillsModule.taskAutoSkillIDs(items, vaultTaskSkillSourceActive(projectID), projectID)
    : items
      .filter(item => item.auto_attach &&
        (item.scope === "global" || (item.scope === "project" && item.project_id === projectID)))
      .map(item => item.id);
}

function availableTaskSkills(projectID: string, includeIDs: string[] = []): Skill[] {
  // Skills are vault packages only. The lazy module carries the exact
  // applicability gate (project binding and runtime read); when it failed to
  // load, the same vault catalog returned by GET /api/v1/skills is the
  // fallback. The legacy skills table is never merged here.
  if (vaultTaskSkillsModule) return availableVaultTaskSkills(projectID, includeIDs);
  if (projectID === "project_pet") {
    // The Pet Task is the system administrator view: every global and project
    // package stays visible even though project_pet owns no vault space.
    return state.skills.filter(item => item.can_update !== false && (item.scope === "global" || item.scope === "project"));
  }
  return state.skills.filter(item => item.enabled && item.status === "active" && item.scope !== "archive" && item.can_update !== false &&
    (item.scope === "global" || item.project_id === projectID || item.bound_project_id === projectID));
}

function taskSkillSourceHint(projectID: string): string {
  if (!vaultTaskSkillsModule) return "";
  const readiness = vaultTaskSkillsModule.vaultTaskSkillHint(state.vaultSkillsOn, state.vaultSkillsRead, state.vaultSkillsIndex, state.vaultSkillsBound, projectID);
  if (readiness) return readiness;
  return vaultTaskSkillsModule.vaultTaskAutoSourceHint(vaultTaskSkillSourceActive(projectID));
}

function taskSkillOptions(projectID: string, selected: string[] = [], includeAutoDefaults = false): string {
  const items = availableTaskSkills(projectID);
  const defaults = includeAutoDefaults ? autoTaskSkillIDs(projectID) : [];
  const hint = taskSkillSourceHint(projectID);
  return renderTaskSkills(items, projectID, [...new Set([...selected, ...defaults])])
    + (hint ? `<div class="field-help task-skill-source-hint">${escapeHTML(hint)}</div>` : "");
}

function bindTaskSkillSearch(root: HTMLElement | null): void {
  if (!root) return;
  // Property assignment keeps repeated render passes from stacking listeners.
  root.oninput = event => {
    const target = event.target;
    if (!(target instanceof HTMLInputElement) || !target.matches("[data-task-skill-search]")) return;
    filterTaskSkillOptions(target.closest(".task-skill-options") || root, target.value);
  };
}

function syncTaskSkills(): void {
  const projectID = String((document.querySelector<HTMLSelectElement>("#task-project"))?.value || "");
  const container = document.querySelector<HTMLElement>("#task-skill-options");
  if (!container) return;
  const selected = [...container.querySelectorAll<HTMLInputElement>('input[name="skill_ids"]:checked')].map(input => input.value);
  const nextSelected = taskSkillsDirty ? selected : autoTaskSkillIDs(projectID);
  container.innerHTML = taskSkillOptions(projectID, nextSelected);
  syncTaskFormFoldCounts();
}

function openProjectDialog(project: Project | null): void {
  const dialog = document.querySelector<HTMLDialogElement>("#project-dialog");
  if (!dialog) return;
  const editId = dialog.querySelector<HTMLInputElement>("#project-edit-id");
  const nameInput = dialog.querySelector<HTMLInputElement>("#project-name");
  const descInput = dialog.querySelector<HTMLTextAreaElement>("#project-desc");
  const typeSelect = dialog.querySelector<HTMLSelectElement>("#project-type");
  const repoInput = dialog.querySelector<HTMLInputElement>("#project-repo");
  const branchInput = dialog.querySelector<HTMLInputElement>("#project-branch");
  if (editId) editId.value = project ? project.id : "";
  if (nameInput) nameInput.value = project ? project.name : "";
  if (descInput) descInput.value = project ? (project.description || "") : "";
  if (typeSelect) typeSelect.value = project ? (project.project_type || "folder") : "folder";
  if (repoInput) repoInput.value = project?.repository_identity || "";
  if (branchInput) branchInput.value = project?.default_branch || "main";
  syncProjectTypeFields();
  const title = dialog.querySelector(".dialog-head h2");
  if (title) title.textContent = project ? "编辑项目" : "新建项目";
  const submit = dialog.querySelector<HTMLButtonElement>(".primary");
  if (submit) submit.textContent = project ? tr("保存") : t("flow.create");
  dialog.showModal();
  nameInput?.focus();
}

// Only offer directories already visible to this owner via the viewer.
// File inputs in a browser cannot supply a server-side absolute path.
function bindWorkspaceFolders(): void {
  const host = document.querySelector<HTMLElement>("[data-folder-options]");
  const path = document.querySelector<HTMLInputElement>("#ws-root-path");
  if (!host || !path) return;
  let version = 0;
  function action(text: string, click: () => void) {
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = text;
    button.onclick = click;
    host!.append(button);
  }
  function roots() {
    version++;
    host!.replaceChildren();
    const seen = new Set<string>();
    for (const ws of state.workspaces) {
      if (ws.read_only || ws.channel_retired || ws.transport !== "native" || ws.health === "error" || !ws.root_path) continue;
      const key = /^(?:[a-z]:[\\/]|\\\\)/i.test(ws.root_path)
        ? ws.root_path.replaceAll("\\", "/").replace(/\/+$/, "").toLowerCase()
        : ws.root_path.replace(/\/+$/, "");
      if (seen.has(key)) continue;
      seen.add(key);
      action(ws.root_path, () => void browse(ws, ""));
    }
    if (!host!.children.length) host!.textContent = t("flow.pathHint");
  }
  async function browse(ws: Workspace, rel: string) {
    const id = ++version;
    const separator = ws.root_path.includes("\\") ? "\\" : "/";
    const full = rel ? ws.root_path.replace(/[\\/]+$/, "") + separator + rel.replaceAll("/", separator) : ws.root_path;
    host!.replaceChildren();
    action("← " + full, () => rel ? void browse(ws, rel.split("/").slice(0, -1).join("/")) : roots());
    try {
      const result = await api.request<{entries: {kind:string; path:string; masked?:boolean}[]}>(
        workspaceViewerEndpoints("", ws.id).view + "/tree?" + new URLSearchParams({path: rel}));
      if (id !== version || !host!.isConnected) return;
      action(t("flow.show"), () => {
        path!.value = full;
        host!.closest("details")!.open = false;
        path!.focus();
      });
      for (const entry of result.entries) if (!entry.masked && entry.kind === "directory") {
        action(entry.path, () => void browse(ws, entry.path));
      }
    } catch {
      if (id === version) host!.append(t("workspaceViewer.workspaceUnavailable"));
    }
  }
  // Only a deliberate selection writes to the input. Closing the picker
  // also invalidates any tree response from its previous location.
  host.closest("details")!.addEventListener("toggle", roots);
}

function syncWorkspaceFields(): void {
  const localitySelect = document.querySelector<HTMLSelectElement>("#ws-locality");
  const transportSelect = document.querySelector<HTMLSelectElement>("#ws-transport");
  const rootInput = document.querySelector<HTMLInputElement>("#ws-root-path");
  const sshFields = document.querySelector<HTMLElement>(".ssh-fields");
  const wslFields = document.querySelector<HTMLElement>(".wsl-fields");
  const sshHost = document.querySelector<HTMLInputElement>('[name="ssh_host"]');
  const sshUser = document.querySelector<HTMLInputElement>('[name="ssh_user"]');
  const sshAuth = document.querySelector<HTMLSelectElement>('[name="ssh_auth"]');
  const sshPassword = document.querySelector<HTMLInputElement>('[name="ssh_password"]');
  const clearSSHPassword = document.querySelector<HTMLInputElement>('[name="clear_ssh_password"]');
  if (!localitySelect || !transportSelect) return;
  const locality = localitySelect.value;
  const allowed = workspaceTransportOptions(locality);
  if (!allowed.some(([value]) => value === transportSelect.value)) {
    transportSelect.innerHTML = allowed.map(([value, label]) => `<option value="${value}">${label}</option>`).join("");
    transportSelect.value = allowed[0][0];
  }
  const transport = transportSelect.value;
  const native = transport === "native";
  const folder = document.querySelector<HTMLElement>("#ws-folders");
  if (folder) folder.hidden = !native;
  const pathName = document.querySelector<HTMLElement>("#ws-path-label");
  if (pathName) pathName.textContent = native ? t("flow.directory") : "Root Path";
  const info = document.querySelector<HTMLElement>(".workspace-agent-api-status-block .field-help");
  if (info) info.hidden = transport !== "ssh";
  if (sshFields) sshFields.style.display = transport === "ssh" ? "" : "none";
  if (wslFields) wslFields.style.display = transport === "wsl" ? "" : "none";
  const configured = sshPassword?.dataset.configured === "true";
  const clearPassword = Boolean(clearSSHPassword?.checked);
  if (sshHost) sshHost.required = transport === "ssh";
  if (sshUser) sshUser.required = transport === "ssh";
  if (sshPassword) {
    sshPassword.disabled = transport !== "ssh" || clearPassword;
    sshPassword.required = transport === "ssh" && sshAuth?.value === "password" && !configured;
  }
  if (sshAuth) {
    sshAuth.disabled = transport !== "ssh";
    sshAuth.setCustomValidity(
      transport === "ssh" && sshAuth.value === "password" && clearPassword
        ? "密码认证不能同时清除已保存密码"
        : "",
    );
  }
  if (transport === "wsl") populateWSLDistros();
  if (rootInput) rootInput.placeholder = transport === "wsl" ? "/home/user/project（WSL 内路径）" : transport === "ssh" ? "/workspace 或远程路径" : "E:\\project 或本机路径";
}

// workspaceAgentAPIStatusText describes the connection AHA selected. It is
// deliberately read-only: the normal Workspace dialog no longer offers a mode or
// address, because choosing either by hand is what made remote workspaces break
// when they left the LAN.
function workspaceAgentAPIStatusText(workspace: Workspace | null): string {
  if (!workspace) return "保存后由 AHA 自动选择连接方式。";
  const probe = (workspace.capabilities?.agent_api || {}) as {via?: string; url?: string; error?: string};
  const migration = workspace.agent_api_migration_note ? `配置迁移：${workspace.agent_api_migration_note}` : "";
  if ((workspace.agent_api_status === "ready" || probe.status === "ready") && (workspace.agent_api_resolved_url || probe.url)) {
    const via = probe.via === "stdio" ? "SSH stdio" : probe.via === "tunnel" ? "SSH 反向隧道" : "直连";
    return `${via}（自动选择）${migration ? ` · ${migration}` : ""}`;
  }
  if (workspace.agent_api_status === "error" || probe.status === "unavailable") {
    const reason = workspace.agent_api_error || probe.error || "自动连接失败";
    return `不可用：${reason}${migration ? ` · ${migration}` : ""}`;
  }
  return `自动选择（尚未检测）${migration ? ` · ${migration}` : ""}`;
}

function backendProtocolLabel(model: Model): string {
  const wire = model.wire_api || (model.backend === "claude" ? "anthropic_messages" : "responses");
  const protocol = wire === "anthropic_messages" ? "messages" : wire === "chat_completions" ? "chat" : wire;
  return `${model.backend}.${protocol}`;
}

function modelSupportsImage(model: Model): boolean {
  return model.capabilities?.supports_image_input !== false;
}

function setMessage(type: "error" | "notice", value: string): void {
  state[type] = value;
  // Feedback banners are re-created by the next render, so announce from the
  // persistent region instead of relying on a newly inserted live node.
  announceStatus(String(value));
  // Render now: an action that only reports a failure (opening a browser
  // login window, a rejected delete) has no follow-up reload, so waiting for
  // the clearing timer would hide the message before it was ever shown.
  if (state.auth?.authenticated && !state.loading) render();
  window.setTimeout(() => {
    if (state[type] === value) {
      state[type] = "";
      render();
    }
  }, 5000);
}

async function runWithFeedback(
  button: HTMLElement | null,
  label: string,
  action: () => Promise<void>,
  onError?: (message: string) => void,
): Promise<void> {
  if (!button) {
    await action();
    return;
  }
  const original = button.innerHTML;
  const wasDisabled = button.disabled;
  button.disabled = true;
  button.innerHTML = `${icon("spinner", true)}<span>${label}</span>`;
  try {
    await action();
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    if (onError) {
      onError(message);
    } else {
      setMessage("error", message);
      render();
    }
  } finally {
    button.disabled = wasDisabled;
    button.innerHTML = original;
  }
}

function viewFromName(value: unknown): View | null {
  if (value === "pet-diary" || value === "approvals" || value === "ideas") return "pet-workbench"; // Legacy bookmarks and saved navigation.
  if (value === "hardware") return "resources";
  if (isSettingsView(value)) return value;
  const views: View[] = ["projects", "channels", "models", "resources", "tasks", "knowledge", "pet-settings", "pet-workbench"];
  return views.includes(value as View) ? value as View : null;
}

// #hardware is the pre-resources bookmark. Rewrite it once at boot so old
// links land on the resources page's hardware tab instead of disappearing.
function applyLocationHash(): boolean {
  const raw = window.location.hash.replace(/^#/, "");
  if (!raw) return false;
  const [name, query = ""] = raw === "pet/records/knowledge" ? ["pet-workbench", "tab=records"] : raw.split("?");
  const view = viewFromName(name);
  if (!view) return false;
  state.view = view;
  if (view === "pet-workbench") {
    const params = new URLSearchParams(query);
    const requested = params.get("tab") || (name === "approvals" || name === "ideas" ? name : "overview");
    if (params.has("tab") || name !== "pet-workbench" || !petWorkbenchPageKeeper.binding) {
      petWorkbenchTab = mapPetWorkbenchTab(requested);
      petRecordsGroup = petRecordGroupFor(params.get("group") || requested);
    }
    if (name === "pet-diary" && !query) window.history.replaceState(null, "", "#pet-workbench");
    else if (name !== "pet-workbench" || (params.has("tab") && petWorkbenchTab === "records")) {
      window.history.replaceState(null, "", petWorkbenchHash(petWorkbenchTab, petRecordsGroup));
    }
  }
  if (view === "resources") {
    const params = new URLSearchParams(query);
    state.resourcesTab = params.get("tab") === "apps" ? "apps" : params.get("tab") === "mail" ? "mail" : params.get("tab") === "browser" ? "browser" : "hardware";
    if (name === "hardware") {
      window.history.replaceState(null, "", "#resources?tab=hardware");
    }
  }
  return true;
}

// applyLocationHash() gives a hash priority over the navigation snapshot at
// boot. Keep the address bar honest when the user leaves a deep-linked view:
// drop the old hash so the next refresh restores the view they are on now.
function syncViewHash(): void {
  const target = staleViewHashTarget(
    window.location.hash,
    window.location.pathname,
    window.location.search,
    state.view,
    name => viewFromName(name) !== null,
  );
  if (target === null) return;
  window.history.replaceState(null, "", target);
}

// Switching the top-level view is shared by the sidebar, the palette and the
// mobile search entry so every path resets the same per-view state.
function switchView(nextView: View): void {
  if (nextView === "tasks" && state.view !== "tasks") invalidateTaskSkills();
  if (state.view === "tasks" && !state.selectedTask && !projectTaskVisit && nextView === "projects") parkedTaskScroll = window.scrollY;
  leaveProjectVisit();
  if (nextView !== "pet-workbench") closePetWorkbenchDialogs();
  cancelTaskOpen();
  // Leaving a task detail stops its live tool panels like closeTaskDetail.
  if (state.selectedTask) stopTaskToolPanels();
  state.view = nextView;
  if (nextView === "models") {
    state.modelSearch = "";
    state.modelProviderFilter = "";
    state.modelPage = 1;
    state.modelSelected.clear();
    state.providerPage = 1;
    state.codexAccountPage = 1;
  }
  if (nextView === "proxy") resourceStates.proxy.loaded = false;
  state.selectedTask = null;
  clearTaskCardFocusReturn();
  state.selectedProject = null;
  state.dialogProjectID = "";
  closeEvents();
  render();
  void refreshOnboarding();
  void ensureViewData(state.view, nextView === "proxy").then(() => {
    // Entering the workbench already rendered its page and started exactly one
    // load; a second full render here used to rebind and abort that request.
    if (state.view === "pet-workbench" && petWorkbenchPageKeeper.binding) return;
    render();
  });
}

const recentTaskProjectKey = "aha2.recentTaskProject";

function defaultTaskProject(projects: Project[]): string {
  const filtered = state.taskProjectFilters.size === 1 && projects.find(item => state.taskProjectFilters.has(item.id));
  if (filtered) return filtered.id;
  let recent: string | null | undefined;
  try {
    recent = safeLocalStorage()?.getItem(recentTaskProjectKey);
  } catch {
    // The first available project is the fallback when storage is unavailable.
  }
  return projects.find(item => item.id === recent)?.id || projects[0]?.id || "";
}

function canCreateInProject(project: Project): boolean {
  return !project.channel_retired && !isSystemProject(project);
}

function taskCreationProjects(projects: Project[]): Project[] {
  return projects.filter(canCreateInProject);
}

type KnowledgeTriageDraft = import("./knowledge_vault.js").KnowledgeTriageDraft;

async function showTaskCreateDialog(draft?: KnowledgeTriageDraft, workspace?: Workspace): Promise<boolean> {
  await loadTaskSkills();
  const projectList = listPages.projects.hasMore
    ? (await api.projects().catch(() => ({projects: state.projects}))).projects
    : state.projects;
  const dialog = document.querySelector<HTMLDialogElement>("#task-dialog");
  if (dialog?.open) return true;
  const select = dialog?.querySelector<HTMLSelectElement>("#task-project");
  if (!dialog || !select || state.view !== "tasks" || state.selectedTask) return false;
  const projects = taskCreationProjects(projectList);
  if (draft?.projectID && !projects.some(project => project.id === draft.projectID)) return false;
  select.replaceChildren(...projects.map(item => new Option(item.name, item.id)));
  if (workspace && !projects.some(item => item.id === workspace.project_id)) return false;
  select.value = workspace?.project_id || draft?.projectID || defaultTaskProject(projects);
  taskSkillsDirty = false;
  syncTaskWorkspaces(false, workspace?.id);
  dialog.showModal();
  const handoff = dialog.querySelector<HTMLElement>("#task-channel-handoff");
  if (handoff) void taskChannelHandoffPage.load().then(module => module?.mountTaskChannelHandoff(handoff)).catch(() => undefined);
  if (draft) {
    const title = dialog.querySelector<HTMLInputElement>('[name="title"]')!;
    title.value = draft.title;
    dialog.querySelector<HTMLTextAreaElement>('[name="request"]')!.value = draft.request;
    title.focus();
    title.setSelectionRange(title.value.length, title.value.length);
  }
  return true;
}

/* Global command palette -------------------------------------------------- */

function commandPaletteAllItems(): CommandItem[] {
  const page = (id: string, label: string, detailKey: string, keywords: string[], run?: () => void) =>
    createCommandItem("page", id, label, t(`palette.page.${detailKey}Detail`), keywords, id, run);
  const action = (id: string, label: string, detail: string, keywords: string[], target: string, run: () => unknown, focusAfter?: () => boolean | void) =>
    createCommandItem("action", id, label, detail, keywords, target, run, focusAfter);
  const projectByID = (id: string) => state.projects.find(item => item.id === id);
  const openPendingApprovals = () => openPetWorkbenchFor("handle-pending");
  const modelsLabel = t("nav.models");
  return [
    ...state.tasks.map(task => {
      const project = projectByID(task.project_id);
      const workspace = state.workspaces.find(item => item.id === task.workspace_id);
      const status = statusLabel(task.status);
      const code = task.code || "";
      return createCommandItem(
        "task",
        task.id,
        task.title,
        [code, project?.name, workspace?.name, status].filter(Boolean).join(" · "),
        [code, code.replace(/^task-/, ""), task.status, status, project?.name || "", workspace?.name || "", task.current_goal || ""],
      );
    }),
    ...state.projects.map(project =>
      createCommandItem("project", project.id, project.name, t("palette.projectDetail"), [project.name, "project", "项目"]),
    ),
    ...state.workspaces.map(workspace => {
      const project = projectByID(workspace.project_id);
      return createCommandItem(
        "workspace",
        workspace.id,
        workspace.name,
        ["Workspace", project?.name, workspace.root_path].filter(Boolean).join(" · "),
        [workspace.name, workspace.root_path, project?.name || "", "workspace"],
        workspace.project_id,
      );
    }),
    page("models", modelsLabel, "models", ["model", "models", "open models", "模型", "打开模型页"]),
    // The workbench page entry is "Approvals (Pet workbench)": pending
    // approvals are on the overview.
    page("pet-workbench", t("palette.petApprovalsPage"), "approvals", ["approval", "approvals", "open approvals", "审批", "打开审批", "pet", "宠物"], openPendingApprovals),
    page("pet-approval-history", t("palette.petApprovalHistory"), "approvalHistory", ["approval", "approvals", "history", "审批", "记录", "历史"], () => openPetWorkbenchFor("approval-history")),
    page("knowledge", t("nav.knowledge"), "knowledge", ["knowledge", "doc", "知识", "文档"]),
    page("channels", t("nav.channels"), "channels", ["channel", "channels", "bot", "渠道"]),
    page("mcp", "MCP", "mcp", ["mcp", "tool", "工具"]),
    page("advanced", t("nav.advancedSettings"), "advanced", ["settings", "advanced", "设置", "高级"]),
    ...settingsSections.filter(([id]) => !["advanced", "mcp", "data"].includes(id)).map(([id, key]) =>
      page(id, t(key), "advanced", [id, t("advanced.title"), ...(id === "other" ? ["password", "network", "密码", "安全", "Origin"] : [])])),
    page("data", t("advanced.data.title"), "data", ["data", "storage", "数据", "清理"]),
    action("new-task", t("palette.newTask"), t("palette.newTaskDetail"), ["new", "create", "task", "新建", "任务"], "new-task", openTaskCreateDialog),
    action("open-onboarding", t("onboarding.open"), t("onboarding.openDetail"), ["onboarding", "setup", "guide", "getting started", "首装", "引导"], "onboarding", openOnboardingChecklist, () => { onboarding?.focus(); return true; }),
    action("open-pet-workbench", t("palette.openPetWorkbench"), `${t("petWorkbench.title")} · ${petWorkbenchShortcutText()}`, ["pet", "workbench", "宠物", "工作台", "alt+p"], "pet-workbench", () => openPetWorkbenchFor("overview")),
  ];
}

function openCommandPaletteProject(projectID: string): void {
  cancelTaskOpen();
  if (state.view === "tasks" && !state.selectedTask && !projectTaskVisit) parkedTaskScroll = window.scrollY;
  leaveProjectVisit();
  const project = state.projects.find(item => item.id === projectID) || null;
  state.view = "projects";
  state.selectedProject = project;
  state.dialogProjectID = projectID;
  state.selectedTask = null;
  clearTaskCardFocusReturn();
  closeEvents();
  render();
  if (!project) void ensureViewData("projects").then(() => render());
}

async function openTaskCreateDialog(draft?: KnowledgeTriageDraft, workspace?: Workspace): Promise<boolean> {
  cancelTaskOpen();
  state.view = "tasks";
  state.selectedTask = null;
  clearTaskCardFocusReturn();
  state.selectedProject = null;
  state.dialogProjectID = "";
  closeEvents();
  render();
  await ensureViewData("tasks");
  render();
  return showTaskCreateDialog(draft, workspace);
}

async function openKnowledgeTriageDraft(draft: KnowledgeTriageDraft): Promise<boolean> {
  if (draft.projectID) return openTaskCreateDialog(draft);
  const taskID = assistantTaskID();
  if (!taskID) return false;
  await openTask(taskID);
  if (state.selectedTask?.task.id !== taskID) return false;
  const existing = state.taskDraft;
  if (!existing.includes(draft.request)) setTaskComposerText([existing, draft.request].filter(Boolean).join("\n\n"));
  return true;
}

// petWorkbenchFocusTarget is the element an entry asked focus to land on:
// the overview's "for you" list or the records tab's approval history
// heading. The workbench sets it while painting; the palette (which restores
// focus after navigating) and the shortcut call focusPetWorkbenchTarget last.
let petWorkbenchFocusTarget: HTMLElement | null = null;

function focusPetWorkbenchTarget(): boolean {
  const target = petWorkbenchFocusTarget;
  petWorkbenchFocusTarget = null;
  if (!target?.isConnected) return false;
  target.focus({preventScroll: true});
  return true;
}

// openPetWorkbenchFor routes every pet workbench entry by intent:
// "handle-pending" opens the overview and moves focus to its "for you" list;
// "approval-history" opens the records tab on the approval history group.
function openPetWorkbenchFor(intent: PetWorkbenchIntent | "overview"): void {
  petWorkbenchTab = intent === "overview" ? "overview" : petWorkbenchIntentTab(intent);
  if (intent === "handle-pending") petWorkbenchFocusNeeds = true;
  if (state.view === "pet-workbench" && petWorkbenchPageKeeper.binding?.show) {
    petWorkbenchPageKeeper.binding.show(petWorkbenchTab);
    return;
  }
  switchView("pet-workbench");
}

function navigateCommandPaletteItem(item: CommandItem): void | Promise<void> {
  if (item.kind === "task") {
    leaveProjectVisit();
    return openTask(item.target);
  }
  if (item.kind === "project" || item.kind === "workspace") openCommandPaletteProject(item.target);
  else if (item.kind === "page") {
    const view = viewFromName(item.target);
    if (view) switchView(view);
  }
}

const commandPalette = createCommandPaletteController({
  canOpen: () => Boolean(state.auth?.authenticated) && !document.querySelector(".project-task-drawer[open]"),
  items: commandPaletteAllItems,
  select: navigateCommandPaletteItem,
  afterFocus: focusPetWorkbenchTarget,
  onError: error => {
    setMessage("error", error instanceof Error ? error.message : String(error));
    render();
  },
  t,
  icon,
  escape: escapeHTML,
});

async function openOnboardingChecklist(fromBar = false): Promise<void> {
  const guide = await loadOnboarding();
  if (!state.auth?.authenticated) return;
  guide.open(fromBar);
  guide.focus();
}

commandPalette.attach();

// Alt+P opens the pet workbench's overview from anywhere, including a text
// field (like Ctrl+K). It waits while a dialog or the command palette is
// open and while an IME is composing.
document.addEventListener("keydown", event => {
  if (event.defaultPrevented || !isPetWorkbenchShortcut(event)) return;
  if (!state.auth?.authenticated || document.querySelector("dialog[open]")) return;
  event.preventDefault();
  openPetWorkbenchFor("overview");
});

// Escape dismisses the Task detail like its back control. A dialog, the command
// palette, an open Task tool panel and text controls keep their own Escape
// behavior, so only an otherwise plain detail layer is closed here.
document.addEventListener("keydown", event => {
  if (event.defaultPrevented || event.isComposing || event.keyCode === 229 || event.key !== "Escape") return;
  // The narrow-window band is an overlay above the detail; Escape closes that
  // layer first instead of leaving the whole Task.
  if (state.taskBandNarrowOpen) {
    event.preventDefault();
    closeTaskBandOverlay();
    return;
  }
  if (!state.selectedTask || document.querySelector("dialog[open]")) return;
  const popover = document.querySelector<HTMLDetailsElement>(".conversation-filter-popover[open]");
  if (popover) {
    const focusInside = popover.contains(document.activeElement);
    popover.open = false;
    if (focusInside) popover.querySelector("summary")?.focus();
  }
  const slashOpen = document.querySelector("#slash-command-menu:not([hidden])");
  if (slashOpen) dismissTaskSlashCommands();
  if (popover || slashOpen) {
    event.preventDefault();
    return;
  }
  if (state.taskTool) return;
  if (event.target instanceof Element && event.target.closest("input, textarea, select, [contenteditable='true']")) return;
  event.preventDefault();
  closeTaskDetail();
});

async function bootstrap(): Promise<void> {
  const savedNavigation = loadNavigationSnapshot();
  const hashRouted = applyLocationHash();
  initialHashRoute = hashRouted;
  if (!hashRouted) {
    const savedView = viewFromName(savedNavigation.view);
    if (savedView) state.view = savedView;
  }
  try {
    // generalSettings is a plain GET that does not depend on the auth response,
    // so start both requests together and only await settings once the session
    // says the owner is signed in. The catch keeps a 401 for anonymous screens
    // from surfacing as an unhandled rejection.
    const authRequest = api.authStatus();
    const generalRequest = api.generalSettings().catch(() => null);
    state.auth = await authRequest;
    api.setCSRF(state.auth.csrf_token);
    if (state.auth.authenticated) {
      const general = await generalRequest;
      if (general?.general) {
        state.generalSettings = general.general;
        applyLocale(general.general.language);
      }
      if (isWorkspaceViewer) return;
      // Owner is signed in: one non-forced check drives the settings badge even
      // when the update panel has never been opened.
      startUpdateBadge();
      state.loading = false;
      state.hydrating = true;
      render();
      await loadCoreData();
      state.hydrating = false;
      render();
      await restoreNavigationState(savedNavigation);
      navigationRestoring = false;
      persistNavigationState();
      openGlobalEvents();
      await ensureViewData(state.view);
      // View-specific hydration can render again after restoreNavigationState.
      // Make the final startup render authoritative for a restored conversation.
      if (state.selectedTask) requestConversationBottom();
      prefetchSecondaryData();
    }
  } catch (error) {
    state.error = error instanceof Error ? error.message : String(error);
  } finally {
    navigationRestoring = false;
    state.loading = false;
    if (state.selectedTask) requestConversationBottom();
    render();
    if (state.auth?.authenticated && !perfMetrics.firstScreenMs) {
      perfMetrics.firstScreenMs = Math.round(performance.now() - bootStartedAt);
      if (perfEnabled) console.info(`[aha-perf] first screen ${perfMetrics.firstScreenMs}ms`);
    }
  }
}

async function loadAll(): Promise<void> {
  await Promise.all([loadCoreData(true), ensureViewData(state.view, true)]);
}

// Account lists (and the model catalogs they carry) every runtime picker reads.
const ACCOUNT_RESOURCES: ResourceKey[] = ["models", "accounts", "claude-accounts", "agy-accounts"];

// The one Claude account list read: the view load and the Claude panel's
// refresh share it, so neither writes a response invalidated meanwhile.
async function loadClaudeAccountList(current: () => boolean): Promise<void> {
  const accounts = (await api.claudeAccounts(true)).accounts || [];
  if (current()) state.claudeAccounts = accounts;
}

// An account was refreshed, added, switched or removed. loadAll only reloads
// the current view, and the owner may have left the Models page while the
// refresh ran, so every account list is marked stale for the next view that
// reads it (Create Task, Agent config), and pet settings reloads its own
// catalog.
async function accountsChanged(): Promise<void> {
  // Invalidate before reloading: the owner may switch views while loadAll
  // runs, and whichever view reads an account list next must fetch it again.
  for (const key of ACCOUNT_RESOURCES) loadResource.invalidate(key);
  await loadAll();
  window.dispatchEvent(new CustomEvent("aha:accounts-changed"));
}

function forgetProject(projectID: string): void {
  if (state.selectedProject?.id === projectID) state.selectedProject = null;
  state.projects = state.projects.filter(item => item.id !== projectID);
  state.workspaces = state.workspaces.filter(item => item.project_id !== projectID);
  state.tasks = state.tasks.filter(item => item.project_id !== projectID);
}

async function purgeArchivedChannelProject(project: Project): Promise<boolean> {
  if (!project.channel_instance_id) throw new Error("归档 Project 缺少渠道实例关联，无法安全永久删除。");
  const revision = state.channelInstances.find(item => item.id === project.channel_instance_id)?.revision || 0;
  const result = await purgeRetiredChannelInstance(project.channel_instance_id, revision);
  if (result === "name_mismatch") {
    setMessage("error", "输入的实例名不匹配，未执行永久删除。");
    return false;
  }
  if (result !== "purged") return false;
  forgetProject(project.id);
  state.channelInstances = state.channelInstances.filter(item => item.id !== project.channel_instance_id);
  setMessage("notice", "渠道归档及其本地宿主资源已永久删除");
  return true;
}

async function loadCoreData(force = false): Promise<void> {
  if (state.hydrating || force) void refreshOnboarding();
  await Promise.all([
    loadResource("projects", force, async () => {
      const result = await api.projects({limit: projectRefreshLimit()});
      state.projects = result.projects || [];
      projectActiveTaskCount = result.active_task_count;
      listPages.projects = {cursor: result.next_cursor || "", hasMore: Boolean(result.has_more), loadingMore: false};
    }),
    loadResource("workspaces", force, async () => { state.workspaces = (await api.workspaces()).workspaces || []; }),
    loadResource("tasks", force, async current => {
      const result = await api.tasks("", {limit: taskRefreshLimit(), order: taskListOrder});
      if (!current()) return;
      state.tasks = result.tasks || [];
      state.taskFacetCounts = result.counts || null;
      taskLoadMoreNoMatch = false;
      listPages.tasks = {cursor: result.next_cursor || "", hasMore: Boolean(result.has_more), loadingMore: false};
    }),
  ]);
  void loadResource("system", force, async () => {
    const system = await api.system();
    if (system?.system) state.system = system.system;
  });
}

// The vault route owns its library request. Only Projects needs this
// independent count, and a slow response must not hold up navigation.
let knowledgeVaultProbe: Promise<void> | null = null;
function refreshProjectKnowledgeCount(): void {
  if (knowledgeVaultProbe) return;
  const request = api.knowledgeVaultLibraries().then(result => {
    if (knowledgeVaultProbe !== request) return;
    projectKnowledgeCount = result?.index_ready && !result.warning
      ? (result.libraries || []).reduce((total, library) =>
        total + (library.kind === "global" || library.kind === "project" ? library.count : 0), 0)
      : undefined;
  }).catch(() => {
    if (knowledgeVaultProbe === request) projectKnowledgeCount = undefined;
  }).finally(() => {
    if (knowledgeVaultProbe !== request) return;
    knowledgeVaultProbe = null;
    if (state.view === "projects" && state.auth?.authenticated) render();
  });
  knowledgeVaultProbe = request;
}

function clearTaskSkills(): void {
  state.skills = [];
  state.vaultSkills = [];
  state.vaultSkillsBound = [];
  state.vaultSkillsOn = state.vaultSkillsRead = state.vaultSkillsIndex = false;
}

function invalidateTaskSkills(): void {
  taskSkillsGeneration++;
  loadResource.invalidate("skills");
  clearTaskSkills();
}

function resetVaultData(): void {
  knowledgeVaultProbe = null;
  projectKnowledgeCount = undefined;
  invalidateTaskSkills();
  knowledgeVaultPage.loaded()?.resetKnowledgeVaultPage();
}

function loadTaskSkills(force = false): Promise<void> {
  return loadResource("skills", force, async current => {
    // Join a forced refresh even if an earlier read succeeded. A failed
    // refresh must leave the next open free to retry.
    resourceStates.skills.loaded = false;
    // Only an unavailable chunk needs the full /skills fallback. Never
    // replace a disabled catalog or a failed runtime check with that list.
    const module = await import("./task_vault_skills.js").catch(() => null);
    if (!current()) return;
    try {
      if (!module) {
        const fallback = await api.skills();
        if (!current()) return;
        clearTaskSkills();
        vaultTaskSkillsModule = null;
        state.skills = fallback.skills || [];
        return;
      }
      const vault = await module.loadVaultTaskSkills();
      if (!current()) return;
      vaultTaskSkillsModule = module;
      state.vaultSkills = vault.skills;
      state.vaultSkillsOn = vault.available;
      state.vaultSkillsRead = vault.runtimeRead;
      state.vaultSkillsIndex = vault.indexReady;
      state.vaultSkillsBound = vault.boundProjects;
    } catch (error) {
      if (!current()) return;
      clearTaskSkills();
      throw error;
    }
  });
}

async function loadNextPage(kind: "projects" | "tasks" | "knowledge"): Promise<void> {
  if (kind === "tasks" && scopedTasks()) return refreshTaskSearch(true);
  const page = listPages[kind];
  if (!page.hasMore || !page.cursor || page.loadingMore) return;
  page.loadingMore = true;
  render();
  try {
    if (kind === "projects") {
      const result = await api.projects({limit: initialListPageSize, cursor: page.cursor});
      state.projects = mergeByID(state.projects, result.projects || []);
      page.cursor = result.next_cursor || "";
      page.hasMore = Boolean(result.has_more);
    } else if (kind === "tasks") {
      const result = await api.tasks("", {limit: initialListPageSize, cursor: page.cursor, order: taskListOrder}).catch(error => {
        if ((error as {code?: string})?.code !== "invalid_cursor") throw error;
        // The cursor no longer matches the list order, so continuing it would
        // skip or repeat Tasks. Start the list over from the first page.
        page.cursor = "";
        page.hasMore = false;
        return null;
      });
      if (!result) {
        await loadCoreData(true);
        return;
      }
      const matchedBefore = filteredTasks().length;
      state.tasks = mergeByID(state.tasks, result.tasks || []);
      if (result.counts) state.taskFacetCounts = result.counts;
      taskLoadMoreNoMatch = filteredTasks().length === matchedBefore;
      page.cursor = result.next_cursor || "";
      page.hasMore = Boolean(result.has_more);
    } else {
      const result = await api.knowledge("", "", "", {limit: initialListPageSize, cursor: page.cursor, summary: true});
      state.knowledge = mergeByID(state.knowledge, result.knowledge || []);
      state.knowledgeProposals = result.proposals || state.knowledgeProposals;
      page.cursor = result.next_cursor || "";
      page.hasMore = Boolean(result.has_more);
    }
  } finally {
    page.loadingMore = false;
    render();
  }
}

function loadMoreHTML(kind: "projects" | "tasks" | "knowledge"): string {
  const page = kind === "tasks" && scopedTasks() ? taskSearchPage : listPages[kind];
  if (!page.hasMore) return "";
  const busy = page.loadingMore && !(page === taskSearchPage && taskSearchSilent);
  return `<div class="list-load-more"><button type="button" data-load-more="${kind}" ${busy ? "disabled" : ""}>${busy ? `${icon("spinner", true)}加载中…` : "加载更多"}</button></div>`;
}

function runtimeCatalogRequests(view: View, force = false): Promise<void>[] {
  const jobs: Promise<void>[] = [];
  if (["models", "tasks", "channels"].includes(view)) {
    jobs.push(loadResource("providers", force, async () => {
      state.providers = (await api.providers()).providers || [];
      if (state.modelProviderFilter && !state.providers.some(provider => provider.id === state.modelProviderFilter)) {
        state.modelProviderFilter = "";
        state.modelPage = 1;
      }
    }));
    jobs.push(loadResource("models", force, async current => {
      if (force) forgetAllModelHealth();
      const models = (await api.models()).models || [];
      if (!current()) return;
      state.models = models;
      // Drop health results and selections for models that no longer exist so a
      // stale badge or batch action cannot outlive its model record.
      const ids = new Set(state.models.map(item => item.id));
      for (const id of Object.keys(state.modelHealth)) {
        if (!ids.has(id)) forgetModelHealth(id);
      }
      pruneModelSelection(state.modelSelected, state.models);
    }));
    jobs.push(loadResource("accounts", force, async current => {
      const accounts = (await api.codexAccounts()).accounts || [];
      if (current()) state.codexAccounts = accounts;
    }));
  }
  if (view === "models" || view === "tasks") jobs.push(loadResource("claude-accounts", force, loadClaudeAccountList));
  if (view === "models" || view === "tasks" || view === "channels") jobs.push(loadResource("agy-accounts", force, async current => {
    const result = await loadAgyAccounts(current);
    if (!current()) return;
    state.agyAccounts = result.accounts;
    state.agyLocalLogin = result.local_login ?? null;
  }));
  return jobs;
}

async function ensureViewData(view: View, force = false, prefetch = false): Promise<void> {
  const jobs: Promise<void>[] = [];
  if (["projects", "tasks", "channels", "knowledge"].includes(view)) jobs.push(loadCoreData(force));
  jobs.push(...runtimeCatalogRequests(view, force));
  if (view === "models") jobs.push(loadResource("env", force, async () => { state.envGroups = (await api.envGroups()).env_groups || []; }));
  if (view === "resources") {
    jobs.push(loadResource("hardware", force, async () => {
      state.hardwareResources = (await api.hardwareResources()).resources || [];
    }));
    jobs.push(loadResource("browser", force, fetchBrowserResources));
    jobs.push(loadResource("mail-accounts", force, async () => {
      state.mailAccounts = (await api.mailAccounts()).accounts || [];
    }));
    jobs.push(loadResource("mail-templates", force, async () => {
      state.mailTemplates = (await api.mailTemplates()).templates || [];
    }));
    jobs.push(loadResource("mail-messages", force, async () => {
      state.mailMessages = (await api.mailMessages({status: state.mailFilterStatus, account_id: state.mailFilterAccount, limit: 100})).messages || [];
    }));
  }
  if (view === "tasks") {
    const skills = loadTaskSkills(force);
    if (force) jobs.push(skills);
  }
  if (view === "tasks" || view === "mcp") jobs.push(loadMCPServers(force));
  if (view === "channels") {
    jobs.push(loadResource("channels", force, async () => {
      const [providers, instances] = await Promise.all([api.channelProviders(), api.channelInstances()]);
      state.channelProviders = providers.providers || [];
      state.channelInstances = instances.instances || [];
    }));
  }
  if (view === "projects" && !prefetch) refreshProjectKnowledgeCount();
  if (view === "tasks" && scopedTasks()) jobs.push(refreshTaskSearch());
  if (view === "proxy") jobs.push(loadResource("proxy", force, async () => {
    const result = await api.proxySettings();
    if (result.proxy) state.proxySettings = result.proxy;
    if (result.managed) state.managedProxy = result.managed;
  }));
  if (resourcesForView(view).includes("advanced")) jobs.push(loadResource("advanced", force, async () => {
    const [security, agentAPI, backend, network] = await Promise.all([api.securitySettings(), api.agentAPISettings(), api.backendSettings(), api.networkSettings()]);
    if (security.security) state.securitySettings = security.security;
    if (agentAPI.agent_api) state.agentAPISettings = agentAPI.agent_api;
    if (backend.backend) state.backendSettings = backend.backend;
    if (network.network) state.networkSettings = network.network;
  }));
  if (view === "vault") jobs.push(refreshKnowledgeVaultSettings());
  // The overview only needs a status snapshot. Leave conflicts and proxy
  // profiles to their own pages.
  if (view === "advanced" && !prefetch && !resourceStates.sync.loading) {
    const previous = state.syncState;
    void api.syncStatus().then(status => {
      if (state.view !== "advanced" || !status.state || state.syncState !== previous || resourceStates.sync.loading) return;
      state.syncState = status.state;
      state.syncPending = status.pending || 0;
      state.syncNextRunAt = status.next_run_at || "";
      state.syncRun = status.run || state.syncRun;
      render();
    }).catch(() => { /* Keep the last known badge on failure. */ });
  }
  if (view === "data") jobs.push(loadDataInventory(force), loadDatabaseStats(force));
  if (view === "sync") jobs.push(loadResource("sync", force, async () => {
    const [settings, status, conflicts] = await Promise.all([api.syncSettings(), api.syncStatus(), api.syncConflicts()]);
    state.syncSettings = settings.sync;
    state.syncSettingsReady = true;
    state.syncState = status.state;
    state.syncPending = status.pending || 0;
    state.syncRun = status.run || state.syncRun;
    state.syncConflicts = conflicts.conflicts || [];
    state.syncNextRunAt = status.next_run_at || "";
    if (state.view === "sync") render();
  }));
  if (view === "prompts") jobs.push(loadResource("prompts", force, loadPromptCatalog));
  await Promise.all(jobs);
}

function mailResourcesData(): MailResourcesData {
  const keys: ResourceKey[] = ["mail-accounts", "mail-templates", "mail-messages"];
  const error = state.mailResourcesError || keys.map(key => resourceStates[key].error).find(Boolean) || "";
  const loading = state.mailResourcesLoading || keys.some(key => resourceStates[key].loading)
    || (keys.every(key => !resourceStates[key].loaded) && !error);
  return {
    subTab: state.mailSubTab,
    accounts: state.mailAccounts,
    templates: state.mailTemplates,
    messages: state.mailMessages,
    projects: state.projects,
    filterStatus: state.mailFilterStatus,
    filterAccount: state.mailFilterAccount,
    showArchived: state.mailShowArchived,
    loading,
    error,
  };
}

function browserResourcesData(): BrowserResourcesData {
  const resource = resourceStates.browser;
  return {
    profiles: state.browserProfiles,
    host: state.browserHost,
    loading: state.browserResourcesLoading || ((resource.loading || !resource.loaded) && !state.browserResourcesError),
    error: state.browserResourcesError || resource.error || "",
  };
}

async function reloadMailResources(options: {status?: string; account?: string} = {}): Promise<void> {
  if (options.status !== undefined) state.mailFilterStatus = options.status;
  if (options.account !== undefined) state.mailFilterAccount = options.account;
  state.mailResourcesLoading = true;
  state.mailResourcesError = "";
  render();
  try {
    await Promise.all([
      loadResource("mail-accounts", true, async () => {
        state.mailAccounts = (await api.mailAccounts()).accounts || [];
      }),
      loadResource("mail-templates", true, async () => {
        state.mailTemplates = (await api.mailTemplates()).templates || [];
      }),
      loadResource("mail-messages", true, async () => {
        state.mailMessages = (await api.mailMessages({status: state.mailFilterStatus, account_id: state.mailFilterAccount, limit: 100})).messages || [];
      }),
    ]);
  } catch (error) {
    state.mailResourcesError = error instanceof Error ? error.message : String(error);
  } finally {
    state.mailResourcesLoading = false;
    render();
  }
}

async function reloadHardwareResources(): Promise<void> {
  await loadResource("hardware", true, async () => {
    state.hardwareResources = (await api.hardwareResources()).resources || [];
  });
}

// The browser tab must fail closed with an owner-facing message. A timed-out
// read (the API client bounds these requests) is not a host diagnostic and
// should tell the owner to retry instead of echoing "signal timed out".
function browserLoadError(error: unknown): string {
  if (error instanceof Error && (error.name === "TimeoutError" || error.name === "AbortError")) {
    return "浏览器资源加载超时，请刷新重试";
  }
  return error instanceof Error ? error.message : String(error);
}

async function fetchBrowserResources(): Promise<void> {
  state.browserResourcesLoading = true;
  state.browserResourcesError = "";
  try {
    const [profiles, host] = await Promise.all([
      api.browserProfiles().catch(error => {
        state.browserResourcesError = browserLoadError(error);
        return {profiles: [] as BrowserProfile[]};
      }),
      api.browserHost().then(result => result.host).catch(error => ({
        available: false, host_id: "", edge_available: false,
        code: "browser_host_unavailable",
        error: browserLoadError(error),
      }) as BrowserHostView),
    ]);
    state.browserProfiles = profiles.profiles || [];
    state.browserHost = host;
  } finally {
    state.browserResourcesLoading = false;
  }
}

async function reloadBrowserResources(): Promise<void> {
  await loadResource("browser", true, fetchBrowserResources);
}

function loadDataInventory(force = false): Promise<void> {
  return loadResource("data", force, async () => {
    state.dataInventoryLoading = true;
    state.dataInventoryError = "";
    try {
      // A cleanup response already contains a newer inventory.
      const previous = state.dataInventory;
      const result = await api.dataInventory();
      if (state.dataInventory === previous) state.dataInventory = result.inventory;
    } catch (error) {
      state.dataInventoryError = error instanceof Error ? error.message : String(error);
      // Rethrow so the loader does not mark a failed inventory as loaded; an
      // idle prefetch may retry it later.
      throw error;
    } finally {
      state.dataInventoryLoading = false;
    }
  });
}

// Database statistics load separately from the file inventory so a slow or
// failing database read never hides the directory sizes.
let databaseStatsRequest: Promise<void> | null = null;
function loadDatabaseStats(force = false): Promise<void> {
  const view = state.dataRetention;
  if (!force && view.database) return Promise.resolve();
  if (databaseStatsRequest) return databaseStatsRequest;
  view.loading = true;
  view.error = "";
  databaseStatsRequest = api.databaseStats(force).then(result => {
    view.database = result.database;
  }).catch((error: unknown) => {
    view.error = error instanceof Error ? error.message : String(error);
  }).finally(() => {
    view.loading = false;
    databaseStatsRequest = null;
    if (state.view === "data" && state.auth?.authenticated) render();
  });
  return databaseStatsRequest;
}

function cancelSecondaryPrefetch(): void {
  if (secondaryPrefetchHandle !== null) {
    const cancelIdle = (window as unknown as {cancelIdleCallback?: (handle: number) => void}).cancelIdleCallback;
    if (cancelIdle) cancelIdle(secondaryPrefetchHandle);
    secondaryPrefetchHandle = null;
  }
  if (secondaryPrefetchTimer) {
    window.clearTimeout(secondaryPrefetchTimer);
    secondaryPrefetchTimer = 0;
  }
}

// Warm only the current view once the page is idle. The previous version chained
// models -> channels -> knowledge 250 ms after paint, which fired ~10 requests
// into the exact window where a user opens a Task. Here a skip is final: once the
// user has interacted or opened a Task there is no background warm-up at all, and
// loaded resources are deduplicated by loadResource().
function prefetchSecondaryData(): void {
  cancelSecondaryPrefetch();
  if (secondaryPrefetchDone || userInteracted) return;
  const run = (): void => {
    secondaryPrefetchHandle = null;
    secondaryPrefetchTimer = 0;
    if (secondaryPrefetchDone) return;
    if (!state.auth?.authenticated || userInteracted || state.selectedTask || openingTaskID) {
      secondaryPrefetchDone = true;
      return;
    }
    // A hidden tab stays idle-worthy for later; the visibility handler retries.
    if (document.hidden) return;
    secondaryPrefetchDone = true;
    perfMetrics.prefetchRuns++;
    void petDeskPage.load();
    // ensureViewData issues all of its loader calls synchronously, so the count
    // window only needs to cover the call itself; counting in its finally would
    // also attribute unrelated loads that start while it is in flight.
    prefetchRequestTracking++;
    try {
      void ensureViewData(state.view, false, true);
    } finally {
      prefetchRequestTracking = Math.max(0, prefetchRequestTracking - 1);
    }
  };
  const requestIdle = (window as unknown as {requestIdleCallback?: (callback: () => void, options?: {timeout: number}) => number}).requestIdleCallback;
  if (requestIdle) {
    secondaryPrefetchHandle = requestIdle(run, {timeout: 2500});
  } else {
    // Short fallback for browsers/WebViews without requestIdleCallback.
    secondaryPrefetchTimer = window.setTimeout(run, 1200);
  }
}

function noteUserInteraction(): void {
  if (userInteracted) return;
  userInteracted = true;
  cancelSecondaryPrefetch();
}
window.addEventListener("pointerdown", noteUserInteraction, {capture: true, passive: true});
window.addEventListener("keydown", noteUserInteraction, {capture: true});
function persistNavigationState(): void {
  if (navigationRestoring) return;
  if (projectTaskVisit) return;
  saveNavigationSnapshot({
    view: state.view, projectID: state.selectedProject?.id, taskID: state.selectedTask?.task.id,
    project: state.selectedProject || undefined, task: state.selectedTask?.task,
    agentID: state.selectedTaskAgent,
  });
}
async function restoreNavigationState(saved = loadNavigationSnapshot()): Promise<void> {
  const savedView = viewFromName(saved.view);
  if (!initialHashRoute && savedView) state.view = savedView;
  if (initialHashRoute) return;
  const savedProject = state.projects.find(project => project.id === saved.projectID) || saved.project;
  state.selectedProject = savedProject || null;
  if (savedProject && !state.projects.some(project => project.id === savedProject.id)) {
    state.projects.push(savedProject);
  }
  const savedTask = state.tasks.find(task => task.id === saved.taskID) || saved.task;
  if (!saved.taskID || !savedTask) return;
  if (!state.tasks.some(task => task.id === savedTask.id)) state.tasks.push(savedTask);
  state.view = "tasks"; state.selectedProject = null;
  await openTask(saved.taskID);
  if (saved.agentID && saved.agentID !== "main" && state.selectedTask?.agents.some(agent => agent.agent_id === saved.agentID)) {
    await selectTaskAgent(saved.agentID);
  }
}
function syncVisualViewportHeight(): void {
  const viewport = window.visualViewport;
  const height = Math.round(layoutPixels(viewport?.height || window.innerHeight));
  const offsetTop = Math.round(layoutPixels(viewport?.offsetTop || 0));
  const layoutHeight = Math.round(layoutViewportHeight() || height);
  const bottomInset = Math.max(0, layoutHeight - offsetTop - height);
  document.documentElement.style.setProperty("--visual-viewport-height", `${height}px`);
  document.documentElement.style.setProperty("--visual-viewport-offset-top", `${offsetTop}px`);
  document.documentElement.style.setProperty("--visual-viewport-bottom-inset", `${bottomInset}px`);
}

function authErrorMessage(error: unknown, fallback: string): string {
  const typed = error as Error & {code?: string};
  if (typed.code === "recovery_failed") return t("login.recoveryFailed");
  if (typed.code === "invalid_current_password") return t("login.invalidCurrentPassword");
  if (typed.code === "invalid_new_password") return t("login.invalidNewPassword");
  if (typed.code === "auth_rate_limited") return t("login.rateLimited");
  return error instanceof Error ? error.message : fallback;
}

function persistTaskToolLayout(): void {
  try {
    localStorage.setItem(taskToolLayoutKey, JSON.stringify({width: state.taskToolWidth, pinnedTool: state.taskToolPinned}));
  } catch {
    // Layout persistence is best-effort in restricted WebViews.
  }
}

function persistSidebarLayout(): void {
  try {
    localStorage.setItem(sidebarLayoutKey, JSON.stringify({
      width: state.sidebarWidth,
      memoCollapsed: state.sidebarMemoCollapsed,
      memoColor: state.sidebarMemoColor,
    }));
  } catch {
    // Layout persistence is best-effort in restricted WebViews.
  }
}

function persistSidebarMemo(): void {
  if (sidebarMemoSaveTimer) {
    window.clearTimeout(sidebarMemoSaveTimer);
    sidebarMemoSaveTimer = 0;
  }
  try {
    localStorage.setItem(sidebarMemoKey, JSON.stringify(state.sidebarMemoItems));
  } catch {
    // Memo persistence is best-effort in restricted WebViews.
  }
}

function scheduleSidebarMemoSave(): void {
  if (sidebarMemoSaveTimer) window.clearTimeout(sidebarMemoSaveTimer);
  sidebarMemoSaveTimer = window.setTimeout(() => {
    sidebarMemoSaveTimer = 0;
    persistSidebarMemo();
    const status = document.querySelector<HTMLElement>("#sidebar-memo-status");
    if (status) status.textContent = "已保存";
  }, 500);
}

// Only a memo that actually holds text can become a Task, and a finished one is
// already dealt with. The button is always rendered and hidden by CSS off the
// row's own empty/done classes, which the input and checkbox handlers already
// maintain, so no re-render is needed as the owner types.
function sidebarMemoCanCreateTask(item: SidebarMemoItem): boolean {
  return Boolean(item.text.trim()) && !item.done;
}

function sidebarMemoItemsHTML(): string {
  const items = state.sidebarMemoItems.length ? state.sidebarMemoItems : [newSidebarMemoItem()];
  return `<div class="sidebar-memo-list">${items.map(item => `<div class="sidebar-memo-item ${item.done ? "done" : ""} ${item.text ? "" : "sidebar-memo-empty"}" data-sidebar-memo-item="${escapeHTML(item.id)}">
    <input type="checkbox" data-sidebar-memo-done="${escapeHTML(item.id)}" ${item.done ? "checked" : ""} aria-label="标记完成">
    <button type="button" class="sidebar-memo-preview" data-sidebar-memo-edit="${escapeHTML(item.id)}" aria-label="编辑备忘"><span class="sidebar-memo-preview-text">${escapeHTML(item.text || t("sidebar.notesPlaceholder"))}</span></button>
    <textarea data-sidebar-memo-text="${escapeHTML(item.id)}" placeholder="${t("sidebar.notesPlaceholder")}" maxlength="${SIDEBAR_MEMO_MAX_LENGTH}" rows="1" aria-label="编辑备忘">${escapeHTML(item.text)}</textarea>
    <div class="sidebar-memo-actions"><button type="button" class="icon-button sidebar-memo-task" data-sidebar-memo-task="${escapeHTML(item.id)}" title="用这条便签创建任务" aria-label="用这条便签创建任务">${icon("tasks")}</button><button type="button" class="icon-button" data-sidebar-memo-remove="${escapeHTML(item.id)}" title="删除事项" aria-label="删除事项">${icon("close")}</button></div>
  </div>`).join("")}</div><button type="button" class="sidebar-memo-add" id="add-sidebar-memo-item">${icon("plus")}${t("sidebar.addItem")}</button>`;
}

// The first line becomes the Task title so the create form is immediately
// submittable; `title` is required and a memo is usually one long paragraph.
function sidebarMemoTaskTitle(text: string): string {
  const firstLine = text.split(/\r?\n/).map(line => line.trim()).find(Boolean) || "";
  return firstLine.length > 60 ? `${firstLine.slice(0, 60)}…` : firstLine;
}

// The create panel only exists in the tasks view and reads that view's loaded
// projects, workspaces, models and skills, so this navigates there first and
// fills the panel once its data has settled. It deliberately does not add a
// second create form: there stays exactly one Task creation path.
async function createTaskFromMemo(memoID: string): Promise<void> {
  const item = state.sidebarMemoItems.find(candidate => candidate.id === memoID);
  const text = item?.text.trim() || "";
  if (!item || !text) return;
  persistSidebarMemo();
  await openTaskCreateDialog({title: sidebarMemoTaskTitle(text), request: text});
}

function focusSidebarMemoItem(id: string): void {
  window.setTimeout(() => {
    enterSidebarMemoEdit(id);
  }, 0);
}

function fitSidebarMemoTextarea(input: HTMLTextAreaElement): void {
  input.style.height = "22px";
  if (!input.value) return;
  input.style.height = "0px";
  input.style.height = `${Math.max(30, input.scrollHeight)}px`;
}

function fitSidebarMemoTextareas(root: ParentNode = document): void {
  root.querySelectorAll<HTMLTextAreaElement>("[data-sidebar-memo-text]").forEach(fitSidebarMemoTextarea);
}

function enterSidebarMemoEdit(id: string, root: ParentNode = document): void {
  const item = root.querySelector<HTMLElement>(`[data-sidebar-memo-item="${CSS.escape(id)}"]`);
  const input = item?.querySelector<HTMLTextAreaElement>("[data-sidebar-memo-text]");
  if (!item || !input) return;
  item.classList.add("editing");
  fitSidebarMemoTextarea(input);
  input.focus();
  input.setSelectionRange(input.value.length, input.value.length);
}

function bindSidebarMemoItems(root: HTMLElement): void {
  root.querySelectorAll<HTMLInputElement>("[data-sidebar-memo-done]").forEach(input => input.addEventListener("change", () => {
    const item = state.sidebarMemoItems.find(candidate => candidate.id === input.dataset.sidebarMemoDone);
    if (!item) return;
    item.done = input.checked;
    input.closest<HTMLElement>(".sidebar-memo-item")?.classList.toggle("done", item.done);
    persistSidebarMemo();
  }));
  root.querySelectorAll<HTMLTextAreaElement>("[data-sidebar-memo-text]").forEach(input => input.addEventListener("input", () => {
    const item = state.sidebarMemoItems.find(candidate => candidate.id === input.dataset.sidebarMemoText);
    if (!item) return;
    item.text = input.value.slice(0, SIDEBAR_MEMO_MAX_LENGTH);
    const row = input.closest<HTMLElement>(".sidebar-memo-item");
    const preview = row?.querySelector<HTMLElement>(".sidebar-memo-preview-text");
    if (preview) preview.textContent = item.text || t("sidebar.notesPlaceholder");
    row?.classList.toggle("sidebar-memo-empty", !item.text);
    fitSidebarMemoTextarea(input);
    scheduleSidebarMemoSave();
    const status = root.querySelector<HTMLElement>("#sidebar-memo-status");
    if (status) status.textContent = "正在保存";
  }));
  root.querySelectorAll<HTMLTextAreaElement>("[data-sidebar-memo-text]").forEach(input => input.addEventListener("blur", () => {
    persistSidebarMemo();
    const row = input.closest<HTMLElement>(".sidebar-memo-item");
    row?.classList.remove("editing");
    const status = root.querySelector<HTMLElement>("#sidebar-memo-status");
    if (status) status.textContent = "已保存";
  }));
  root.querySelectorAll<HTMLButtonElement>("[data-sidebar-memo-edit]").forEach(button => button.addEventListener("click", () => {
    enterSidebarMemoEdit(button.dataset.sidebarMemoEdit || "", root);
  }));
  root.querySelectorAll<HTMLButtonElement>("[data-sidebar-memo-task]").forEach(button => button.addEventListener("click", () => {
    void createTaskFromMemo(button.dataset.sidebarMemoTask || "");
  }));
  fitSidebarMemoTextareas(root);
  root.querySelectorAll<HTMLButtonElement>("[data-sidebar-memo-remove]").forEach(button => button.addEventListener("click", () => {
    const index = state.sidebarMemoItems.findIndex(item => item.id === button.dataset.sidebarMemoRemove);
    if (index < 0) return;
    if (state.sidebarMemoItems.length === 1) {
      state.sidebarMemoItems[0] = newSidebarMemoItem();
    } else {
      state.sidebarMemoItems.splice(index, 1);
    }
    persistSidebarMemo();
    root.innerHTML = sidebarMemoItemsHTML();
    bindSidebarMemoItems(root);
    focusSidebarMemoItem(state.sidebarMemoItems[Math.min(index, state.sidebarMemoItems.length - 1)].id);
  }));
  root.querySelector<HTMLButtonElement>("#add-sidebar-memo-item")?.addEventListener("click", () => {
    const item = newSidebarMemoItem();
    state.sidebarMemoItems.push(item);
    persistSidebarMemo();
    root.innerHTML = sidebarMemoItemsHTML();
    bindSidebarMemoItems(root);
    focusSidebarMemoItem(item.id);
  });
}

function applySidebarLayout(): void {
  const shellElement = document.querySelector<HTMLElement>(".app-shell");
  if (!shellElement) return;
  shellElement.style.setProperty("--sidebar-width", `${state.sidebarWidth}px`);
  const memo = shellElement.querySelector<HTMLElement>(".sidebar-memo");
  memo?.classList.toggle("collapsed", state.sidebarMemoCollapsed);
  const color = SIDEBAR_MEMO_COLORS[state.sidebarMemoColor] || SIDEBAR_MEMO_COLORS.graphite;
  if (memo) {
    memo.dataset.memoColor = state.sidebarMemoColor;
    memo.style.setProperty("--memo-surface", color.surface);
    memo.style.setProperty("--memo-input", color.input);
    memo.style.setProperty("--memo-border", color.border);
    memo.style.setProperty("--memo-text", color.text);
    memo.style.setProperty("--memo-placeholder", color.placeholder);
  }
  const toggle = shellElement.querySelector<HTMLButtonElement>("#toggle-sidebar-memo");
  if (toggle) {
    toggle.setAttribute("aria-label", state.sidebarMemoCollapsed ? "展开便签" : "折叠便签");
    toggle.title = state.sidebarMemoCollapsed ? "展开便签" : "折叠便签";
    toggle.innerHTML = icon(state.sidebarMemoCollapsed ? "chevron-up" : "chevron-down");
  }
  shellElement.querySelector<HTMLElement>("#sidebar-resizer")?.setAttribute("aria-valuenow", String(state.sidebarWidth));
}

function resizeSidebar(width: number): void {
  const availableMax = Math.max(SIDEBAR_MIN_WIDTH, Math.min(SIDEBAR_MAX_WIDTH, layoutViewportWidth() - 420));
  state.sidebarWidth = Math.round(Math.min(availableMax, Math.max(SIDEBAR_MIN_WIDTH, width)));
  applySidebarLayout();
}

function adjustSidebarWidth(delta: number): void {
  const availableMax = Math.max(SIDEBAR_MIN_WIDTH, Math.min(SIDEBAR_MAX_WIDTH, layoutViewportWidth() - 420));
  state.sidebarWidth = Math.round(Math.min(availableMax, Math.max(SIDEBAR_MIN_WIDTH, state.sidebarWidth + delta)));
}

function bindSidebarControls(): void {
  const shellElement = document.querySelector<HTMLElement>(".app-shell");
  const resizer = shellElement?.querySelector<HTMLElement>("#sidebar-resizer");
  const memoToggle = shellElement?.querySelector<HTMLButtonElement>("#toggle-sidebar-memo");
  const memoList = shellElement?.querySelector<HTMLElement>(".sidebar-memo-body");
  applySidebarLayout();
  sidebarMemoResizeObserver?.disconnect();
  sidebarMemoResizeObserver = null;
  if (memoList && typeof ResizeObserver !== "undefined") {
    sidebarMemoResizeObserver = new ResizeObserver(() => fitSidebarMemoTextareas(memoList));
    const sidebar = shellElement?.querySelector<HTMLElement>(".sidebar");
    if (sidebar) sidebarMemoResizeObserver.observe(sidebar);
  }
  memoToggle?.addEventListener("click", () => {
    state.sidebarMemoCollapsed = !state.sidebarMemoCollapsed;
    persistSidebarLayout();
    applySidebarLayout();
  });
  if (memoList) bindSidebarMemoItems(memoList);
  shellElement.querySelectorAll<HTMLButtonElement>("[data-sidebar-memo-color]").forEach(button => {
    button.addEventListener("click", () => {
      const color = normalizeSidebarMemoColor(button.dataset.sidebarMemoColor);
      state.sidebarMemoColor = color;
      persistSidebarLayout();
      applySidebarLayout();
    });
  });
  if (!resizer) return;
  resizer.setAttribute("aria-valuenow", String(state.sidebarWidth));
  resizer.addEventListener("dblclick", () => {
    state.sidebarWidth = SIDEBAR_DEFAULT_WIDTH;
    persistSidebarLayout();
    applySidebarLayout();
  });
  resizer.addEventListener("keydown", event => {
    if (event.key !== "ArrowLeft" && event.key !== "ArrowRight" && event.key !== "Home") return;
    event.preventDefault();
    state.sidebarWidth = event.key === "Home" ? SIDEBAR_DEFAULT_WIDTH : state.sidebarWidth;
    if (event.key !== "Home") adjustSidebarWidth(event.key === "ArrowRight" ? 8 : -8);
    persistSidebarLayout();
    applySidebarLayout();
  });
  resizer.addEventListener("pointerdown", event => {
    if (layoutViewportWidth() <= 760) return;
    event.preventDefault();
    resizer.setPointerCapture?.(event.pointerId);
    document.body.classList.add("sidebar-resizing");
    const startX = event.clientX;
    const startWidth = state.sidebarWidth;
    const move = (moveEvent: PointerEvent) => resizeSidebar(startWidth + layoutPixels(moveEvent.clientX - startX));
    const finish = () => {
      document.body.classList.remove("sidebar-resizing");
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", finish);
      window.removeEventListener("pointercancel", finish);
      persistSidebarLayout();
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", finish);
    window.addEventListener("pointercancel", finish);
  });
}

function applyTaskToolLayout(): void {
  const grid = document.querySelector<HTMLElement>(".task-grid");
  const panel = document.querySelector<HTMLElement>(".task-tool-panel");
  if (!grid || !panel) return;
  grid.classList.add("task-tool-split");
  grid.style.setProperty("--task-tool-width", `${state.taskToolWidth}%`);
  panel.classList.add("split");
  const resizer = panel.querySelector<HTMLElement>("#task-tool-resizer");
  resizer?.setAttribute("aria-valuenow", String(state.taskToolWidth));
}

function resizeTaskTool(desiredWidth: number, grid: HTMLElement): void {
  const width = grid.clientWidth;
  if (width <= 0) return;
  const minTool = Math.min(320, width * .4);
  const minConversation = Math.min(360, width * .45);
  const minWidth = Math.max(width * .3, minTool);
  const maxWidth = Math.min(width * .7, width - minConversation);
  const toolWidth = Math.min(maxWidth, Math.max(minWidth, desiredWidth));
  state.taskToolWidth = normalizeTaskToolWidth(toolWidth / width * 100);
  applyTaskToolLayout();
}

function bindTaskToolLayout(): void {
  const grid = document.querySelector<HTMLElement>(".task-grid");
  const resizer = document.querySelector<HTMLElement>("#task-tool-resizer");
  if (!grid || !resizer) return;
  resizer.setAttribute("aria-valuenow", String(state.taskToolWidth));
  resizer.addEventListener("dblclick", () => {
    state.taskToolWidth = TASK_TOOL_DEFAULT_WIDTH;
    persistTaskToolLayout();
    applyTaskToolLayout();
  });
  resizer.addEventListener("keydown", event => {
    if (event.key !== "ArrowLeft" && event.key !== "ArrowRight" && event.key !== "Home") return;
    event.preventDefault();
    state.taskToolWidth = event.key === "Home"
      ? TASK_TOOL_DEFAULT_WIDTH
      : normalizeTaskToolWidth(state.taskToolWidth + (event.key === "ArrowLeft" ? 2 : -2));
    persistTaskToolLayout();
    applyTaskToolLayout();
  });
  resizer.addEventListener("pointerdown", event => {
    if (layoutViewportWidth() <= 760) return;
    event.preventDefault();
    resizer.setPointerCapture?.(event.pointerId);
    document.body.classList.add("task-tool-resizing");
    const startX = event.clientX;
    const startWidth = grid.clientWidth * state.taskToolWidth / 100;
    const move = (moveEvent: PointerEvent) => resizeTaskTool(startWidth - layoutPixels(moveEvent.clientX - startX), grid);
    const finish = () => {
      document.body.classList.remove("task-tool-resizing");
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", finish);
      window.removeEventListener("pointercancel", finish);
      persistTaskToolLayout();
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", finish);
    window.addEventListener("pointercancel", finish);
  });
}

function selectedConversationCategories(): ConversationCategory[] {
  return (Object.keys(state.taskCategories) as ConversationCategory[]).filter(category => state.taskCategories[category]);
}

// Measured 2026-11 with a 1000-message fixture at 1280x800: 1000 DOM message
// nodes, 79,819px of scroll height and a 1,099ms openTask. Rows are variable
// (56-102px: plain text, tool output, collapsed code), so the conversation is
// windowed around the viewport (see conversationWindow in conversation_ui.ts and
// the controller in main.ts). Live state is capped at 300 rows, but 300 mounted
// variable-height rows are still enough to make every patch expensive.
const initialConversationPageSize = 20;

function stopTaskToolPanels(): void {
  if (state.taskTool === "hardware") stopHardwarePanel();
  if (state.taskTool === "browser") desktopTaskPage.loaded()?.stopDesktopPanel();
}

function cancelTaskOpen(): void {
  taskOpenVersion++;
  taskOpenError = "";
  openingTaskID = "";
  state.taskDetailLoading = false;
}

// One exit for both dismiss paths (Escape and the back control): stop the live
// feeds, put focus back on the row that opened the detail, and let a later list
// refresh fall back to the list container when that row disappears.
function closeTaskDetail(): void {
  if (projectTaskVisit && !projectTaskVisit.restoreFilters) return returnFromProjectVisit();
  cancelTaskOpen();
  stopTaskToolPanels();
  const returnID = taskCardFocusReturnID;
  state.selectedTask = null;
  resetTaskSharedControlState();
  clearTaskCardFocusReturn();
  closeEvents();
  void refreshTaskSearch();
  render();
  focusTaskListReturnTarget(returnID);
}

function showTaskLoading(task: Task): void {
  stopTaskToolPanels();
  closeEvents();
  taskOpenError = "";
  state.view = "tasks";
  state.selectedProject = null;
  state.selectedTask = {
    task,
    turns: [],
    agents: [],
    event_cursor: 0,
    server_time_ms: Date.now(),
  };
  state.selectedTaskAgent = "main";
  resetConversationVirtualState();
  state.taskConversation = [];
  state.taskConversationHasMore = false;
  state.taskConversationBefore = 0;
  state.taskConversationLatest = 0;
  state.taskContext = null;
  state.taskMailOptions = null;
  state.taskMailLoading = true;
  state.taskMailError = "";
  resetTaskSharedControlState();
  state.taskTool = "";
  // Drafts live in taskDraftStore keyed by Task + agent. Switching Tasks only
  // changes which entry the composer reads; it never clears the store.
  state.taskDraft = readTaskDraft(state.taskDraftStore, task.id, "main").text;
  state.taskChannelDestination = undefined;
  state.taskChannelState = null;
  state.taskChannelLoading = false;
  state.taskChannelMemberQuery = "";
  state.taskChannelSelected = "";
  state.taskPermissionHistory = false;
  taskChannelLoadVersion++;
  state.taskDetailLoading = true;
  loadingOlderConversation = false;
  render();
}

let taskSharedControlProbe: SharedControlProbe = {desktop: null, browser: null};
let taskSharedControlProbed = false;
let taskSharedControlProbeVersion = 0;
let taskSharedControlLastProbeAt = 0;
let taskDesktopStateSeq = 0;
let taskBrowserStateSeq = 0;
let taskAppStateSeq = 0;

function resetTaskSharedControlState(): void {
  state.taskSharedControlActive = false;
  taskSharedControlProbe = {desktop: null, browser: null};
  taskSharedControlProbed = false;
  taskSharedControlProbeVersion++;
  taskSharedControlLastProbeAt = 0;
  taskDesktopStateSeq++;
  taskBrowserStateSeq++;
  taskAppStateSeq++;
}

function syncTaskHardwareIndicator(detail: TaskDetail | null = state.selectedTask): void {
  syncTaskToolConnected("hardware", isTaskHardwareActive(detail?.hardware));
}

function syncTaskSharedControlIndicator(active = state.taskSharedControlActive): void {
  syncTaskToolConnected("browser", active);
}

function applyTaskSharedControlUpdate(taskID: string, patch: Partial<SharedControlProbe>): void {
  if (!state.selectedTask || state.selectedTask.task.id !== taskID) return;
  if (state.selectedTask.task.read_only || state.selectedTask.task.status === "draft") {
    state.taskSharedControlActive = false;
    taskSharedControlProbe = {desktop: null, browser: null};
    syncTaskSharedControlIndicator(false);
    return;
  }
  if (patch.appShared !== undefined) {
    taskAppStateSeq++;
    taskSharedControlProbe.appShared = patch.appShared;
  }
  if ("desktop" in patch) {
    taskDesktopStateSeq++;
    taskSharedControlProbe = {...taskSharedControlProbe, desktop: patch.desktop ?? null};
  }
  if ("browser" in patch) {
    taskBrowserStateSeq++;
    taskSharedControlProbe = {...taskSharedControlProbe, browser: patch.browser ?? null};
  }
  const active = hasActiveSharedControlTarget(taskSharedControlProbe);
  state.taskSharedControlActive = active;
  syncTaskSharedControlIndicator(active);
}

// Independent of host health and desktop reads. Panel snapshots and newer
// Task opens supersede any older summary still in flight.
async function probeTaskApps(taskID: string, refreshList = false): Promise<void> {
  const task = state.selectedTask?.task;
  if (!task || task.id !== taskID || task.read_only || task.status === "draft") return;
  const seq = ++taskAppStateSeq;
  // A list refresh can be cancelled by hiding the panel. Keep the summary
  // independent so the toolbar still updates if the Owner switches views.
  if (refreshList) desktopTaskPage.loaded()?.refreshVisibleTaskApps(taskID);
  try {
    const result = await api.request<{shared: boolean}>(`/api/v1/tasks/${encodeURIComponent(taskID)}/apps?summary=1`);
    if (seq !== taskAppStateSeq || state.selectedTask?.task.id !== taskID || typeof result.shared !== "boolean") return;
    if (!refreshList && taskSharedControlProbe.appShared !== undefined && taskSharedControlProbe.appShared !== result.shared) {
      desktopTaskPage.loaded()?.refreshVisibleTaskApps(taskID);
    }
    applyTaskSharedControlUpdate(taskID, {appShared: result.shared});
    desktopTaskPage.loaded()?.syncDesktopPanelSharedControl(taskID, {appShared: result.shared});
  } catch {
    // A failed metadata read says nothing about the last known authorization.
  }
}

async function probeTaskSharedControl(detail: TaskDetail, version: number): Promise<void> {
  const taskID = detail.task.id;
  if (detail.task.read_only || detail.task.status === "draft") {
    if (version === taskOpenVersion && state.selectedTask?.task.id === taskID) {
      state.taskSharedControlActive = false;
      taskSharedControlProbe = {desktop: null, browser: null};
      taskSharedControlProbed = true;
      syncTaskSharedControlIndicator(false);
    }
    return;
  }
  const probeVersion = ++taskSharedControlProbeVersion;
  taskSharedControlLastProbeAt = Date.now();
  const desktopSeq = taskDesktopStateSeq;
  const browserSeq = taskBrowserStateSeq;
  const [desktopResult, browserResult] = await Promise.allSettled([
    api.request<{status?: SharedControlProbe["desktop"]}>(`/api/v1/tasks/${encodeURIComponent(taskID)}/desktop`),
    api.taskBrowser(taskID),
  ]);
  if (version !== taskOpenVersion || probeVersion !== taskSharedControlProbeVersion
    || !state.selectedTask || state.selectedTask.task.id !== taskID) return;
  const nextProbe: SharedControlProbe = {
    appShared: taskSharedControlProbe.appShared,
    desktop: taskDesktopStateSeq === desktopSeq
      ? (desktopResult.status === "fulfilled" ? (desktopResult.value?.status || null) : null)
      : taskSharedControlProbe.desktop,
    browser: taskBrowserStateSeq === browserSeq
      ? (browserResult.status === "fulfilled" ? (browserResult.value?.browser || null) : null)
      : taskSharedControlProbe.browser,
  };
  taskSharedControlProbe = nextProbe;
  taskSharedControlProbed = true;
  const active = hasActiveSharedControlTarget(nextProbe);
  state.taskSharedControlActive = active;
  syncTaskSharedControlIndicator(active);
  if (state.taskTool === "browser") {
    desktopTaskPage.loaded()?.syncDesktopPanelSharedControl(taskID, nextProbe);
  }
}

async function openTask(taskID: string, preview?: Task): Promise<void> {
  // Opening a Task takes priority over any idle warm-up or queued list refresh.
  cancelSecondaryPrefetch();
  secondaryPrefetchDone = true;
  const openStartedAt = performance.now();
  const version = ++taskOpenVersion;
  openingTaskID = taskID;
  const summary = preview || taskListItems().find(task => task.id === taskID) || state.tasks.find(task => task.id === taskID);
  // Deep links and palette hits can precede the first list page.
  showTaskLoading(summary || {
    id: taskID, title: taskID, project_id: "", workspace_id: "", status: "",
    original_request: "", current_goal: "", isolation: "inplace", collaboration_mode: "single",
    max_agents: 1, knowledge_policy: "inherit", skill_ids: [], agent_capabilities: {},
    total_tokens: 0, created_at: "", updated_at: "",
  });
  try {
    void taskAttachmentDropPage.load();
    // Read-only mirrors use the same filter state as local Tasks: the control
    // and the request must always name the same categories.
    const categories: ConversationCategory[] = selectedConversationCategories();
    const pagePromise = summary?.status === "draft"
      ? Promise.resolve(null)
      : api.agentConversation(taskID, "main", {limit: initialConversationPageSize, categories});
    // Either body can fail first. Observe both promises from the start.
    const [detail, initialPage] = await Promise.all([api.task(taskID), pagePromise]);
    if (version !== taskOpenVersion) return;
    const page = summary?.status === "draft" && detail.task.status !== "draft"
      ? await api.agentConversation(taskID, "main", {limit: initialConversationPageSize, categories})
      : initialPage;
    if (version !== taskOpenVersion) return;
    detail.agents ||= [];
    detail.task.needs_decision = needsTaskDecision(detail.task, detail.memory);
    state.selectedTask = detail;
    syncTaskListTask(detail.task);
    state.selectedTaskAgent = detail.agents.some(agent => agent.agent_id === "main")
      ? "main"
      : (detail.agents[0]?.agent_id || "main");
    state.taskDraft = readTaskDraft(state.taskDraftStore, detail.task.id, state.selectedTaskAgent).text;
    state.taskConversation = page?.conversation.items || [];
    state.taskConversationHasMore = page?.conversation.has_more || false;
    state.taskConversationBefore = page?.conversation.next_before || 0;
    state.taskConversationLatest = page?.conversation.latest_sequence || 0;
    // Either opening request can win the race. Replay anything committed
    // after the earlier boundary. Later detail reads never acknowledge SSE.
    state.taskEventCursor = Math.min(detail.event_cursor || 0, page?.event_cursor ?? Infinity);
    state.taskContext = null;
    // Every pinned tool panel stays open across task switches, including
    // Shared Control: read-only, draft, and unshared tasks render their own
    // empty/read-only state instead of collapsing the pinned panel.
    state.taskTool = state.taskToolPinned;
    state.taskDetailLoading = false;
    commandPalette.rememberTask(taskID);
    requestConversationBottom();
    if (detail.task.read_only || detail.task.status === "draft") closeEvents();
    else {
      openEvents(taskID, state.taskEventCursor);
      if (hasTurnConflict(detail, state.taskConversation) || (taskID === "task_pet" && page?.event_cursor == null)) {
        scheduleTaskRefresh(taskID);
      }
    }
    render();
    if (!detail.task.read_only && detail.task.status !== "draft") {
      void probeTaskApps(taskID);
      void probeTaskSharedControl(detail, version);
    }
    // The band rides on state.tasks; switching Tasks must not leave it showing
    // the snapshot from before the switch.
    refreshListData();
    void loadTaskMail(taskID);
    void loadTaskChannelDestination(taskID, version);
    if (state.taskTool === "channel" && taskChannelRouteEditable(detail)) {
      void reloadTaskChannelState().catch(error => {
        if (version === taskOpenVersion) setMessage("error", error instanceof Error ? error.message : String(error));
      });
    } else if (state.taskTool === "context" && detail.task.status !== "draft") {
      void api.agentContext(taskID, "main").then(context => {
        if (version !== taskOpenVersion || !state.selectedTask || state.selectedTask.task.id !== taskID || state.taskTool !== "context") return;
        if (state.selectedTaskAgent !== "main") return;
        state.taskContext = context;
        render();
      }).catch(error => {
        if (version === taskOpenVersion) setMessage("error", error instanceof Error ? error.message : String(error));
      });
    }
  } catch (error) {
    if (version !== taskOpenVersion) return;
    if (handleTaskAccessError(error)) return;
    if (!state.taskDetailLoading) throw error;
    api.resetTaskReads();
    taskOpenError = t(error instanceof Error && error.name === "TimeoutError" ? "task.openTimeout" : "task.openFailed");
    render();
  } finally {
    if (version === taskOpenVersion) {
      openingTaskID = "";
      const elapsed = performance.now() - openStartedAt;
      perfMetrics.taskOpenCount++;
      perfMetrics.taskOpenLastMs = Math.round(elapsed);
      perfMetrics.taskOpenTotalMs += elapsed;
      if (perfEnabled) console.debug(`[aha-perf] openTask ${perfMetrics.taskOpenLastMs}ms`);
    }
  }
}

function taskChannelButtonLabel(destination: ChannelDestination | null | undefined): string {
  if (!destination) return "连接渠道";
  const bound = state.taskChannelState?.routes?.length || 0;
  if (bound > 1) return `已绑定 ${bound} 个渠道`;
  const kind = destination.endpoint_kind === "group_digital_human" ? "群聊" : "私聊";
  const name = destination.display_name || (kind === "群聊" ? "未命名群聊" : "Owner 私聊");
  return `主渠道已连接 · ${kind} · ${destination.instance_name} · ${name}`;
}

// Pending permission requests ride on the channel toolbar entry; the base
// channel label stays readable and the count is appended in the same format the
// removed permissions tool used.
function taskChannelToolLabel(pending = state.selectedTask ? taskPermissionPendingCount(state.selectedTask) : 0): string {
  const label = taskChannelButtonLabel(state.taskChannelDestination);
  if (pending <= 0) return label;
  return `${label}（${pending > 99 ? "99+" : pending} 条待审批）`;
}

function updateTaskChannelButton(): void {
  const buttons = document.querySelectorAll<HTMLButtonElement>('[data-task-tool="channel"]');
  if (!buttons.length) return;
  const connected = Boolean(state.taskChannelDestination);
  const label = taskChannelButtonLabel(state.taskChannelDestination);
  const tooltip = taskChannelToolLabel();
  buttons.forEach(button => {
    syncTaskToolConnectedButton(button, connected);
    button.title = tooltip;
    button.setAttribute("aria-label", label);
  });
}

async function loadTaskChannelDestination(taskID: string, version: number): Promise<void> {
  if (!state.selectedTask || state.selectedTask.task.id !== taskID || state.selectedTask.task.read_only || state.selectedTask.task.channel_instance_id) return;
  const loadVersion = ++taskChannelLoadVersion;
  try {
    const result = await api.taskChannelRoutes(taskID, state.taskChannelSelected);
    if (loadVersion !== taskChannelLoadVersion || version !== taskOpenVersion || !state.selectedTask || state.selectedTask.task.id !== taskID) return;
    applyTaskChannelResult(result);
    updateTaskChannelButton();
  } catch {
    // Opening the channel tool retries the full request and surfaces the error.
  }
}

// A context answer belongs to the Task and Agent it was asked for. A slower
// one must not show that Agent's live inbox under the Agent selected since.
async function loadTaskContext(taskID: string, agentID: string): Promise<boolean> {
  const context = await api.agentContext(taskID, agentID);
  if (state.selectedTask?.task.id !== taskID || state.selectedTaskAgent !== agentID) return false;
  state.taskContext = context;
  return true;
}

async function selectTaskAgent(agentID: string): Promise<void> {
  if (!state.selectedTask || !state.selectedTask.agents.some(agent => agent.agent_id === agentID) || agentID === state.selectedTaskAgent) return;
  const taskID = state.selectedTask.task.id;
  state.taskDraftStore = writeTaskDraft(state.taskDraftStore, taskID, state.selectedTaskAgent, {
    text: state.taskDraft,
    attachments: currentAttachmentDrafts(),
  });
  const previousAgent = state.selectedTaskAgent;
  agentConfigIntent++;
  state.selectedTaskAgent = agentID;
  state.taskDraft = readTaskDraft(state.taskDraftStore, taskID, agentID).text;
  persistTaskDrafts();
  composerDraftSyncPending = true;
  if (!await reloadConversation(() => {
    state.selectedTaskAgent = previousAgent;
    state.taskDraft = readTaskDraft(state.taskDraftStore, taskID, previousAgent).text;
  })) return;
  resetConversationVirtualState();
  const agent = state.selectedTask.agents.find(item => item.agent_id === agentID);
  if (agent) agent.unread_count = 0;
  state.taskContext = null;
  if (state.taskTool === "context") {
    const version = conversationVersion;
    await loadTaskContext(taskID, agentID);
    if (version !== conversationVersion) return;
  }
  requestConversationBottom();
}

function syncAgentConfigFields(preserveSelection = false): void {
  const inherited = Boolean(document.querySelector<HTMLInputElement>('[name="inherit_main"]')?.checked);
  document.querySelectorAll<HTMLElement>(".agent-runtime-fields").forEach(element => {
    element.classList.toggle("disabled", inherited);
    element.querySelectorAll<HTMLInputElement | HTMLSelectElement>("input,select").forEach(input => {
      // A disabled skill remains read-only even when runtime fields are enabled.
      if (input.name !== "skill_ids") input.disabled = inherited;
    });
  });
  if (!inherited) {
    const workspace = state.workspaces.find(item => item.id === state.selectedTask?.task.workspace_id);
    const agent = state.selectedTask?.agents.find(item => item.agent_id === state.selectedTaskAgent);
    const agy = workspace?.capabilities?.agy;
    const backends = runtimeBackendChoices(state.models, state.codexAccounts, agent, agy?.status === "ready" || hasManagedAgyForWorkspace(workspace));
    setRuntimeBackends("agent-config", [...new Set([...backends, ...backendOptionsForWorkspace(workspace)])], preserveSelection);
    syncRuntimeWorkspaceCatalogs("agent-config", workspace);
    syncRuntimeFields("agent-config", state.models, state.codexAccounts, false);
  }
}

async function openTaskAgentConfig(agentID: string): Promise<void> {
  const task = state.selectedTask?.task;
  const auth = state.auth;
  if (!task || !auth?.authenticated) return;
  const {id: taskID, project_id: projectID} = task;
  const visit = taskOpenVersion;
  const generation = taskSkillsGeneration;
  const selecting = selectTaskAgent(agentID);
  const intent = ++agentConfigIntent;
  const current = () => intent === agentConfigIntent && visit === taskOpenVersion
    && auth === state.auth && auth.authenticated
    && state.selectedTask?.task.id === taskID && state.selectedTask.task.project_id === projectID
    && state.selectedTaskAgent === agentID && state.selectedTask.agents.some(agent => agent.agent_id === agentID)
    && (agentID !== "main" || generation === taskSkillsGeneration);
  await selecting;
  if (!current()) return;
  if (agentID === "main") {
    // Palette and project links can bypass the Tasks view's background
    // loads. Join the same catalog requests only when opening the editor.
    await Promise.all([loadTaskSkills(), loadMCPServers(), ...runtimeCatalogRequests("tasks")]);
    if (!current()) return;
    if (!resourceStates.skills.loaded || resourceStates.skills.error) {
      setMessage("error", t("task.config.skillsLoadFailed"));
      return;
    }
  }
  const previous = document.querySelector("#agent-config-dialog");
  render();
  const dialog = document.querySelector<HTMLDialogElement>("#agent-config-dialog");
  const form = dialog?.querySelector<HTMLFormElement>("#agent-config-form");
  // Rendering may be deferred while another editor or modal is active.
  if (!dialog || !form || dialog === previous || !current()) return;
  agentConfigSessions.set(form, {current, boundSkills: [...(state.selectedTask?.task.skill_ids || [])]});
  dialog.showModal();
  syncAgentConfigFields();
  agentConfigBaseline = agentConfigFormSnapshot(form);
  syncAgentFoldCounts();
}

function bindTaskAgentControls(): void {
  document.querySelectorAll<HTMLElement>("[data-agent-select]").forEach(button => button.addEventListener("click", async () => {
    await selectTaskAgent(button.dataset.agentSelect || "main");
    render();
  }));
  document.querySelectorAll<HTMLElement>("[data-agent-config]").forEach(button => button.addEventListener("click", () => {
    void openTaskAgentConfig(button.dataset.agentConfig || "main");
  }));
  bindModelReturnPrimary();
}

// The task header's "切回主模型" button. onclick keeps this idempotent: the
// model-slot region is redrawn live, so the button can appear (cooldown over)
// or reappear without a full render.
function bindModelReturnPrimary(): void {
  document.querySelectorAll<HTMLButtonElement>("[data-model-return-primary]").forEach(button => {
    button.onclick = () => {
      const taskID = state.selectedTask?.task.id;
      if (!taskID) return;
      void runWithFeedback(button, "切换中", async () => {
        await api.returnTaskToPrimaryModel(taskID);
        await refreshTaskRuntime(taskID);
        render();
      });
    };
  });
}

// Redraws the header's model-slot region when the slot, the cooldown or the
// local clock (a cooldown that just ended) changes what it shows.
// innerHTML reads back normalized (data-model-return-primary=""), so the new
// markup is normalized the same way before comparing; otherwise an unchanged
// region would be rewritten, replacing a button mid-click.
const taskModelSlotScratch = document.createElement("template");

function syncTaskModelSlot(detail: TaskDetail): void {
  const region = document.querySelector<HTMLElement>("#task-model-slot");
  if (!region) return;
  taskModelSlotScratch.innerHTML = renderTaskModelSlot(detail);
  if (region.innerHTML !== taskModelSlotScratch.innerHTML) region.innerHTML = taskModelSlotScratch.innerHTML;
  bindModelReturnPrimary();
}

// Completed Tasks expose exactly one write action: reopening. The button only
// opens the confirmation dialog; the reopen call happens on dialog submit.
// Assigning onclick/onsubmit keeps this idempotent, because the composer is
// rebuilt whenever the Task freezes or reopens.
function bindReopenTaskControls(): void {
  const dialog = document.querySelector<HTMLDialogElement>("#reopen-task-dialog");
  const button = document.querySelector<HTMLButtonElement>("#reopen-task");
  if (button) button.onclick = () => dialog?.showModal();
  const form = document.querySelector<HTMLFormElement>("#reopen-task-form");
  if (!form) return;
  // The generic [data-close] binding only runs at bind time, which predates a
  // dialog inserted when the Task freezes live, so wire the dismissals here.
  dialog?.querySelectorAll<HTMLElement>("[data-close]").forEach(element => {
    element.onclick = () => dialog.close();
  });
  form.onsubmit = async event => {
    event.preventDefault();
    const taskID = state.selectedTask?.task.id;
    dialog?.close();
    if (!taskID) return;
    try {
      await api.reopenTask(taskID);
      setMessage("notice", "任务已重新打开，可以继续编辑和发送消息");
    } catch (error) {
      setMessage("error", error instanceof Error ? error.message : String(error));
    }
    await refreshTaskRuntime(taskID);
  };
}

async function reloadConversation(restore: () => void): Promise<boolean> {
  if (!state.selectedTask) return false;
  const taskID = state.selectedTask.task.id;
  const agentID = state.selectedTaskAgent;
  const version = ++conversationVersion;
  // An incremental read for the previous filter/Agent cannot advance this
  // page. Replay its refresh once the new page has established its cursor.
  if (taskRefreshPending || taskRetryTimer !== null) taskRefreshQueued = true;
  clearTaskRetry();
  taskRefreshVersion++;
  taskRefreshPending = false;
  conversationLoading = true;
  loadingOlderConversation = false;
  api.resetTaskReads();
  try {
    const page = await api.agentConversation(taskID, agentID, {
      limit: initialConversationPageSize,
      categories: selectedConversationCategories(),
    });
    if (version !== conversationVersion || state.selectedTask?.task.id !== taskID || state.selectedTaskAgent !== agentID) return false;
    state.taskConversation = page.conversation.items || [];
    state.taskConversationHasMore = page.conversation.has_more;
    state.taskConversationBefore = page.conversation.next_before || 0;
    state.taskConversationLatest = page.conversation.latest_sequence || 0;
    if (hasTurnConflict(state.selectedTask, state.taskConversation)) scheduleTaskRefresh(taskID);
    return true;
  } catch (error) {
    if (version !== conversationVersion || handleTaskAccessError(error)) return false;
    restore();
    setMessage("error", t("task.openFailed"));
    return false;
  } finally {
    if (version === conversationVersion) {
      conversationLoading = false;
      if (taskRefreshQueued) scheduleTaskRefresh(taskID);
    }
  }
}

function taskRuntimeSignature(detail: TaskDetail | null): string {
  if (!detail) return "";
  return JSON.stringify({
    task: [detail.task.status, detail.task.updated_at, detail.task.needs_decision],
    usage: state.taskTool === "context" ? detail.usage_summary : undefined,
    round: detail.latest_round ? [
      detail.latest_round.id, detail.latest_round.status, detail.latest_round.started_at, detail.latest_round.finished_at,
    ] : null,
    turns: (detail.turns || []).map(turn => [
      turn.id, turn.status, turn.attempt, turn.generation, turn.started_at, turn.finished_at,
      turn.context_window, turn.prompt_chars, turn.backend_session_id, turn.usage, turn.error,
    ]),
    agents: (detail.agents || []).map(agent => [
      agent.agent_id, agent.status, agent.runtime_config_snapshot_id, agent.unread_count, agent.updated_at,
      agent.model_slot,
    ]),
    // Elapsed time is intentionally absent: the card ticks it locally, while a
    // phase or tool change must be able to trigger an incremental re-render.
    activity: detail.activity ? [
      detail.activity.phase, detail.activity.tool_name, detail.activity.since_ms,
      detail.activity.turn_id, detail.activity.attempt,
    ] : null,
    hardware: detail.hardware,
    memory: detail.memory,
    // A new or resolved permission request must redraw the channel badge even
    // when no Task/Turn field changed.
    permissions: (detail.permission_requests || []).map(item => [item.id, item.status]),
  });
}

let mailRefreshRequested = false;

async function loadTaskMail(taskID: string): Promise<void> {
  const version = taskOpenVersion;
  const current = () => version === taskOpenVersion && state.selectedTask?.task.id === taskID;
  if (!current()) return;
  state.taskMailLoading = true;
  state.taskMailError = "";
  try {
    const [options, accounts] = await Promise.all([
      api.taskMail(taskID),
      api.mailAccounts().catch(() => null),
    ]);
    if (!current()) return;
    state.taskMailOptions = options;
    if (accounts) state.mailAccounts = accounts.accounts || [];
  } catch (error) {
    if (current()) state.taskMailError = error instanceof Error ? error.message : String(error);
  } finally {
    if (current()) {
      state.taskMailLoading = false;
      syncTaskMailIndicator();
      render();
    }
  }
}

function clearOwnerTaskView(): void {
  cancelTaskOpen();
  stopTaskToolPanels();
  closeEvents();
  state.selectedTask = null;
  state.taskConversation = [];
  state.taskContext = null;
  state.taskMailOptions = null;
  state.taskChannelState = null;
  state.taskDraft = "";
  resetTaskSharedControlState();
  clearTaskCardFocusReturn();
  clearNavigationSnapshot();
}

function endOwnerSession(): void {
  clearOwnerTaskView();
  state.auth = {...state.auth!, authenticated: false};
  api.setCSRF();
  onboarding?.reset();
  resetVaultData();
  state.selectedProject = null;
  authRecoveryOpen = false;
  closeGlobalEvents();
  stopUpdateBadge();
}

function handleTaskAccessError(error: unknown): boolean {
  const status = (error as {status?: number} | null)?.status;
  if (status === 404) {
    clearOwnerTaskView();
    // A focused editor or modal must not defer removal of an unavailable page.
    app?.replaceChildren();
    state.error = t("task.unavailable");
    refreshListData();
  } else if (status === 401 || status === 403) {
    endOwnerSession();
    state.error = t("task.sessionLost");
  } else {
    return false;
  }
  render();
  return true;
}

function clearTaskRetry(): void {
  if (taskRetryTimer !== null) window.clearTimeout(taskRetryTimer);
  taskRetryTimer = null;
}

function syncRefreshWarning(): void {
  const banner = document.querySelector<HTMLElement>("#task-refresh-warning");
  if (!banner) return;
  banner.hidden = !taskRefreshFailures;
  const button = banner.querySelector("button");
  if (button) button.disabled = taskRefreshPending;
}

async function refreshTaskRuntime(taskID: string): Promise<void> {
  if (state.taskDetailLoading || state.selectedTask?.task.id !== taskID) return;
  const version = taskOpenVersion;
  const agentID = state.selectedTaskAgent;
  if (conversationLoading) {
    taskRefreshQueued = true;
    return;
  }
  // Explicit refreshes (notably after a write) supersede older reads. A
  // background update during the read gets one trailing, fresh pair of GETs.
  const request = ++taskRefreshVersion;
  const current = () => request === taskRefreshVersion && version === taskOpenVersion
    && state.selectedTask?.task.id === taskID && state.selectedTaskAgent === agentID;
  if (taskRefreshTimer !== null) window.clearTimeout(taskRefreshTimer);
  taskRefreshTimer = null;
  if (!taskRefreshPending) taskRefreshQueued = false;
  clearTaskRetry();
  taskRefreshPending = true;
  if (taskRefreshFailures) syncRefreshWarning();
  const previous = state.selectedTask;
  const previousStatus = previous.task.status;
  const previousSignature = taskRuntimeSignature(previous);
  const previousBandSignature = taskBandSignature(previous.task);
  const previousContext = state.taskContext ? JSON.stringify(state.taskContext) : "";
  const previousMail = state.taskMailOptions ? JSON.stringify(state.taskMailOptions) : "";
  const refreshMail = mailRefreshRequested
    || Boolean(state.taskMailOptions?.accounts?.length || state.taskMailOptions?.messages?.length);
  const after = state.taskConversationLatest;
  let result;
  try {
    result = await Promise.all([
      api.task(taskID),
      api.agentConversation(taskID, agentID, {after, limit: 100, categories: selectedConversationCategories()}),
    ]);
    if (current()) taskRefreshFailures = 0;
  } catch (error) {
    if (!current() || handleTaskAccessError(error)) return;
    api.resetTaskReads();
    taskRefreshQueued = false;
    taskRefreshFailures++;
    // Coalesce SSE, heartbeat checks and fallback behind one retry. A
    // successful heartbeat does not mean the missed snapshot was recovered.
    if (events) {
      taskRetryTimer = window.setTimeout(() => {
        taskRetryTimer = null;
        if (current()) scheduleTaskRefresh(taskID);
      }, Math.min(30_000, 500 * 2 ** Math.min(taskRefreshFailures - 1, 6)));
    }
    return;
  } finally {
    if (current()) {
      taskRefreshPending = false;
      syncRefreshWarning();
      if (taskRefreshQueued) scheduleTaskRefresh(taskID);
    }
  }
  if (!current()) return;
  const [detail, page] = result;
  detail.agents ||= [];
  detail.task.needs_decision = needsTaskDecision(detail.task, detail.memory);
  state.selectedTask = detail;
  syncTaskHardwareIndicator(detail);
  if (detail.task.read_only || detail.task.status === "draft") {
    resetTaskSharedControlState();
    syncTaskSharedControlIndicator(false);
  }
  if (!detail.task.read_only && detail.task.status !== "draft"
    && shouldRefreshSharedControlOnFallback({
      realtimeState: state.taskRealtimeState,
      lastProbeAt: taskSharedControlLastProbeAt,
    })) {
    void probeTaskApps(taskID);
    void probeTaskSharedControl(detail, version);
  }
  // The band reads state.tasks, so a status/title change seen through the
  // per-Task stream has to reach that copy too. Without this the band keeps
  // showing a finished Task until the list page is visited again.
  if (taskBandSignature(detail.task) !== previousBandSignature) {
    syncTaskListTask(detail.task);
    patchTaskBand();
  }
  if (taskStatusNeedsAnnouncement(previousStatus, detail.task.status)) {
    announceStatus(tr(taskStatusText(detail.task, detail.memory)), detail.task.code || detail.task.title);
  }
  let changed = taskRuntimeSignature(detail) !== previousSignature;
  if (applyPetSilentInspectionUpdate(state.taskConversation, page.conversation.updated_silent_inspection)) changed = true;
  syncTaskClock(detail, hasActiveTaskTurn(previous) ? "arm" : "keep");
  if (page.conversation.items?.length) {
    const seen = new Set(state.taskConversation.map(item => item.sequence));
    const appended = page.conversation.items.filter(item => !seen.has(item.sequence));
    if (appended.length) {
      // Only new evidence can trigger an immediate recheck. A full forward
      // page also needs a follow-up even if this was the final stream event.
      if (hasTurnConflict(detail, appended)
        || (after > 0 && page.conversation.has_more && Number(page.conversation.latest_sequence) > after)) {
        scheduleTaskRefresh(taskID);
      }
      // A reader who left the bottom keeps their position; the hint tells them
      // there is new content instead of yanking the viewport.
      if (!conversationFollowBottom) conversationUnreadMessages += appended.filter(item => !isPetSilentInspection(item)).length;
      state.taskConversation.push(...appended);
      changed = true;
      if (taskID === "task_pet") {
        const user = appended.find(item => item.kind === "user_message");
        if (user) notifyPetTaskThinking();
        const reply = [...appended].reverse().find(item => item.kind === "agent_message");
        if (reply) notifyPetTaskReply(reply.summary || "");
        if (!user && !reply && appended.some(item => item.kind === "turn_duration")) {
          notifyPetTaskIdle();
        }
      }
    }
    if (state.taskConversation.length > 300) {
      state.taskConversation = state.taskConversation.slice(-300);
      state.taskConversationHasMore = true;
      state.taskConversationBefore = state.taskConversation[0]?.sequence || 0;
    }
  }
  state.taskConversationLatest = Math.max(state.taskConversationLatest, page.conversation.latest_sequence || 0);
  const selectedAgent = detail.agents.find(agent => agent.agent_id === state.selectedTaskAgent);
  if (selectedAgent) selectedAgent.unread_count = 0;
  // Publish the snapshot before waiting on optional panels. A slow or
  // failed context read must not leave a terminal Turn ticking in the DOM.
  if (changed) updateTaskLiveRegions();
  let panelsChanged = false;
  if (state.taskTool === "context" && state.taskContext) {
    const context = await api.agentContext(taskID, agentID);
    if (!current()) return;
    state.taskContext = context;
    panelsChanged = JSON.stringify(context) !== previousContext;
  }
  if (refreshMail) {
    const [options, accounts] = await Promise.all([
      api.taskMail(taskID).catch(() => null),
      api.mailAccounts().catch(() => null),
    ]);
    if (!current()) return;
    if (options) {
      state.taskMailOptions = options;
      syncTaskMailIndicator();
      panelsChanged ||= JSON.stringify(options) !== previousMail;
    }
    if (accounts) state.mailAccounts = accounts.accounts || [];
    mailRefreshRequested = false;
  }
  if (panelsChanged) updateTaskLiveRegions();
}

async function refresh(): Promise<void> {
  try {
    await loadAll();
    if (state.selectedTask) await refreshTaskRuntime(state.selectedTask.task.id);
  } catch (error) {
    setMessage("error", error instanceof Error ? error.message : String(error));
  }
  render();
}

function loginView(): string {
  const register = state.auth?.registration_open;
  const recovery = !register && authRecoveryOpen;
  return `<div class="login-layout">
    <aside class="login-brand">
      <div class="brand-lockup"><span class="brand-mark"><img src="/assets/aha-logo.svg" alt=""></span><strong>AHA</strong></div>
      <p>${t("login.tagline")}</p>
      <div class="secure-note">${icon("shield")}<span>${t("login.secure")}</span></div>
    </aside>
    <main class="login-main">
      ${recovery ? `<form id="password-recovery-form" class="auth-form">
        <h1>${t("login.recoveryTitle")}</h1>
        <p>${t("login.recoveryIntro")}</p>
        <label>${t("login.account")}<input name="username" value="${escapeHTML(state.auth?.username || "owner")}" autocomplete="username" required></label>
        <label>${t("login.setupToken")}<input name="setup_token" type="password" autocomplete="one-time-code" required></label>
        <label>${t("login.newPassword")}<input name="new_password" type="password" autocomplete="new-password" minlength="10" required></label>
        <label>${t("login.confirmPassword")}<input name="confirm_password" type="password" autocomplete="new-password" minlength="10" required></label>
        <button class="primary full" type="submit">${t("login.resetLogin")}</button>
        <button id="back-to-login" class="auth-link" type="button">${t("login.backLogin")}</button>
        ${state.error ? `<div class="form-error" role="alert">${escapeHTML(state.error)}</div>` : ""}
      </form>` : `<form id="auth-form" class="auth-form">
        <h1>${register ? t("login.initOwner") : t("login.login")}</h1>
        <p>${register ? t("login.initIntro") : t("login.loginIntro")}</p>
        ${register ? `<label>${t("login.setupToken")}<input name="setup_token" autocomplete="one-time-code" required></label>` : ""}
        <label>${t("login.account")}<input name="username" value="owner" autocomplete="username" required></label>
        <label>${t("login.password")}<input name="password" type="password" autocomplete="${register ? "new-password" : "current-password"}" minlength="10" required></label>
        <button class="primary full" type="submit">${register ? t("login.createOwner") : t("login.login")}</button>
        ${register ? "" : `<button id="forgot-password" class="auth-link" type="button">${t("login.forgot")}</button>`}
        ${state.error ? `<div class="form-error" role="alert">${escapeHTML(state.error)}</div>` : ""}
      </form>`}
    </main>
  </div>`;
}

function petPendingApprovalLabel(): string {
  return `${t("petWorkbench.title")} · ${t("petWorkbench.pendingCount", {count: petApprovalCounter.pending})}`;
}

function petWorkbenchShortcutText(): string {
  return petWorkbenchShortcutLabel();
}

// The pet nav button's name carries the shortcut so it can be discovered
// from the tooltip and read out by a screen reader.
function petNavLabel(pending: number): string {
  return `${pending > 0 ? petPendingApprovalLabel() : t("nav.pet")} (${petWorkbenchShortcutText()})`;
}

function updatePetPendingApprovalIndicators(): void {
  const pending = petApprovalCounter.pending;
  const added = seenPendingApprovals === null ? 0 : pending - seenPendingApprovals;
  seenPendingApprovals = pending;
  petDeskPage.loaded()?.paintPetProgressApprovalCount(document, pending);
  if (added > 0) announceStatus(t("a11y.newApprovals", {count: added}));
  document.querySelectorAll<HTMLElement>('[data-view="pet-workbench"]').forEach(button => {
    button.classList.toggle("has-pending", pending > 0);
    const label = petNavLabel(pending);
    button.title = label;
    button.setAttribute("aria-label", label);
    button.querySelector(".task-tool-badge")?.remove();
    button.insertAdjacentHTML("beforeend", petPendingApprovalBadge(pending));
  });
}

async function refreshPetPendingApprovalCount(afterMutation = false): Promise<void> {
  if (!state.auth?.authenticated) return;
  try { await petApprovalCounter.refresh(afterMutation); }
  catch { /* Retain the last successful count; the bounded poll retries. */ }
}

// A pet_approval event changes the badge and, when the approvals tab is open,
// the mounted list. Reconnect uses the same path to catch up on missed events.
function refreshPetApprovalState(): void {
  void refreshPetPendingApprovalCount(true);
  petWorkbenchPageKeeper.binding?.refresh?.();
}

function navButton(view: View, glyph: string, label: Parameters<typeof t>[0]): string {
  const pending = view === "pet-workbench" ? petApprovalCounter.pending : 0;
  const description = view === "pet-workbench" ? petNavLabel(pending) : t(label);
  const active = state.view === view || (view === "advanced" && isSettingsView(state.view));
  const shortcut = view === "pet-workbench" ? ` aria-keyshortcuts="Alt+P"` : "";
  return `<button data-view="${view}" class="${active ? "active" : ""}${pending > 0 ? " has-pending" : ""}" title="${escapeHTML(description)}" aria-label="${escapeHTML(description)}"${shortcut}>${icon(glyph)}<span>${t(label)}</span>${petPendingApprovalBadge(pending)}</button>`;
}

function shell(content: string, options: {taskShell?: boolean; taskBand?: string} = {}): string {
  const nav = [
    ["projects", "projects", "nav.projects"],
    ["tasks", "tasks", "nav.tasks"],
    ["channels", "channel", "nav.channels"],
    ["knowledge", "knowledge", "nav.knowledge"],
    ["models", "model", "nav.models"],
    ["resources", "hardware", "nav.resources"],
    ["pet-workbench", "bot", "nav.pet"],
  ] as const;
  const mobileNav = [...nav, ["advanced", "settings", "nav.advanced"] as const];
  // The Task detail shell fixes the sidebar to its icon rail and inserts the
  // task band between nav and workspace. Every other page keeps the existing
  // resizable sidebar.
  const taskShell = options.taskShell === true;
  const bandExpanded = taskShell && taskBandExpanded();
  const bandOverlay = taskShell && taskBandNarrow() && state.taskBandNarrowOpen;
  const shellClass = `app-shell${taskShell ? " task-shell" : ""}${taskShell && !bandExpanded ? " task-band-collapsed" : ""}${bandOverlay ? " task-band-overlay" : ""}`;
  return `<div class="${shellClass}">
    <aside class="sidebar">
      <div class="brand-lockup"><span class="brand-mark"><img src="/assets/aha-logo.svg" alt=""></span><div><strong>AHA</strong><small>${t("brand.tagline")}</small></div></div>
      <button type="button" class="command-palette-trigger" data-command-palette-open aria-label="${t("palette.ariaLabel")}（${paletteShortcutLabel()}）" title="${t("palette.placeholder")}">${icon("search")}<span>${t("palette.search")}</span><kbd>${paletteShortcutLabel()}</kbd></button>
      <nav>${nav.map(([view, glyph, label]) => navButton(view, glyph, label)).join("")}</nav>
      <section class="sidebar-memo ${state.sidebarMemoCollapsed ? "collapsed" : ""}">
        <header><strong>${icon("edit")}便签</strong><button id="toggle-sidebar-memo" class="icon-button" type="button" aria-label="${state.sidebarMemoCollapsed ? "展开便签" : "折叠便签"}" title="${state.sidebarMemoCollapsed ? "展开便签" : "折叠便签"}">${icon(state.sidebarMemoCollapsed ? "chevron-up" : "chevron-down")}</button></header>
        <div class="sidebar-memo-colors" role="group" aria-label="便签背景颜色">${Object.entries(SIDEBAR_MEMO_COLORS).map(([id, color]) => `<button type="button" class="sidebar-memo-swatch ${state.sidebarMemoColor === id ? "active" : ""}" data-sidebar-memo-color="${id}" aria-label="${color.label}" title="${color.label}" style="--swatch-color:${color.surface}"></button>`).join("")}</div>
        <div class="sidebar-memo-body">${sidebarMemoItemsHTML()}<small id="sidebar-memo-status">已保存</small></div>
      </section>
      <div class="system-meta"><span title="AHA2 ${escapeHTML(state.system.web_version || state.system.version || "dev")}">AHA2 ${escapeHTML(state.system.web_version || state.system.version || "dev")}</span><span id="system-uptime">${systemUptimeText()}</span></div>
      <div class="owner-block"><button id="owner-avatar" class="avatar" type="button" title="Owner">O</button><div><strong>${escapeHTML(state.auth?.username || "Owner")}</strong><small>${t("owner.signedIn")}</small></div><div class="owner-actions"><button id="advanced-settings" class="icon-button${updateBadgeButtonClass()}" type="button" data-view="advanced" title="${escapeHTML(settingsButtonTitle())}" aria-label="${escapeHTML(settingsButtonTitle())}">${icon("settings")}${updateBadgeMarkup()}</button><button id="logout" class="icon-button" title="${t("owner.logout")}">${icon("logout")}</button></div></div>
    </aside>
    ${taskShell ? "" : `<div id="sidebar-resizer" class="sidebar-resizer" role="separator" aria-label="调整侧栏宽度" aria-orientation="vertical" aria-valuemin="${SIDEBAR_MIN_WIDTH}" aria-valuemax="${SIDEBAR_MAX_WIDTH}" aria-valuenow="${state.sidebarWidth}" tabindex="0" title="拖动调整侧栏宽度，双击恢复默认"></div>`}
    ${taskShell ? (options.taskBand || "") : ""}
    <header class="mobile-header"><div class="brand-lockup"><span class="brand-mark"><img src="/assets/aha-logo.svg" alt=""></span><strong>AHA</strong></div><button id="mobile-context" class="icon-button">${icon("menu")}</button></header>
    <main class="workspace">${resourceStatusHTML()}${onboarding?.bar(state.view, state.selectedTask?.task.id) || ""}${banner()}${content}</main>
    <button type="button" class="command-palette-fab" data-command-palette-open aria-label="${t("palette.ariaLabel")}（${paletteShortcutLabel()}）" title="${t("palette.placeholder")}">${icon("search")}</button>
    <nav class="bottom-nav">${mobileNav.map(([view, glyph, label]) => navButton(view, glyph, label)).join("")}</nav>
  </div>`;
}

function banner(): string {
  const messages = `${state.error ? `<div class="banner error">${escapeHTML(state.error)}</div>` : ""}${state.notice ? `<div class="banner success">${escapeHTML(state.notice)}</div>` : ""}`;
  return `<div class="banner-stack">${messages}</div>`;
}

function resourceStatusHTML(): string {
  const resources = resourcesForView(state.view);
  const failed = resources.filter(key => resourceStates[key].error);
  if (failed.length) return `<div class="app-hydrating resource-error" role="alert"><span>${t("resource.partialFailure")}</span><button type="button" id="retry-view-data">${t("common.retry")}</button></div>`;
  return "";
}

function systemUptimeText(now = Date.now()): string {
  const started = Date.parse(state.system.started_at || "");
  if (!Number.isFinite(started)) return t("uptime.unknown");
  const seconds = Math.max(0, Math.floor((now - started) / 1000));
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  const value = `${days ? t("uptime.days", {count: days}) : ""}${hours ? t("uptime.hours", {count: hours}) : ""}${t("uptime.minutes", {count: minutes})}`;
  return t("uptime.online", {value: value.trim()});
}

function updateSystemUptime(): void {
  const element = document.querySelector<HTMLElement>("#system-uptime");
  if (element) element.textContent = systemUptimeText();
}

function pageHead(title: string, description: string, actions = ""): string {
  return `<header class="page-head"><div><h1>${title}</h1><p>${description}</p></div><div class="actions">${actions}</div></header>`;
}

// Project previews never use the Tasks page's search state. Only the explicit
// full-page action borrows the list controls, restoring the parked result set
// (including its cursor) before leaving that temporary view.
function temporarilyFilterTasks(source: ProjectTaskSource, active: boolean): () => void {
  const projects = state.taskProjectFilters, statuses = state.taskStatusFilters, devices = state.taskDeviceFilters;
  const query = taskSearchQuery, items = taskSearchItems, page = taskSearchPage, scope = taskScope;
  const error = taskSearchError, noMatch = taskLoadMoreNoMatch;
  scheduleTaskSearch.cancel();
  state.taskProjectFilters = new Set([source.project.id]);
  state.taskStatusFilters = new Set(active ? ["active"] : []);
  state.taskDeviceFilters = new Set();
  state.taskOpenFilter = "";
  taskSearchQuery = "";
  resetTaskSearch();
  return () => {
    scheduleTaskSearch.cancel();
    taskSearchVersion++;
    state.taskProjectFilters = projects;
    state.taskStatusFilters = statuses;
    state.taskDeviceFilters = devices;
    state.taskOpenFilter = "";
    taskSearchQuery = query;
    taskSearchItems = items;
    taskSearchPage = {...page, loadingMore: false};
    taskScope = scope;
    taskSearchError = error;
    taskSearchSilent = false;
    taskLoadMoreNoMatch = noMatch;
  };
}

interface ProjectTaskVisit {
  id: number;
  source: ProjectTaskSource;
  workspaceFilterID?: string;
  resume: () => void;
  restoreFilters?: () => void;
  returning?: "drawer" | "tasks";
}
let projectTaskVisit: ProjectTaskVisit | undefined;
let projectVisitID = 0;
let parkedTaskScroll: number | undefined;

function leaveProjectVisit(): void {
  taskBatch = undefined;
  projectTaskVisit?.restoreFilters?.();
  projectTaskVisit = undefined;
}

function returnFromProjectVisit(destination: "drawer" | "tasks" = "drawer"): void {
  if (!projectTaskVisit || projectTaskVisit.returning) return;
  projectTaskVisit.returning = destination;
  history.back();
}

// Use the same URL for the child view. No hashchange, persisted task ID or
// second history entry is needed when the browser or the back button returns.
window.addEventListener("popstate", event => {
  const visit = projectTaskVisit;
  if (!visit || event.state?.projectTaskParent !== visit.id) return;
  history.replaceState(event.state.previous, "");
  cancelTaskOpen();
  stopTaskToolPanels();
  closeEvents();
  clearTaskCardFocusReturn();
  state.selectedTask = null;
  resetTaskSharedControlState();
  if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  leaveProjectVisit();
  if (visit.returning === "tasks") {
    // Native history restores the project's scroll after popstate. Mount the
    // parked list on the next frame so its own position wins.
    requestAnimationFrame(() => {
      if (state.view !== "tasks" || state.selectedTask || projectTaskVisit) return;
      render();
      void refreshTaskSearch();
    });
    return;
  }
  visit.resume();
});

function previewProjectTasks(button: HTMLElement): void {
  const workspaceID = button.dataset.workspaceTasks;
  const workspace = state.workspaces.find(item => item.id === workspaceID);
  if (workspaceID && !workspace) return;
  const project = state.projects.find(item => item.id === (workspace?.project_id || button.dataset.projectTasks));
  if (!project) return;
  const device = workspace?.read_only
    ? t("tasks.mirrorHit", {device: workspace.owner_device_id || t("tasks.unknownDevice")})
    : t("tasks.localHit");
  const source = {project, workspace, title: workspace ? workspace.name + " · " + device : project.name};
  const detail = state.selectedProject;
  const active = button.hasAttribute("data-active-only");
  const selector = workspace
    ? `[data-workspace-tasks="${CSS.escape(workspace.id)}"]`
    : `[data-project-tasks="${CSS.escape(project.id)}"]${active ? "[data-active-only]" : ":not([data-active-only])"}`;
  const top = button.getBoundingClientRect().top;
  const scroll = window.scrollY;
  function restorePosition(): HTMLElement | null {
    const entry = document.querySelector<HTMLElement>(selector);
    window.scrollTo(0, entry ? window.scrollY + entry.getBoundingClientRect().top - top : scroll);
    return entry;
  }
  projectListPage.loaded()?.openProjectTasks(source, active, {
    escapeHTML,
    status: task => `<span class="status ${statusClass(task.status)}">${escapeHTML(taskStatusText(task))}</span>`,
    close: () => {
      flushDeferredRender();
      restorePosition()?.focus({preventScroll: true});
    },
    visit: (activeOnly, reopen, task) => {
      const visit: ProjectTaskVisit = {
        id: ++projectVisitID, source,
        resume() {
          state.view = "projects";
          state.selectedProject = detail && (state.projects.find(item => item.id === detail.id) || detail);
          state.dialogProjectID = detail?.id || "";
          render();
          restorePosition();
          reopen();
        },
      };
      projectTaskVisit = visit;
      history.replaceState({projectTaskParent: visit.id, previous: history.state}, "");
      history.pushState({projectTaskVisit: visit.id}, "");
      if (task) {
        void openTask(task.id, task).catch(error => {
          if (projectTaskVisit !== visit) return;
          setMessage("error", errorText(error));
          returnFromProjectVisit();
        });
      } else {
        visit.workspaceFilterID = source.workspace?.id;
        visit.restoreFilters = temporarilyFilterTasks(source, activeOnly);
        state.view = "tasks";
        state.selectedProject = null;
        render();
        void ensureViewData("tasks").then(() => render());
      }
    },
  });
}

function temporaryTaskBanner(): string {
  if (!projectTaskVisit?.restoreFilters) return "";
  const {project, workspace, title} = projectTaskVisit.source;
  const origin = workspace ? project.name + " / " + title : project.name;
  let scope = t("projects.workspaceOnly");
  if (!projectTaskVisit.workspaceFilterID) {
    const selected = state.taskProjectFilters;
    let projects = t("tasks.filter.project.all");
    if (selected.size === 1) {
      const [id] = selected;
      projects = state.projects.find(item => item.id === id)?.name || id;
    } else if (selected.size > 1) {
      projects = t("projects.selectedProjects", {count: selected.size});
    }
    scope = t("projects.anyWorkspace", {projects});
  }
  return `<div class="task-filter-hint project-task-return">
    <span data-i18n-ignore>${escapeHTML(t("projects.temporary", {origin}))}<br>${escapeHTML(scope)}</span>
    <button type="button" data-project-return>${t("projects.return")}</button>
    <button type="button" data-project-restore>${t("projects.restore")}</button>
  </div>`;
}

function projectsView(): string {
  const page = projectListPage.loaded();
  if (!page) {
    void projectListPage.load();
    return shell(lazyPageState(projectListPage));
  }
  return shell(page.renderProjectList({
    projects: state.projects, workspaces: state.workspaces, activeTaskCount: projectActiveTaskCount, knowledgeCount: projectKnowledgeCount,
    isSystemProject, projectTypeLabel, escapeHTML, workspaceEntryHTML,
    header: pageHead("项目", "管理逻辑 Project，点开项目配置其 Workspace。", `<button data-dialog="project">${icon("plus")}新建项目</button>`),
    form: projectDialog(), pagination: loadMoreHTML("projects"),
  }));
}

function projectDetailView(project: Project): string {
  const workspaces = state.workspaces.filter(item => item.project_id === project.id);
  const counts = state.projects.find(item => item.id === project.id) || project;
  const archived = project.channel_retired === true;
  const system = isSystemProject(project);
  const page = projectListPage.loaded();
  if (!page) {
    void projectListPage.load();
    return shell(lazyPageState(projectListPage));
  }
  const rows = page.renderProjectWorkspaceRows(workspaces, archived, escapeHTML, canCreateInProject(project));
  return shell(`<section class="page">
    <header class="page-head"><div><button id="back-projects" class="back-link">← 返回项目列表</button><h1>${escapeHTML(project.name)}${archived ? ` <span class="status warn">已归档</span>` : system ? ` <span class="status warn">系统托管</span>` : ""}</h1><p>${projectTypeLabel(project.project_type)}${project.repository_identity ? ` · ${escapeHTML(project.repository_identity)}` : ""}${project.project_type === "git" && project.default_branch ? ` · 默认分支 ${escapeHTML(project.default_branch)}` : ""}${archived ? " · 渠道宿主历史只读" : ""}</p></div><div class="actions">${archived ? `<button type="button" data-channel-project-export="${escapeHTML(project.channel_instance_id || "")}">导出归档</button><button id="delete-project" class="danger">${icon("close")}永久删除</button>` : `<button data-dialog="workspace">${icon("plus")}添加 Workspace</button>${system ? "" : `<button type="button" data-edit-project-detail="${project.id}" class="icon-button" title="编辑项目">${icon("edit")}</button><button id="delete-project" class="danger">${icon("close")}删除项目</button>`}`}</div></header>
    <div class="metrics">
      <div><small>Workspace</small><strong>${workspaces.length}</strong></div>
      <button type="button" aria-haspopup="dialog" data-project-tasks="${escapeHTML(project.id)}"><small>${t("projects.taskLabel")}</small><strong>${counts.task_count ?? 0}${icon("chevron-right")}</strong></button>
      <button type="button" aria-haspopup="dialog" data-project-tasks="${escapeHTML(project.id)}" data-active-only><small>活动任务</small><strong>${counts.active_task_count ?? 0}${icon("chevron-right")}</strong></button>
      <div><small>Ready</small><strong>${workspaces.filter(item => item.health === "ready").length}</strong></div>
    </div>
    <div class="panel project-workspaces"><div class="panel-head"><strong>Workspaces</strong><span>${t("flow.ready")}</span></div>${rows || `<div class="empty">${archived ? tr("暂无 Workspace") : `<button type="button" data-dialog="workspace">${t("flow.first")}</button>`}</div>`}</div>
    ${workspaceDialog()}${workspaceTakeoverDialog()}${projectDialog()}
  </section>`);
}

function projectDialog(): string {
  return `<dialog id="project-dialog"><form id="project-form" method="dialog"><div class="dialog-head"><h2>新建项目</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><input type="hidden" id="project-edit-id" name="project_edit_id" value=""><label>名称<input name="name" id="project-name" required></label><label>描述<textarea name="description" id="project-desc"></textarea></label><label>项目类型<select name="project_type" id="project-type"><option value="folder">普通文件夹</option><option value="git">Git 仓库</option></select></label><div class="git-fields" style="display:none"><label>Git Repository Identity<input name="repository_identity" id="project-repo" placeholder="可选：remote URL"></label><label>默认分支<input name="default_branch" id="project-branch" value="main"></label></div><div class="dialog-actions"><button type="button" data-close>取消</button><button class="primary" value="default">创建项目</button></div></form></dialog>`;
}

function workspaceDialog(): string {
  return `<dialog id="workspace-dialog"><form id="workspace-form" method="dialog">
    <div class="dialog-head"><h2>添加 Workspace</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div>
    <input type="hidden" id="ws-edit-id" name="ws_edit_id" value="">
    <label>项目<select name="project_id" id="ws-project">${state.projects.filter(item => !item.channel_retired).map(item => `<option value="${item.id}" ${item.id === state.dialogProjectID ? "selected" : ""}>${escapeHTML(item.name)}</option>`).join("")}</select></label>
    <label>名称<input name="name" id="ws-name" value="本地开发" required></label>
    <div class="two"><label>位置<select name="locality" id="ws-locality"><option value="local">本地</option><option value="remote">远程</option></select></label><label>Transport<select name="transport" id="ws-transport"></select></label></div>
    <label><span id="ws-path-label">Root Path</span><input name="root_path" id="ws-root-path" placeholder="E:\project 或 /home/user/project" required></label>
    <div id="ws-folders"><small>${t("flow.pathHint")}</small>
      <details><summary>${t("flow.choose")}</summary><div data-folder-options></div></details>
    </div>
    <div class="wsl-fields" style="display:none"><label>WSL Distro<select name="distro" id="ws-distro"></select></label><div class="field-help">Root Path 填 WSL 内的路径，如 /home/user/project</div></div>
    <div class="ssh-fields" style="display:none"><div class="two"><label>SSH Host<input name="ssh_host" placeholder="192.168.1.10"></label><label>SSH User<input name="ssh_user" placeholder="root"></label></div><div class="two"><label>SSH Port<input name="ssh_port" type="number" min="1" max="65535" value="22"></label><label>SSH 登录方式<select name="ssh_auth"><option value="auto">自动（有密码时优先密码）</option><option value="password">密码</option><option value="key">Key (~/.ssh)</option></select></label></div><label>登录密码<input name="ssh_password" type="password" autocomplete="new-password" placeholder="可选"></label><label class="workspace-clear-secret"><input name="clear_ssh_password" type="checkbox">清除已保存密码</label><div class="field-help">密码保存在 Secret Store；编辑时留空会保留原密码。</div></div>
    <div class="workspace-agent-api-status-block"><strong>Agent API</strong><span class="workspace-agent-api-status">保存后由 AHA 自动选择连接方式。</span><div class="field-help">AHA 自动选择：SSH 工作区优先走 SSH stdio（自动准备并复用 helper），失败后回退 SSH 反向隧道，再回退局域网；WSL 工作区使用 localhost。排障用的手动覆盖在“高级设置 → 其他设置”中。</div></div>
    <div class="dialog-actions"><button type="button" data-close>取消</button><button class="primary" value="default">添加 Workspace</button></div>
  </form></dialog>`;
}

const PROVIDER_PAGE_SIZE = 5;
const CODEX_ACCOUNT_PAGE_SIZE = 3;
let modelSearchRenderTimer: number | null = null;

function filteredModels(): Model[] {
  return state.models.filter(item => (!state.modelProviderFilter || item.provider_id === state.modelProviderFilter) && textMatchesQuery([
    item.display_name,
    item.wire_model,
    item.provider_name,
    item.provider_id,
    item.backend,
    backendProtocolLabel(item),
  ], state.modelSearch));
}

function scheduleModelPageRender(): void {
  if (modelSearchRenderTimer !== null) window.clearTimeout(modelSearchRenderTimer);
  modelSearchRenderTimer = window.setTimeout(() => {
    modelSearchRenderTimer = null;
    refreshModelResults();
  }, 120);
}

function selectedModelIDs(): string[] {
  const live = new Set(state.models.map(item => item.id));
  return [...state.modelSelected].filter(id => live.has(id));
}

function currentModelPage(): ReturnType<typeof buildModelPage> {
  return buildModelPage(filteredModels(), state.modelPage, MODEL_PAGE_SIZE);
}

function modelRowHTML(item: Model): string {
  const selected = state.modelSelected.has(item.id);
  const title = item.wire_model ? `${item.display_name} · ${item.wire_model}` : item.display_name;
  const protocol = backendProtocolLabel(item).split(".").at(-1);
  const shortProtocol = protocol === "messages" ? "Messages" : protocol === "chat" ? "Chat" : "Responses";
  const wire = item.wire_model && item.wire_model !== item.display_name
    ? `<small class="model-wire-id" title="${escapeHTML(item.wire_model)}">${escapeHTML(item.wire_model)}</small>` : "";
  return `<tr class="model-row" data-model-card="${escapeHTML(item.id)}"><td class="model-select-cell"><input type="checkbox" data-select-model="${escapeHTML(item.id)}" ${selected ? "checked" : ""} aria-label="选择 ${escapeHTML(item.display_name)}"></td><td class="model-name-cell"><strong title="${escapeHTML(title)}"><span class="model-name-text">${escapeHTML(item.display_name)}</span>${modelSupportsImage(item) ? '<span class="capability-badge">图片</span>' : ''}</strong><div class="model-row-meta">${modelBackendBadge(item.backend)}<span>${shortProtocol}</span>${wire}</div></td><td class="model-actions-cell"><div class="model-row-actions"><div class="model-health-cell">${renderModelHealthCell(item.id, state.modelHealth[item.id])}</div><div class="row-actions"><button type="button" data-edit-model="${item.id}" class="icon-button" title="编辑模型">${icon("edit")}</button><button type="button" data-delete-model="${item.id}" class="icon-button" title="删除模型">${icon("close")}</button></div></div></td></tr>`;
}

function modelGroupRowsHTML(group: ReturnType<typeof buildModelPage>["groups"][number]): string {
  const groupIDs = group.items.map(item => item.id);
  const groupAllSelected = modelSelectionState(state.modelSelected, groupIDs) === "all";
  const count = group.total > group.items.length
    ? `共 ${group.total} 个 · 本页 ${group.items.length} 个`
    : `共 ${group.total} 个`;
  return `<tr class="model-group-row" data-model-group="${escapeHTML(group.providerId)}"><td class="model-select-cell"><input type="checkbox" data-select-model-group="${escapeHTML(group.providerId)}" ${groupAllSelected ? "checked" : ""} aria-label="全选本页分组 ${escapeHTML(group.providerName)}"><span class="model-group-select-label">全选本页</span></td><td colspan="2" class="model-group-title"><strong>${escapeHTML(group.providerName)}</strong><span class="model-group-count">${count}</span></td></tr>${group.items.map(modelRowHTML).join("")}`;
}

function modelResultsHTML(): string {
  const visibleModels = filteredModels();
  const modelPage = buildModelPage(visibleModels, state.modelPage, MODEL_PAGE_SIZE);
  const pageAllSelected = modelSelectionState(state.modelSelected, modelPage.pageIDs) === "all";
  const groups = modelPage.groups.map(modelGroupRowsHTML).join("");
  const modelEmpty = state.models.length === 0 ? "在对应供应商的行内点击「添加模型」。" : "没有匹配的模型。";
  const modelTotal = (state.modelSearch.trim() || state.modelProviderFilter)
    ? `匹配 ${visibleModels.length} / 共 ${state.models.length} 个`
    : `共 ${state.models.length} 个`;
  return `${modelBatchBarHTML(selectedModelIDs().length)}<div class="table-wrap models-table-wrap"><table class="models-table"><thead><tr><th class="model-select-cell"><input type="checkbox" data-select-models-page ${pageAllSelected ? "checked" : ""} aria-label="全选本页模型"><span class="model-page-select-label">全选本页</span></th><th>模型</th><th class="model-actions-head">操作</th></tr></thead><tbody>${groups || `<tr><td colspan="3">${modelEmpty}</td></tr>`}</tbody></table></div>${paginationHTML("models", modelPage.slice, modelTotal)}`;
}

function batchCheckSelectedModels(): void {
  const ids = selectedModelIDs();
  if (!ids.length) return;
  // Each model keeps its own row state; a rejection is recorded on that row and
  // the bounded worker pool continues with the remaining models.
  void runModelHealthChecks(state, ids, async modelID => (await api.checkModelHealth(modelID)).health, refreshModelResults);
}

function batchDeleteSelectedModels(button: HTMLElement | null): void {
  const ids = selectedModelIDs();
  if (!ids.length) {
    state.modelSelected.clear();
    refreshModelResults();
    return;
  }
  if (!window.confirm(`提交批量删除 ${ids.length} 个模型的审批？批准后才会全部删除。`)) return;
  void runWithFeedback(button, "提交中", async () => {
    await api.requestBatchDeleteModels(ids);
    state.modelSelected.clear();
    setMessage("notice", `已创建 1 张批量删除审批（${ids.length} 个模型）。请在「宠物工作台 → 审批」批准后执行。`);
    await loadAll();
    render();
  });
}

// Search results must not go through render(): the global render defers while
// a text input is focused. Replace only the results region so the search box
// and its focus (and caret) stay intact while typing.
function refreshModelResults(): void {
  const container = document.querySelector<HTMLElement>("#model-results");
  if (container) {
    container.innerHTML = modelResultsHTML();
    syncModelSelectionIndicators(container);
  }
}

// The rendered checked attributes only cover "all"; a partial selection is the
// browser's indeterminate state, which markup cannot express.
function syncModelSelectionIndicators(container: HTMLElement): void {
  const page = currentModelPage();
  const pageBox = container.querySelector<HTMLInputElement>("[data-select-models-page]");
  if (pageBox) {
    const indicator = modelSelectionIndicator(state.modelSelected, page.pageIDs);
    pageBox.checked = indicator.checked;
    pageBox.indeterminate = indicator.indeterminate;
  }
  container.querySelectorAll<HTMLInputElement>("[data-select-model-group]").forEach(box => {
    const group = page.groups.find(item => item.providerId === box.dataset.selectModelGroup);
    const indicator = modelSelectionIndicator(state.modelSelected, group ? group.items.map(item => item.id) : []);
    box.checked = indicator.checked;
    box.indeterminate = indicator.indeterminate;
  });
}

const MODEL_EDIT_EFFORTS = ["low", "medium", "high", "xhigh", "max"];

function syncModelEditWireOptions(current?: string): void {
  const backend = document.querySelector<HTMLSelectElement>("#model-edit-backend")?.value || "";
  const select = document.querySelector<HTMLSelectElement>("#model-edit-wire");
  if (!select) return;
  const preferred = persistedWireValue(current ?? select.value);
  const options = modelWireOptions(backend);
  select.innerHTML = options.map(option => `<option value="${persistedWireValue(option.value)}">${option.label}</option>`).join("");
  if (options.some(option => persistedWireValue(option.value) === preferred)) select.value = preferred;
  select.disabled = options.length === 1;
}

function saveModelFromDialog(button: HTMLButtonElement): void {
  const dialog = button.closest("dialog");
  const id = button.dataset.modelId;
  if (!dialog || !id || dialog.dataset.modelSaving) return;
  const nameInput = dialog.querySelector<HTMLInputElement>("#model-edit-name")!;
  const wireModelInput = dialog.querySelector<HTMLInputElement>("#model-edit-wire-model")!;
  const displayName = nameInput.value.trim();
  const wireModel = wireModelInput.value.trim();
  modelDialogMessage("model-edit-error", "");
  setModelFormFieldError(nameInput, displayName ? "" : tr("请填写显示名称"));
  setModelFormFieldError(wireModelInput, wireModel ? "" : tr("请填写模型 ID"));
  if (!displayName || !wireModel) {
    (displayName ? wireModelInput : nameInput).focus();
    return;
  }
  const payload = {
    display_name: displayName,
    wire_model: wireModel,
    wire_api: dialog.querySelector<HTMLSelectElement>("#model-edit-wire")!.value,
    backend: dialog.querySelector<HTMLSelectElement>("#model-edit-backend")!.value,
    context_window: Number(dialog.querySelector<HTMLInputElement>("#model-edit-context")!.value),
    max_output_tokens: Number(dialog.querySelector<HTMLInputElement>("#model-edit-maxout")!.value),
    auto_compact_window: Number(dialog.querySelector<HTMLInputElement>("#model-edit-compact")!.value),
    default_reasoning_effort: dialog.querySelector<HTMLSelectElement>("#model-edit-effort")!.value,
    supports_image_input: dialog.querySelector<HTMLInputElement>("#model-edit-image")!.checked,
  };
  void runWithFeedback(button, tr("保存中"), async () => {
    dialog.dataset.modelSaving = "true";
    try {
      const {model} = await api.updateModel(id, payload);
      state.models = state.models.map(item => item.id === id ? {...item, ...model} : item);
      forgetModelHealth(id);
      dialog.close();
      setMessage("notice", "模型已更新");
      void loadResource("env", true, async () => { state.envGroups = (await api.envGroups()).env_groups || []; });
    } finally {
      delete dialog.dataset.modelSaving;
    }
  }, message => modelDialogMessage("model-edit-error", message));
}

function openEditModelDialog(id: string): void {
  const model = state.models.find(item => item.id === id);
  if (!model) return;
  const nameInput = document.querySelector<HTMLInputElement>("#model-edit-name");
  const backendInput = document.querySelector<HTMLSelectElement>("#model-edit-backend");
  const effortInput = document.querySelector<HTMLSelectElement>("#model-edit-effort");
  const contextInput = document.querySelector<HTMLInputElement>("#model-edit-context");
  const maxoutInput = document.querySelector<HTMLInputElement>("#model-edit-maxout");
  const compactInput = document.querySelector<HTMLInputElement>("#model-edit-compact");
  const imageInput = document.querySelector<HTMLInputElement>("#model-edit-image");
  if (nameInput) nameInput.value = model.display_name;
  const wireModelInput = document.querySelector<HTMLInputElement>("#model-edit-wire-model");
  if (wireModelInput) wireModelInput.value = model.wire_model || "";
  if (backendInput) backendInput.value = model.backend;
  syncModelEditWireOptions(model.wire_api);
  if (effortInput) {
    const effort = model.default_reasoning_effort || "";
    // A model that declares its tiers offers exactly those (plus a stored one).
    const efforts = modelEditEffortOptions(MODEL_EDIT_EFFORTS, model.capabilities?.reasoning_efforts, effort);
    effortInput.replaceChildren(new Option(tr("继承默认"), ""), ...efforts.map(value => new Option(value, value)));
    effortInput.value = effort;
  }
  setModelFormFieldError(nameInput, "");
  setModelFormFieldError(wireModelInput, "");
  modelDialogMessage("model-edit-error", "");
  if (contextInput) contextInput.value = String(model.context_window || 0);
  if (maxoutInput) maxoutInput.value = String(model.max_output_tokens || 0);
  if (compactInput) compactInput.value = String(model.auto_compact_window || 0);
  if (imageInput) imageInput.checked = modelSupportsImage(model);
  (document.querySelector<HTMLDialogElement>("#model-edit-dialog"))?.showModal();
  document.querySelector<HTMLElement>("#save-model-edit")?.setAttribute("data-model-id", id);
}

// checkModelHealthByID runs one model row's health check. Progress and the
// result stay in that row: other rows keep their own state and stay clickable,
// and a failure must not raise a global error banner. The state machine lives in
// model_health.ts so clearing and request generations are behavior-tested.
async function checkModelHealthByID(id: string): Promise<void> {
  await runModelHealthCheck(state, id, async modelID => (await api.checkModelHealth(modelID)).health, refreshModelResults);
}

// forgetModelHealth clears one model's result and invalidates any request that
// is still in flight for it.
function forgetModelHealth(id: string): void {
  clearModelHealth(state, id);
}

// forgetAllModelHealth is for Provider changes and forced reloads, where the
// stored credential or endpoint can change for every model at once.
function forgetAllModelHealth(): void {
  clearAllModelHealth(state);
}

function deleteModelByID(id: string, button: HTMLElement | null): void {
  if (!id) return;
  if (!window.confirm("删除该模型？使用此模型的任务会暂停输入，进入任务后可重新选择模型。")) return;
  void runWithFeedback(button, "删除中", async () => {
    await api.deleteModel(id);
    forgetModelHealth(id);
    state.modelSelected.delete(id);
    setMessage("notice", "模型已删除");
    await loadAll();
    render();
  });
}

const mountedModelDialogs = new WeakMap<HTMLElement, ModelAddDialog>();

async function prepareModelAddDialog(retry = false): Promise<ModelAddDialog | null> {
  const module = await (retry ? modelAddPage.retry() : modelAddPage.load());
  const slot = document.querySelector<HTMLElement>("#model-add-slot");
  if (!slot || !module) return null;
  const mounted = mountedModelDialogs.get(slot);
  if (mounted) return mounted;
  const dialog = module.mountModelAddDialog(slot, {
    providers: () => state.providers,
    models: () => state.models,
    escapeHTML,
    onCreated: (created, health, providerID, anthropicBaseURL) => {
      const createdIDs = new Set(created.map(model => model.id));
      const providerName = state.providers.find(provider => provider.id === providerID)?.name;
      state.models = [...state.models.filter(model => !createdIDs.has(model.id)),
        ...created.map(model => ({...model, provider_name: providerName}))];
      Object.assign(state.modelHealth, health);
      if (anthropicBaseURL) {
        state.providers = state.providers.map(provider => provider.id === providerID
          ? {...provider, anthropic_base_url: anthropicBaseURL} : provider);
      }
      refreshModelResults();
      void loadResource("env", true, async () => { state.envGroups = (await api.envGroups()).env_groups || []; });
    },
    onReload: models => {
      state.models = models;
      refreshModelResults();
    },
  });
  mountedModelDialogs.set(slot, dialog);
  return dialog;
}

function openModelDialog(providerID?: string): void {
  const slot = document.querySelector<HTMLElement>("#model-add-slot");
  if (!slot) return;
  const mounted = mountedModelDialogs.get(slot);
  if (mounted) {
    mounted.open(providerID);
    return;
  }
  void prepareModelAddDialog(true).then(dialog => {
    if (dialog) dialog.open(providerID);
    else if (slot.isConnected) setMessage("error", modelAddPage.error() || t("chunk.error"));
  });
}

function modelDialogMessage(id: string, message: string): void {
  const element = document.getElementById(id);
  if (!element) return;
  element.textContent = message;
  element.hidden = !message;
}

function modelsView(): string {
  const providerPage = paginateItems(state.providers, state.providerPage, PROVIDER_PAGE_SIZE);
  const providers = providerPage.items.map(item => {
    const id = escapeHTML(item.id);
    const active = state.modelProviderFilter === item.id;
    return `<article class="list-row provider-row${active ? " active" : ""}" data-provider-row="${id}">
      <button type="button" class="item-title provider-filter" data-filter-provider="${id}" aria-pressed="${active}" title="${escapeHTML(t("models.filterProvider"))}">${icon("server")}<span><strong>${escapeHTML(item.name)}</strong><small>${escapeHTML(item.base_url || item.id)}</small></span></button>
      <span class="status ${item.credential_configured ? "good" : "warn"}">${t(item.credential_configured ? "models.keyReady" : "models.keyMissing")}</span>
      <span class="row-actions"><button type="button" data-add-provider-models="${id}">${icon("plus")}添加模型</button><button type="button" data-edit-provider="${id}" class="icon-button" title="编辑 Provider" aria-label="编辑 Provider">${icon("edit")}</button><button type="button" data-delete-provider="${id}" class="icon-button" title="删除 Provider" aria-label="删除 Provider">${icon("close")}</button></span>
    </article>`;
  }).join("");
  const codexPage = paginateItems(state.codexAccounts, state.codexAccountPage, CODEX_ACCOUNT_PAGE_SIZE);
  return shell(`<section class="page models-page">
    ${pageHead(t("nav.models"), t("models.subtitle"))}
    ${backendsPanelHTML()}
    <div class="provider-layout">
      <div class="provider-sidebar">
        ${renderCodexAccounts(codexPage.items, paginationHTML("codex-accounts", codexPage))}
        ${renderAgyAccounts(state.agyAccounts, state.agyLocalLogin)}
        ${claudeAccountsPage.loaded()?.renderClaudeAccounts(state.claudeAccounts) ?? lazyPageState(claudeAccountsPage)}
      </div>
      <div class="provider-main">
        <section class="panel provider-panel"><div class="panel-head"><strong>${t("models.providers")}</strong><button data-dialog="provider">${icon("plus")}添加 Provider</button></div>${providers || `<div class="empty">先添加 Provider（API Base URL + API Key）。</div>`}${paginationHTML("providers", providerPage)}</section>
        <section class="panel model-panel"><div class="panel-head"><strong>${t("nav.models")}</strong><input id="model-search" name="model-query" class="model-search" type="search" autocomplete="off" data-1p-ignore="true" data-lpignore="true" data-bwignore="true" spellcheck="false" readonly placeholder="${escapeHTML(t("models.searchPlaceholder"))}" aria-label="${escapeHTML(t("models.searchPlaceholder"))}" value="${escapeHTML(state.modelSearch)}"></div><div id="model-results">${modelResultsHTML()}</div></section>
      </div>
    </div>
    ${providerDialog()}<div id="model-add-slot"></div>${editModelDialog()}
  </section>`);
}

const uiScaleOptions = ["auto", "100", "125", "150", "175", "200"];
// Text-only size, independent of the interface scale; ui-scale.js applies it.
const fontScaleOptions = ["100", "110", "120", "130", "150", "175", "200"];

function advancedSettingsView(): string {
  if (!systemUpdatePage.loaded()) void systemUpdatePage.load();
  const perfPanelOn = isPerfPanelOn();
  const language = normalizeLanguagePreference(state.generalSettings.language);
  return advancedSubview(`<section class="page advanced-settings-page advanced-settings-home">
    <header class="page-head"><div><h1>${t("settings.general")}</h1><p>${t("advanced.subtitle")}</p></div><button type="button" data-onboarding-return>${t("onboarding.open")}</button></header>
    <section id="system-update" class="panel system-update-panel">${systemUpdatePage.loaded() ? "" : lazyPageState(systemUpdatePage)}</section>
    <section class="panel language-settings-panel">
      <div class="language-settings-copy">${icon("settings")}<div><strong>${t("language.title")}</strong><small>${t("language.desc")}</small></div></div>
      <div class="language-settings-field"><label class="language-settings-control"><span>${t("language.select")}</span><select id="language-setting">
        <option value="auto" ${language === "auto" ? "selected" : ""}>${t("language.auto")}</option>
        <option value="zh-CN" ${language === "zh-CN" ? "selected" : ""}>${t("language.zh")}</option>
        <option value="en-US" ${language === "en-US" ? "selected" : ""}>${t("language.en")}</option>
      </select></label>
      <p class="field-help">${t("language.note")}</p></div>
    </section>
    <section class="panel language-settings-panel desktop-scale">
      <div class="language-settings-copy">${icon("monitor")}<strong>${t("settings.appearance")}</strong></div>
      <div class="language-settings-field desktop-scale"><label class="language-settings-control"><span>${t("uiScale.title")}</span><select id="ui-scale-setting">
        ${uiScaleOptions.map(value => `<option value="${value}" ${(document.documentElement.dataset.uiScalePreference || "auto") === value ? "selected" : ""}>${value === "auto" ? t("language.auto") : value + "%"}</option>`).join("")}
      </select></label>
      <p class="field-help">${t("uiScale.note")}</p></div>
      <div class="language-settings-field desktop-scale"><label class="language-settings-control"><span>${t("fontScale.title")}</span><select id="font-scale-setting">
        ${fontScaleOptions.map(value => `<option value="${value}" ${(document.documentElement.dataset.fontScalePreference || "100") === value ? "selected" : ""}>${t(`fontScale.${value}`)}</option>`).join("")}
      </select></label>
      <p class="field-help">${t("fontScale.note")}</p></div>
    </section>
    <section class="panel spaced account-security-panel perf-panel-settings-panel">
      <div class="panel-head"><strong>${t("settings.debug")}</strong><span id="perf-panel-status">${perfPanelOn ? "已开启" : "已关闭"}</span></div>
      <div class="perf-preference">
        <label class="security-setting-toggle"><input id="perf-panel-setting" name="perf_panel" type="checkbox" ${perfPanelOn ? "checked" : ""}><span><strong>显示性能面板</strong><small>开启后显示 API/首屏耗时面板；关闭后立即隐藏。</small></span></label>
        <p class="field-help">${t("settings.perfNote")}</p>
      </div>
    </section>
  </section>`);
}

function formatDataSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${value >= 100 || unit === 0 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`;
}

function dataCategoryText(category: {id: string; label: string; note?: string}, field: "label" | "note"): string {
  const key = `data.category.${category.id}${field === "note" ? ".note" : ""}`;
  const translated = t(key);
  if (translated !== key) return translated;
  return field === "note" ? (category.note || "") : category.label;
}

// A preview request can outlive the dialog (Owner closes it or reopens). The
// controller only lets the newest request write state, so a slow response
// never reopens a closed dialog or overwrites a newer retry.
const dataBackupPreviewRequest = createLatestRequest<DataBackupPreview>({
  load: () => api.previewBackupCleanup().then(result => result.preview),
  onResolve: preview => { state.dataBackupPreview = preview; },
  // Keep the dialog open with a retry action. Closing it here would hide the
  // only explanation for a failed scan.
  onError: message => { state.dataBackupError = message; },
  onSettled: () => refreshBackupDialog(),
});

function requestBackupPreview(): void {
  state.dataBackupPreview = null;
  state.dataBackupError = "";
  refreshBackupDialog();
  dataBackupPreviewRequest.start();
}

// Global render() deliberately defers while a modal dialog is open. Dialog
// state (preview, plan, error) must therefore be refreshed in place; otherwise
// the dialog would stay on "reading" forever. The helpers below replace only
// the dialog body and rebind the buttons inside it.
function updateOpenDialogBody(selector: string, html: string): HTMLDialogElement | null {
  const dialog = document.querySelector<HTMLDialogElement>(selector);
  const body = dialog?.querySelector<HTMLElement>(".data-db-dialog-body");
  if (!dialog?.open || !body) return null;
  body.innerHTML = html;
  return dialog;
}

function dataBackupDialog(): string {
  return `<dialog class="data-db-dialog" data-backup-dialog aria-labelledby="data-backup-title">
    <header class="data-db-dialog-head">
      <strong id="data-backup-title">${t("data.cleanBackups")}</strong>
      <button type="button" class="icon-button" data-backup-close aria-label="${t("data.db.close")}">×</button>
    </header>
    <div class="data-db-dialog-body">${dataBackupDialogBody()}</div>
  </dialog>`;
}

function refreshBackupDialog(): void {
  const dialog = updateOpenDialogBody("[data-backup-dialog]", dataBackupDialogBody());
  if (!dialog) {
    render();
    return;
  }
  bindBackupDialogBodyActions(dialog);
}

function dataBackupDialogBody(): string {
  const preview = state.dataBackupPreview;
  let body = `<p class="field-help">${t("data.backupsReading")}</p>`;
  if (state.dataBackupError) {
    body = `<p class="form-error" data-backup-error>${escapeHTML(t("data.backupsError", {message: state.dataBackupError}))}</p>
      <div class="data-cleanup-actions">
        <button type="button" data-backup-retry>${t("data.backupsRetry")}</button>
      </div>`;
  } else if (preview) {
    if (preview.candidates.length === 0) {
      body = `<p class="data-cleanup-note">${t("data.backupsNone")}</p>`;
    } else {
      const retained = preview.retained
        ? `<p class="field-help">${escapeHTML(t("data.backupsRetained", {name: preview.retained.name, size: formatDataSize(preview.retained.bytes)}))}</p>`
        : "";
      body = `<p class="data-cleanup-note">${escapeHTML(t("data.backupsPreviewIntro", {keep: preview.keep}))}</p>
        ${retained}
        <p>${escapeHTML(t("data.backupsCandidates", {count: preview.candidates.length, size: formatDataSize(preview.freed_bytes)}))}</p>
        <ul class="data-backup-list">${preview.candidates.map(item => `<li><code>${escapeHTML(item.name)}</code><span class="field-help">${formatDataSize(item.bytes)}</span></li>`).join("")}</ul>
        <div class="data-cleanup-actions">
          <button type="button" class="danger" data-backup-confirm ${state.dataBackupBusy ? "disabled" : ""}>${t("data.backupsConfirm")}</button>
        </div>`;
    }
  }
  return body;
}

function dataManagementView(): string {
  const inventory = state.dataInventory;
  const busy = state.dataInventoryLoading || state.dataRetention.loading;
  const cleaning = state.dataBackupBusy || state.dataLogsBusy;
  const directory = inventory?.data_dir || state.system.data_dir;
  const placeholder = state.dataInventoryError || inventory
    ? "—" : `<div class="data-scan" role="status">${t("settings.scanning")}</div>`;
  const rows = inventory
    ? inventory.categories.map(category => {
      const cleanup = category.id === "backups"
        ? `<button type="button" data-data-cleanup="backups" ${cleaning || state.dataInventoryLoading || category.bytes === 0 || (inventory?.backup_count ?? 0) <= 1 ? "disabled" : ""}>${t("data.cleanBackups")}</button>`
        : category.id === "logs"
          ? `<button type="button" data-data-cleanup="logs" ${cleaning || state.dataInventoryLoading || category.bytes === 0 ? "disabled" : ""}>${t(state.dataLogsBusy ? "data.cleaning" : "data.cleanLogs")}</button>`
          // Offline compaction belongs beside the other cleanup entries, not
          // on the database-details card below. The dialog only explains the
          // steps and prints the CLI command; it never starts a VACUUM.
          : category.id === "database"
            ? `<button type="button" data-db-offline-compact>${t("data.db.offlineCompact")}</button>`
            : `<span class="field-help">${t("common.readOnly")}</span>`;
      const note = dataCategoryText(category, "note");
      return `<tr>
        <td><div class="data-category"><strong>${escapeHTML(dataCategoryText(category, "label"))}</strong>${note ? `<small class="field-help">${escapeHTML(note)}</small>` : ""}</div></td>
        <td class="data-size">${formatDataSize(category.bytes)}</td>
        <td>${cleanup}</td>
      </tr>`;
    }).join("")
    : "";
  return advancedSubview(`<section class="page data-management-page">
    <header class="page-head"><div><h1>${t("data.title")}</h1><p>${t("data.subtitle")}</p></div><button type="button" data-data-refresh ${busy || cleaning ? "disabled" : ""}>${busy ? `${icon("spinner", true)}${t("common.loading")}` : t("common.refresh")}</button></header>
    ${state.dataInventoryError ? `<div class="security-warning active">${escapeHTML(state.dataInventoryError)}</div>` : ""}
    <section class="panel data-summary">
      <div><span class="field-help">${t("data.dataDir")}</span><code>${escapeHTML(directory || (state.dataInventoryError ? "—" : t("common.loading")))}</code></div>
      <strong>${inventory ? formatDataSize(inventory.total_bytes) : "—"}</strong>
    </section>
    <section class="panel spaced">
      <div class="panel-head"><strong>${t("data.details")}</strong><small class="field-help">${t("data.detailsNote")}</small></div>
      <div class="table-wrap"><table class="data-table"><thead><tr><th>${t("data.category")}</th><th>${t("data.size")}</th><th>${t("data.safeAction")}</th></tr></thead><tbody>${rows || `<tr><td colspan="3" class="field-help">${placeholder}</td></tr>`}</tbody></table></div>
    </section>
    ${dataBackupDialog()}
    ${renderDatabasePanel(state.dataRetention)}
    <section class="panel spaced">
      <div class="panel-head"><strong>${t("data.cleanupScope")}</strong></div>
      <div class="data-cleanup-note"><p class="field-help">${t("data.cleanupScopeBody")}</p></div>
    </section>
  </section>`);
}

// Per size field, kept across re-renders: one PUT at a time, so the server
// ends with the newest choice. A choice made meanwhile is applied at once and
// sent when the current PUT settles; only a failure of the newest choice goes
// back to the value the server last confirmed.
const scaleSaves: Record<string, {target: string; confirmed: string; busy?: boolean}> = {};

function bindLanguageSetting(): void {
  // Both sizes are saved on the server (desktop only; the fields are hidden
  // on mobile). A choice applies at once through ui-scale.js, which rereads
  // the dataset on resize.
  for (const [name, key, field] of [["ui-scale", "uiScalePreference", "ui_scale"], ["font-scale", "fontScalePreference", "font_scale"]] as const) {
    const root = document.documentElement.dataset;
    const apply = (next: string) => {
      root[key] = next;
      const select = document.querySelector<HTMLSelectElement>(`#${name}-setting`);
      if (select) select.value = next;
      window.dispatchEvent(new Event("resize"));
    };
    const send = (save: typeof scaleSaves[string]) => {
      const value = save.target;
      save.busy = true;
      void api.updateGeneralSettings({[field]: value}).then(result => {
        // Only this size: the reply may predate a newer language choice.
        state.generalSettings = {...state.generalSettings, [field]: save.confirmed = result.general[field] || value};
        if (save.target === value && state.view === "advanced") setMessage("notice", t("settings.scaleSaved"));
      }, (error: unknown) => {
        if (save.target !== value) return;
        apply(save.confirmed);
        setMessage("error", `${t("scale.saveFailed")}: ${error instanceof Error ? error.message : error}`);
      }).finally(() => {
        save.busy = false;
        if (save.target !== value) send(save);
      });
    };
    document.querySelector<HTMLSelectElement>(`#${name}-setting`)?.addEventListener("change", event => {
      const save = scaleSaves[field] ||= {target: "", confirmed: root[key]!};
      apply(save.target = (event.target as HTMLSelectElement).value);
      if (!save.busy) send(save);
    });
  }
  const select = document.querySelector<HTMLSelectElement>("#language-setting");
  select?.addEventListener("change", () => {
    const language = normalizeLanguagePreference(select.value);
    select.disabled = true;
    void api.updateGeneralSettings({language}).then(result => {
      state.generalSettings = result.general;
      applyLocale(result.general.language);
      loadResource.invalidate("prompts");
      setMessage("notice", t("language.saved"));
      render();
    }).catch((error: unknown) => {
      select.disabled = false;
      const message = error instanceof Error ? error.message : String(error);
      setMessage("error", `${t("language.saveFailed")}: ${message}`);
    });
  });
}

// The switch applies immediately: enabling installs the observer and starts the
// panel in place, so the Owner can keep the page they are diagnosing.
function bindPerfPanelSetting(): void {
  const toggle = document.querySelector<HTMLInputElement>("#perf-panel-setting");
  if (!toggle) return;
  toggle.addEventListener("change", () => {
    if (toggle.checked) enablePerfPanel();
    else disablePerfPanel();
    // Re-read the effective state so a storage failure leaves the control
    // showing the truth instead of the optimistic click state.
    toggle.checked = isPerfPanelOn();
    setMessage("notice", toggle.checked ? "性能面板已开启" : "性能面板已关闭");
    render();
  });
}

function bindDataManagementPage(): void {
  bindDataRetentionPanel();
  const refresh = document.querySelector<HTMLButtonElement>("[data-data-refresh]");
  refresh?.addEventListener("click", () => {
    void runWithFeedback(refresh, t("common.loading"), async () => {
      await Promise.all([loadDataInventory(true), loadDatabaseStats(true)]);
      render();
    });
  });
  document.querySelectorAll<HTMLButtonElement>("[data-data-cleanup]").forEach(button => {
    button.addEventListener("click", () => {
      const category = button.dataset.dataCleanup || "";
      if (category === "backups") {
        state.dataBackupDialogOpen = true;
        render();
        requestBackupPreview();
        return;
      }
      if (category === "logs") {
        const logs = state.dataInventory?.categories.find(item => item.id === "logs");
        if (!window.confirm(t("data.confirmLogs", {size: formatDataSize(logs?.bytes || 0)}))) return;
        state.dataLogsBusy = true;
        render();
        void api.cleanupData({category, confirm: true}).then(result => {
          state.dataInventory = result.result.inventory;
          const skipped = result.result.skipped ? t("data.skipped", {count: result.result.skipped}) : "";
          setMessage("notice", `${t("data.cleanedLogs", {count: result.result.removed, size: formatDataSize(result.result.freed_bytes)})}${skipped}`);
        }).catch((error: unknown) => {
          setMessage("error", error instanceof Error ? error.message : String(error));
        }).finally(() => {
          state.dataLogsBusy = false;
          if (state.view === "data") render();
        });
      }
    });
  });
  bindBackupCleanupDialog();
}

// bindBackupCleanupDialog wires the preview dialog. The preview is fetched
// when the button is clicked; confirming always keeps the newest backup.
function bindBackupCleanupDialog(): void {
  const dialog = document.querySelector<HTMLDialogElement>("[data-backup-dialog]");
  if (!dialog) {
    if (state.dataBackupDialogOpen) state.dataBackupDialogOpen = false;
    return;
  }
  dialog.querySelector("[data-backup-close]")?.addEventListener("click", () => {
    state.dataBackupDialogOpen = false;
    dataBackupPreviewRequest.invalidate();
    dialog.close();
  });
  dialog.addEventListener("close", () => {
    // A render replaces the whole dialog while it is open; the detached node's
    // close event must not clear the error state of the replacement.
    if (!dialog.isConnected) return;
    dataBackupPreviewRequest.invalidate();
    state.dataBackupDialogOpen = false;
    state.dataBackupError = "";
  });
  bindBackupDialogBodyActions(dialog);
  if (state.dataBackupDialogOpen && !dialog.open) dialog.showModal();
  if (!state.dataBackupDialogOpen && dialog.open) dialog.close();
}

function bindBackupDialogBodyActions(dialog: HTMLDialogElement): void {
  dialog.querySelector("[data-backup-retry]")?.addEventListener("click", () => {
    requestBackupPreview();
  });
  const confirm = dialog.querySelector<HTMLButtonElement>("[data-backup-confirm]");
  confirm?.addEventListener("click", () => {
    if (!state.dataBackupPreview?.can_clean || state.dataBackupBusy) return;
    state.dataBackupBusy = true;
    void runWithFeedback(confirm, t("data.cleaning"), async () => {
      const result = await api.cleanupData({category: "backups", confirm: true});
      state.dataInventory = result.result.inventory;
      const skipped = result.result.skipped ? t("data.skipped", {count: result.result.skipped}) : "";
      setMessage("notice", `${t("data.cleanedBackups", {count: result.result.removed, size: formatDataSize(result.result.freed_bytes)})}${skipped}`);
    }).finally(() => {
      state.dataBackupBusy = false;
      state.dataBackupDialogOpen = false;
      state.dataBackupPreview = null;
      // Closing before render lets the deferred page refresh apply; render()
      // intentionally refuses to tear down an open modal.
      if (dialog.open) dialog.close();
      render();
    });
  });
}

function bindDataRetentionPanel(): void {
  const view = state.dataRetention;
  bindCategoryDialogs(view);
  bindOfflineCompactionDialog(view);
}

function retentionCategory(view: DataRetentionViewState, categoryId: string): DatabaseCategory | null {
  return view.database?.categories.find(category => category.id === categoryId) ?? null;
}

function findCategoryDialog(categoryId: string): HTMLDialogElement | null {
  return [...document.querySelectorAll<HTMLDialogElement>("dialog[data-db-dialog]")]
    .find(node => node.dataset.dbDialog === categoryId) ?? null;
}

// refreshCategoryDialog replaces only the open dialog body and rebinds its
// buttons. The global render() defers while a modal is open, so without this a
// preview or purge result written to view state never reached the DOM until the
// Owner closed the dialog.
function refreshCategoryDialog(view: DataRetentionViewState, categoryId: string): void {
  const dialog = findCategoryDialog(categoryId);
  const category = retentionCategory(view, categoryId);
  const body = dialog?.querySelector<HTMLElement>(".data-db-dialog-body");
  if (!dialog?.open || !body || !category) {
    render();
    return;
  }
  // The body is regenerated from state, which holds the saved settings. Keep
  // whatever the Owner has typed so a failed preview does not silently reset
  // the form while the dialog stays open.
  const previousDays = dialog.querySelector<HTMLInputElement>("#data-hardware-io-days, #data-conversation-days")?.value;
  const previousTool = dialog.querySelector<HTMLInputElement>("#data-conversation-tool")?.checked;
  const previousUpdate = dialog.querySelector<HTMLInputElement>("#data-conversation-update")?.checked;
  const html = categoryDialogBody(view, category);
  if (!html) {
    render();
    return;
  }
  body.innerHTML = html;
  const daysInput = dialog.querySelector<HTMLInputElement>("#data-hardware-io-days, #data-conversation-days");
  if (daysInput && previousDays !== undefined) daysInput.value = previousDays;
  const tool = dialog.querySelector<HTMLInputElement>("#data-conversation-tool");
  if (tool && previousTool !== undefined) tool.checked = previousTool;
  const update = dialog.querySelector<HTMLInputElement>("#data-conversation-update");
  if (update && previousUpdate !== undefined) update.checked = previousUpdate;
  bindCategoryDialogBodyActions(view, categoryId);
}

function bindCategoryDialogBodyActions(view: DataRetentionViewState, categoryId: string): void {
  const category = retentionCategory(view, categoryId);
  if (category?.cleanup === "hardware_io") bindHardwareIOPurgeForm(view, categoryId);
  else if (category?.cleanup === "conversation") bindConversationPurgeForm(view, categoryId);
}

// bindCategoryDialogs opens one independent dialog per A-K category row. The
// cleanup button lives inside <summary>, so its click must not also toggle the
// details element.
function bindCategoryDialogs(view: DataRetentionViewState): void {
  document.querySelectorAll<HTMLButtonElement>("[data-db-cleanup]").forEach(button => {
    button.addEventListener("click", (event) => {
      event.preventDefault();
      event.stopPropagation();
      view.openDialog = button.dataset.dbCleanup || "";
      render();
    });
  });
  document.querySelectorAll<HTMLDialogElement>("dialog[data-db-dialog]").forEach(dialog => {
    const id = dialog.dataset.dbDialog || "";
    dialog.querySelector("[data-db-dialog-close]")?.addEventListener("click", () => {
      view.openDialog = "";
      dialog.close();
    });
    dialog.addEventListener("close", () => {
      if (view.openDialog === id) view.openDialog = "";
    });
    bindCategoryDialogBodyActions(view, id);
    if (view.openDialog === id && !dialog.open) dialog.showModal();
  });
}

// The purge request stays synchronous on the server; this poll mirrors its
// phase and counters so the open dialog can show deleting progress instead of
// an indefinite "reading" button.
function purgeProgressPlaceholder(kind: "hardware_io" | "conversation"): DatabasePurgeProgress {
  const now = new Date().toISOString();
  return {kind, running: true, phase: "preparing", planned_rows: 0, deleted_rows: 0, batches: 0, started_at: now, updated_at: now, duration_ms: 0};
}

const purgePollTimers = new Map<string, number>();

function stopPurgePoll(kind: string): void {
  const timer = purgePollTimers.get(kind);
  if (timer !== undefined) window.clearInterval(timer);
  purgePollTimers.delete(kind);
}

function startPurgePoll(view: DataRetentionViewState, kind: "hardware_io" | "conversation", categoryId: string): void {
  stopPurgePoll(kind);
  const read = kind === "hardware_io"
    ? () => api.hardwareIOPurgeProgress()
    : () => api.conversationPurgeProgress();
  const timer = window.setInterval(() => {
    void read().then(response => {
      if (kind === "hardware_io") view.progress = response.progress;
      else view.conversationProgress = response.progress;
      if (!response.progress.running) stopPurgePoll(kind);
      // While the dialog is closed nothing is visible; the next open render
      // reads the latest snapshot. Avoid a full page render every second.
      if (findCategoryDialog(categoryId)?.open) refreshCategoryDialog(view, categoryId);
    }).catch(() => {
      // Keep the last snapshot. The purge request's own completion or failure
      // still refreshes the dialog and clears the busy state.
    });
  }, 1000);
  purgePollTimers.set(kind, timer);
}

function bindHardwareIOPurgeForm(view: DataRetentionViewState, categoryId: string): void {
  const daysInput = document.querySelector<HTMLInputElement>("#data-hardware-io-days");
  const save = document.querySelector<HTMLButtonElement>("[data-hardware-io-save]");
  const preview = document.querySelector<HTMLButtonElement>("[data-hardware-io-preview]");
  const purge = document.querySelector<HTMLButtonElement>("[data-hardware-io-purge]");
  const formError = document.querySelector<HTMLElement>("[data-hardware-io-form-error]");
  if (!daysInput || !save || !preview || !purge) return;
  // The batch cap is an internal safety limit now: the dialog exposes only the
  // retention window, so send the stored cap (or the server-side default).
  const maxDeleteRows = view.database?.retention?.max_delete_rows || 200000;
  // Re-check the form on every edit: invalid values disable every action, and
  // a preview only enables cleanup while the form still matches it.
  const formValues = (): {retention_days: number; max_delete_rows: number} | null => {
    const message = retentionFormError(daysInput.value);
    if (formError) {
      formError.textContent = message;
      formError.hidden = !message;
    }
    if (message) return null;
    return {retention_days: Number(daysInput.value), max_delete_rows: maxDeleteRows};
  };
  const syncButtons = (): void => {
    const values = formValues();
    const busy = Boolean(view.busy);
    save.disabled = busy || !values;
    preview.disabled = busy || !values;
    purge.disabled = !values || !purgeEnabled(view, values.retention_days, values.max_delete_rows);
    const stale = Boolean(values && view.plan && (view.plan.retention_days !== values.retention_days || view.plan.max_delete_rows !== values.max_delete_rows));
    purge.title = stale ? t("data.db.previewStale") : "";
  };
  daysInput.addEventListener("input", syncButtons);
  syncButtons();
  const run = (kind: DataRetentionViewState["busy"], button: HTMLButtonElement, action: (values: {retention_days: number; max_delete_rows: number}) => Promise<void>, onStarted?: () => void): void => {
    const values = formValues();
    if (!values || view.busy) return;
    view.busy = kind;
    view.actionError = "";
    if (kind !== "purge") view.progress = null;
    refreshCategoryDialog(view, categoryId);
    onStarted?.();
    void runWithFeedback(button, kind === "purge" ? t("data.db.purging") : t("common.loading"), () => action(values), message => {
      view.actionError = message;
    }).finally(() => {
      view.busy = "";
      stopPurgePoll("hardware_io");
      refreshCategoryDialog(view, categoryId);
    });
  };
  save.addEventListener("click", () => run("save", save, async values => {
    const result = await api.updateHardwareIORetention(values);
    if (view.database) view.database.retention = result.retention;
    setMessage("notice", t("data.db.saved"));
  }));
  preview.addEventListener("click", () => {
    if (view.busy) return;
    view.result = null;
    view.plan = null;
    run("preview", preview, async values => {
      view.plan = (await api.previewHardwareIOPurge(values)).plan;
      // Keep the previewed values in the form after the in-place refresh.
      if (view.database) view.database.retention = {...view.database.retention, ...values};
    });
  });
  purge.addEventListener("click", () => {
    const values = formValues();
    const plan = view.plan;
    if (!values || !plan || !purgeEnabled(view, values.retention_days, values.max_delete_rows)) return;
    if (!window.confirm(t("data.db.confirmPurge", {rows: plan.run_rows, cutoff: formatDateTime(plan.cutoff), size: formatBytes(plan.run_bytes_estimate)}))) return;
    run("purge", purge, async confirmed => {
      try {
        const response = await api.purgeHardwareIO({...confirmed, confirm: true});
        view.result = response.result;
        view.plan = null;
        if (response.database) view.database = {...response.database, retention: {...response.database.retention, ...confirmed}};
        const skip = response.result.skip_reason ? ` ${skipReasonText(response.result.skip_reason)}` : "";
        setMessage("notice", `${t("data.db.resultDeleted", {rows: response.result.deleted_rows, batches: response.result.batches})}${skip}`);
      } catch (error) {
        // A failed run still reports its partial result; keep it in the dialog.
        const failed = (error as {body?: {result?: HardwareIOPurgeResult}}).body?.result;
        if (failed) {
          view.result = failed;
          view.plan = null;
        }
        throw error;
      }
    }, () => {
      view.progress = purgeProgressPlaceholder("hardware_io");
      startPurgePoll(view, "hardware_io", categoryId);
    });
  });
}

function bindConversationPurgeForm(view: DataRetentionViewState, categoryId: string): void {
  const daysInput = document.querySelector<HTMLInputElement>("#data-conversation-days");
  const tool = document.querySelector<HTMLInputElement>("#data-conversation-tool");
  const update = document.querySelector<HTMLInputElement>("#data-conversation-update");
  const save = document.querySelector<HTMLButtonElement>("[data-conversation-save]");
  const preview = document.querySelector<HTMLButtonElement>("[data-conversation-preview]");
  const purge = document.querySelector<HTMLButtonElement>("[data-conversation-purge]");
  const formError = document.querySelector<HTMLElement>("[data-conversation-form-error]");
  if (!daysInput || !tool || !update || !save || !preview || !purge) return;
  const formValues = (): {retention_days: number; purge_tool: boolean; purge_update: boolean} | null => {
    const message = conversationFormError(daysInput.value, tool.checked, update.checked);
    if (formError) {
      formError.textContent = message;
      formError.hidden = !message;
    }
    if (message) return null;
    return {retention_days: Number(daysInput.value), purge_tool: tool.checked, purge_update: update.checked};
  };
  const syncButtons = (): void => {
    const values = formValues();
    const busy = Boolean(view.conversationBusy);
    save.disabled = busy || !values;
    preview.disabled = busy || !values;
    purge.disabled = !values || !conversationPurgeEnabled(view, values.retention_days, values.purge_tool, values.purge_update);
    const stale = Boolean(values && view.conversationPlan
      && (view.conversationPlan.retention_days !== values.retention_days
        || view.conversationPlan.purge_tool !== values.purge_tool
        || view.conversationPlan.purge_update !== values.purge_update));
    purge.title = stale ? t("data.db.previewStale") : "";
  };
  daysInput.addEventListener("input", syncButtons);
  tool.addEventListener("change", syncButtons);
  update.addEventListener("change", syncButtons);
  syncButtons();
  const run = (kind: DataRetentionViewState["conversationBusy"], button: HTMLButtonElement, action: (values: {retention_days: number; purge_tool: boolean; purge_update: boolean}) => Promise<void>, onStarted?: () => void): void => {
    const values = formValues();
    if (!values || view.conversationBusy) return;
    view.conversationBusy = kind;
    view.conversationActionError = "";
    if (kind !== "purge") view.conversationProgress = null;
    refreshCategoryDialog(view, categoryId);
    onStarted?.();
    void runWithFeedback(button, kind === "purge" ? t("data.db.purging") : t("common.loading"), () => action(values), message => {
      view.conversationActionError = message;
    }).finally(() => {
      view.conversationBusy = "";
      stopPurgePoll("conversation");
      refreshCategoryDialog(view, categoryId);
    });
  };
  save.addEventListener("click", () => run("save", save, async values => {
    const result = await api.updateConversationRetention(values);
    if (view.database) view.database.conversation_retention = result.retention;
    setMessage("notice", t("data.db.conversationSaved"));
  }));
  preview.addEventListener("click", () => {
    if (view.conversationBusy) return;
    view.conversationResult = null;
    view.conversationPlan = null;
    run("preview", preview, async values => {
      view.conversationPlan = (await api.previewConversationPurge(values)).plan;
      if (view.database) view.database.conversation_retention = {...view.database.conversation_retention, ...values};
    });
  });
  purge.addEventListener("click", () => {
    const values = formValues();
    const plan = view.conversationPlan;
    if (!values || !plan || !conversationPurgeEnabled(view, values.retention_days, values.purge_tool, values.purge_update)) return;
    if (!window.confirm(t("data.db.conversationConfirm", {
      rows: plan.run_rows,
      cutoff: formatDateTime(plan.cutoff),
      size: formatBytes(plan.run_bytes_estimate),
    }))) return;
    run("purge", purge, async confirmed => {
      try {
        const response = await api.purgeConversation({...confirmed, confirm: true});
        view.conversationResult = response.result;
        view.conversationPlan = null;
        if (response.database) view.database = {...response.database, conversation_retention: {...response.database.conversation_retention, ...confirmed}};
        const skip = response.result.skip_reason ? ` ${skipReasonText(response.result.skip_reason)}` : "";
        setMessage("notice", `${t("data.db.resultDeleted", {rows: response.result.deleted_rows, batches: response.result.batches})}${skip}`);
      } catch (error) {
        const failed = (error as {body?: {result?: ConversationPurgeResult}}).body?.result;
        if (failed) {
          view.conversationResult = failed;
          view.conversationPlan = null;
        }
        throw error;
      }
    }, () => {
      view.conversationProgress = purgeProgressPlaceholder("conversation");
      startPurgePoll(view, "conversation", categoryId);
    });
  });
}

// The offline guide has the same close/reopen race as the backup preview: an
// older request must never overwrite a newer info response or error.
const offlineCompactionInfoRequest = createLatestRequest({
  load: () => api.offlineCompactionInfo().then(result => result.info),
  onResolve: info => { state.dataRetention.offlineCompaction = info; },
  onError: message => { state.dataRetention.offlineCompactionError = message; },
  onSettled: () => {
    state.dataRetention.offlineCompactionLoading = false;
    refreshOfflineCompactionDialog();
  },
});

function refreshOfflineCompactionDialog(): void {
  const dialog = updateOpenDialogBody("[data-offline-compact-dialog]", offlineCompactionDialogBody(state.dataRetention));
  if (!dialog) {
    render();
    return;
  }
  bindOfflineCompactionDialogBodyActions(dialog, state.dataRetention);
}

function requestOfflineCompactionInfo(view: DataRetentionViewState): void {
  view.offlineCompaction = null;
  view.offlineCompactionLoading = true;
  view.offlineCompactionError = "";
  refreshOfflineCompactionDialog();
  offlineCompactionInfoRequest.start();
}

function bindOfflineCompactionDialog(view: DataRetentionViewState): void {
  const open = document.querySelector<HTMLButtonElement>("[data-db-offline-compact]");
  open?.addEventListener("click", () => {
    view.openDialog = "offline-compact";
    requestOfflineCompactionInfo(view);
  });
  const dialog = document.querySelector<HTMLDialogElement>("[data-offline-compact-dialog]");
  if (!dialog) return;
  dialog.querySelector("[data-offline-compact-close]")?.addEventListener("click", () => {
    offlineCompactionInfoRequest.invalidate();
    view.openDialog = "";
    dialog.close();
  });
  dialog.addEventListener("close", () => {
    // A render replaces the dialog while it is open; the detached node's close
    // event must not cancel the replacement's in-flight request.
    if (!dialog.isConnected) return;
    offlineCompactionInfoRequest.invalidate();
    if (view.openDialog === "offline-compact") view.openDialog = "";
  });
  bindOfflineCompactionDialogBodyActions(dialog, view);
  if (view.openDialog === "offline-compact" && !dialog.open) dialog.showModal();
}

function bindOfflineCompactionDialogBodyActions(dialog: HTMLDialogElement, view: DataRetentionViewState): void {
  dialog.querySelector<HTMLButtonElement>("[data-offline-compaction-refresh]")?.addEventListener("click", () => {
    if (view.offlineCompactionLoading) return;
    requestOfflineCompactionInfo(view);
  });
  const copy = dialog.querySelector<HTMLButtonElement>("[data-offline-copy]");
  copy?.addEventListener("click", () => {
    const command = dialog.querySelector<HTMLElement>("[data-offline-command]")?.textContent || "";
    if (!command) return;
    void copyText(command).then(() => {
      copy.textContent = t("data.db.offlineCopied");
      window.setTimeout(() => {
        if (copy.isConnected) copy.textContent = t("data.db.offlineCopy");
      }, 1600);
    }).catch(() => {
      setMessage("error", t("data.db.offlineCopyFailed"));
    });
  });
}

function renderWorkspaceTerminalSettings(): string {
  const module = workspaceTerminalPage.loaded();
  if (!module) { void workspaceTerminalPage.load(); return lazyPageState(workspaceTerminalPage); }
  return module.renderWorkspaceTerminalSettings(state.securitySettings, escapeHTML);
}

function runtimeSettingsView(): string {
  const backendSettings = state.backendSettings;
  const agentAPI = state.agentAPISettings;
  const agentAPIMigrationNote = String(agentAPI.migration_note || "");
  return advancedSubview(`<section class="page advanced-settings-page">
    <header class="page-head"><h1>${t("settings.runtime")}</h1></header>
    <section class="panel spaced account-security-panel backend-timeout-settings-panel">
      <div class="panel-head"><strong>Backend 超时</strong><span>${t("settings.backends")}</span></div>
      <form id="backend-settings-form">
			<div class="two">
				<label>无活动超时（分钟）<input name="idle_timeout_minutes" type="number" min="1" max="1440" step="1" value="${Math.round(backendSettings.idle_timeout_seconds / 60)}" required></label>
				<label>单次执行总时限（小时）<input name="turn_timeout_hours" type="number" min="0.0167" max="168" step="any" value="${Number((backendSettings.turn_timeout_seconds / 3600).toFixed(4))}" required></label>
			</div>
			<div class="field-help">无活动超时只在 Backend 持续没有输出时触发；总时限从本次执行启动开始计算。两项可以独立设置，保存后对后续执行生效。</div>
			<div class="dialog-actions"><button class="primary" type="submit">保存 Backend 设置</button></div>
		</form>
	</section>
    <section class="panel spaced account-security-panel agent-api-override-panel">
      <div class="panel-head"><strong>${t("settings.apiOverride")}</strong><span>${t("settings.troubleshooting")}</span></div>
      <form id="agent-api-override-form">
        <label>${t("settings.apiAddress")}<input name="url" type="url" value="${escapeHTML(agentAPI.url)}" placeholder="https://aha.example.com"></label>
        <div class="field-help">${t("settings.apiHelp")}</div>
        <div class="field-help">${t("settings.apiLimit")}</div>
        <div class="field-help">${t("settings.automatic")} <code>${escapeHTML(agentAPI.effective_url || "-")}</code>${agentAPI.startup_url ? ` · ${t("settings.startup")} <code>${escapeHTML(agentAPI.startup_url)}</code>` : ""}</div>
        <div class="field-help">${t("settings.helper")} <code>.aha2-context/share/agent-proxy</code></div>
        ${agentAPIMigrationNote ? `<div class="security-warning active">${t("settings.migration")} · ${escapeHTML(agentAPIMigrationNote)}</div>` : ""}
        <div class="dialog-actions"><button class="primary" type="submit">${t("settings.saveOverride")}</button><button type="button" id="clear-agent-api-override">${t("settings.clearOverride")}</button></div>
      </form>
    </section>
  </section>`);
}

function networkSettingsView(): string {
  const origin = state.securitySettings;
  const network = state.networkSettings;
  const accessScope = origin.access_scope === "local" ? "local" : "lan";
  const restartRequired = Boolean(network.restart_required);
  const directory = state.system.data_dir || state.dataInventory?.data_dir || "";
  return advancedSubview(`<section class="page advanced-settings-page">
    <header class="page-head"><h1>${t("settings.network")}</h1></header>
    <section class="panel spaced account-security-panel access-scope-panel">
      <div class="panel-head"><strong>访问范围</strong><span>${accessScope === "local" ? "仅本机" : "本机与局域网"}</span></div>
      <form id="access-scope-form">
        <label>允许访问的来源<select name="access_scope"><option value="lan" ${accessScope === "lan" ? "selected" : ""}>本机与局域网</option><option value="local" ${accessScope === "local" ? "selected" : ""}>仅本机</option></select></label>
        <div class="field-help">${t("settings.scopeHelp")}</div>
        <div class="security-warning ${accessScope === "local" ? "active" : ""}">${accessScope === "local" ? t("settings.scopeLocal") : `局域网内可达的设备都能打开登录页，实际进入仍需 Owner 密码。`}</div>
        <div class="dialog-actions"><button class="primary" type="submit">保存访问范围</button></div>
      </form>
    </section>
    ${renderWorkspaceTerminalSettings()}
    <section class="panel spaced account-security-panel listen-address-panel">
      <div class="panel-head"><strong>监听地址</strong><span>${restartRequired ? "需重启生效" : "已生效"}</span></div>
      <form id="listen-address-form">
        <label>监听地址<input name="listen_address" value="${escapeHTML(network.listen_address)}" placeholder="${escapeHTML(network.startup_listen_address || "0.0.0.0:8766")}"></label>
        <div class="field-help">${t("settings.listenFormat", {address: escapeHTML(network.startup_listen_address || "-")})}</div>
        ${restartRequired
          ? `<div class="security-warning active">${t("settings.listenPending", {saved: escapeHTML(network.listen_address), current: escapeHTML(network.startup_listen_address)})}</div>`
          : `<div class="field-help">${t("settings.restart")}</div>`}
        <div class="dialog-actions"><button class="primary" type="submit">保存监听地址</button></div>
      </form>
    </section>
    <section class="panel spaced account-security-panel">
      <div class="panel-head"><strong>Origin 安全校验</strong><span>${origin.validate_origin ? "已启用" : "已关闭"}</span></div>
      <form id="origin-validation-form">
        <label class="security-setting-toggle"><input name="validate_origin" type="checkbox" ${origin.validate_origin ? "checked" : ""} ${origin.startup_override ? "disabled" : ""}><span><strong>校验浏览器请求 Origin</strong><small>建议保持启用。只有反向代理无法正确传递外部 Host 时才关闭。</small></span></label>
        <div class="security-warning ${origin.validate_origin ? "" : "active"}">${origin.startup_override ? `启动参数 <code>--allow-cross-origin</code> 已强制关闭校验；如需重新启用，请移除参数并重启 AHA2。` : `关闭后，登录、密码恢复、业务写入和硬件 WebSocket 将不再拒绝 Origin 与 Host 不一致的请求；CSRF Token 与登录认证仍然有效。`}</div>
        <div class="dialog-actions"><button class="primary" type="submit" ${origin.startup_override ? "disabled" : ""}>保存安全设置</button></div>
      </form>
    </section>
    <section class="panel spaced account-security-panel">
      <div class="panel-head"><strong>修改密码</strong><span>${escapeHTML(state.auth?.username || "Owner")}</span></div>
      <form id="change-password-form">
        <label>当前密码<input name="current_password" type="password" autocomplete="current-password" required></label>
        <label>新密码<input name="new_password" type="password" autocomplete="new-password" minlength="10" required></label>
        <label>确认新密码<input name="confirm_password" type="password" autocomplete="new-password" minlength="10" required></label>
        <div class="dialog-actions"><button class="primary" type="submit">修改密码</button></div>
      </form>
    </section>
    <section class="panel spaced recovery-note">
      <div class="panel-head"><strong>${t("login.recoveryTitle")}</strong></div>
      <div><p>${t("login.recoveryIntro")}</p>
        <p>${t("settings.recoveryFile")} <code>${escapeHTML(recoveryFile(directory))}</code></p>
        <p>${t("settings.recoveryOverride")}</p>
      </div>
    </section>
  </section>`);
}

function advancedSubview(content: string): string {
  return shell(settingsLayout(state.view, content, {
    originOff: state.securitySettings.validate_origin === false,
    syncError: Boolean(state.syncState?.last_error || state.syncRun.error),
    conflicts: state.syncConflicts.length,
    proxyEnabled: Boolean(state.proxySettings.mode && state.proxySettings.mode !== "off"),
  }));
}

function providerDialog(): string {
  return `<dialog id="provider-dialog"><div class="dialog-head"><h2>添加 Provider</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><div class="dialog-body"><input type="hidden" id="provider-edit-id" name="provider_edit_id" value=""><label>名称<input id="provider-name" placeholder="网关名称" aria-describedby="provider-name-error"><span id="provider-name-error" class="field-error" hidden></span></label><label>API Base URL（OpenAI 风格）<input id="provider-base-url" placeholder="https://api.example.com/v1" aria-describedby="provider-base-url-error"><span id="provider-base-url-error" class="field-error" hidden></span></label><label>Anthropic Base URL（可选，仅当与上方不同）<input id="provider-anthropic-url" placeholder="https://api.example.com/anthropic"></label><label>API Key<input id="provider-api-key" type="password" placeholder="输入 API Key"></label><div id="provider-form-error" class="form-error" role="alert" hidden></div><div class="dialog-actions"><button type="button" data-close>取消</button><button type="button" id="save-provider">保存 Provider</button><button type="button" id="save-provider-and-add" class="primary">保存并添加模型</button></div></div></dialog>`;
}

function editModelDialog(): string {
  return `<dialog id="model-edit-dialog"><div class="dialog-head"><h2>编辑模型</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><div class="dialog-body"><label>显示名称<input id="model-edit-name" aria-describedby="model-edit-name-error"><span id="model-edit-name-error" class="field-error" hidden></span></label><label>模型 ID（发送给后端）<input id="model-edit-wire-model" spellcheck="false" aria-describedby="model-edit-wire-model-error"><span id="model-edit-wire-model-error" class="field-error" hidden></span><span class="field-help">决定实际发送给上游的模型 ID。Claude 走第三方网关且上下文窗口 ≥ 1M 时，后端会自动启用 1M 窗口。</span></label><div class="two"><label>模型协议<select id="model-edit-wire"></select></label><label>Agent Backend<select id="model-edit-backend">${backendSelectOptionsHTML()}</select></label></div><div class="two"><label>默认推理强度<select id="model-edit-effort"></select></label><label>Context Window<input id="model-edit-context" type="number" value="0"></label></div><label>Max Output Tokens<input id="model-edit-maxout" type="number" value="0"></label><label>自动压缩窗口（tokens）<input id="model-edit-compact" type="number" min="0" step="1000" value="0"><span class="field-help">按上下文窗口的 80% 计算，并预留最大输出与 16K 余量；0 表示交给 Agent CLI 自己决定。Claude Code 和 Codex 会读取该值。</span></label><label class="security-setting-toggle"><input id="model-edit-image" type="checkbox"><span><strong>支持图片输入</strong><small>默认开启；仅当该模型确实不能接收图片时关闭。DSH 会据此在 profile 里声明 input 模态。</small></span></label><div id="model-edit-error" class="form-error" role="alert" hidden></div><div class="dialog-actions"><button type="button" data-close>取消</button><button type="button" id="save-model-edit" class="primary">保存</button></div></div></dialog>`;
}

function workspaceTakeoverDialog(): string {
  return `<dialog id="workspace-takeover-dialog"><form id="workspace-takeover-form"><div class="dialog-head"><h2>接管只读 Workspace</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><input type="hidden" name="source_id"><p class="field-help">接管会创建新的本机 Workspace；远端镜像保持只读且不会被修改。</p><label>名称<input name="name" required></label><div class="two"><label>Transport<select name="transport"><option value="native">Native</option><option value="wsl">WSL</option><option value="ssh">SSH</option></select></label><label>本机 Root Path<input name="root_path" required placeholder="必须重新确认本机路径"></label></div><label class="workspace-takeover-wsl">WSL Distro<input name="distro" placeholder="例如 Ubuntu"></label><div class="workspace-takeover-ssh"><div class="two"><label>SSH Host<input name="ssh_host"></label><label>SSH User<input name="ssh_user"></label></div><div class="two"><label>SSH Port<input name="ssh_port" type="number" min="1" max="65535" value="22"></label><label>SSH Auth<select name="ssh_auth"><option value="auto">Auto</option><option value="password">Password</option><option value="key">Key</option></select></label></div><label class="reuse-remote-secret"><input name="reuse_remote_credential" type="checkbox">复用已同步的端到端加密 SSH 凭据</label><label>或输入新密码<input name="ssh_password" type="password" autocomplete="new-password"></label></div><div class="dialog-actions"><button type="button" data-close>取消</button><button class="primary" type="submit">创建本机副本</button></div></form></dialog>`;
}

interface TaskFilterOption {
  value: string;
  label: string;
  // Absent until the server totals load; the popover then omits the number
  // instead of showing a page-derived count that would be wrong.
  count?: number;
}

function taskFilterSelection(kind: TaskFilterKind): Set<string> {
  if (kind === "project") return state.taskProjectFilters;
  if (kind === "status") return state.taskStatusFilters;
  return state.taskDeviceFilters;
}

function taskFilterPopover(
  kind: TaskFilterKind,
  label: string,
  allLabel: string,
  options: TaskFilterOption[],
): string {
  const selected = taskFilterSelection(kind);
  const selectedLabels = options.filter(option => selected.has(option.value)).map(option => option.label);
  const summary = formatTaskFilterSummary({
    kind,
    selectedLabels,
    selectedCount: selected.size,
    totalCount: options.length,
    allLabel,
    selectedCountText: count => t("tasks.filter.selectedCount", {count}),
    separator: t("tasks.filter.joinSeparator"),
  });
  const triggerTitle = selectedLabels.length
    ? t("tasks.filter.triggerSelectedTitle", {label, values: selectedLabels.join(t("tasks.filter.joinSeparator"))})
    : t("tasks.filter.triggerTitle", {label});
  const rows = options.map(option => `<label class="task-filter-option" title="${escapeHTML(option.label)}">
    <input type="checkbox" data-task-filter-option="${kind}" value="${escapeHTML(option.value)}" ${selected.has(option.value) ? "checked" : ""}>
    <span><strong>${escapeHTML(option.label)}</strong>${option.count === undefined ? "" : `<small>${option.count}</small>`}</span>
  </label>`).join("");
  return `<details class="task-filter-popover" data-task-filter="${kind}" ${state.taskOpenFilter === kind ? "open" : ""}>
    <summary class="task-filter-trigger" title="${escapeHTML(triggerTitle)}">${icon("filter")}<span><small>${escapeHTML(label)}</small><strong>${escapeHTML(summary)}</strong></span></summary>
    <div class="task-filter-menu">
      <header><strong>${escapeHTML(t("tasks.filter.menuTitle", {label}))}</strong><button type="button" data-task-filter-clear="${kind}" ${selected.size ? "" : "disabled"}>${escapeHTML(t("tasks.filter.allButton"))}</button></header>
      <div>${rows || `<div class="empty">暂无可选项</div>`}</div>
    </div>
  </details>`;
}

function needsTaskDecision(task: Task, memory?: TaskDetail["memory"]): boolean {
  const view = memory?.view;
  const needs = view ? view.task_status === task.status && (
    (view.open_questions === "current" && memory?.open_questions?.some(q => q.trim())) ||
    memory?.lines?.some(line => view.lines?.[line.id] === "current" && line.owner === "owner" && line.state !== "closed")
  ) : task.needs_decision;
  return task.status === "waiting_user" && !task.read_only && Boolean(needs);
}

function taskStatusText(task: Task, memory?: TaskDetail["memory"]): string {
  return needsTaskDecision(task, memory) ? t("tasks.decision") : tr(statusLabel(task.status));
}

interface TaskBatch {
  scope: TaskDeleteScope;
  project: string;
  selection?: TaskDeleteSelection;
  limit: number;
  keep: string;
  appliedKeep: string;
}
let taskBatch: TaskBatch | undefined;
// True only while a batch is being submitted; the server job tracks the rest.
let deletingTasks = false;
let taskDeletionVersion = 0;
// The Tasks this page submitted, to drop their drafts once all are gone.
let submittedTaskDelete: {jobID: string; ids: Set<string>} | undefined;
let taskDeleteListTimer = 0;
const taskDeleteJob = createTaskDeleteJobPanel({
  changed: onTaskDeleteJobChanged,
  errorText: error => errorText(error),
});

function batchScope(): TaskDeleteScope | undefined {
  if (state.taskProjectFilters.size !== 1) return;
  return {
    project_id: [...state.taskProjectFilters][0],
    workspace_id: projectTaskVisit?.workspaceFilterID || "",
    search: taskSearchQuery.trim(),
    statuses: taskSearchStatuses(state.taskProjectFilters, state.taskStatusFilters, state.taskDeviceFilters),
    devices: [...state.taskDeviceFilters],
  };
}

function taskBatchSummary(batch: TaskBatch): string[] {
  const selection = batch.selection!;
  const total = selection.items.length;
  const kept = selection.items.filter(item => !selection.selected.has(item.id));
  const lines = [
    t("tasks.batch.scope", {project: batch.project}),
    t("tasks.batch.counts", {total, selected: selection.selected.size, kept: kept.length, protected: total - selection.eligible.size}),
  ];
  if (kept.length && selection.selected.size) {
    const codes = kept.slice(0, 20).map(item => item.code || item.id);
    if (kept.length > codes.length) codes.push(t("tasks.batch.more", {count: kept.length}));
    lines.push(t("tasks.batch.kept", {codes: codes.join(", ")}));
  }
  return lines;
}

function taskBatchHTML(): string {
  const batch = taskBatch;
  if (!batch) return "";
  const selection = batch.selection;
  if (!selection || deletingTasks) return `<div class="task-batch-bar" role="status">${t(deletingTasks ? "tasks.batch.deleting" : "tasks.batch.loading")}</div>`;
  const count = selection.selected.size;
  const [scope, counts, kept] = taskBatchSummary(batch);
  return `<div class="task-batch-bar">
    <div class="task-batch-summary"><span>${escapeHTML(scope)}</span><strong aria-live="polite">${escapeHTML(counts)}</strong></div>
    <button type="button" data-task-batch-all ${selection.eligible.size ? "" : "disabled"}>${t("tasks.batch.all")}</button>
    <button type="button" data-task-batch-none ${count ? "" : "disabled"}>${t("tasks.batch.none")}</button>
    <label>${t("tasks.batch.keep")}<input type="number" min="1" max="${selection.items.length}" step="1" required data-task-keep inputmode="numeric" placeholder="N" value="${escapeHTML(batch.keep)}"></label>
    <button type="button" data-task-batch-rest ${selection.eligible.size ? "" : "disabled"}>${t("tasks.batch.rest")}</button>
    <button type="button" data-task-batch-delete class="danger" ${count && count <= batch.limit && batch.keep === batch.appliedKeep ? "" : "disabled"}>${t("tasks.batch.delete", {count})}</button>
    ${count > batch.limit ? `<small role="alert">${t("tasks.batch.limit", {limit: batch.limit})}</small>` : ""}
    ${kept ? `<small>${escapeHTML(kept)}</small>` : ""}
  </div>`;
}

function taskPickHTML(task: Task): string {
  const selection = taskBatch?.selection;
  const enabled = !deletingTasks && !task.read_only && !task.channel_retired && selection?.eligible.has(task.id);
  const label = t("tasks.batch.select", {task: task.code || task.title});
  return `<div class="task-card-actions">
    <span class="status task-card-actions-status ${statusClass(task.status)}">${taskStatusText(task)}</span>
    <label class="task-pick" title="${escapeHTML(enabled ? label : t("tasks.batch.disabled"))}">
      <input type="checkbox" data-task-pick="${escapeHTML(task.id)}" aria-label="${escapeHTML(label)}" ${selection?.selected.has(task.id) ? "checked" : ""} ${enabled ? "" : "disabled"}>
    </label>
  </div>`;
}

// Follow a running batch in the lists, and leave a Task that was just deleted.
function onTaskDeleteJobChanged(job: TaskDeleteJob | null, previous: TaskDeleteJob | null | undefined): void {
  const running = job?.status === "running";
  if (running !== (previous?.status === "running")) {
    if (running) taskBatch = undefined;
    if (state.view === "tasks" && !state.selectedTask) patchTaskList();
  }
  // The first state after sign-in comes with freshly loaded lists.
  if (!job || previous === undefined) return;
  // A short job of another page may already be over when first seen here.
  const finished = !running && (previous?.id !== job.id || previous.status === "running");
  if (finished) {
    window.clearTimeout(taskDeleteListTimer);
    taskDeleteListTimer = 0;
    const submitted = submittedTaskDelete;
    submittedTaskDelete = undefined;
    void refreshAfterTaskDelete(submitted?.jobID === job.id && job.deleted === job.total ? submitted.ids : new Set());
  } else if (running && previous?.id === job.id && job.deleted > previous.deleted && !taskDeleteListTimer) {
    taskDeleteListTimer = window.setTimeout(() => {
      taskDeleteListTimer = 0;
      void refreshAfterTaskDelete(new Set());
    }, 3000);
  }
}

async function refreshAfterTaskDelete(ids: Set<string>): Promise<void> {
  if (!state.auth?.authenticated) return;
  const open = state.selectedTask?.task.id;
  if (open && !ids.has(open)) {
    try {
      await api.task(open);
    } catch (error) {
      if ((error as {status?: number}).status === 404) ids.add(open);
    }
    // Keep the open Task as it is; only the band behind it follows the list.
    if (!ids.size) {
      refreshListData();
      return;
    }
  }
  if (!await refreshDeletedTasks(ids)) setMessage("error", t("tasks.batch.listError"));
  else render();
}

async function toggleTaskBatch(): Promise<void> {
  if (deletingTasks || taskDeleteJob.running()) return;
  if (taskBatch) {
    taskBatch = undefined;
    patchTaskList();
    return;
  }
  const scope = batchScope();
  if (!scope) {
    state.taskOpenFilter = "project";
    const chooser = document.querySelector<HTMLDetailsElement>('[data-task-filter="project"]');
    if (chooser) chooser.open = true;
    setMessage("notice", t("tasks.batch.project"));
    return;
  }
  const project = state.projects.find(item => item.id === scope.project_id)?.name || scope.project_id;
  const batch: TaskBatch = {scope, project, keep: "", appliedKeep: "", limit: 0};
  taskBatch = batch;
  patchTaskList();
  try {
    const preview = await api.previewTaskDeletion(scope);
    if (taskBatch !== batch) return;
    if (!preview.ok || !Array.isArray(preview.tasks) || !preview.limit) throw new Error(t("tasks.batch.loadError"));
    batch.selection = new TaskDeleteSelection(preview.tasks);
    batch.limit = preview.limit;
    patchTaskList();
  } catch (error) {
    if (taskBatch !== batch) return;
    taskBatch = undefined;
    setMessage("error", t("tasks.batch.loadError") + " " + String(error));
  }
}

async function refreshDeletedTasks(ids: Set<string>): Promise<boolean> {
  if (ids.has(openingTaskID) || ids.has(state.selectedTask?.task.id || "")) {
    cancelTaskOpen();
    stopTaskToolPanels();
    state.selectedTask = null;
    resetTaskSharedControlState();
    clearTaskCardFocusReturn();
    closeEvents();
  }
  for (const key of Object.keys(state.taskDraftStore)) {
    if (ids.has(key.split(TASK_DRAFT_SEPARATOR)[0])) delete state.taskDraftStore[key];
  }
  persistTaskDrafts();
  state.tasks = state.tasks.filter(item => !ids.has(item.id));
  taskSearchItems = taskSearchItems.filter(item => !ids.has(item.id));
  commandPalette.rebuildIfOpen();
  taskSearchVersion++;
  taskDeletionVersion++;
  loadResource.invalidate("tasks");
  try {
    await Promise.all([loadCoreData(true), refreshTaskSearch()]);
    return !taskSearchError && !resourceStates.tasks.error;
  } catch {
    return false;
  }
}

async function deleteTaskBatch(): Promise<void> {
  const batch = taskBatch;
  if (!batch?.selection || deletingTasks || taskDeleteJob.running() || JSON.stringify(batch.scope) !== JSON.stringify(batchScope())) return;
  const targets = batch.selection.targets();
  const count = targets.length;
  if (!count || count > batch.limit || batch.keep !== batch.appliedKeep) return;
  const breakdown = new Map<string, number>();
  for (const {status} of targets) breakdown.set(status, (breakdown.get(status) || 0) + 1);
  const statuses = [...breakdown].map(([status, n]) => `${tr(statusLabel(status))} × ${n}`).join(" · ");
  const workspace = state.workspaces.find(item => item.id === batch.scope.workspace_id);
  const prompt = [...taskBatchSummary(batch), workspace?.name || batch.scope.workspace_id,
    batch.scope.search, statuses, t("tasks.batch.confirm", {count})].filter(Boolean).join("\n");
  if (!window.confirm(prompt)) return;
  deletingTasks = true;
  patchTaskList();
  try {
    const result = await api.deleteTasks(batch.scope, targets);
    if (!result.ok || !result.job) throw new Error(t("tasks.batch.failed"));
    taskBatch = undefined;
    submittedTaskDelete = {jobID: result.job.id, ids: new Set(targets.map(item => item.id))};
    taskDeleteJob.adopt(result.job);
  } catch (error) {
    taskBatch = undefined;
    const message = error instanceof Error ? error.message : String(error);
    setMessage("error", (error as {status?: number}).status ? message : t("tasks.batch.failed"));
    void refreshTaskSearch();
    // The response may be lost after the server accepted the batch.
    void taskDeleteJob.refresh();
  } finally {
    deletingTasks = false;
    render();
  }
}

function taskCardSignature(task: Task, project?: Project, workspace?: Workspace): string {
  // A stable signature lets a list refresh keep every unchanged row as the
  // same DOM node, so focus, text selection and in-row state survive.
  return stableTextSignature([task, project?.name || "", workspace?.root_path || "",
    taskBatch && [deletingTasks, taskBatch.selection?.eligible.has(task.id), taskBatch.selection?.selected.has(task.id)]]);
}

function taskCardHtml(task: Task): string {
  const project = state.projects.find(item => item.id === task.project_id);
  const ws = state.workspaces.find(item => item.id === task.workspace_id);
  const archived = task.channel_retired === true || task.read_only_reason === "channel_retired";
  // Read-only rows already carry their own state badge in the action column, so
  // only ordinary rows get the mobile action-column status copy; the mobile
  // breakpoint hides the title badge for every row to avoid showing it twice.
  const readonlyBadge = archived || task.read_only || task.status === "completed";
  // The card body is the keyboard entry point; the edit/delete buttons are
  // siblings so they stay independently operable and never open the Task.
  const goal = isPetSystemTask(task)
    ? t(task.status === "active" ? "tasks.petSummaryActive" : "tasks.petSummaryIdle")
    : markdownSummary(task.current_goal);
  const exactTokens = formatTokenCount(task.total_tokens);
  const compactTokens = formatCompactTokenCount(task.total_tokens);
  const activity = taskListActivityTimestamp(task);
  const activityDisplay = activity.at ? formatDateTime(activity.at, "minute") : "";
  const updatedFull = formatDateTime(task.updated_at);
  const createdFull = formatDateTime(task.created_at);
  const activityTitle = activity.isUpdated
    ? (createdFull && createdFull !== updatedFull
      ? t("tasks.lastActiveWithCreated", {updated: updatedFull, created: createdFull})
      : t("tasks.lastActive", {updated: updatedFull}))
    : (createdFull ? t("tasks.createdAt", {created: createdFull}) : "");
  const openLabel = [task.code, task.title, tr(taskStatusText(task))].filter(Boolean).join(" ");
  return `<article class="task-card" data-task="${task.id}" data-task-signature="${taskCardSignature(task, project, ws)}">
    <div class="task-card-main" role="button" tabindex="0" data-task-open aria-label="${escapeHTML(openLabel)}">
      <div class="task-card-title"><span class="task-code">${escapeHTML(task.code || "")}</span><h3 data-task-title="${task.id}">${escapeHTML(task.title)}</h3><span class="status task-card-title-status ${statusClass(task.status)}">${taskStatusText(task)}</span></div>
      ${goal && goal !== task.title ? `<p class="task-goal">${escapeHTML(goal)}</p>` : ""}
      <div class="task-meta">
        <span title="所属项目">${icon("projects")}<span>${escapeHTML(project?.name || task.project_id)}</span></span>
        <span title="工作目录">${icon("monitor")}<span>${escapeHTML(ws?.root_path || "-")}</span></span>
        ${task.task_branch ? `<span title="任务分支">${icon("branch")}<span>${escapeHTML(task.task_branch)}</span></span>` : ""}
        <span data-task-tokens title="${escapeHTML(t("tasks.tokensTooltip", {exact: exactTokens}))}">${icon("model")}<span>${compactTokens} tokens</span></span>
        ${activityDisplay ? `<span data-task-activity-time title="${escapeHTML(activityTitle)}">${icon("clock")}<span>${activityDisplay}</span></span>` : ""}
      </div>
    </div>
    ${taskBatch ? taskPickHTML(task) : `<div class="task-card-actions${readonlyBadge ? "" : " has-status"}">
      ${readonlyBadge ? "" : `<span class="status task-card-actions-status ${statusClass(task.status)}"><span class="task-card-actions-status-text">${taskStatusText(task)}</span></span>`}
      ${archived ? `<span class="status warn">归档只读</span>` : task.read_only ? `<button type="button" data-retire-remote-task="${task.id}" class="icon-button danger" title="移除孤立只读任务">${icon("close")}</button><span class="status warn" title="所属设备：${escapeHTML(task.owner_device_id || "未知")}">只读</span>` : task.status === "completed" ? `<span data-completed-readonly class="status warn" title="${t("flow.frozen")}">${tr("已完成只读")}</span><button type="button" data-delete-task="${task.id}" class="icon-button" title="删除任务">${icon("close")}</button>` : `<button type="button" data-edit-task-title="${task.id}" class="icon-button" title="编辑标题">${icon("edit")}</button><button type="button" data-delete-task="${task.id}" class="icon-button" title="删除任务">${icon("close")}</button>`}
    </div>`}
  </article>`;
}

function filteredTasks(): Task[] {
  return taskListItems().filter(item => taskMatchesFilters(
    item,
    state.taskProjectFilters,
    state.taskStatusFilters,
    state.taskDeviceFilters,
  ));
}

// The band is the default work queue: local device, every project, unfinished
// or failed, and never the terminal completed/cancelled Tasks. It reuses the
// shared predicate instead of reading the list's manual filter state.
function taskBandTasks(): Task[] {
  return state.tasks.filter(taskInDefaultTaskScope);
}

// Only the fields the band renders; token counters and timestamps change
// constantly and must not redraw the band on every runtime refresh.
let bandRevision = 0;
function taskBandSignature(task: Task): string {
  return stableTextSignature([task.id, task.code || "", task.title, task.status, task.project_id, task.workspace_id, task.needs_decision, task.read_only]);
}

function syncTaskListTask(task: Task): void {
  bandRevision++;
  const index = state.tasks.findIndex(item => item.id === task.id);
  if (index >= 0) state.tasks[index] = task;
}

// Replace the band in place while the detail stays mounted. The band's own
// cards are the only focus targets inside it, so focus is restored by task id
// across the replacement. Returns false when no band is mounted.
function patchTaskBand(): boolean {
  const band = document.querySelector<HTMLElement>(".task-band");
  if (!band) return false;
  const template = document.createElement("template");
  template.innerHTML = taskBandHTML();
  const next = template.content.querySelector<HTMLElement>(".task-band");
  if (!next) return false;
  const focused = document.activeElement instanceof Element
    ? document.activeElement.closest<HTMLElement>("[data-task-band-open]")?.dataset.taskBandOpen || ""
    : "";
  band.className = next.className;
  band.innerHTML = next.innerHTML;
  if (focused) {
    band.querySelector<HTMLElement>(`[data-task-band-open="${CSS.escape(focused)}"]`)?.focus({preventScroll: true});
  }
  bindTaskBand();
  return true;
}

function taskBandCardHTML(task: Task): string {
  const project = state.projects.find(item => item.id === task.project_id);
  const workspace = state.workspaces.find(item => item.id === task.workspace_id);
  const active = state.selectedTask?.task.id === task.id;
  const label = [task.code, task.title, taskStatusText(task)].filter(Boolean).join(" ");
  return `<button type="button" class="task-band-card${active ? " active" : ""}" data-task-band-open="${escapeHTML(task.id)}" ${active ? 'aria-current="true"' : ""} aria-label="${escapeHTML(label)}">
    <span class="task-band-card-top"><span class="status ${statusClass(task.status)}">${escapeHTML(taskStatusText(task))}</span><span class="task-code">${escapeHTML(task.code || "")}</span></span>
    <strong class="task-band-card-title">${escapeHTML(task.title)}</strong>
    <span class="task-band-card-meta"><span title="所属项目">${icon("projects")}${escapeHTML(task.project_id === "project_pet" ? t("pet.settings.pet") : project?.name || t("task.projectUnknown"))}</span><span title="所属 Workspace">${icon("monitor")}${escapeHTML(workspace?.name || task.workspace_id)}</span></span>
  </button>`;
}

function taskBandHTML(): string {
  const tasks = taskBandTasks();
  const expanded = taskBandExpanded();
  const narrow = taskBandNarrow();
  const body = tasks.length
    ? `<div class="task-band-list">${tasks.map(taskBandCardHTML).join("")}</div>`
    : `<div class="task-band-empty">${icon("tasks")}<strong>没有需要处理的任务</strong><small>未完成与异常的本机任务会出现在这里。</small></div>`;
  const band = `<aside class="task-band${expanded ? "" : " collapsed"}${narrow && expanded ? " narrow-expanded" : ""}" data-task-band aria-label="任务带">
        <header class="task-band-head"><div><strong>任务</strong><small title="${t("flow.band")}">${DEFAULT_TASK_SCOPE_LABEL}</small></div><span class="task-band-count" title="符合条件的任务数">${tasks.length}</span><button type="button" class="icon-button" data-task-band-toggle aria-label="收起任务带" title="收起任务带">${icon("chevron-left")}</button></header>
        <div class="task-band-body">${body}</div>
        <button type="button" class="task-band-rail" data-task-band-toggle aria-label="展开任务带" title="展开任务带">${icon("chevron-right")}<span>任务</span>${tasks.length ? `<small>${tasks.length}</small>` : ""}</button>
      </aside>`;
  return `${narrow && expanded ? '<button type="button" class="task-band-backdrop" data-task-band-close aria-label="收起任务带"></button>' : ""}${band}`;
}

function closeTaskBandOverlay(): void {
  if (!state.taskBandNarrowOpen) return;
  state.taskBandNarrowOpen = false;
  render();
  document.querySelector<HTMLElement>(".task-band-rail[data-task-band-toggle]")?.focus({preventScroll: true});
}

function bindTaskBand(): void {
  const focusBandToggle = () => {
    const toggles = [...document.querySelectorAll<HTMLElement>("[data-task-band-toggle]")];
    (toggles.find(toggle => toggle.offsetParent !== null) || toggles[0])?.focus();
  };
  document.querySelectorAll<HTMLElement>("[data-task-band-toggle]").forEach(button => {
    button.addEventListener("click", () => {
      if (taskBandNarrow()) {
        // Narrow windows never let the band take width from the detail; the
        // expanded band floats over it and the saved preference stays intact.
        state.taskBandNarrowOpen = !state.taskBandNarrowOpen;
      } else {
        state.taskBandCollapsed = !state.taskBandCollapsed;
        persistTaskBandCollapsed(state.taskBandCollapsed);
      }
      render();
      focusBandToggle();
    });
  });
  document.querySelectorAll<HTMLElement>("[data-task-band-close]").forEach(button => {
    button.addEventListener("click", () => closeTaskBandOverlay());
  });
  document.querySelectorAll<HTMLElement>("[data-task-band-open]").forEach(button => {
    button.addEventListener("click", () => {
      const taskID = button.dataset.taskBandOpen || "";
      if (!taskID || openingTaskID === taskID) return;
      if (taskID === state.selectedTask?.task.id) {
        if (taskBandNarrow()) {
          state.taskBandNarrowOpen = false;
          render();
        }
        return;
      }
      // In a narrow window the band is an overlay; picking a Task should reveal
      // the detail it was covering.
      state.taskBandNarrowOpen = false;
      taskCardFocusReturnID = taskID;
      void openTask(taskID).catch(error => {
        taskCardFocusReturnID = "";
        setMessage("error", error instanceof Error ? error.message : String(error));
        render();
      });
    });
  });
}

function tasksPageHTML(): string {
  // Counts describe the whole set, so they come from the server aggregate
  // rather than the loaded page; a page-derived count is wrong as soon as the
  // list outgrows one page. Until the first response lands, show no numbers.
  const counts = state.taskFacetCounts;
  const projectOptions = state.projects.map(item => ({
    value: item.id, label: item.name, count: counts?.project?.[item.id],
  }));
  const localOnly = state.taskDeviceFilters.size === 1 && state.taskDeviceFilters.has(LOCAL_TASK_DEVICE_FILTER);
  const sameScope = !taskSearchQuery.trim() && !state.taskProjectFilters.size && (!state.taskDeviceFilters.size ||
    (localOnly && !Object.entries(counts?.device || {}).some(([id, n]) => id !== LOCAL_TASK_DEVICE_FILTER && n > 0)));
  const statusCounts = taskScope?.status || (sameScope ? counts?.status : undefined) || {};
  const groupedStatus = taskStatusGroupCounts(taskScope || !scopedTasks() ? statusCounts : counts?.status || {});
  const activeOnly = state.taskStatusFilters.has("active");
  const statusOptions: TaskFilterOption[] = (Object.keys(TASK_STATUS_GROUP_LABELS) as TaskStatusGroup[]).map(group => ({
    value: group, label: t(`tasks.filter.status.${group}`), count: groupedStatus[group],
  }));
  if (activeOnly) {
    statusOptions.unshift({
      value: "active", label: t("tasks.filter.status.active"),
      count: taskScope ? taskScope.status.active || 0 : undefined,
    });
  }
  const deviceOptions = taskDeviceFilterOptions(counts?.device || {});
  const filtered = filteredTasks();
  const rows = filtered.map(item => taskCardHtml(item)).join("");
  const hiddenCounts = taskStatusGroupCounts(statusCounts);
  if (activeOnly) hiddenCounts.open -= statusCounts.active || 0;
  const hidden = hiddenTaskStatusGroups(hiddenCounts, state.taskStatusFilters);
  const cancelled = isDefaultTaskFilterSelection(state.taskProjectFilters, state.taskStatusFilters, state.taskDeviceFilters)
    ? statusCounts.cancelled || 0 : 0;
  const hiddenText = hiddenTaskStatusText(hidden, cancelled, (group, count) => {
    const status = group === "cancelled" ? tr(statusLabel(group))
      : activeOnly && group === "open" ? t("tasks.filter.status.otherOpen") : t(`tasks.filter.status.${group}`);
    return t("tasks.hiddenGroup", {count, status});
  });
  const sourceLabel = (item: {read_only?: boolean; owner_device_id?: string}) => item.read_only
    ? t("tasks.mirrorHit", {device: item.owner_device_id || t("tasks.unknownDevice")}) : t("tasks.localHit");
  const hits = (taskScope?.hidden || []).map(item =>
    `<button type="button" data-task-hit="${escapeHTML(item.id)}">${escapeHTML(item.code)} · ${escapeHTML(tr(statusLabel(item.status)))} · ${escapeHTML(sourceLabel(item))} · ${t("tasks.viewHit")}</button>`).join("");
  const totalTasks = counts ? Object.values(counts.status || {}).reduce((sum, value) => sum + value, 0) : 0;
  const searchActive = Boolean(taskSearchQuery.trim());
  const loaded = taskListItems().length;
  const countTitle = t("tasks.matchCount", {matched: taskScope?.matched ?? filtered.length, loaded});
  const searchStatus = taskSearchError ? t("tasks.searchError") : scopedTasks() && taskSearchPage.loadingMore && !taskSearchSilent ? t("tasks.searchLoading") : "";
  const onlyProject = state.taskProjectFilters.size === 1 && [...state.taskProjectFilters][0];
  const emptyProject = onlyProject && !searchActive && counts?.project && !counts.project[onlyProject] &&
    taskCreationProjects(state.projects).some(item => item.id === onlyProject);
  const empty = emptyProject ? `${t("tasks.emptyProject")} <button type="button" data-create-first-task>${t("tasks.createFirst")}</button>`
    : hiddenText ? t("tasks.hiddenOnly") : searchActive || state.tasks.length ? tr("没有符合条件的任务") : tr("创建第一个任务开始执行。");
  const noMatchHint = taskLoadMoreNoMatch
    ? `<div class="task-filter-hint" data-task-load-more-empty>${icon("filter")}<span>${t("tasks.noNewMatches")}</span>${state.taskStatusFilters.size && !hiddenText ? `<button type="button" data-task-show-all>${t("tasks.showAll")}</button>` : ""}</div>`
    : "";
  return `<section class="page">
    ${pageHead("任务", "Task 是长期目标，每条用户输入创建一个独立 Turn。", `<button data-dialog="task">${icon("plus")}创建任务</button>`)}
    <div data-onboarding-host></div>
    ${temporaryTaskBanner()}
    <div class="task-search-bar"><input id="task-list-search" type="search" autocomplete="off" data-allow-rerender="true" placeholder="${t("tasks.search")}" aria-label="${t("tasks.search")}" value="${escapeHTML(taskSearchQuery)}"><span class="task-search-status" aria-live="polite">${escapeHTML(searchStatus)}</span>
      <button type="button" data-task-batch-toggle ${deletingTasks || taskDeleteJob.running() ? "disabled" : ""}>${t(taskBatch ? "tasks.batch.exit" : "tasks.batch.enter")}</button>
    </div>
    <div class="task-filters">
      ${taskFilterPopover("project", t("tasks.filter.project"), t("tasks.filter.project.all"), projectOptions)}
      ${taskFilterPopover("status", t("tasks.filter.status"), t("tasks.filter.status.all"), statusOptions)}
      ${taskFilterPopover("device", t("tasks.filter.device"), t("tasks.filter.device.all"), deviceOptions)}
      ${activeOnly ? `<button type="button" data-task-show-all aria-label="${t("tasks.showAll")}">${t("tasks.filter.status.active")} ×</button>` : ""}
      <span class="task-count" title="${escapeHTML(countTitle)}">${escapeHTML(countTitle)}${counts ? " / "+t("tasks.globalCount", {count: totalTasks}) : ""}</span>
    </div>
    <div data-task-batch-host>${taskBatchHTML()}</div>
    ${hiddenText ? `<div class="task-filter-hint" data-task-hidden-status>${icon("filter")}<span>${t("tasks.hidden", {groups: hiddenText})}</span>${hits}<button type="button" data-task-show-all>${t("tasks.showAll")}</button></div>` : ""}
    <div class="task-list" tabindex="-1">${rows || `<div class="empty">${searchStatus ? "" : empty}</div>`}${noMatchHint}${emptyProject ? "" : loadMoreHTML("tasks")}</div>
    ${taskDialog()}
  </section>`;
}

function tasksView(): string {
  if (state.selectedTask) return taskDetailView(state.selectedTask);
  return shell(tasksPageHTML());
}

interface TaskListFocus {
  task: string;
  tag: string;
  attributes: string;
  selectionStart?: number | null;
  selectionEnd?: number | null;
}

function taskListFocusAttributes(element: HTMLElement): string {
  return [...element.attributes]
    .filter(attribute => attribute.name.startsWith("data-"))
    .map(attribute => `${attribute.name}=${attribute.value}`)
    .sort()
    .join(";");
}

function captureTaskListFocus(root: HTMLElement): TaskListFocus | null {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement) || !root.contains(active)) return null;
  const control = active as HTMLInputElement;
  return {
    task: active.closest<HTMLElement>("[data-task]")?.dataset.task || "",
    tag: active.tagName,
    attributes: taskListFocusAttributes(active),
    selectionStart: "selectionStart" in control ? control.selectionStart : undefined,
    selectionEnd: "selectionEnd" in control ? control.selectionEnd : undefined,
  };
}

function restoreTaskListFocus(root: HTMLElement, state: TaskListFocus | null): void {
  if (!state) return;
  const scopes = state.task
    ? [...root.querySelectorAll<HTMLElement>(`[data-task="${CSS.escape(state.task)}"]`)]
    : [root];
  for (const scope of scopes) {
    const candidates = [scope, ...scope.querySelectorAll<HTMLElement>("*")]
      .filter(element => element.tagName === state.tag && taskListFocusAttributes(element) === state.attributes);
    const target = candidates.find(element => !element.hasAttribute("disabled"));
    if (!target) continue;
    try { target.focus({preventScroll: true}); } catch { target.focus(); }
    const control = target as HTMLInputElement;
    if (state.selectionStart !== undefined && "setSelectionRange" in control) {
      try { control.setSelectionRange(state.selectionStart, state.selectionEnd ?? state.selectionStart); } catch { /* unsupported input type */ }
    }
    return;
  }
  // The row (or the focused control in it) was removed by the refresh. Keep
  // focus on the list container instead of letting it drop onto BODY.
  try { root.focus({preventScroll: true}); } catch { root.focus(); }
}

function patchTaskRows(list: HTMLElement, nextList: HTMLElement): void {
  const selector = ":scope > article[data-task]";
  const desired = [...nextList.querySelectorAll<HTMLElement>(selector)];
  const current = new Map([...list.querySelectorAll<HTMLElement>(selector)].map(row => [row.dataset.task || "", row]));
  const plan = planKeyedNodes(
    [...current].map(([key, row]) => ({key, signature: row.dataset.taskSignature || ""})),
    desired.map(row => ({key: row.dataset.task || "", signature: row.dataset.taskSignature || ""})),
  );
  const source = new Map(desired.map(row => [row.dataset.task || "", row]));
  const replace = new Set(plan.replace);
  const focus = captureTaskListFocus(list);
  for (const key of plan.remove) current.get(key)?.remove();
  let previous: Element | null = null;
  for (const key of plan.order) {
    const next = source.get(key);
    if (!next) continue;
    let row = current.get(key) || null;
    // Unchanged rows stay the exact same node. Only changed rows are replaced,
    // which is what keeps scroll and in-row focus stable across refreshes.
    if (row && replace.has(key)) {
      const replacement = next.cloneNode(true) as HTMLElement;
      row.replaceWith(replacement);
      row = replacement;
    }
    if (!row) {
      row = next.cloneNode(true) as HTMLElement;
      list.insertBefore(row, previous ? previous.nextSibling : list.firstElementChild);
    } else {
      const expected = previous ? previous.nextElementSibling : list.firstElementChild;
      if (row !== expected) list.insertBefore(row, previous ? previous.nextSibling : list.firstElementChild);
    }
    previous = row;
  }
  restoreTaskListFocus(list, focus);
}

function patchTaskListTail(list: HTMLElement, nextList: HTMLElement): void {
  const isRow = (element: Element) => element.matches("article[data-task]");
  const current = [...list.children].filter(element => !isRow(element));
  const desired = [...nextList.children].filter(element => !isRow(element));
  if (current.map(element => element.outerHTML).join("") === desired.map(element => element.outerHTML).join("")) return;
  const focus = captureTaskListFocus(list);
  current.forEach(element => element.remove());
  list.append(...desired.map(element => element.cloneNode(true)));
  restoreTaskListFocus(list, focus);
}

function patchTaskHiddenHint(section: HTMLElement, nextSection: HTMLElement): void {
  const current = section.querySelector<HTMLElement>("[data-task-hidden-status]");
  const desired = nextSection.querySelector<HTMLElement>("[data-task-hidden-status]");
  if (!desired) {
    current?.remove();
    return;
  }
  if (!current) {
    section.querySelector(".task-list")?.before(desired.cloneNode(true));
    return;
  }
  if (current.outerHTML !== desired.outerHTML) replaceInteractiveRegion(current, desired.innerHTML);
}

// performListRefresh reconciles only the task list's changed rows and chrome.
// Returning false means the expected list shell is absent (another view, or a
// detail just opened), and the caller falls back to a full render.
function patchTaskList(): boolean {
  if (state.selectedTask || openingTaskID) return false;
  const section = document.querySelector<HTMLElement>("section.page");
  const list = section?.querySelector<HTMLElement>(".task-list");
  const filters = section?.querySelector<HTMLElement>(".task-filters");
  if (!section || !list || !filters) return false;
  const template = document.createElement("template");
  template.innerHTML = tasksPageHTML();
  const nextSection = template.content.querySelector<HTMLElement>("section.page");
  const nextList = nextSection?.querySelector<HTMLElement>(".task-list");
  const nextFilters = nextSection?.querySelector<HTMLElement>(".task-filters");
  if (!nextSection || !nextList || !nextFilters) return false;

  // The filters popover holds open state, checkbox selection and focus. Swapping
  // only its inner HTML through the interactive-region helper restores all of
  // them, while the surrounding page and scroll position stay untouched.
  if (filters.outerHTML !== nextFilters.outerHTML) replaceInteractiveRegion(filters, nextFilters.innerHTML);

  const count = section.querySelector<HTMLElement>(".task-count");
  const nextCount = nextSection.querySelector<HTMLElement>(".task-count");
  if (count && nextCount && (count.textContent !== nextCount.textContent || count.title !== nextCount.title)) {
    count.textContent = nextCount.textContent;
    count.title = nextCount.title;
  }

  const searchStatus = section.querySelector(".task-search-status");
  if (searchStatus) searchStatus.textContent = nextSection.querySelector(".task-search-status")?.textContent || "";
  const toggle = section.querySelector<HTMLButtonElement>("[data-task-batch-toggle]");
  if (toggle) {
    toggle.textContent = t(taskBatch ? "tasks.batch.exit" : "tasks.batch.enter");
    toggle.disabled = deletingTasks || taskDeleteJob.running();
  }
  const batchHost = section.querySelector<HTMLElement>("[data-task-batch-host]");
  const nextBatch = nextSection.querySelector<HTMLElement>("[data-task-batch-host]");
  if (batchHost && nextBatch && batchHost.innerHTML !== nextBatch.innerHTML) {
    const focus = captureTaskListFocus(batchHost);
    batchHost.innerHTML = nextBatch.innerHTML;
    restoreTaskListFocus(batchHost, focus);
  }
  patchTaskHiddenHint(section, nextSection);
  patchTaskRows(list, nextList);
  patchTaskListTail(list, nextList);
  // Replaced rows, filter controls and the tail are fresh nodes; bind them now
  // so actions work immediately, without unsettling the untouched rows.
  bindTaskListControls(section);
  return true;
}

function taskDialog(): string {
  const projects = taskCreationProjects(state.projects);
  const projectID = defaultTaskProject(projects);
  const autoSkills = autoTaskSkillIDs(projectID);
  const mcp = renderMCPOptions(state.mcpServers, [], {excludeBuiltin: true});
  const agentConfig = renderAgentConfigForm({
    prefix: "task",
    models: state.models,
    accounts: state.codexAccounts,
    agyAccounts: state.agyAccounts,
    claudeAccounts: state.claudeAccounts,
    skills: state.skills,
    mcpServers: state.mcpServers,
    projectID,
    effort: "high",
    skillIDs: autoSkills,
    mcpIDs: [],
    fastMode: false,
    skillsBody: taskSkillOptions(projectID, autoSkills),
    skillsBodyID: "task-skill-options",
    mcpBody: mcp.body,
    mcpBodyID: "task-mcp-options",
    mcpTotal: mcp.total,
  });
  // The first submit button is the native Enter default and the fallback for requestSubmit().
  return `<dialog id="task-dialog" class="wide agent-config-dialog"><form id="task-form">
    <div class="dialog-head"><div><h2>创建任务</h2><small>${t("flow.creationHelp")}</small></div><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div>
    <div class="dialog-body">
      <section class="agent-config-section">
        <h3>基本信息</h3>
        <label>标题<input name="title" required></label>
        <div class="two"><label>项目<select name="project_id" id="task-project" required>${projects.map(item => `<option value="${escapeHTML(item.id)}" ${item.id === projectID ? "selected" : ""}>${escapeHTML(item.name)}</option>`).join("")}</select></label><label>Workspace<select name="workspace_id" id="task-workspace" required></select></label></div>
        <label>目标<textarea name="request" required></textarea></label>
      </section>
      ${agentConfig}
      <section class="agent-config-section agent-config-task">
        <h3>${tr("任务设置")}</h3>
        <details><summary>${t("flow.more")}</summary>
        <div class="two"><label>协作模式<select name="collaboration_mode"><option value="auto">Auto</option><option value="single">Single</option></select></label><label>最大 Agent 数<input name="max_agents" type="number" min="1" value="3"></label></div>
        <label>Knowledge<select name="knowledge_policy"><option value="enabled">开启</option><option value="disabled">关闭</option></select></label>
        </details>
        <div id="task-channel-handoff" class="task-handoff" hidden></div>
        <div id="task-git-isolation"><label>任务隔离<select name="isolation" id="task-isolation"><option value="inplace" selected>原地执行（默认）</option><option value="worktree">独立 Worktree</option></select></label><div id="task-worktree-settings"><label>Worktree 根目录<input name="worktree_dir" id="task-worktree-dir" placeholder="默认：仓库上一级/.aha2-worktrees"></label><div class="field-help">系统会在根目录下追加 Task ID；切换为原地执行后不使用此配置。</div></div><div class="two" id="task-branches"><label>目标分支<input name="target_branch" placeholder="默认当前分支"></label><label>任务分支<input name="task_branch" placeholder="aha/task-name"></label></div></div>
      </section>
    </div>
    <div class="dialog-actions agent-config-actions"><button type="button" data-close>取消</button><button class="primary" type="submit" name="start_mode" value="immediate">${t("flow.start")}</button><button type="submit" name="start_mode" value="manual">${t("flow.save")}</button></div>
  </form></dialog>`;
}

// Keeps each collapsed summary truthful about what is switched on inside it.
// Both dialogs share the same helpers, so the create panel and the Agent config
// dialog report counts in exactly the same words.
function syncMCPFoldCount(scope: string, id: string): void {
  const root = document.querySelector<HTMLElement>(`#${scope}`);
  if (!root) return;
  const selected = root.querySelectorAll<HTMLInputElement>(`#${id} input[name="mcp_server_ids"]`).length;
  const checked = root.querySelectorAll<HTMLInputElement>(`#${id} input[name="mcp_server_ids"]:checked`).length;
  const badge = root.querySelector<HTMLElement>(`#${id} [data-fold-count]`);
  if (badge) badge.textContent = checked ? `已选 ${checked}` : (selected ? "未选择" : "无可用");
}

function syncSkillsFoldCount(scope: string, id: string): void {
  const root = document.querySelector<HTMLElement>(`#${scope}`);
  if (!root) return;
  const selected = root.querySelectorAll<HTMLInputElement>(`#${id} input[name="skill_ids"]:checked`).length;
  const badge = root.querySelector<HTMLElement>(`#${id} [data-fold-count]`);
  if (badge) badge.textContent = selected ? `已选 ${selected}` : "未选择";
}

// A model without Fast disables the switch: it keeps its checked state for a
// model that has it, but the form sends no fast_mode (the server keeps or
// defaults it, and each run checks the live catalog) and summaries show off.
function fastModePayload(prefix: string, root: ParentNode = document): {fast_mode?: boolean} {
  const input = root.querySelector<HTMLInputElement>(`#${prefix}-fast-mode-row input[name="fast_mode"]`);
  return input?.disabled ? {} : {fast_mode: Boolean(input?.checked)};
}

function syncFastFoldCount(scope: string, prefix: string): void {
  const root = document.querySelector<HTMLElement>(`#${scope}`);
  if (!root) return;
  const checked = fastModePayload(prefix, root).fast_mode;
  const badge = root.querySelector<HTMLElement>(`#${prefix}-fast-fold [data-fold-count]`);
  if (badge) badge.textContent = checked ? "开" : "关";
}

// The advanced section carries one combined summary next to its title, matching
// the fold badges underneath: 技能 N · MCP N · Fast 开/关.
function syncAdvancedSummary(scope: string, prefix: string): void {
  const root = document.querySelector<HTMLElement>(`#${scope}`);
  if (!root) return;
  const skills = root.querySelectorAll<HTMLInputElement>(`#${prefix}-skills-fold input[name="skill_ids"]:checked`).length;
  const mcp = root.querySelectorAll<HTMLInputElement>(`#${prefix}-mcp-fold input[name="mcp_server_ids"]:checked`).length;
  const fast = !!fastModePayload(prefix, root).fast_mode;
  const backend = root.querySelector<HTMLSelectElement>(`#${prefix}-backend`)?.value || "";
  const summary = root.querySelector<HTMLElement>(`#${prefix}-advanced-summary`);
  if (!summary) return;
  if (!root.querySelector<HTMLElement>(`#${prefix}-skills-fold`)) {
    summary.textContent = backend === "codex" ? t(fast ? "task.config.fastOn" : "task.config.fastOff") : "";
    return;
  }
  summary.textContent = agentConfigSummary(skills, mcp, fast, backend);
}

function syncTaskFormFoldCounts(): void {
  syncSkillsFoldCount("task-dialog", "task-skills-fold");
  syncMCPFoldCount("task-dialog", "task-mcp-fold");
  syncFastFoldCount("task-dialog", "task");
  syncAdvancedSummary("task-dialog", "task");
}

function syncAgentFoldCounts(): void {
  syncSkillsFoldCount("agent-config-dialog", "agent-config-skills-fold");
  syncMCPFoldCount("agent-config-dialog", "agent-config-mcp-fold");
  syncFastFoldCount("agent-config-dialog", "agent-config");
  syncAdvancedSummary("agent-config-dialog", "agent-config");
}
let slashCommandSelection = 0;
let slashCommandDismissed = false;

function dismissTaskSlashCommands(): void {
  slashCommandDismissed = true;
  const menu = document.querySelector<HTMLElement>("#slash-command-menu");
  if (menu) menu.hidden = true;
}

function availableTaskSlashCommands(): typeof TASK_SLASH_COMMANDS[number][] {
  const detail = state.selectedTask;
  if (!detail) return [];
  const turns = latestAgentTurns(detail.turns);
  const active = turns.some(turn => isActiveTurn(turn.status));
  const selectedActive = turns.some(turn => turn.agent_id === state.selectedTaskAgent && isActiveTurn(turn.status));
  return TASK_SLASH_COMMANDS.filter(command => {
    if (command.name === "/interrupt") return active;
    if (command.name === "/complete") return !active && detail.task.status !== "completed";
    if (command.name === "/compact" || command.name === "/reset") return !selectedActive && detail.task.status !== "draft";
    if (command.name === "/reopen") return ["completed", "failed", "blocked", "cancelled"].includes(detail.task.status);
    return false;
  });
}

function matchingTaskSlashCommands(value: string): typeof TASK_SLASH_COMMANDS[number][] {
  return matchingSlashCommands(value, availableTaskSlashCommands());
}

function slashCommandMenuHtml(value: string): string {
  const commands = matchingTaskSlashCommands(value);
  slashCommandSelection = Math.min(slashCommandSelection, Math.max(0, commands.length - 1));
  return commands.map((command, index) => `<button type="button" class="${index === slashCommandSelection ? "active" : ""}" data-slash-command="${escapeHTML(command.insert)}"><span>task</span><strong>${escapeHTML(command.name)}</strong><small>${escapeHTML(command.desc)}</small></button>`).join("");
}

function exactTaskSlashCommand(value: string): typeof TASK_SLASH_COMMANDS[number] | undefined {
  return exactSlashCommand(value, availableTaskSlashCommands());
}

function taskTakeoverDialog(detail: TaskDetail): string {
  if (!detail.task.read_only) return "";
  const workspaces = state.workspaces.filter(item => item.project_id === detail.task.project_id && !item.read_only && Boolean(item.root_path));
  const hardware = detail.hardware || [];
  const groups = hardware.map(group => `<fieldset class="takeover-hardware" data-hardware-id="${escapeHTML(group.id)}"><legend>${escapeHTML(group.description || group.id)}</legend><input type="hidden" data-field="id" value="${escapeHTML(group.id)}"><input type="hidden" data-field="description" value="${escapeHTML(group.description || "")}"><input type="hidden" data-field="mode" value="${escapeHTML(group.mode)}"><div class="two"><label>本机串口<input data-field="serial-device" placeholder="${escapeHTML(group.serial?.device || "无需串口")}" ${group.serial?.device ? "required" : ""}></label><label>Baudrate<input data-field="serial-baudrate" type="number" value="${Number(group.serial?.baudrate || 115200)}"></label></div>${group.network?.protocol === "adb" && group.network?.adb_connection === "usb" ? `<label>本机 USB 设备序列号<input data-field="network-adb-serial" placeholder="${escapeHTML(group.network?.adb_serial || "")}" required></label><input type="hidden" data-field="network-adb-connection" value="usb">` : `<div class="two"><label>本机网络地址<input data-field="network-host" placeholder="${escapeHTML(group.network?.host || "无需网络")}" ${group.network?.host ? "required" : ""}></label><label>端口<input data-field="network-port" type="number" value="${Number(group.network?.port || 22)}"></label></div><input type="hidden" data-field="network-adb-connection" value="${group.network?.protocol === "adb" ? (group.network?.adb_connection === "tcp" ? "tcp" : "wireless") : ""}">`}<input type="hidden" data-field="network-protocol" value="${escapeHTML(group.network?.protocol || "raw")}"><input type="hidden" data-field="network-ssh-auth" value="${escapeHTML(group.network?.ssh_auth || "auto")}"><label>用户名<input data-field="username" value="${escapeHTML(group.username || "")}"></label>${group.password_configured ? `<label class="reuse-remote-secret"><input data-field="reuse-remote-credential" type="checkbox" checked>复用已同步的端到端加密凭据</label>` : ""}<label>${group.password_configured ? "或输入新密码" : "密码（可选）"}<input data-field="password" type="password" autocomplete="new-password"></label></fieldset>`).join("");
  return `<dialog id="task-takeover-dialog" class="wide"><form id="task-takeover-form"><div class="dialog-head"><h2>接管只读 Task</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><p class="field-help">接管会创建新的本机 Task。请重新选择本机 Workspace，并确认所有设备专属路径和端点。</p><label>标题<input name="title" required value="${escapeHTML(detail.task.title)} (本机)"></label><label>需求<textarea name="request" required>${escapeHTML(detail.task.original_request || detail.task.current_goal || detail.task.title)}</textarea></label><label>本机 Workspace<select name="workspace_id" id="takeover-task-workspace" required>${workspaces.map(item => `<option value="${item.id}">${escapeHTML(item.name)} · ${escapeHTML(item.root_path)}</option>`).join("") || '<option value="">请先为此项目创建本机 Workspace</option>'}</select></label>${runtimeFieldsHTML("takeover-task", state.models, state.codexAccounts, {}, "", {agyAccounts: state.agyAccounts, claudeAccounts: state.claudeAccounts})}<div class="two"><label>推理强度<select name="reasoning_effort" id="takeover-task-effort"></select></label><label>文件访问<select name="filesystem"><option value="workspace-write">工作区可写</option><option value="read-only">只读</option><option value="danger-full-access">完全访问</option></select></label></div><div class="two"><label>协作模式<select name="collaboration_mode"><option value="auto" ${detail.task.collaboration_mode === "auto" ? "selected" : ""}>Auto</option><option value="single" ${detail.task.collaboration_mode === "single" ? "selected" : ""}>Single</option></select></label><label>最大 Agent 数<input name="max_agents" type="number" min="1" value="${Number(detail.task.max_agents || 3)}"></label></div><label>审批<select name="approval"><option value="never">无需确认</option><option value="auto">自动批准</option></select></label>${groups ? `<section><h3>本机硬件重绑定</h3>${groups}</section>` : ""}<div class="dialog-actions"><button type="button" data-close>取消</button><button class="primary" type="submit" ${workspaces.length ? "" : "disabled"}>创建本机 Task</button></div></form></dialog>`;
}

// Binding a route needs a local, editable Task; channel-hosted and read-only
// mirrors still render the approval section, just without the route switcher.
function taskChannelRouteEditable(detail: TaskDetail | null | undefined): boolean {
  return Boolean(detail && !detail.task.read_only && !detail.task.channel_instance_id);
}

function taskChannelPanelHTML(): string {
  const detail = state.selectedTask;
  const approvals = detail ? taskPermissionSectionHtml(detail) : "";
  // Channel-hosted and read-only mirrors cannot bind a route; the approval
  // section still renders on its own.
  if (!taskChannelRouteEditable(detail)) {
    return `<div class="task-channel-tool">${approvals}</div>`;
  }
  const module = taskChannelPanelPage.loaded();
  if (!module) {
    void taskChannelPanelPage.load();
    return `<div class="task-channel-tool">${lazyPageState(taskChannelPanelPage)}${approvals}</div>`;
  }
  return module.renderTaskChannelPanel({
    taskID: detail?.task.id || "", loading: state.taskChannelLoading, result: state.taskChannelState,
    memberQuery: state.taskChannelMemberQuery, approvalsHTML: approvals,
  });
}

// The toolbar entry shows whether any channel is bound; the selected group
// comes from the server, which falls back to the first route when the
// remembered group was unbound or moved to another Task.
function applyTaskChannelResult(result: TaskChannelState): void {
  state.taskChannelState = result;
  const routes = result.routes ?? (result.route ? [result.route] : []);
  const selected = routes.find(route => route.conversation_id === result.selected_conversation_id) || routes[0];
  if (selected?.conversation_id !== state.taskChannelSelected) state.taskChannelMemberQuery = "";
  state.taskChannelSelected = selected?.conversation_id || "";
  // A route whose conversation left the selectable list still counts as bound.
  const view: Partial<TaskChannelRouteView> = selected || {};
  state.taskChannelDestination = selected
    ? result.destinations.find(item => item.conversation_id === selected.conversation_id) || {
      conversation_id: selected.conversation_id, instance_id: selected.instance_id, instance_name: view.instance_name || "",
      provider_key: view.provider_key || "", endpoint_kind: view.endpoint_kind === "group_digital_human" ? "group_digital_human" : "assistant_dm",
      display_name: view.display_name || "", status: "unavailable", updated_at: "",
    }
    : null;
}

// Another page, the pet or a takeover changed this Task's bindings. The open
// panel reloads with the selected group (the server falls back to the first
// route if that group left); a closed panel only refreshes the toolbar entry.
function refreshTaskChannelRoutes(taskID: string): void {
  if (!state.selectedTask || state.selectedTask.task.id !== taskID || !taskChannelRouteEditable(state.selectedTask)) return;
  if (state.taskTool === "channel") {
    void reloadTaskChannelState(false).then(() => render()).catch(() => undefined);
  } else {
    void loadTaskChannelDestination(taskID, taskOpenVersion);
  }
}

async function reloadTaskChannelState(renderAfter = true, conversationID = ""): Promise<void> {
  // Channel-hosted and read-only Tasks cannot have a primary route; asking the
  // server would return 400 and surface a false error just because the channel
  // page is pinned. The page still renders approvals.
  if (!state.selectedTask || !taskChannelRouteEditable(state.selectedTask)) return;
  const taskID = state.selectedTask.task.id;
  const loadVersion = ++taskChannelLoadVersion;
  state.taskChannelLoading = true;
  if (renderAfter) render();
  try {
    const result = await api.taskChannelRoutes(taskID, conversationID || state.taskChannelSelected);
    if (loadVersion !== taskChannelLoadVersion || !state.selectedTask || state.selectedTask.task.id !== taskID) return;
    applyTaskChannelResult(result);
  } finally {
    if (loadVersion !== taskChannelLoadVersion) return;
    state.taskChannelLoading = false;
    if (renderAfter) render();
  }
}

function currentAttachmentDrafts(): Attachment[] {
  if (!state.selectedTask) return [];
  return readTaskDraft(state.taskDraftStore, state.selectedTask.task.id, state.selectedTaskAgent).attachments;
}

function attachmentURL(item: Pick<Attachment, "task_id" | "id">): string {
  return `/api/v1/tasks/${encodeURIComponent(item.task_id)}/attachments/${encodeURIComponent(item.id)}`;
}

function attachmentSize(size: number): string {
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
  return `${(size / (1024 * 1024)).toFixed(1)} MB`;
}

function previewableAttachment(mediaType: string): boolean {
  return ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(mediaType);
}

function attachmentTrayHTML(attachments: Attachment[]): string {
  return attachments.length ? `<div class="composer-attachment-tray">${attachments.map(item => `<article>${previewableAttachment(item.media_type) ? `<img src="${attachmentURL(item)}" alt="">` : icon("attachment")}<span><strong>${escapeHTML(item.name)}</strong><small>${attachmentSize(item.size)}</small></span><button type="button" class="icon-button" data-remove-attachment="${escapeHTML(item.id)}" title="移除附件">${icon("close")}</button></article>`).join("")}</div>` : "";
}

function attachmentButtonTitle(): string {
  return messageAttachmentUploadPending ? "正在上传附件" : `添加附件或直接粘贴图片（${taskAttachmentLimitHint()}）`;
}

function messageAttachmentBlockedReason(disabled: boolean, count: number): string {
  if (disabled) return "当前无法上传附件";
  if (messageSubmitPending) return "消息发送中…";
  if (messageAttachmentUploadPending) return "正在上传附件";
  if (count >= TASK_ATTACHMENT_MAX_COUNT) return "附件数量已达上限";
  return "";
}

function attachmentButtonContent(count: number): string {
  return messageAttachmentUploadPending
    ? `${icon("spinner", true)}<small>${count}</small>`
    : `${icon("attachment")}${count ? `<small>${count}</small>` : ""}`;
}

function renderAttachmentComposer(disabled: boolean): string {
  const attachments = currentAttachmentDrafts();
  return `<span class="composer-attachment-drop-hint" hidden></span>${attachmentTrayHTML(attachments)}<input id="message-attachment-input" type="file" multiple hidden ${disabled ? "disabled" : ""}><button id="message-attachment-pick" class="composer-attachment-button" type="button" title="${escapeHTML(attachmentButtonTitle())}" aria-label="${escapeHTML(`添加附件（${taskAttachmentLimitHint()}）`)}" ${messageAttachmentBlockedReason(disabled, attachments.length) ? "disabled" : ""}>${attachmentButtonContent(attachments.length)}</button>`;
}

let messageAttachmentUploadPending = false;

function clipboardImageFiles(event: ClipboardEvent): File[] {
  const clipboard = event.clipboardData;
  if (!clipboard) return [];
  const source = Array.from(clipboard.items || [])
    .filter(item => item.kind === "file" && item.type.startsWith("image/"))
    .map(item => item.getAsFile())
    .filter((file): file is File => Boolean(file));
  const images = source.length ? source : Array.from(clipboard.files || []).filter(file => file.type.startsWith("image/"));
  return images.map((file, index) => {
    if (file.name && !/^image\.(png|jpe?g|gif|webp)$/i.test(file.name)) return file;
    const extension = file.type === "image/jpeg" ? "jpg" : file.type.split("/")[1] || "png";
    return new File([file], `pasted-image-${Date.now()}-${index + 1}.${extension}`, {type: file.type, lastModified: Date.now()});
  });
}

function refreshMessageAttachmentDOM(): void {
  const input = document.querySelector<HTMLInputElement>("#message-attachment-input");
  const button = document.querySelector<HTMLButtonElement>("#message-attachment-pick");
  if (!input || !button) return;
  document.querySelector(".composer-attachment-tray")?.remove();
  const attachments = currentAttachmentDrafts();
  input.insertAdjacentHTML("beforebegin", attachmentTrayHTML(attachments));
  button.title = attachmentButtonTitle();
  button.innerHTML = attachmentButtonContent(attachments.length);
  bindRemoveAttachmentButtons();
  syncTaskComposerState(document.querySelector<HTMLTextAreaElement>("#message-form textarea"));
}

async function uploadMessageAttachments(files: File[]): Promise<void> {
  if (!files.length || !state.selectedTask || messageAttachmentUploadPending) return;
  const taskID = state.selectedTask.task.id;
  const agentID = state.selectedTaskAgent;
  const sameComposer = () => state.selectedTask?.task.id === taskID && state.selectedTaskAgent === agentID;
  const drafts = currentAttachmentDrafts();
  const validationError = taskAttachmentValidationError(drafts.length, files);
  if (validationError) {
    setMessage("error", validationError);
    return;
  }
  const initial = readTaskDraft(state.taskDraftStore, taskID, agentID);
  state.taskDraftStore = writeTaskDraft(state.taskDraftStore, taskID, agentID, {text: initial.text, attachments: drafts});
  persistTaskDrafts();
  messageAttachmentUploadPending = true;
  refreshMessageAttachmentDOM();
  try {
    for (const file of files) {
      const result = await api.uploadAttachment(taskID, file);
      // Re-read the target key after the await: the owner may have switched
      // Task or agent meanwhile, or removed another attachment. Appending to
      // the live entry keeps this upload in its own draft instead of writing
      // whatever the composer happens to show now.
      const current = readTaskDraft(state.taskDraftStore, taskID, agentID);
      state.taskDraftStore = writeTaskDraft(state.taskDraftStore, taskID, agentID, {
        text: current.text,
        attachments: [...current.attachments, result.attachment],
      });
      persistTaskDrafts();
      if (sameComposer()) refreshMessageAttachmentDOM();
    }
    if (sameComposer()) setMessage("notice", `已添加 ${files.length} 个附件`);
  } catch (error) {
    setMessage("error", error instanceof Error ? error.message : String(error));
  } finally {
    messageAttachmentUploadPending = false;
    refreshMessageAttachmentDOM();
  }
}

function bindRemoveAttachmentButtons(): void {
  document.querySelectorAll<HTMLButtonElement>("[data-remove-attachment]").forEach(button => button.addEventListener("click", async () => {
    if (!state.selectedTask) return;
    const taskID = state.selectedTask.task.id;
    const agentID = state.selectedTaskAgent;
    const id = button.dataset.removeAttachment || "";
    button.disabled = true;
    try {
      await api.deleteAttachment(taskID, id);
      // The removal belongs to the Task/agent that owns the button, even if
      // the owner switched away while the request was in flight.
      const current = readTaskDraft(state.taskDraftStore, taskID, agentID);
      state.taskDraftStore = writeTaskDraft(state.taskDraftStore, taskID, agentID, {
        text: current.text,
        attachments: current.attachments.filter(item => item.id !== id),
      });
      persistTaskDrafts();
      if (state.selectedTask?.task.id === taskID && state.selectedTaskAgent === agentID) refreshMessageAttachmentDOM();
    } catch (error) {
      button.disabled = false;
      setMessage("error", error instanceof Error ? error.message : String(error));
    }
  }));
}

function renderTaskSlashCommandMenu(textarea: HTMLTextAreaElement | null): void {
  const menu = document.querySelector<HTMLElement>("#slash-command-menu");
  if (!menu || !textarea) return;
  const html = !slashCommandDismissed && !textarea.disabled && document.activeElement === textarea
    ? slashCommandMenuHtml(textarea.value) : "";
  if (html) {
    const filter = document.querySelector<HTMLDetailsElement>(".conversation-filter-popover[open]");
    if (filter) filter.open = false;
  }
  menu.innerHTML = html;
  menu.hidden = !html;
}

function syncTaskComposerState(textarea: HTMLTextAreaElement | null): void {
  if (!textarea) return;
  const detail = state.selectedTask;
  const agent = detail?.agents.find(item => item.agent_id === state.selectedTaskAgent);
  const runtimeError = agent?.runtime_config_valid === false
    ? (agent.runtime_config_error || "模型配置不可用，请修改模型配置") : "";
  const flags = detail && taskComposerFlags(detail);
  const disabled = Boolean(runtimeError || state.taskDetailLoading || flags?.readOnly || flags?.draft);
  textarea.disabled = disabled || messageSubmitPending;
  if (runtimeError) textarea.placeholder = runtimeError;
  else if (messageSubmitPending) textarea.placeholder = "消息发送中…";
  else if (detail && !disabled) textarea.placeholder = taskMessageHint(detail);
  resizeGrowingTextarea(textarea);
  renderTaskSlashCommandMenu(textarea);
  const attachmentCount = currentAttachmentDrafts().length;
  const input = textarea.form?.querySelector<HTMLInputElement>("#message-attachment-input");
  const button = textarea.form?.querySelector<HTMLButtonElement>("#message-attachment-pick");
  if (input) input.disabled = disabled;
  if (button) button.disabled = Boolean(messageAttachmentBlockedReason(disabled, attachmentCount));
  const send = textarea.form?.querySelector<HTMLButtonElement>("#message-send");
  if (send) send.disabled = textarea.disabled || messageAttachmentUploadPending ||
    (!textarea.value.trim() && attachmentCount === 0);
}

function setTaskComposerText(value: string): void {
  const textarea = document.querySelector<HTMLTextAreaElement>("#message-form textarea");
  if (!textarea) return;
  textarea.value = value;
  state.taskDraft = value;
  if (state.selectedTask) {
    state.taskDraftStore = writeTaskDraft(state.taskDraftStore, state.selectedTask.task.id, state.selectedTaskAgent, {
      text: value,
      attachments: currentAttachmentDrafts(),
    });
    scheduleTaskDraftsPersist();
  }
  dismissTaskSlashCommands();
  syncTaskComposerState(textarea);
  textarea.focus();
}

async function executeTaskSlashCommand(value: string): Promise<boolean> {
  const text = String(value || "").trim().toLowerCase();
  if (!text.startsWith("/")) return false;
  const command = TASK_SLASH_COMMANDS.find(item => item.name === text);
  if (!command) throw new Error(`未知命令：${text}`);
  const detail = state.selectedTask;
  if (!detail) throw new Error("未选择 Task");
  const taskID = detail.task.id;
  if (command.name === "/interrupt") {
    const round = detail.latest_round;
    if (!round || !hasActiveTaskTurn(detail)) {
      throw new Error("当前没有运行中的 Round");
    }
    await api.interruptRound(round.id);
  } else if (command.name === "/complete") {
    await api.completeTask(taskID);
  } else if (command.name === "/reopen") {
    await api.reopenTask(taskID);
  } else {
    const action = command.name === "/compact" ? "compact" : "reset";
    if (!await executeAgentSessionAction(api, taskID, state.selectedTaskAgent, action)) return true;
  }
  await refreshTaskRuntime(taskID);
  return true;
}

function updateLiveDurations(): void {
  const now = performance.now();
  document.querySelectorAll<HTMLElement>("[data-live-elapsed-ms]").forEach(element => {
    const base = Number(element.dataset.liveElapsedMs || 0);
    const syncedAt = Number(element.dataset.liveSyncedAt || now);
    const elapsed = base + (element.dataset.liveRunning === "true" ? Math.max(0, now - syncedAt) : 0);
    element.textContent = formatDuration(elapsed);
  });
}

function runTaskClock(): void {
  const second = Math.floor(Date.now() / 1000);
  if (second !== taskClockSecond) {
    taskClockSecond = second;
    updateLiveDurations();
  }
  if (state.selectedTask) {
    taskClockFrame = window.requestAnimationFrame(runTaskClock);
  } else {
    taskClockFrame = null;
  }
}

// Healthy heartbeats carry no state. Bound silence for a running Turn,
// without polling idle Tasks or competing with the disconnected fallback.
function syncTaskClock(detail: TaskDetail, settlement: "arm" | "keep" = "arm"): void {
  const running = hasActiveTaskTurn(detail);
  // afterTurnTerminal updates the Agent after publishing the Turn event.
  // A second mixed snapshot must neither cancel nor restart the one-shot check.
  const settling = events && !running && detail.turns?.length && (detail.latest_round?.status === "running"
    || detail.agents.some(agent => ["active", "running", "starting", "preparing"].includes(agent.status)));
  if (settling && settlement === "keep") return;
  if (taskCheckTimer !== null) window.clearTimeout(taskCheckTimer);
  taskCheckTimer = null;
  if (!events || !running) {
    if (taskClockFrame !== null) window.cancelAnimationFrame(taskClockFrame);
    taskClockFrame = null;
    if (!settling) return;
  } else if (taskClockFrame === null) {
    taskClockSecond = -1;
    taskClockFrame = window.requestAnimationFrame(runTaskClock);
  }
  taskCheckTimer = window.setTimeout(() => {
    taskCheckTimer = null;
    // An opening stream can cancel fallback before its first tick. Always
    // enqueue settlement, even if it has to follow an in-flight refresh.
    if (settling || (taskFallbackTimer === null && !taskRefreshPending)) scheduleTaskRefresh(detail.task.id);
  }, running ? 10_000 : 1_000);
}

interface ConversationAnchor {
  key: string;
  /** The item's top relative to the scroll container's viewport. */
  viewportOffset: number;
}

interface ConversationViewport {
  scrollTop: number;
  clientHeight: number;
  atBottom: boolean;
  anchor: ConversationAnchor | null;
}

function conversationMessageNodes(list: HTMLElement | null): HTMLElement[] {
  return list ? [...list.querySelectorAll<HTMLElement>("[data-message-id]")] : [];
}

function conversationContentTop(): number {
  return conversationHeaderHeight + conversationPaddingTop;
}

function captureConversationAnchor(list: HTMLElement | null): ConversationAnchor | null {
  if (!list) return null;
  const listTop = layoutRect(list).top;
  for (const node of conversationMessageNodes(list)) {
    const rect = layoutRect(node);
    if (rect.bottom > listTop + 1) {
      const key = node.dataset.messageId || "";
      if (key) return {key, viewportOffset: rect.top - listTop};
    }
  }
  // A scrollbar drag can land inside a spacer with no row rendered around the
  // viewport. Anchor on the virtual row at that offset instead, so rebuilding
  // the window keeps the same content under the reader.
  const keys = conversationItemKeys(state.taskConversation);
  if (!keys.length) return null;
  let offset = Math.max(0, list.scrollTop - conversationContentTop());
  for (const key of keys) {
    const height = conversationHeights.get(key) ?? conversationVirtualEstimatePx;
    if (offset < height) return {key, viewportOffset: -offset};
    offset -= height;
  }
  const last = keys[keys.length - 1];
  return {key: last, viewportOffset: -(conversationHeights.get(last) ?? conversationVirtualEstimatePx)};
}

function restoreConversationAnchor(list: HTMLElement, anchor: ConversationAnchor | null): void {
  if (!anchor?.key) return;
  const node = conversationMessageNodes(list).find(item => item.dataset.messageId === anchor.key);
  if (node) {
    const delta = (layoutRect(node).top - layoutRect(list).top) - anchor.viewportOffset;
    if (Math.abs(delta) >= 0.5) list.scrollTop += delta;
    return;
  }
  const items = conversationRenderableItems(state.taskConversation);
  const index = items.findIndex(item => item.id === anchor.key);
  if (index < 0) return;
  let top = 0;
  for (let position = 0; position < index; position += 1) {
    top += conversationHeights.get(items[position].id) ?? conversationVirtualEstimatePx;
  }
  list.scrollTop = conversationContentTop() + top - anchor.viewportOffset;
}

function measureConversationChrome(list: HTMLElement): void {
  const header = list.querySelector<HTMLElement>("#load-older-conversation");
  let headerHeight = 0;
  if (header) {
    const style = window.getComputedStyle(header);
    headerHeight = layoutRect(header).height
      + (Number.parseFloat(style.marginTop) || 0)
      + (Number.parseFloat(style.marginBottom) || 0);
  }
  const paddingTop = Number.parseFloat(window.getComputedStyle(list).paddingTop) || 0;
  if (Math.abs(headerHeight - conversationHeaderHeight) > 0.5 || Math.abs(paddingTop - conversationPaddingTop) > 0.5) {
    conversationHeaderHeight = headerHeight;
    conversationPaddingTop = paddingTop;
  }
}

// Margins are folded into the measured height because the spacers must cover
// the same distance the normal flow would: message and status-card margins
// differ, and adjacent sibling margins do not collapse through a spacer.
function conversationNodeHeight(node: HTMLElement): number {
  const style = window.getComputedStyle(node);
  return layoutRect(node).height
    + (Number.parseFloat(style.marginTop) || 0)
    + (Number.parseFloat(style.marginBottom) || 0);
}

function measureConversationMessages(list: HTMLElement): boolean {
  let changed = false;
  for (const node of conversationMessageNodes(list)) {
    const key = node.dataset.messageId || "";
    if (!key) continue;
    const height = conversationNodeHeight(node);
    if (!Number.isFinite(height) || height <= 0) continue;
    const previous = conversationHeights.get(key);
    if (previous === undefined || Math.abs(previous - height) > 0.5) {
      conversationHeights.set(key, height);
      changed = true;
    }
  }
  return changed;
}

function captureConversationMessageState(list: HTMLElement | null): Map<string, {expanded: boolean; details: boolean[]}> {
  const captured = new Map<string, {expanded: boolean; details: boolean[]}>();
  for (const node of conversationMessageNodes(list)) {
    const key = node.dataset.messageId || "";
    if (!key) continue;
    const defaultExpanded = node.dataset.defaultExpanded === "true";
    const state = {
      expanded: node.classList.contains("expanded"),
      details: [...node.querySelectorAll("details")].map(detail => detail.open),
    };
    if (state.expanded !== defaultExpanded || state.details.some(Boolean)) {
      captured.set(key, state);
      conversationMessageUI.set(key, state);
    } else {
      // Returned to default state: drop the remembered override.
      conversationMessageUI.delete(key);
    }
  }
  return captured;
}

function restoreConversationMessageState(root: HTMLElement, captured: Map<string, {expanded: boolean; details: boolean[]}>): void {
  for (const node of conversationMessageNodes(root)) {
    const key = node.dataset.messageId || "";
    const state = captured.get(key) || conversationMessageUI.get(key);
    if (!state) continue;
    setMessageExpanded(node, state.expanded);
    node.querySelectorAll("details").forEach((detail, index) => {
      if (state.details[index] !== undefined) detail.open = state.details[index];
    });
  }
}

function conversationFocusedMessageKey(): string {
  const active = document.activeElement;
  if (!(active instanceof Element)) return "";
  return active.closest<HTMLElement>("[data-message-id]")?.dataset.messageId || "";
}

function liveConversationViewport(list: HTMLElement | null): ConversationViewport {
  if (!list) {
    return {scrollTop: 0, clientHeight: Math.max(320, Math.round(layoutViewportHeight() * 0.6)), atBottom: true, anchor: null};
  }
  return {
    scrollTop: list.scrollTop,
    clientHeight: list.clientHeight,
    atBottom: scrollConversationToBottom || (conversationFollowBottom && conversationIsAtBottom(list)),
    anchor: captureConversationAnchor(list),
  };
}

function conversationWindowOptions(viewport: ConversationViewport): ConversationWindowOptions {
  return {
    heights: conversationHeights,
    scrollTop: viewport.scrollTop,
    clientHeight: viewport.clientHeight,
    headerHeight: conversationHeaderHeight,
    paddingTop: conversationPaddingTop,
    overscanPx: conversationVirtualOverscanPx,
    estimateHeight: conversationVirtualEstimatePx,
    atBottom: viewport.atBottom,
    anchorKey: viewport.anchor?.key || "",
    pinnedKey: conversationFocusedMessageKey(),
  };
}

function conversationWindowFor(viewport: ConversationViewport): {window: ConversationWindow; count: number} {
  const keys = conversationItemKeys(state.taskConversation);
  return {window: conversationWindow(keys, conversationWindowOptions(viewport)), count: keys.length};
}

function conversationListHtml(viewport?: ConversationViewport): string {
  const list = document.querySelector<HTMLElement>("#conversation-list");
  return renderConversationList(
    state.taskConversation,
    state.selectedTask,
    state.taskConversationHasMore,
    conversationWindowOptions(viewport || liveConversationViewport(list)),
  );
}

function syncConversationSpacers(list: HTMLElement, window: ConversationWindow, count: number): void {
  const top = list.querySelector<HTMLElement>('[data-ui-key="conversation-spacer-top"]');
  const bottom = list.querySelector<HTMLElement>('[data-ui-key="conversation-spacer-bottom"]');
  if (window.start <= 0) top?.remove();
  else if (top) top.style.height = `${Math.max(0, window.topHeight)}px`;
  if (window.end >= count) bottom?.remove();
  else if (bottom) bottom.style.height = `${Math.max(0, window.bottomHeight)}px`;
}

function noteConversationWindowBounds(list: HTMLElement, window: ConversationWindow): void {
  list.dataset.windowStart = String(window.start);
  list.dataset.windowEnd = String(window.end);
}

function resetConversationVirtualState(): void {
  conversationHeights.clear();
  conversationMessageUI.clear();
  conversationUnreadMessages = 0;
  conversationHeaderHeight = 0;
  conversationPaddingTop = 0;
  if (conversationWindowFrame) window.cancelAnimationFrame(conversationWindowFrame);
  conversationWindowFrame = 0;
  if (conversationMeasureFrame) window.cancelAnimationFrame(conversationMeasureFrame);
  conversationMeasureFrame = 0;
  conversationResizeObserver?.disconnect();
}

function scheduleConversationWindowUpdate(): void {
  if (conversationWindowFrame) return;
  conversationWindowFrame = window.requestAnimationFrame(() => {
    conversationWindowFrame = 0;
    updateConversationWindow();
  });
}

function updateConversationWindow(force = false): void {
  const list = document.querySelector<HTMLElement>("#conversation-list");
  if (!list || state.taskDetailLoading) return;
  measureConversationChrome(list);
  const viewport = liveConversationViewport(list);
  const {window, count} = conversationWindowFor(viewport);
  const renderedStart = Number(list.dataset.windowStart ?? "-1");
  const renderedEnd = Number(list.dataset.windowEnd ?? "-1");
  if (!force && renderedStart === window.start && renderedEnd === window.end) {
    syncConversationSpacers(list, window, count);
    return;
  }
  const nextHTML = conversationListHtml(viewport);
  if (conversationRenderedHTML.get(list) === nextHTML) {
    noteConversationWindowBounds(list, window);
    syncConversationSpacers(list, window, count);
    return;
  }
  patchConversationList(list, nextHTML, window, true);
  conversationRenderedHTML.set(list, nextHTML);
  syncConversationNewMessagesHint();
}

// Growth that happened above the viewport shifts every row the reader is
// looking at, but the browser does not adjust scrollTop for it. The height
// cache still holds the previous size when the resize notification or image
// load arrives, so the shift can be applied before the anchor is captured.
// Doing it here rather than in the image handler also covers the case where
// the observer reports the image's new size before its load event runs.
function compensateConversationGrowthAboveViewport(list: HTMLElement): void {
  const listTop = layoutRect(list).top;
  let growth = 0;
  for (const node of conversationMessageNodes(list)) {
    const previous = conversationHeights.get(node.dataset.messageId || "");
    if (previous === undefined) continue;
    const delta = conversationNodeHeight(node) - previous;
    if (Math.abs(delta) < 0.5) continue;
    // Layout already reflects the change, so reconstruct where the row ended
    // before it: a row that overlapped the viewport then is the reader's
    // anchor row, its top did not move, and the existing anchor capture
    // handles it. Only a row entirely above the viewport shifts every visible
    // row.
    if (layoutRect(node).bottom - delta > listTop + 1) continue;
    growth += delta;
  }
  if (Math.abs(growth) >= 0.5) list.scrollTop += growth;
}

function refreshConversationMeasurements(): void {
  const list = document.querySelector<HTMLElement>("#conversation-list");
  if (!list || state.taskDetailLoading) return;
  measureConversationChrome(list);
  compensateConversationGrowthAboveViewport(list);
  const anchor = captureConversationAnchor(list);
  if (!measureConversationMessages(list)) return;
  const {window, count} = conversationWindowFor(liveConversationViewport(list));
  syncConversationSpacers(list, window, count);
  restoreConversationAnchor(list, anchor);
  scheduleConversationWindowUpdate();
}

function observeConversationRows(list: HTMLElement): void {
  // A long-lived observer can stop reporting after being disconnected and
  // re-observed on the same nodes within one turn (the browser deduplicates
  // the same-node notification), which leaves an expanded or image-grown row
  // unmeasured. Rebuild the observer so the next resize is delivered.
  conversationResizeObserver?.disconnect();
  const observer = new ResizeObserver(() => {
    if (conversationMeasureFrame) return;
    conversationMeasureFrame = window.requestAnimationFrame(() => {
      conversationMeasureFrame = 0;
      refreshConversationMeasurements();
    });
  });
  conversationResizeObserver = observer;
  observer.observe(list);
  conversationMessageNodes(list).forEach(node => observer.observe(node));
  watchConversationImages(list);
}

function syncConversationNewMessagesHint(): void {
  const button = document.querySelector<HTMLButtonElement>("#conversation-new-messages");
  if (!button) return;
  button.hidden = conversationUnreadMessages <= 0;
  if (conversationUnreadMessages > 0) {
    button.textContent = t("conversation.newMessages", {count: conversationUnreadMessages});
  }
}
function taskFailureBannerHtml(detail: TaskDetail): string {
  if (!["failed", "blocked"].includes(detail.task.status)) return "";
  const failure = [...(detail.turns || [])].reverse().find(turn => turn.status === "failed" || turn.status === "blocked");
  if (!failure) return "";
  return `<div class="task-failure-banner"><strong>失败原因</strong><span>${escapeHTML(failure.error || "Backend 执行失败，未返回详细原因")}</span><small>可直接发送下一条消息创建新 Round 重试</small></div>`;
}

function taskComposerFlags(detail: TaskDetail): {
  archivedReadOnly: boolean; remoteReadOnly: boolean; completed: boolean; readOnly: boolean; draft: boolean;
} {
  const archivedReadOnly = detail.task.channel_retired === true || detail.task.read_only_reason === "channel_retired";
  const remoteReadOnly = Boolean(detail.task.read_only && !archivedReadOnly);
  const completed = detail.task.status === "completed";
  return {archivedReadOnly, remoteReadOnly, completed, readOnly: archivedReadOnly || remoteReadOnly || completed, draft: detail.task.status === "draft"};
}

// A completed Task is frozen: the input box is replaced by a reopen affordance
// that still requires an explicit confirmation dialog before reopening.
function completedComposerHtml(detail: TaskDetail): string {
  const remoteReadOnly = Boolean(detail.task.read_only && detail.task.read_only_reason !== "channel_retired");
  if (remoteReadOnly) {
    return `<div class="composer-completed-hint">${icon("lock")}<div><strong>任务已完成</strong><small>该 Task 属于其他设备，本机只读，不能重新打开。</small></div></div>`;
  }
  return `<div class="composer-reopen-hint">${icon("lock")}<div><strong>${t("flow.frozen")}</strong></div></div><button type="button" id="reopen-task" class="primary composer-reopen-button">${icon("refresh")}<span>重新打开任务</span></button>`;
}

// The composer is marked invalid while it cannot accept input, which dims the
// input box and shows the reason banner.
function messageComposerInvalid(detail: TaskDetail, runtimeError = ""): boolean {
  const {readOnly, draft} = taskComposerFlags(detail);
  return !state.taskDetailLoading && Boolean(runtimeError || readOnly || draft);
}

// The composer is a <form> in every state except "completed": the send button is
// type=submit and the Enter key calls requestSubmit(), so the frozen state is the
// only one allowed to drop the form.
function messageComposerElement(detail: TaskDetail): "form" | "div" {
  return taskComposerFlags(detail).completed ? "div" : "form";
}

function messageComposerClass(detail: TaskDetail, options: {runtimeError?: string} = {}): string {
  const {completed} = taskComposerFlags(detail);
  if (completed) return "composer composer-completed";
  return `composer${messageComposerInvalid(detail, options.runtimeError) ? " runtime-invalid" : ""}`;
}

function messageComposerOpenTag(detail: TaskDetail, options: {runtimeError?: string} = {}): string {
  return `<${messageComposerElement(detail)} id="message-form" class="${messageComposerClass(detail, options)}">`;
}

function hasActiveTaskTurn(detail: TaskDetail, agentID?: string): boolean {
  return latestAgentTurns(detail.turns).some(turn => (!agentID || turn.agent_id === agentID) && isActiveTurn(turn.status));
}

function taskMessageHint(detail: TaskDetail): string {
  const active = hasActiveTaskTurn(detail, state.selectedTaskAgent);
  return active ? `${state.selectedTaskAgent} 正在执行，发送后将排队`
    : detail.task.status === "failed" ? "输入消息重试，或输入 /reopen" : `发送给 ${state.selectedTaskAgent}，输入 / 查看命令`;
}

function messageComposerHtml(detail: TaskDetail, options: {runtimeError?: string} = {}): string {
  const {archivedReadOnly, remoteReadOnly, completed, readOnly, draft} = taskComposerFlags(detail);
  if (completed) return completedComposerHtml(detail);
  const runtimeError = options.runtimeError || "";
  const disabled = Boolean(state.taskDetailLoading || runtimeError || readOnly || draft);
  const warning = state.taskDetailLoading ? "" : draft ? "先启动任务后再发送消息"
    : archivedReadOnly ? "渠道实例已归档，此 Task 只读"
    : remoteReadOnly ? "该 Task 属于其他设备，本机只读" : runtimeError;
  const placeholder = state.taskDetailLoading ? "正在加载任务…" : draft ? "启动任务后可发送消息" : readOnly ? "只读 Task"
    : runtimeError || taskMessageHint(detail);
  return `${warning ? `<div class="composer-runtime-warning">${escapeHTML(warning)}</div>` : ""}${renderComposerTools(detail, state.selectedTaskAgent)}<div id="slash-command-menu" class="slash-command-menu" hidden></div>${renderAttachmentComposer(disabled)}<textarea name="content" placeholder="${escapeHTML(placeholder)}" ${disabled ? "disabled" : ""}>${escapeHTML(state.taskDraft)}</textarea><button id="message-send" class="primary" aria-label="发送" ${disabled ? "disabled" : ""}>${icon("send")}<span class="send-label">发送</span></button>`;
}

// Rebuilds the composer as a whole node so the element type, event bindings and
// frozen class all follow the Task status. The node is built from the same
// messageComposerOpenTag/messageComposerHtml pair the first render uses, so the
// live path and a full render cannot drift apart.
function messageComposerNode(detail: TaskDetail, options: {runtimeError?: string} = {}): HTMLElement {
  const template = document.createElement("template");
  template.innerHTML = `${messageComposerOpenTag(detail, options)}${messageComposerHtml(detail, options)}</${messageComposerElement(detail)}>`;
  return template.content.firstElementChild as HTMLElement;
}

// Completion can arrive over SSE, rebuilding only part of the screen. The frozen
// composer, its reopen dialog and the turn placeholder are reconciled here so a
// Task that finishes (or is reopened) while the page is open stays consistent
// without waiting for a full render.
function syncCompletedTaskFrozen(detail: TaskDetail): void {
  const completed = detail.task.status === "completed";
  const composer = document.querySelector<HTMLElement>("#message-form");
  if (composer && completed !== composer.classList.contains("composer-completed")) {
    const focusedBefore = document.activeElement === composer || document.activeElement === document.body;
    composer.replaceWith(messageComposerNode(detail));
    bindMessageComposer();
    // Replacing a focused node drops focus, so hand it back after a reopen.
    if (focusedBefore) document.querySelector<HTMLTextAreaElement>("#message-form textarea")?.focus();
  }
  let dialog = document.querySelector<HTMLDialogElement>("#reopen-task-dialog");
  if (completed && !dialog) {
    document.querySelector("#task-screen-dialogs")?.insertAdjacentHTML("beforeend", reopenTaskDialog(detail));
    dialog = document.querySelector<HTMLDialogElement>("#reopen-task-dialog");
  } else if (!completed && dialog) {
    dialog.remove();
  }
  bindReopenTaskControls();
  const frozenSlot = document.querySelector<HTMLElement>("#task-frozen-slot");
  if (frozenSlot) replaceRegionHTML(frozenSlot, completeAction(detail));
  const turnSlot = document.querySelector<HTMLElement>("#agent-turn-slot");
  const nextTurn = renderAgentTurnCard(detail, state.taskRealtimeState, undefined, state.selectedTaskAgent, {
    conversationItems: state.taskConversation,
    canInterrupt: !taskComposerFlags(detail).readOnly,
  });
  if (turnSlot && turnSlot.innerHTML !== nextTurn) {
    turnSlot.innerHTML = nextTurn;
    bindTurnInterruptButton(turnSlot);
  }
}

function reopenTaskDialog(detail: TaskDetail): string {
  return `<dialog id="reopen-task-dialog"><form id="reopen-task-form"><div class="dialog-head"><h2>重新打开任务</h2><button type="button" data-close class="icon-button" aria-label="${t("common.closeDialog")}">${icon("close")}</button></div><div class="dialog-body"><p class="field-help">${escapeHTML(detail.task.code || detail.task.title)}</p><p>${t("tasks.reopenHint")}</p></div><div class="dialog-actions"><button type="button" data-close>取消</button><button type="submit" class="primary">确认重新打开</button></div></form></dialog>`;
}

function visibleTaskPermissionRequests(items: TaskPermissionRequest[]): TaskPermissionRequest[] {
  return items.filter(item => item.status === "pending" || item.status === "approved" || item.status === "rejected" || item.status === "expired");
}

function taskPermissionPendingCount(detail: TaskDetail): number {
  return (detail.permission_requests || []).filter(item => item.status === "pending").length;
}

function taskPermissionRiskLabel(risk?: string): string {
  if (risk === "high") return "高";
  if (risk === "medium") return "中";
  if (risk === "low") return "低";
  return risk || "";
}

function taskPermissionStatusLabel(status: string): string {
  if (status === "approved") return "已批准";
  if (status === "rejected") return "已拒绝";
  if (status === "expired") return "已过期";
  return "待审批";
}

// Requests are collapsed rows so a long history does not take over the panel.
// Expanding one shows the full request and, when it is still pending, the
// Owner decision buttons. Every row is a one-line summary: applicant, action,
// status. The action ellipsizes instead of widening the panel.
function taskPermissionCardsHtml(items: TaskPermissionRequest[]): string {
  return items.map(item => {
    const pending = item.status === "pending";
    const status = taskPermissionStatusLabel(item.status);
    const statusClass = pending ? "pending" : item.status;
    const applicant = item.applicant_name || "群成员";
    const action = item.action || "未填写动作";
    const risk = taskPermissionRiskLabel(item.risk);
    const actions = pending
      ? `<div class="task-permission-actions"><button type="button" class="primary" data-task-permission-decision="approve" data-task-permission-id="${escapeHTML(item.id)}">批准</button><button type="button" data-task-permission-decision="reject" data-task-permission-id="${escapeHTML(item.id)}">拒绝</button></div>`
      : "";
    return `<details class="task-permission-item ${pending ? "pending" : ""}" data-task-permission-request="${escapeHTML(item.id)}">
      <summary>
        <span class="task-permission-summary"><strong>${escapeHTML(applicant)}</strong>${item.applicant_is_bot ? '<span class="task-permission-bot">Bot</span>' : ""}<span class="task-permission-summary-action">${escapeHTML(action)}</span></span>
        <span class="task-permission-status ${statusClass}">${escapeHTML(status)}</span>
      </summary>
      <div class="task-permission-detail">
        <p><strong>范围</strong><span>${escapeHTML(item.scope || "—")}</span></p>
        <p><strong>原因</strong><span>${escapeHTML(item.reason || "—")}</span></p>
        ${risk ? `<p><strong>风险</strong><span>${escapeHTML(risk)}</span></p>` : ""}
        <p><strong>申请时间</strong><span>${escapeHTML(formatDateTime(item.created_at))}</span></p>
        <p><strong>处理人</strong><span>${escapeHTML(item.decider_name || "—")}</span></p>
        <p><strong>处理说明</strong><span>${escapeHTML(item.decision_reason || "—")}</span></p>
        ${actions}
      </div>
    </details>`;
  }).join("");
}

// The channel page owns permission requests. It defaults to pending work; the
// history toggle narrows the same list to processed records. It renders even
// when the Task has no channel binding, so approvals never become unreachable.
function taskPermissionSectionHtml(detail: TaskDetail): string {
  const requests = visibleTaskPermissionRequests(detail.permission_requests || []);
  const pending = requests.filter(item => item.status === "pending");
  const history = state.taskPermissionHistory;
  const items = history
    ? requests.filter(item => item.status !== "pending").slice(0, 50)
    : pending.slice(0, 20);
  const empty = history ? "没有已处理的权限申请。" : "当前没有待审批的权限申请。";
  const summary = pending.length ? `${pending.length} 条待审批` : "没有待审批";
  const toggle = `<button type="button" id="toggle-task-permission-history" class="task-permission-history-toggle ${history ? "active" : ""}" aria-pressed="${history}">${history ? "只看待审批" : "查看历史"}</button>`;
  return `<section id="task-channel-permissions" class="task-permission-requests task-channel-permissions ${pending.length ? "has-pending" : ""}" data-task-permission-history="${history}">
    <div class="task-permission-head"><div class="task-permission-head-title"><strong>权限申请</strong><small>${summary}</small></div>${toggle}</div>
    ${items.length ? taskPermissionCardsHtml(items) : `<div class="task-permission-empty">${empty}</div>`}
  </section>`;
}

// SSE refreshes only patch the conversation. Keep the channel toolbar badge in
// sync so a request created while the Task is open is visible without reloading.
function syncTaskPermissionIndicators(detail: TaskDetail): void {
  const buttons = document.querySelectorAll<HTMLButtonElement>('[data-task-tool="channel"]');
  if (!buttons.length) return;
  const pending = taskPermissionPendingCount(detail);
  const label = taskChannelToolLabel(pending);
  const aria = taskChannelButtonLabel(state.taskChannelDestination);
  buttons.forEach(button => {
    const badge = button.querySelector<HTMLElement>(".task-tool-badge");
    button.classList.toggle("has-pending", pending > 0);
    button.closest(".task-tool-pill")?.classList.toggle("has-pending", pending > 0);
    button.title = label;
    button.setAttribute("aria-label", aria);
    if (pending > 0) {
      if (badge) badge.textContent = pending > 99 ? "99+" : String(pending);
      else button.insertAdjacentHTML("beforeend", `<span class="task-tool-badge">${pending > 99 ? "99+" : pending}</span>`);
    } else {
      badge?.remove();
    }
  });
}

// The mail tool is the only entry point; mirror the pending approval count on
// its toolbar button so a mail_* SSE event is visible without a full render.
function syncTaskMailIndicator(): void {
  const buttons = document.querySelectorAll<HTMLButtonElement>('[data-task-tool="mail"]');
  if (!buttons.length) return;
  const connected = isTaskMailActive(state.taskMailOptions);
  const pending = taskMailPendingCount();
  const label = pending > 0 ? `邮件（${pending > 99 ? "99+" : pending} 条待审批）` : "邮件";
  buttons.forEach(button => {
    syncTaskToolConnectedButton(button, connected);
    const badge = button.querySelector<HTMLElement>(".task-tool-badge");
    button.classList.toggle("has-pending", pending > 0);
    button.closest(".task-tool-pill")?.classList.toggle("has-pending", pending > 0);
    button.title = label;
    button.setAttribute("aria-label", label);
    if (pending > 0) {
      if (badge) badge.textContent = pending > 99 ? "99+" : String(pending);
      else button.insertAdjacentHTML("beforeend", `<span class="task-tool-badge">${pending > 99 ? "99+" : pending}</span>`);
    } else {
      badge?.remove();
    }
  });
}

function taskCtxHtml(): string {
  if (state.selectedTask?.task.status === "draft") {
    return `<div class="task-tool-placeholder">${icon("context")}<h3>${t("context.noContext")}</h3><p>${t("context.startTask")}</p></div>`;
  }
  const value = state.taskContext;
  if (!value) return `<div class="ctx-loading">${icon("refresh")}${t("context.loading")}</div>`;
  const context = value.context || {};
  const sessionActionDisabled = !state.selectedTask || taskComposerFlags(state.selectedTask).readOnly
    || hasActiveTaskTurn(state.selectedTask, state.selectedTaskAgent);
  const promptChars = Number(context.metrics?.aha_prompt_chars || context.prompt_chars || 0);
  const promptTitle = promptChars > 0
    ? t("context.promptWithChars", {count: new Intl.NumberFormat("en-US").format(Math.round(promptChars))})
    : t("context.prompt");
  return `<div class="ctx-view">
    ${renderTaskUsage(state.selectedTask?.usage_summary)}
    ${renderContextMetrics(context, sessionActionDisabled)}
    <details class="prompt-snapshot"><summary>${escapeHTML(promptTitle)}</summary><div class="prompt-snapshot-body markdown-body">${renderMarkdown(context.prompt || t("context.noPrompt"))}</div></details>
    ${renderLiveInbox(context.live_inbox)}
  </div>`;
}

function taskMailActions(): {reload: () => Promise<void>; notify: (type: "error" | "notice", message: string) => void} {
  return {
    notify: setMessage,
    reload: async () => {
      const taskID = state.selectedTask?.task.id;
      if (!taskID) return;
      mailRefreshRequested = true;
      await refreshTaskRuntime(taskID);
      syncTaskMailIndicator();
      render();
    },
  };
}

function taskMailPanelHTML(detail: TaskDetail): string {
  // Other task tools receive this string but ignore it. Building it eagerly
  // would fetch the mail chunk the first time any task detail opens.
  if (state.taskTool !== "mail") return "";
  return renderTaskMailPanel(detail, state.taskMailOptions, state.mailAccounts, state.taskMailLoading, state.taskMailError);
}

function taskMailPendingCount(): number {
  return (state.taskMailOptions?.messages || []).filter(card => card.message.status === "pending_approval").length;
}

function workspaceEntryHTML(className: string, {task = "", workspace = "", project = "", reason = "",
  label = t("workspaceViewer.open"), content = icon("folder"), detailsID = "", extraAttrs = "",
}: {task?: string; workspace?: string; project?: string; reason?: string; label?: string; content?: string; detailsID?: string; extraAttrs?: string}): string {
  return `<a class="${className} workspace-viewer-entry" data-workspace-entry="${reason ? "" : escapeHTML(task)}" data-workspace-id="${reason ? "" : escapeHTML(workspace)}" data-workspace-project="${escapeHTML(project)}" ${project ? 'role="link"' : ""} ${detailsID ? `aria-describedby="${escapeHTML(detailsID)}"` : ""} ${extraAttrs} aria-disabled="true" aria-label="${escapeHTML(project && reason ? `${label} — ${reason}` : label)}" title="${escapeHTML(reason || t("common.loading"))}" target="_blank" rel="noopener">${content}</a>`;
}

function bindWorkspaceEntries(root: ParentNode = document): void {
  bindWorkspaceLinks(root, announceStatus);
}

function draftOverview(detail: TaskDetail, workspace?: Workspace): string {
  const agent = detail.agents.find(item => item.agent_id === "main");
  const runtime = [agent?.backend, agent?.model_name || agent?.wire_model || agent?.model_id, agent?.reasoning_effort].filter(Boolean);
  const permissions = [agent?.filesystem, agent?.approval].map(value => value || "—").join(" · ");
  const canStart = !taskComposerFlags(detail).readOnly && !state.taskDetailLoading;
  return `<section class="task-draft-summary">
    <h2>${t("flow.draft")}</h2>
    <p>${escapeHTML(detail.task.current_goal || detail.task.original_request || "—")}</p>
    <dl><dt>${t("flow.workspace")}</dt><dd>${escapeHTML(workspace?.name || detail.task.workspace_id)} · ${escapeHTML(detail.task.task_workspace_path || workspace?.root_path || "")}</dd>
    <dt>${tr("模型")}</dt><dd>${escapeHTML(runtime.join(" · ") || "—")}</dd>
    <dt>${t("flow.permissions")}</dt><dd>${escapeHTML(permissions)}</dd></dl>
    ${agent?.runtime_config_error ? `<p role="alert">${escapeHTML(agent.runtime_config_error)}</p>` : ""}
    ${canStart ? `<div class="actions">${agent ? `<button type="button" data-agent-config="main">${t("flow.edit")}</button>` : ""}
      <button type="button" id="start-task" class="primary">${icon("play")}${tr("启动任务")}</button></div>` : ""}
  </section>`;
}

function completeAction(detail: TaskDetail): string {
  if (taskComposerFlags(detail).readOnly || detail.task.status !== "waiting_user" || state.taskDetailLoading ||
      isPetSystemTask(detail.task) || hasActiveTaskTurn(detail)) return "";
  return `<button type="button" id="mark-complete">${t("flow.complete")}</button>`;
}

function taskDetailView(detail: TaskDetail): string {
  const loadingDetail = state.taskDetailLoading;
  if (loadingDetail && taskOpenError) {
    return shell(`<section class="task-screen">
      <header class="task-head"><button id="back-tasks">←</button><div class="task-title-block"><h1><span class="task-code">${escapeHTML(detail.task.code || "")}</span><span class="task-title-text">${escapeHTML(detail.task.title)}</span></h1></div></header>
      <div class="task-detail-loading" role="alert"><strong>${escapeHTML(taskOpenError)}</strong><button type="button" class="primary" id="retry-task-open">${t("common.retry")}</button></div>
    </section>`, {taskShell: true, taskBand: taskBandHTML()});
  }
  const {archivedReadOnly, remoteReadOnly, completed} = taskComposerFlags(detail);
  const draft = detail.task.status === "draft";
  const selectedAgent = detail.agents.find(item => item.agent_id === state.selectedTaskAgent);
  const runtimeError = selectedAgent?.runtime_config_valid === false
    ? (selectedAgent.runtime_config_error || "模型配置不可用，请修改模型配置") : "";
  const project = state.projects.find(item => item.id === detail.task.project_id);
  const workspace = state.workspaces.find(item => item.id === detail.task.workspace_id);
  const agentCount = detail.agents.length || (draft ? 0 : 1);
  const taskMeta = `${detail.task.project_id === "project_pet" ? t("pet.settings.pet") : project?.name || "-"} · ${workspace?.name || "-"} · ${formatTaskHeaderAgents(detail.task.collaboration_mode, agentCount, detail.task.max_agents)}`;
  const chat = `<section class="conversation${draft ? " is-draft" : ""}">
    ${archivedReadOnly ? `<div class="task-failure-banner remote-readonly"><strong>渠道归档只读</strong><span>该渠道实例已归档</span><small>历史内容可查看和导出，不能继续执行或修改</small></div>` : remoteReadOnly ? `<div class="task-failure-banner remote-readonly"><strong>其他设备的只读 Task</strong><span>所属设备：${escapeHTML(detail.task.owner_device_id || "未知")}</span><small>可查看同步历史，不能在本机执行或修改</small><div class="remote-readonly-actions"><button type="button" id="takeover-task">${icon("copy")}接管到本机</button><button type="button" class="danger" data-retire-remote-task="${detail.task.id}">${icon("close")}移除孤立任务</button></div></div>` : ""}
    <div><div id="task-refresh-warning" class="task-failure-banner" role="alert" ${taskRefreshFailures ? "" : "hidden"}><strong>${t("task.refreshFailed")}</strong><span></span><button type="button" ${taskRefreshPending ? "disabled" : ""}>${t("common.retry")}</button></div><div id="task-failure-slot">${taskFailureBannerHtml(detail)}</div></div>
    ${draft ? draftOverview(detail, workspace) : ""}
    <div class="conversation-stream">${renderConversationFilter(state.taskCategories, state.taskConversation.length)}<div class="messages" id="conversation-list">${loadingDetail ? `<div class="task-detail-loading" role="status">${icon("spinner", true)}<strong>正在打开任务</strong><small>加载最近 ${initialConversationPageSize} 条消息…</small></div>` : conversationListHtml()}</div><button type="button" id="conversation-new-messages" class="conversation-new-messages" hidden>${t("conversation.newMessagesFallback")}</button><button class="command-palette-fab task-search-fab" data-command-palette-open aria-label="${t("palette.search")}">${icon("search")}</button></div>
    <div id="agent-turn-slot">${renderAgentTurnCard(detail, state.taskRealtimeState, undefined, state.selectedTaskAgent, {conversationItems: state.taskConversation, canInterrupt: !taskComposerFlags(detail).readOnly})}</div>
    <div id="task-frozen-slot">${completeAction(detail)}</div>
    ${messageComposerOpenTag(detail, {runtimeError})}${messageComposerHtml(detail, {runtimeError})}</${messageComposerElement(detail)}>
  </section>`;
  const toolLayout = state.taskTool ? " task-tool-open task-tool-split" : "";
  // The channel entry is also the approval history entry for channel-hosted
  // and read-only Tasks. Keep it in the toolbar even at zero pending; those
  // Tasks render only the approval section, never the route form.
  const channelVisible = true;
  const viewerConfigured = !remoteReadOnly && !archivedReadOnly && (detail.task.task_workspace_path || (detail.task.isolation !== "worktree" && workspace?.root_path));
  const workspaceShort = escapeHTML(taskToolShortLabel("workspace"));
  const workspaceToolbarEntry = workspaceEntryHTML("task-tool-button", {
    task: detail.task.id,
    reason: viewerConfigured ? "" : t("workspaceViewer.unavailable"),
    content: `<span class="task-tool-icon" aria-hidden="true">${icon("folder")}</span><span class="task-tool-label">${workspaceShort}</span>`,
  });
  const toolPinned = Boolean(state.taskTool) && state.taskToolPinned === state.taskTool;
  const toolBackdrop = state.taskTool
    ? `<button type="button" class="task-tool-backdrop" data-task-tool-backdrop aria-label="${escapeHTML(tr("关闭面板"))}"></button>`
    : "";
  return shell(`<section class="task-screen">
    <header class="task-head"><button id="back-tasks">←</button><div class="task-title-block"><h1><span class="task-code">${escapeHTML(detail.task.code || "")}</span><span class="task-title-text">${escapeHTML(detail.task.title)}</span></h1><div class="task-head-subline"><span class="task-head-meta" title="${escapeHTML(taskMeta)}">${escapeHTML(taskMeta)}</span><span id="task-detail-status" class="status ${statusClass(detail.task.status)}">${taskStatusText(detail.task, detail.memory)}</span><span id="task-model-slot" class="task-model-slot">${renderTaskModelSlot(detail)}</span><span class="task-branch">${escapeHTML(detail.task.task_branch || "")}</span><span id="task-review-slot">${renderTaskReviewDecision(detail.task, tr)}</span><span id="review-evidence">${renderReviewEvidence(detail)}</span></div></div><div class="actions task-tool-actions">${workspaceToolbarEntry}<span class="task-tool-divider" data-tool-divider="workspace" aria-hidden="true"></span>${renderTaskToolButtons(state.taskTool, {includeChannel: channelVisible, channelConnected: Boolean(state.taskChannelDestination), channelLabel: taskChannelButtonLabel(state.taskChannelDestination), pendingPermissions: taskPermissionPendingCount(detail), pendingMail: taskMailPendingCount(), hardwareActive: isTaskHardwareActive(detail.hardware), mailActive: isTaskMailActive(state.taskMailOptions), browserActive: state.taskSharedControlActive, pinned: toolPinned})}</div></header>
    <div class="task-grid${toolLayout}" style="--task-tool-width:${state.taskToolWidth}%">
      ${chat}
      ${toolBackdrop}
      ${renderTaskToolPanel(state.taskTool, detail, state.selectedTaskAgent, taskCtxHtml(), "split", taskChannelPanelHTML(), toolPinned, taskMailPanelHTML(detail), desktopTaskContent())}
    </div>
    ${renderAgentConfigDialog(detail, state.selectedTaskAgent, state.models, state.codexAccounts, availableTaskSkills(detail.task.project_id, detail.task.skill_ids || []), state.mcpServers, state.agyAccounts, state.claudeAccounts)}${taskTakeoverDialog(detail)}<div id="task-screen-dialogs">${completed ? reopenTaskDialog(detail) : ""}</div>
  </section>`, {taskShell: true, taskBand: taskBandHTML()});
}

type RegionUIState = InteractiveRegionState;

function captureRegionUI(root: HTMLElement | null): RegionUIState | null {
  return captureInteractiveRegion(root);
}

function restoreRegionUI(root: HTMLElement | null, state: RegionUIState | null, restoreRootScroll = true): void {
  restoreInteractiveRegion(root, state, restoreRootScroll);
  if (!root) return;
  root.querySelectorAll<HTMLElement>(".message.expanded").forEach(message => setMessageExpanded(message, true));
}

function replaceRegionHTML(root: HTMLElement, html: string): void {
  const ui = captureRegionUI(root);
  root.innerHTML = html;
  restoreRegionUI(root, ui);
}

function requestConversationBottom(): void {
  scrollConversationToBottom = true;
  // An explicit request means the reader wants to be at the bottom from here on,
  // so following resumes even if they had scrolled away before.
  conversationFollowBottom = true;
  composingConversationTouch = false;
  conversationUnreadMessages = 0;
  conversationBottomPinVersion++;
  syncConversationNewMessagesHint();
}

function cancelConversationBottomPin(): void {
  conversationBottomPinVersion++;
  conversationAutoScrollBlockedUntil = Date.now() + 800;
  composerFocusWasAtBottom = false;
}

// A gesture that reaches for the scrollback stops the view from following new
// content until the reader comes back to the bottom. This is deliberately not a
// timeout: a phone drag lasts as long as it lasts, and an expiry that fires
// mid-gesture hands the list back to the auto-scroll the reader is fighting.
function beginConversationGesture(): void {
  composingConversationTouch = true;
  conversationUserScrollUntil = Date.now() + conversationUserScrollWindowMs;
  cancelConversationBottomPin();
}

function noteConversationWheel(): void {
  conversationUserScrollUntil = Date.now() + conversationUserScrollWindowMs;
  cancelConversationBottomPin();
}

function endConversationGesture(): void {
  composingConversationTouch = false;
  const list = document.querySelector<HTMLElement>("#conversation-list");
  if (list && conversationIsAtBottom(list)) {
    conversationFollowBottom = true;
    conversationUnreadMessages = 0;
    syncConversationNewMessagesHint();
  }
}

function conversationIsAtBottom(list: HTMLElement): boolean {
  return list.scrollHeight - list.scrollTop - list.clientHeight < 80;
}

function restoreComposerConversationBottom(): void {
  if (!composerFocusWasAtBottom || !document.body.classList.contains("composer-focused")) return;
  const list = document.querySelector<HTMLElement>("#conversation-list");
  if (list) stabilizeConversationBottom(list);
}

function shouldAutoScrollConversation(wasAtBottom: boolean): boolean {
  // An explicit request (opening a task, sending a message) always wins: the
  // reader asked to be taken to the bottom.
  if (scrollConversationToBottom) return true;
  if (composingConversationTouch) return false;
  if (!conversationFollowBottom) return false;
  return wasAtBottom && Date.now() >= conversationAutoScrollBlockedUntil;
}

function stabilizeConversationBottom(list: HTMLElement): void {
  const pinVersion = ++conversationBottomPinVersion;
  const apply = () => {
    if (pinVersion !== conversationBottomPinVersion || !list.isConnected) return;
    list.scrollTop = list.scrollHeight;
  };
  apply();
  window.requestAnimationFrame(() => {
    apply();
    window.requestAnimationFrame(apply);
  });
  for (const delay of [80, 240, 600]) {
    window.setTimeout(apply, delay);
  }
}

const conversationImageLoadBound = new WeakSet<HTMLImageElement>();

function watchConversationImages(list: HTMLElement): void {
  list.querySelectorAll<HTMLImageElement>("img").forEach(image => {
    if (conversationImageLoadBound.has(image)) return;
    // Do not gate on `complete`: a lazy image can report complete before the
    // browser has queued its request, and the load event then arrives with no
    // listener attached.
    conversationImageLoadBound.add(image);
    image.addEventListener("load", () => conversationImageLoaded(image), {once: true});
  });
}

function conversationImageLoaded(image: HTMLImageElement): void {
  const list = document.querySelector<HTMLElement>("#conversation-list");
  if (!list?.isConnected || !image.isConnected) return;
  // Only an image that occupies space above the reader's viewport pushes every
  // row the reader is looking at downwards.
  const grewAboveViewport = layoutRect(image).top < layoutRect(list).top + 1;
  refreshConversationMeasurements();
  observeConversationRows(list);
  if (!grewAboveViewport || !conversationFollowBottom || composingConversationTouch) return;
  // Measurement shifts the scroll offset with the growth, so a reader who was
  // exactly at the bottom stays there and one inside the follow band stays at
  // the same distance. Re-pin anyway: this is not a new message, so the short
  // post-gesture suppression window does not apply, and the new pin version
  // invalidates any older pending pin.
  stabilizeConversationBottom(list);
}

function captureConversationImages(list: HTMLElement | null): Map<string, HTMLImageElement[]> {
  const images = new Map<string, HTMLImageElement[]>();
  list?.querySelectorAll<HTMLButtonElement>("[data-image-preview]").forEach(button => {
    const key = button.dataset.imagePreview || "";
    const image = button.querySelector<HTMLImageElement>("img");
    if (key && image) images.set(key, [...(images.get(key) || []), image]);
  });
  return images;
}

function restoreConversationImages(list: HTMLElement, images: Map<string, HTMLImageElement[]>): void {
  list.querySelectorAll<HTMLButtonElement>("[data-image-preview]").forEach(button => {
    const image = button.querySelector<HTMLImageElement>("img");
    const preserved = images.get(button.dataset.imagePreview || "")?.shift();
    if (image && preserved && image.getAttribute("src") === preserved.getAttribute("src")) {
      image.replaceWith(preserved);
    }
  });
}

function renderUIScope(): string {
  if (state.selectedTask) return `task:${state.selectedTask.task.id}`;
  if (state.selectedProject) return `project:${state.selectedProject.id}`;
  if (projectTaskVisit?.restoreFilters && state.view === "tasks") return "view:project-tasks";
  return `view:${state.view}`;
}

function hasActiveTextEditor(): boolean {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement) || !app?.contains(active)) return false;
  // Search boxes opt into full re-renders: the region restore puts focus and
  // caret back, so filtering can update while the user is still typing.
  if (active.dataset.allowRerender === "true") return false;
  if (active instanceof HTMLTextAreaElement || active.isContentEditable) return true;
  if (!(active instanceof HTMLInputElement)) return false;
  return !["button", "checkbox", "color", "file", "hidden", "image", "radio", "range", "reset", "submit"].includes(active.type);
}

function conversationNodeKey(element: Element): string {
  if (!(element instanceof HTMLElement)) return "";
  if (element.dataset.messageId) return `message:${element.dataset.messageId}`;
  if (element.id) return `id:${element.id}`;
  if (element.dataset.uiKey) return `ui:${element.dataset.uiKey}`;
  return "";
}

function conversationNodeSignature(element: Element): string {
  if (element instanceof HTMLElement) {
    // Content signatures ignore local view state (expanded message, open
    // output details); a node is only replaced when the server data changed.
    if (element.dataset.messageSignature) return element.dataset.messageSignature;
    if (element.id) return `id:${element.id}`;
  }
  return element.outerHTML;
}

// Live SSE updates reconcile the conversation per message: unchanged messages
// keep their DOM nodes (expanded state, selected text, image elements), and an
// append-only update only inserts the new message. Replacing the whole list
// used to rebuild every row on each token update.
function patchConversationList(
  list: HTMLElement,
  nextHTML: string,
  windowInfo?: ConversationWindow,
  scrollDriven = false,
): void {
  const template = document.createElement("template");
  template.innerHTML = nextHTML;
  const desired = [...template.content.children];
  const current = [...list.children];
  const currentByKey = new Map<string, Element>();
  const currentState: Array<{key: string; signature: string}> = [];
  const desiredByKey = new Map<string, Element>();
  const desiredState: Array<{key: string; signature: string}> = [];
  let currentUnkeyed = 0;
  let desiredUnkeyed = 0;
  for (const node of current) {
    // Items without their own identity fall back to their position among the
    // unkeyed nodes (the empty state), which keeps the keyed messages around it
    // stable.
    const key = conversationNodeKey(node) || `~${currentUnkeyed++}`;
    currentByKey.set(key, node);
    currentState.push({key, signature: conversationNodeSignature(node)});
  }
  for (const node of desired) {
    const key = conversationNodeKey(node) || `~${desiredUnkeyed++}`;
    desiredByKey.set(key, node);
    desiredState.push({key, signature: conversationNodeSignature(node)});
  }
  const plan = planKeyedNodes(currentState, desiredState);
  const replace = new Set(plan.replace);
  const focus = captureRegionUI(list);
  const messageUI = captureConversationMessageState(list);
  const images = captureConversationImages(list);
  const anchor = captureConversationAnchor(list);
  const previousTop = list.scrollTop;
  const wasAtBottom = conversationIsAtBottom(list);
  const autoScroll = !scrollDriven && shouldAutoScrollConversation(wasAtBottom);
  let changed = plan.replace.length > 0 || plan.insert.length > 0 || plan.remove.length > 0;
  for (const key of plan.remove) currentByKey.get(key)?.remove();
  let previous: Element | null = null;
  for (const key of plan.order) {
    const source = desiredByKey.get(key);
    if (!source) continue;
    let node = currentByKey.get(key) || null;
    if (node && replace.has(key)) {
      const replacement = source.cloneNode(true) as Element;
      node.replaceWith(replacement);
      node = replacement;
    }
    if (!node) {
      node = source.cloneNode(true) as Element;
      list.insertBefore(node, previous ? previous.nextSibling : list.firstElementChild);
    } else {
      const expected = previous ? previous.nextElementSibling : list.firstElementChild;
      if (node !== expected) {
        list.insertBefore(node, previous ? previous.nextSibling : list.firstElementChild);
        changed = true;
      }
    }
    previous = node;
  }
  if (windowInfo) noteConversationWindowBounds(list, windowInfo);
  if (!changed) {
    if (scrollConversationToBottom) stabilizeConversationBottom(list);
    observeConversationRows(list);
    return;
  }
  restoreConversationImages(list, images);
  restoreRegionUI(list, focus, false);
  restoreConversationMessageState(list, messageUI);
  measureConversationChrome(list);
  measureConversationMessages(list);
  const renderedWindow = windowInfo || conversationWindowFor(liveConversationViewport(list)).window;
  syncConversationSpacers(list, renderedWindow, conversationItemKeys(state.taskConversation).length);
  if (autoScroll) stabilizeConversationBottom(list);
  else {
    // Restoring the anchored row keeps the same content under the reader when a
    // prepend, a live insert, or a spacer recalculation changes the heights
    // above it. Unlike restoring the previous pixel offset, this does not fight
    // an in-progress drag.
    restoreConversationAnchor(list, anchor);
    if (!anchor) list.scrollTop = previousTop;
  }
  observeConversationRows(list);
  const after = conversationWindowFor(liveConversationViewport(list)).window;
  if (!windowInfo || after.start !== windowInfo.start || after.end !== windowInfo.end) {
    scheduleConversationWindowUpdate();
  }
  bindConversationLiveControls();
}

function updateTaskLiveRegions(): void {
  const detail = state.selectedTask;
  if (!detail || state.taskDetailLoading) return;
  if (appPointerActive) {
    taskLivePending = true;
    return;
  }
  taskLivePending = false;
  const list = document.querySelector<HTMLElement>("#conversation-list");
  if (list) {
    measureConversationChrome(list);
    const viewport = liveConversationViewport(list);
    const {window} = conversationWindowFor(viewport);
    const nextHTML = conversationListHtml(viewport);
    if (conversationRenderedHTML.get(list) !== nextHTML) {
      patchConversationList(list, nextHTML, window);
      conversationRenderedHTML.set(list, nextHTML);
    } else if (scrollConversationToBottom) {
      stabilizeConversationBottom(list);
    }
    syncConversationNewMessagesHint();
    scrollConversationToBottom = false;
  }
  const turnSlot = document.querySelector<HTMLElement>("#agent-turn-slot");
  if (turnSlot) {
    replaceRegionHTML(turnSlot, renderAgentTurnCard(detail, state.taskRealtimeState, undefined, state.selectedTaskAgent, {
      conversationItems: state.taskConversation,
      canInterrupt: !taskComposerFlags(detail).readOnly,
    }));
    bindTurnInterruptButton(turnSlot);
  }
  const failureSlot = document.querySelector<HTMLElement>("#task-failure-slot");
  const nextFailure = taskFailureBannerHtml(detail);
  if (failureSlot && failureSlot.innerHTML !== nextFailure) failureSlot.innerHTML = nextFailure;
  syncTaskPermissionIndicators(detail);
  syncTaskHardwareIndicator(detail);
  syncTaskMailIndicator();
  syncTaskSharedControlIndicator();
  const agentSelect = document.querySelector<HTMLSelectElement>("#composer-agent");
  if (!detail.agents.some(agent => agent.agent_id === state.selectedTaskAgent)) {
    state.selectedTaskAgent = detail.agents.some(agent => agent.agent_id === "main")
      ? "main"
      : (detail.agents[0]?.agent_id || "main");
  }
  const nextAgentOptions = renderComposerAgentOptions(detail, state.selectedTaskAgent);
  const selectedOptionExists = Boolean(agentSelect && [...agentSelect.options].some(option => option.value === state.selectedTaskAgent));
  if (agentSelect && agentSelect.innerHTML !== nextAgentOptions) {
    if (document.activeElement !== agentSelect || !selectedOptionExists) {
      agentSelect.innerHTML = nextAgentOptions;
    } else {
      // Preserve the focused picker while refreshing the statuses in place.
      const next = document.createElement("select");
      next.innerHTML = nextAgentOptions;
      const labels = new Map([...next.options].map(option => [option.value, option.text]));
      for (const option of agentSelect.options) {
        const label = labels.get(option.value);
        if (label && label !== option.text) option.text = label;
      }
    }
  }
  const reviewSlot = document.querySelector<HTMLElement>("#task-review-slot");
  if (reviewSlot) replaceRegionHTML(reviewSlot, renderTaskReviewDecision(detail.task, tr));
  const evidence = document.querySelector<HTMLElement>("#review-evidence");
  if (evidence) replaceRegionHTML(evidence, renderReviewEvidence(detail));
  const taskStatus = document.querySelector<HTMLElement>("#task-detail-status");
  if (taskStatus) {
    taskStatus.className = `status ${statusClass(detail.task.status)}`;
    taskStatus.textContent = taskStatusText(detail.task, detail.memory);
  }
  const toolBody = document.querySelector<HTMLElement>("#task-tool-panel-body");
  if (toolBody && state.taskTool === "hardware") {
    refreshHardwarePanel(detail, setMessage, () => {
      if (state.selectedTask?.task.id === detail.task.id) syncTaskHardwareIndicator(detail);
    });
  } else if (toolBody && state.taskTool === "browser") {
    desktopTaskPage.loaded()?.refreshDesktopPanel(
      detail,
      setMessage,
      update => applyTaskSharedControlUpdate(detail.task.id, update),
      taskSharedControlProbed ? taskSharedControlProbe : {appShared: taskSharedControlProbe.appShared ?? false},
    );
  } else if (toolBody && state.taskTool) {
    replaceRegionHTML(toolBody, renderTaskToolContent(state.taskTool, detail, taskCtxHtml(), taskChannelPanelHTML(), taskMailPanelHTML(detail), state.selectedTaskAgent));
    bindSessionActions();
    bindMemoryGoalToggle(toolBody);
    if (state.taskTool === "channel") bindTaskChannelPanel();
    if (state.taskTool === "mail") bindTaskMailPanel(detail, state.taskMailOptions, taskMailActions());
  }
  const count = document.querySelector<HTMLElement>("#conversation-filter-loaded");
  if (count) count.textContent = `${state.taskConversation.length} 条已加载`;
  syncCompletedTaskFrozen(detail);
  syncTaskModelSlot(detail);
  const textarea = document.querySelector<HTMLTextAreaElement>("#message-form textarea");
  syncTaskComposerState(textarea);
  updateLiveDurations();
}

function render(): void {
  if (!app) return;
  if (state.view !== "tasks" || state.selectedTask || !state.auth?.authenticated) taskBatch = undefined;
  if (state.auth?.authenticated) taskDeleteJob.render();
  else taskDeleteJob.stop();
  if (isWorkspaceViewer && state.auth?.authenticated && !state.loading) {
    const module = workspaceViewerPage.loaded();
    if (module) {
      if (!app.querySelector(".workspace-viewer")) module.mountWorkspaceViewer(app, copyText);
    } else {
      app.innerHTML = lazyPageState(workspaceViewerPage);
      app.querySelector("[data-chunk-retry]")?.addEventListener("click", () => { void workspaceViewerPage.retry(); });
      void workspaceViewerPage.load();
    }
    return;
  }
  flushDeferredListRefresh();
  if (!state.auth?.authenticated || state.view !== "resources" || state.resourcesTab !== "apps" || state.selectedTask || state.selectedProject) {
    resourcesPage.loaded()?.leaveAppResources();
  }
  // Keep the mounted workbench page across same-view renders: the body identity
  // survives, so bindPetWorkbenchPage reuses its loader instead of aborting the
  // request and starting another. Leaving the view or ending the session
  // (logout) releases and aborts it before any other render path can return
  // early. A changed programmatic tab is followed on the preserved page.
  if (!state.auth?.authenticated) {
    window.dispatchEvent(new Event("aha-logout"));
    leaveProjectVisit();
    delete petWorkbenchSnapshots.overview;
    delete petWorkbenchSnapshots.records;
  }
  const preservedWorkbenchPage = petWorkbenchPageKeeper.beforeRender({
    view: state.view,
    authenticated: Boolean(state.auth?.authenticated),
    tab: normalizedPetWorkbenchTab(),
  });
  if (state.auth?.authenticated) {
    mountAssistant();
    setAssistantVisible(true);
  } else {
    setAssistantVisible(false);
  }
  if (!state.auth?.authenticated || !state.selectedTask || state.taskTool !== "browser"
    || document.querySelector<HTMLElement>("#desktop-tool")?.dataset.taskId !== state.selectedTask.task.id) desktopTaskPage.loaded()?.stopDesktopPanel();
  document.body.classList.toggle("task-view-active", Boolean(state.selectedTask));
  if (state.loading) {
    delete app.dataset.uiScope;
    app.innerHTML = `<div class="loading boot-loading" role="status" aria-busy="true"><span class="brand-mark"><img src="/assets/aha-logo.svg" alt=""></span><strong>AHA2</strong><span class="boot-spinner" aria-hidden="true"></span></div>`;
    return;
  }
  if (!state.auth?.authenticated) {
    delete app.dataset.uiScope;
    app.innerHTML = loginView();
    bindAuth();
    return;
  }
  // Never tear down the DOM while a modal dialog is open, or the dialog would
  // close unexpectedly. Defer until the dialog closes (see close listener).
  // The knowledge settings dialog opts out: it reopens itself and restores
  // focus after each render so index/Git status can update in place.
  if (document.querySelector("dialog[open]:not(#kv-settings-dialog)")) {
    state.renderPending = true;
    return;
  }
  if (state.view === "sync" && isSyncSettingsFormEditing(document.querySelector<HTMLFormElement>("#sync-settings-form"), document.activeElement)) {
    state.renderPending = true;
    return;
  }
  if (appPointerActive) {
    state.renderPending = true;
    return;
  }
  if (hasActiveTextEditor()) {
    state.renderPending = true;
    return;
  }
  if (state.taskTool === "browser" && state.selectedTask
    && document.querySelector<HTMLElement>("#desktop-tool")?.dataset.taskId === state.selectedTask.task.id
    && desktopTaskPage.loaded()?.desktopPanelInteracting()) {
    state.renderPending = true;
    updateTaskLiveRegions();
    return;
  }
  persistNavigationState();
  // The snapshot and the address bar describe the same committed view. Doing
  // this here (not at the top of render) keeps the boot-time deep link intact
  // while still covering every navigation path that sets state.view directly.
  if (!projectTaskVisit) syncViewHash();
  if (document.activeElement instanceof HTMLTextAreaElement && document.activeElement.closest("#message-form")) {
    state.renderPending = true;
    return;
  }
  state.renderPending = false;
  const nextUIScope = renderUIScope();
  const preservePageUI = app.dataset.uiScope === nextUIScope;
  const previousAppUI = preservePageUI ? captureRegionUI(app) : null;
  const previousConversation = document.querySelector<HTMLElement>("#conversation-list");
  const previousWindowScroll = window.scrollY;
  const previousTurnUI = captureRegionUI(document.querySelector<HTMLElement>("#agent-turn-slot"));
  const previousToolUI = captureRegionUI(document.querySelector<HTMLElement>("#task-tool-panel-body"));
  const previousConversationUI = captureRegionUI(previousConversation);
  const previousConversationImages = captureConversationImages(previousConversation);
  const previousConversationMessageUI = captureConversationMessageState(previousConversation);
  if (previousConversation) measureConversationChrome(previousConversation);
  const previousConversationAnchor = captureConversationAnchor(previousConversation);
  const previousScrollTop = previousConversation?.scrollTop || 0;
  const wasAtConversationBottom = previousConversation
    ? previousConversation.scrollHeight - previousConversation.scrollTop - previousConversation.clientHeight < 80
    : false;
  const autoScrollConversation = shouldAutoScrollConversation(wasAtConversationBottom);
  // A whole-view render can replace the conversation too (tool panels, status
  // changes). Rebuild the window around the same anchor instead of rendering
  // all messages or rewinding the reader.
  const nextConversationViewport: ConversationViewport | null = previousConversation && !state.taskDetailLoading
    ? {
      scrollTop: previousScrollTop,
      clientHeight: previousConversation.clientHeight,
      atBottom: autoScrollConversation,
      anchor: previousConversationAnchor,
    }
    : null;
  let content: string;
  if (state.selectedProject) {
    content = projectDetailView(state.selectedProject);
  } else {
    const views: Record<View, () => string> = {
      projects: projectsView,
		channels: () => shell(renderChannels(state.channelProviders, state.channelInstances, {models: state.models, accounts: state.codexAccounts, agyAccounts: state.agyAccounts, projects: state.projects, workspaces: state.workspaces})),
      models: modelsView,
      resources: () => shell(renderResourcesPage({
        tab: state.resourcesTab,
        hardware: state.hardwareResources,
        mail: mailResourcesData(),
        browser: browserResourcesData(),
      })),
      tasks: tasksView,
      // The knowledge navigation is always the vault page. A disabled or
      // not-yet-migrated instance gets the vault chunk's blocked landing with
      // a settings CTA; it never falls back to the legacy workspace UI.
      knowledge: () => shell(renderKnowledgeVaultPage({render, setMessage, announce: announceStatus})),
      prompts: () => advancedSubview(renderPromptAdmin()),
      proxy: () => advancedSubview(renderProxySettings(
        state.proxySettings,
        state.managedProxy,
        !resourceStates.proxy.loaded || resourceStates.proxy.loading,
      )),
      sync: () => advancedSubview(renderSyncSettings(state.syncSettings, state.syncState, state.syncPending, state.syncConflicts, state.syncRun, state.syncSettingsReady, state.syncNextRunAt)),
      advanced: advancedSettingsView,
      data: dataManagementView,
      other: networkSettingsView,
      runtime: runtimeSettingsView,
      vault: () => advancedSubview(`<section class="page advanced-settings-page">
        <header class="page-head"><h1>${t("settings.vault")}</h1></header>
        ${renderKnowledgeVaultSettingsPanel()}
      </section>`),
      mcp: mcpView,
      "pet-settings": () => advancedSubview(`<section class="page pet-settings-page"><div id="pet-settings-host"><div class="field-help">正在打开宠物设置…</div></div></section>`),
      "pet-workbench": () => shell(petWorkbenchView()),
    };
    content = views[state.view]();
  }
  const preservedDesktop = state.taskTool === "browser" && preservePageUI
    ? document.querySelector<HTMLElement>(`#desktop-tool[data-read-only="${Boolean(state.selectedTask?.task.read_only)}"]`) : null;
  const nextConversationHTML = state.selectedTask && !state.taskDetailLoading
    ? conversationListHtml(nextConversationViewport || undefined)
    : "";
  const nextConversationWindow = nextConversationViewport && !state.taskDetailLoading
    ? conversationWindowFor(nextConversationViewport).window
    : null;
  const preservedConversation = previousConversation && preservePageUI
    && conversationRenderedHTML.get(previousConversation) === nextConversationHTML ? previousConversation : null;
  app.innerHTML = content;
  // Put the live workbench page back after the shell replacement. Its tab and
  // body listeners stay attached, and bindPetWorkbenchPage sees the same body
  // and returns without restarting the load.
  if (preservedWorkbenchPage) {
    // The shell replacement detached the old page; re-insert it as-is so its
    // tab/body listeners and loader stay live. If the new shell has no
    // workbench slot, the page really is gone: release its request now.
    if (!swapPetWorkbenchPage(app, preservedWorkbenchPage)) petWorkbenchPageKeeper.release();
  }
  translateUI(app);
  onboarding?.mount(app.querySelector<HTMLElement>("[data-onboarding-host]"));
  if (preservedDesktop) document.querySelector("#desktop-tool")?.replaceWith(preservedDesktop);
  app.dataset.uiScope = nextUIScope;
  const renderedConversation = document.querySelector<HTMLElement>("#conversation-list");
  if (!preservedConversation && renderedConversation) restoreConversationImages(renderedConversation, previousConversationImages);
  let workbenchBindFailed = false;
  try {
    bindCommon();
  } catch (error) {
    // An earlier binding throwing must not leave the freshly rendered workbench
    // template on its "loading" placeholder with no loader running.
    if (state.view !== "pet-workbench") throw error;
    workbenchBindFailed = true;
    showPetWorkbenchBindFailure(error);
  }
  if (state.view === "pet-workbench" && !workbenchBindFailed && !petWorkbenchBindCurrent()) {
    showPetWorkbenchBindFailure(new Error(t("petWorkbench.loadFailed")));
  }
  if (preservedConversation) document.querySelector("#conversation-list")?.replaceWith(preservedConversation);
  if (state.view === "pet-settings") void showPetSettings();
  restoreRegionUI(app, previousAppUI, false);
  if (composerDraftSyncPending) {
    composerDraftSyncPending = false;
    const draftTextarea = document.querySelector<HTMLTextAreaElement>("#message-form textarea");
    if (draftTextarea && draftTextarea.value !== state.taskDraft) {
      draftTextarea.value = state.taskDraft;
      syncTaskComposerState(draftTextarea);
    }
  }
  if (state.selectedTask) {
    restoreRegionUI(document.querySelector<HTMLElement>("#agent-turn-slot"), previousTurnUI);
    restoreRegionUI(document.querySelector<HTMLElement>("#task-tool-panel-body"), previousToolUI);
  }
  // Markup can only express "all selected"; a partial page selection is the
  // checkbox's live indeterminate state. A whole-view render rebuilds the model
  // results from markup, so re-apply the indicator exactly like the local
  // results refresh does, after region restore has finished writing values.
  const modelResults = document.querySelector<HTMLElement>("#model-results");
  if (modelResults) syncModelSelectionIndicators(modelResults);
  const nextConversation = document.querySelector<HTMLElement>("#conversation-list");
  if (nextConversation) {
    if (preservedConversation) {
      if (scrollConversationToBottom) stabilizeConversationBottom(nextConversation);
      syncConversationNewMessagesHint();
    } else {
      restoreRegionUI(nextConversation, previousConversationUI, false);
      if (!state.taskDetailLoading) {
        conversationRenderedHTML.set(nextConversation, nextConversationHTML);
        restoreConversationMessageState(nextConversation, previousConversationMessageUI);
        measureConversationChrome(nextConversation);
        measureConversationMessages(nextConversation);
        const count = conversationItemKeys(state.taskConversation).length;
        if (nextConversationWindow) {
          noteConversationWindowBounds(nextConversation, nextConversationWindow);
          syncConversationSpacers(nextConversation, nextConversationWindow, count);
          observeConversationRows(nextConversation);
        }
        if (autoScrollConversation) {
          stabilizeConversationBottom(nextConversation);
        } else if (previousConversationAnchor) {
          restoreConversationAnchor(nextConversation, previousConversationAnchor);
        } else {
          nextConversation.scrollTop = previousScrollTop;
        }
        scheduleConversationWindowUpdate();
        syncConversationNewMessagesHint();
      } else if (!composingConversationTouch) {
        nextConversation.scrollTop = previousScrollTop;
      }
    }
  }
  if (nextUIScope === "view:tasks" && !projectTaskVisit && parkedTaskScroll !== undefined) {
    window.scrollTo(0, parkedTaskScroll);
    parkedTaskScroll = undefined;
  } else if (preservePageUI) window.scrollTo(0, previousWindowScroll);
  else window.scrollTo(0, 0);
  scrollConversationToBottom = false;
}

async function loadAfterWebLogin(): Promise<void> {
  if (isWorkspaceViewer) {
    const settings = await api.generalSettings().catch(() => null);
    if (settings?.general) applyLocale(settings.general.language);
    return;
  }
  await loadAll();
  openGlobalEvents();
  startUpdateBadge();
}

function bindAuth(): void {
  document.querySelector("#forgot-password")?.addEventListener("click", () => {
    authRecoveryOpen = true;
    state.error = "";
    render();
  });
  document.querySelector("#back-to-login")?.addEventListener("click", () => {
    authRecoveryOpen = false;
    state.error = "";
    render();
  });
  document.querySelector<HTMLFormElement>("#password-recovery-form")?.addEventListener("submit", async event => {
    event.preventDefault();
    const element = event.currentTarget;
    const form = new FormData(element);
    const newPassword = String(form.get("new_password") || "");
    if (newPassword !== String(form.get("confirm_password") || "")) {
      state.error = "两次输入的新密码不一致";
      render();
      return;
    }
    const button = element.querySelector<HTMLButtonElement>('button[type="submit"]');
    const original = button?.innerHTML || "";
    if (button) {
      button.disabled = true;
      button.innerHTML = `${icon("spinner", true)}<span>重置中</span>`;
    }
    try {
      const username = String(form.get("username") || "").trim();
      const response = await api.recoverPassword({
        setup_token: String(form.get("setup_token") || "").trim(),
        username,
        new_password: newPassword,
      });
      state.auth = {...response, authenticated: true, registration_open: false, username};
      api.setCSRF(response.csrf_token);
      authRecoveryOpen = false;
      state.error = "";
      await loadAfterWebLogin();
    } catch (error) {
      state.error = authErrorMessage(error, "密码重置失败");
    } finally {
      if (button?.isConnected) {
        button.disabled = false;
        button.innerHTML = original;
      }
    }
    if (element.contains(document.activeElement)) (document.activeElement as HTMLElement).blur();
    render();
  });
  document.querySelector<HTMLFormElement>("#auth-form")?.addEventListener("submit", async event => {
    event.preventDefault();
    const element = event.currentTarget;
    const form = new FormData(element);
    const payload = Object.fromEntries(form.entries()) as Record<string, string>;
    try {
      const response = state.auth?.registration_open ? await api.register(payload) : await api.login(payload);
      state.auth = {...response, authenticated: true, registration_open: false, username: payload.username};
      api.setCSRF(response.csrf_token);
      state.error = "";
      authRecoveryOpen = false;
      await loadAfterWebLogin();
    } catch (error) {
      state.error = error instanceof Error ? error.message : String(error);
    }
    // Keyboard submit leaves focus in the password field. The normal
    // whole-view render guard would keep the login form on screen.
    if (element.contains(document.activeElement)) (document.activeElement as HTMLElement).blur();
    render();
  });
}

const boundTaskListControls = new WeakSet<Element>();

// The task list refreshes in place, replacing changed rows, filter controls and
// the load-more tail. Bind each replacement exactly once so row actions keep
// working after a patch without stacking duplicate handlers on untouched rows.
function bindTaskListControls(root: ParentNode = document): void {
  const each = (selector: string, setup: (element: HTMLElement) => void) => {
    root.querySelectorAll<HTMLElement>(selector).forEach(element => {
      if (boundTaskListControls.has(element)) return;
      boundTaskListControls.add(element);
      setup(element);
    });
  };
  each("[data-project-return]", button => button.onclick = () => returnFromProjectVisit());
  each("[data-project-restore]", button => button.onclick = () => returnFromProjectVisit("tasks"));
  each("[data-task-batch-toggle]", button => button.onclick = event => {
    // Leave the project chooser open when the list has no single project.
    if (!taskBatch && state.taskProjectFilters.size !== 1) event.stopPropagation();
    void toggleTaskBatch();
  });
  const manualSelection = () => {
    if (!taskBatch || deletingTasks) return;
    taskBatch.keep = taskBatch.appliedKeep = "";
    return taskBatch.selection;
  };
  each("[data-task-pick]", input => input.onchange = () => {
    manualSelection()?.toggle(input.dataset.taskPick!, (input as HTMLInputElement).checked);
    patchTaskList();
  });
  each("[data-task-batch-all]", button => button.onclick = () => {
    manualSelection()?.selectExceptNewest(0);
    patchTaskList();
  });
  each("[data-task-batch-none]", button => button.onclick = () => {
    manualSelection()?.selected.clear();
    patchTaskList();
  });
  each("[data-task-keep]", input => input.oninput = () => {
    if (!taskBatch?.selection) return;
    taskBatch.keep = (input as HTMLInputElement).value;
    const button = root.querySelector<HTMLButtonElement>("[data-task-batch-delete]");
    const count = taskBatch.selection.selected.size;
    if (button) button.disabled = !count || count > taskBatch.limit || taskBatch.keep !== taskBatch.appliedKeep;
  });
  each("[data-task-batch-rest]", button => button.onclick = () => {
    const keep = root.querySelector<HTMLInputElement>("[data-task-keep]");
    if (!taskBatch?.selection || !keep?.reportValidity()) return;
    taskBatch.appliedKeep = taskBatch.keep = keep.value;
    taskBatch.selection.selectExceptNewest(keep.valueAsNumber);
    patchTaskList();
  });
  each("[data-task-batch-delete]", button => button.onclick = () => void deleteTaskBatch());
  each("#task-list-search", element => {
    const input = element as HTMLInputElement;
    const update = () => {
      if (taskSearchQuery === input.value) return;
      taskSearchQuery = input.value;
      resetTaskSearch();
      patchTaskList();
      scheduleTaskSearch.schedule(taskSearchQuery);
    };
    input.addEventListener("input", event => {
      if (!(event as InputEvent).isComposing) update();
    });
    input.addEventListener("compositionend", update);
  });
  const openTaskFromCard = (taskID: string): void => {
    if (!taskID || openingTaskID === taskID) return;
    if (taskBatch) {
      root.querySelector<HTMLInputElement>(`[data-task-pick="${CSS.escape(taskID)}"]`)?.click();
      return;
    }
    taskCardFocusReturnID = taskID;
    void openTask(taskID).catch(error => {
      taskCardFocusReturnID = "";
      setMessage("error", error instanceof Error ? error.message : String(error));
      render();
    });
  };
  each("[data-task-hit]", button => button.addEventListener("click", () => openTaskFromCard(button.dataset.taskHit!)));
  each("[data-create-first-task]", button => button.addEventListener("click", () => document.querySelector<HTMLButtonElement>('[data-dialog="task"]')?.click()));
  each("[data-task]", card => {
    card.addEventListener("pointerdown", () => {
      taskListPointerActive = true;
    });
    card.addEventListener("click", event => {
      if ((event.target as HTMLElement).closest(".task-card-actions")) return;
      openTaskFromCard(card.dataset.task!);
    });
  });
  // Enter/Space only activate the card body itself. Key events bubbling from
  // the edit/delete buttons are left to those controls.
  each("[data-task-open]", open => {
    open.addEventListener("keydown", event => {
      if (event.target !== open || (event.key !== "Enter" && event.key !== " ")) return;
      event.preventDefault();
      openTaskFromCard(open.closest<HTMLElement>("[data-task]")?.dataset.task || "");
    });
  });
  each("[data-delete-task]", button => button.addEventListener("click", async event => {
    event.stopPropagation();
    const id = button.dataset.deleteTask!;
    if (!window.confirm("删除该任务？此操作不可恢复。")) return;
    void runWithFeedback(button, "删除中", async () => {
      await api.deleteTask(id);
      const refreshed = await refreshDeletedTasks(new Set([id]));
      setMessage(refreshed ? "notice" : "error", refreshed ? "任务已删除" : t("tasks.batch.refreshError", {count: 1}));
      render();
    });
  }));
  each("[data-retire-remote-task]", button => button.addEventListener("click", async event => {
    event.stopPropagation();
    const id = button.dataset.retireRemoteTask!;
    const task = state.tasks.find(item => item.id === id);
    const title = task?.title || state.selectedTask?.task.title || "该任务";
    if (!window.confirm(`仅当来源设备已停用或数据已清空时才能移除“${title}”。此操作会生成同步删除标记，让所有设备删除该只读镜像，且不可恢复。确定继续？`)) return;
    void runWithFeedback(button, "移除中", async () => {
      await api.retireRemoteTaskMirror(id);
      let synchronized = true;
      try {
        await api.runSync();
      } catch {
        synchronized = false;
      }
      if (state.selectedTask?.task.id === id) {
        state.selectedTask = null;
        clearTaskCardFocusReturn();
        closeEvents();
      }
      setMessage("notice", synchronized
        ? "孤立只读任务已移除，删除标记已推送；其他设备将在下次同步时移除镜像"
        : "孤立只读任务已移除；删除标记将在下次同步时传播到其他设备");
      await loadAll();
      render();
    });
  }));
  each("[data-task-filter]", element => {
    const details = element as HTMLDetailsElement;
    details.addEventListener("toggle", () => {
      if (!details.isConnected) return;
      const kind = details.dataset.taskFilter as TaskFilterKind;
      if (details.open) {
        state.taskOpenFilter = kind;
        document.querySelectorAll<HTMLDetailsElement>("[data-task-filter]").forEach(other => {
          if (other !== details) other.open = false;
        });
      } else if (state.taskOpenFilter === kind) {
        state.taskOpenFilter = "";
      }
    });
  });
  each("[data-task-filter-option]", element => {
    const input = element as HTMLInputElement;
    input.addEventListener("change", () => {
      const kind = input.dataset.taskFilterOption as TaskFilterKind;
      const selected = taskFilterSelection(kind);
      // Active is an exact project shortcut, not a fourth overlapping bucket.
      if (kind === "status") selected.delete("active");
      if (input.checked) selected.add(input.value);
      else selected.delete(input.value);
      state.taskOpenFilter = kind;
      updateTaskFilters();
    });
  });
  each("[data-task-filter-clear]", button => button.addEventListener("click", () => {
    const kind = button.dataset.taskFilterClear as TaskFilterKind;
    taskFilterSelection(kind).clear();
    state.taskOpenFilter = kind;
    updateTaskFilters();
  }));
  each("[data-task-show-all]", button => button.addEventListener("click", () => {
    state.taskStatusFilters.clear();
    state.taskOpenFilter = "";
    updateTaskFilters();
  }));
  each("[data-edit-task-title]", button => button.addEventListener("click", async event => {
    event.stopPropagation();
    const taskID = button.dataset.editTaskTitle!;
    const task = taskListItems().find(item => item.id === taskID);
    const heading = document.querySelector<HTMLElement>(`[data-task-title="${CSS.escape(taskID)}"]`);
    if (!task || !heading) return;
    // A role="button" subtree may not contain focusable controls. While the
    // inline editor is open, expose the row body as a plain container; the
    // card template's button semantics come back in finish().
    const cardMain = heading.closest<HTMLElement>(".task-card-main");
    const cardRole = cardMain?.getAttribute("role") ?? null;
    const cardTabIndex = cardMain?.getAttribute("tabindex") ?? null;
    const cardLabel = cardMain?.getAttribute("aria-label") ?? null;
    cardMain?.removeAttribute("role");
    cardMain?.removeAttribute("tabindex");
    cardMain?.removeAttribute("aria-label");
    const input = document.createElement("input");
    input.className = "task-title-input";
    input.maxLength = 200;
    input.value = task.title;
    heading.replaceWith(input);
    input.focus();
    input.select();
    let settled = false;
    const finish = async (save: boolean) => {
      if (settled) return;
      settled = true;
      // render() refuses to touch the DOM while a text editor still holds
      // focus, so an Enter/Escape close must release focus before re-rendering;
      // otherwise the editor stays stuck in place with its typed value.
      if (document.activeElement === input) input.blur();
      // The list patch keeps an unchanged row as the same DOM node, so put the
      // heading and the row's button semantics back before re-rendering. A
      // cancelled edit leaves the signature unchanged and would otherwise keep
      // the editor markup on screen.
      if (input.isConnected) input.replaceWith(heading);
      if (cardMain?.isConnected) {
        if (cardRole !== null) cardMain.setAttribute("role", cardRole);
        if (cardTabIndex !== null) cardMain.setAttribute("tabindex", cardTabIndex);
        if (cardLabel !== null) cardMain.setAttribute("aria-label", cardLabel);
      }
      const title = input.value.trim();
      if (save && title && title !== task.title) {
        try {
          await api.updateTaskTitle(taskID, title);
          setMessage("notice", "标题已更新");
        } catch (error) {
          setMessage("error", error instanceof Error ? error.message : String(error));
        }
      }
      await loadAll();
      render();
    };
    input.addEventListener("click", event => event.stopPropagation());
    input.addEventListener("mousedown", event => event.stopPropagation());
    input.addEventListener("keydown", event => {
      if (event.key === "Enter") {
        event.preventDefault();
        void finish(true);
      } else if (event.key === "Escape") {
        event.preventDefault();
        void finish(false);
      }
    });
    input.addEventListener("blur", () => void finish(true));
  }));
  each('[data-load-more="tasks"]', button => button.addEventListener("click", () => {
    void loadNextPage("tasks");
  }));
}

function bindCommon(): void {
  bindSidebarControls();
  bindTaskListControls();
  bindTaskBand();
  if (state.view === "models") {
    void prepareModelAddDialog();
    const claudePanel = claudeAccountsPage.loaded();
    if (claudePanel) claudePanel.bindClaudeAccounts(async operation => {
      if (operation === "switch-local") await resourceRequests.get("claude-accounts");
      await loadResource("claude-accounts", true, loadClaudeAccountList);
      if (operation === "switch-local" && resourceStates["claude-accounts"].error) {
        throw new Error(resourceStates["claude-accounts"].error);
      }
      window.dispatchEvent(new CustomEvent("aha:accounts-changed"));
      render();
    });
    else if (!claudeAccountsPage.error()) void claudeAccountsPage.load();
  }
  if (state.view === "models") bindAgyAccounts({
    changed: async operation => {
      // A pre-switch read can still be in flight when the POST succeeds.
      if (operation === "switch-local") await resourceRequests.get("agy-accounts");
      await ensureViewData("models", true);
      if (operation === "switch-local" && resourceStates["agy-accounts"].error) {
        throw new Error(resourceStates["agy-accounts"].error);
      }
      window.dispatchEvent(new CustomEvent("aha:accounts-changed"));
      render();
    },
    setMessage,
  });
  if (state.view === "models") bindCodexAccounts({
    accounts: state.codexAccounts,
    onChanged: async operation => {
      if (operation === "switch-local") await resourceRequests.get("accounts");
      await accountsChanged();
      if (operation === "switch-local" && resourceStates.accounts.error) {
        throw new Error(resourceStates.accounts.error);
      }
      render();
    },
    setMessage,
  });
  if (state.view === "proxy") bindProxySettings({
    settings: state.proxySettings,
    managed: state.managedProxy,
    onChanged: (settings, managed) => {
      state.proxySettings = settings;
      if (managed) state.managedProxy = managed;
      render();
    },
    setMessage,
  });
  if (state.view === "sync") bindSyncSettings({
    settings: state.syncSettings,
    refresh: async () => {
      const [settings, status, conflicts] = await Promise.all([api.syncSettings(), api.syncStatus(), api.syncConflicts()]);
      state.syncSettings = settings.sync; state.syncSettingsReady = true; state.syncState = status.state; state.syncPending = status.pending || 0; state.syncRun = status.run || state.syncRun; state.syncConflicts = conflicts.conflicts || []; state.syncNextRunAt = status.next_run_at || "";
      render();
    },
	pollStatus: async () => {
		const status = await api.syncStatus();
		state.syncState = status.state; state.syncPending = status.pending || 0; state.syncRun = status.run || state.syncRun; state.syncNextRunAt = status.next_run_at || "";
		return state.syncRun;
	},
    setMessage,
    flushDeferredRender,
    initialRun: state.syncRun,
    conflicts: state.syncConflicts,
  });
  if (state.view === "channels") bindChannels({
		context: {models: state.models, accounts: state.codexAccounts, agyAccounts: state.agyAccounts, projects: state.projects, workspaces: state.workspaces},
    instances: state.channelInstances,
    refresh: async () => {
      const [providers, instances, projects, workspaces, tasks] = await Promise.all([
        api.channelProviders(), api.channelInstances(), api.projects({limit: projectRefreshLimit()}), api.workspaces(), api.tasks("", {limit: taskRefreshLimit(), order: taskListOrder}),
      ]);
      state.channelProviders = providers.providers || [];
      state.channelInstances = instances.instances || [];
      state.projects = projects.projects || [];
      projectActiveTaskCount = projects.active_task_count;
      state.workspaces = workspaces.workspaces || [];
      state.tasks = tasks.tasks || [];
      listPages.projects = {cursor: projects.next_cursor || "", hasMore: Boolean(projects.has_more), loadingMore: false};
      listPages.tasks = {cursor: tasks.next_cursor || "", hasMore: Boolean(tasks.has_more), loadingMore: false};
      render();
    },
		setMessage: (kind, message) => setMessage(kind === "error" ? "error" : "notice", message),
		openProject: projectID => {
			state.view = "projects";
			state.selectedProject = state.projects.find(project => project.id === projectID) || null;
			state.dialogProjectID = projectID;
			state.selectedTask = null;
			clearTaskCardFocusReturn();
			closeEvents();
			render();
		},
  });
  bindRuntimeFields("task", state.models, state.codexAccounts, syncTaskGitIsolation, true);
  bindRuntimeFields("takeover-task", state.models, state.codexAccounts, () => syncTakeoverTaskBackend());
  bindRuntimeFields("agent-config", state.models, state.codexAccounts, () => {
    syncAgentConfigFields();
    syncAgentFoldCounts();
  }, true);
  bindRuntimeWorkspaceDetection("task", syncTaskBackend);
  bindRuntimeWorkspaceDetection("takeover-task", syncTakeoverTaskBackend);
  bindRuntimeWorkspaceDetection("agent-config", syncAgentConfigFields, () => state.selectedTask?.task.workspace_id);
  document.querySelectorAll<HTMLElement>("[data-pet-settings]").forEach(button => button.addEventListener("click", () => {
    window.dispatchEvent(new CustomEvent("aha:pet-settings"));
  }));
  const currentTab = document.querySelector<HTMLElement>('.settings-nav [aria-current="page"]');
  const settingsNav = currentTab?.parentElement;
  if (currentTab && settingsNav && settingsNav.scrollWidth > settingsNav.clientWidth) {
    settingsNav.scrollLeft = currentTab.offsetLeft - (settingsNav.clientWidth - currentTab.offsetWidth) / 2;
  }
  document.querySelectorAll<HTMLElement>("[data-view]").forEach(button => button.addEventListener("click", () => {
    switchView(button.dataset.view as View);
  }));
  document.querySelectorAll("[data-onboarding-return]").forEach(button => button.addEventListener("click", () => {
    void openOnboardingChecklist(Boolean(button.closest(".onboarding-return-bar"))).catch(() => {
      setMessage("error", t("onboarding.loadFailed"));
      render();
    });
  }));
  document.querySelector<HTMLElement>("#retry-view-data")?.addEventListener("click", () => {
    void ensureViewData(state.view, true).then(() => render());
  });
  document.querySelectorAll<HTMLElement>('[data-load-more]:not([data-load-more="tasks"])').forEach(button => button.addEventListener("click", () => {
    void loadNextPage(button.dataset.loadMore as "projects" | "tasks" | "knowledge");
  }));
  document.querySelector("#logout")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLElement>("#logout");
    void runWithFeedback(button, "退出中", async () => {
      await api.logout();
      endOwnerSession();
      render();
    });
  });
  document.querySelector("#refresh")?.addEventListener("click", () => {
    const button = document.querySelector<HTMLElement>("#refresh");
    void runWithFeedback(button, "刷新中", refresh);
  });
  document.querySelector("#mobile-context")?.addEventListener("click", () => {
    state.view = "models";
    state.selectedProject = null;
    render();
    void ensureViewData("models").then(() => render());
  });
  document.querySelectorAll<HTMLElement>("[data-dialog]").forEach(button => button.addEventListener("click", () => {
    if (button.dataset.dialog === "workspace") {
      state.dialogProjectID = state.selectedProject?.id || "";
      openWorkspaceDialog(null);
      return;
    }
    if (button.dataset.dialog === "provider") {
      openProviderDialog(null);
      return;
    }
    if (button.dataset.dialog === "project") {
      openProjectDialog(null);
      return;
    }
    if (button.dataset.dialog === "task") {
      void showTaskCreateDialog();
      return;
    }
    document.querySelector<HTMLDialogElement>(`#${button.dataset.dialog}-dialog`)?.showModal();
  }));
  document.querySelectorAll<HTMLElement>("[data-edit-project]").forEach(button => button.addEventListener("click", async event => {
    event.stopPropagation();
    const project = state.projects.find(item => item.id === button.dataset.editProject!);
    if (project) openProjectDialog(project);
  }));
  document.querySelectorAll<HTMLElement>("[data-edit-project-detail]").forEach(button => button.addEventListener("click", () => {
    const project = state.projects.find(item => item.id === button.dataset.editProjectDetail!);
    if (project) openProjectDialog(project);
  }));
  document.querySelectorAll<HTMLElement>("[data-edit-workspace]").forEach(button => button.addEventListener("click", () => {
    const ws = state.workspaces.find(item => item.id === button.dataset.editWorkspace!);
    if (ws) openWorkspaceDialog(ws);
  }));
  document.querySelectorAll<HTMLElement>("[data-takeover-workspace]").forEach(button => button.addEventListener("click", () => {
    const workspace = state.workspaces.find(item => item.id === button.dataset.takeoverWorkspace);
    if (workspace?.read_only) openWorkspaceTakeoverDialog(workspace);
  }));
  document.querySelectorAll<HTMLElement>("[data-retire-remote-workspace]").forEach(button => button.addEventListener("click", event => {
    event.stopPropagation();
    const id = button.dataset.retireRemoteWorkspace || "";
    const workspace = state.workspaces.find(item => item.id === id);
    if (!workspace?.read_only) return;
    if (!window.confirm(`仅当来源设备已停用或源 Workspace 已删除时才能移除“${workspace.name}”。若它仍有只读任务，需先移除这些任务。确定继续？`)) return;
    void runWithFeedback(button, "移除中", async () => {
      const result = await api.retireRemoteWorkspaceMirror(id);
      let pushed = false;
      if (result.synchronized) {
        try {
          await api.runSync();
          pushed = true;
        } catch {}
      }
      setMessage("notice", !result.synchronized
        ? "孤立 Workspace 已从本机移除，并已防止历史同步重放"
        : pushed ? "孤立 Workspace 已移除，删除标记已推送" : "孤立 Workspace 已移除，删除标记将在下次同步时推送");
      await loadAll();
      render();
    });
  }));
  document.querySelectorAll<HTMLElement>("[data-edit-provider]").forEach(button => button.addEventListener("click", () => {
    const provider = state.providers.find(item => item.id === button.dataset.editProvider!);
    if (provider) openProviderDialog(provider);
  }));
  document.querySelectorAll<HTMLElement>("[data-add-provider-models]").forEach(button => {
    button.addEventListener("click", () => openModelDialog(button.dataset.addProviderModels));
  });
  document.querySelectorAll<HTMLElement>("[data-provider-row]").forEach(row => row.addEventListener("click", event => {
    if (event.target instanceof Element && event.target.closest(".row-actions")) return;
    const id = row.dataset.providerRow!;
    state.modelProviderFilter = state.modelProviderFilter === id ? "" : id;
    state.modelPage = 1;
    document.querySelectorAll<HTMLElement>("[data-provider-row]").forEach(item => {
      const active = item.dataset.providerRow === state.modelProviderFilter;
      item.classList.toggle("active", active);
      item.querySelector("[data-filter-provider]")?.setAttribute("aria-pressed", String(active));
    });
    refreshModelResults();
  }));
  const modelSearch = document.querySelector<HTMLInputElement>("#model-search");
  if (modelSearch) {
    // Browser autofill can target the first text input on the page and fill it
    // with the saved username. Keep it read-only until the user interacts, and
    // ignore input events that did not come from a real edit.
    let modelSearchUserInput = false;
    const markModelSearchInput = () => { modelSearchUserInput = true; };
    modelSearch.addEventListener("focus", () => {
      modelSearchUserInput = false;
      modelSearch.readOnly = false;
      if (modelSearch.value !== state.modelSearch) modelSearch.value = state.modelSearch;
    });
    modelSearch.addEventListener("blur", () => {
      modelSearchUserInput = false;
      modelSearch.readOnly = true;
      modelSearch.value = state.modelSearch;
    });
    for (const eventName of ["keydown", "pointerdown", "paste", "compositionend"]) {
      modelSearch.addEventListener(eventName, markModelSearchInput);
    }
    modelSearch.addEventListener("beforeinput", event => {
      if (event.inputType !== "insertReplacementText") modelSearchUserInput = true;
    });
    modelSearch.addEventListener("input", () => {
      if (modelSearch.readOnly || !modelSearchUserInput) {
        modelSearch.value = state.modelSearch;
        return;
      }
      state.modelSearch = modelSearch.value;
      state.modelPage = 1;
      // A filter change hides rows; keeping the old selection would let a
      // batch action delete models the owner can no longer see.
      state.modelSelected.clear();
      scheduleModelPageRender();
    });
  }
  const modelResults = document.querySelector<HTMLElement>("#model-results");
  modelResults?.addEventListener("click", event => {
    const target = event.target as HTMLElement;
    const edit = target.closest<HTMLElement>("[data-edit-model]");
    if (edit) {
      openEditModelDialog(edit.dataset.editModel || "");
      return;
    }
    const remove = target.closest<HTMLElement>("[data-delete-model]");
    if (remove) {
      deleteModelByID(remove.dataset.deleteModel || "", remove);
      return;
    }
    const check = target.closest<HTMLElement>("[data-check-model]");
    if (check) {
      void checkModelHealthByID(check.dataset.checkModel || "");
      return;
    }
    const batchCheck = target.closest<HTMLElement>("[data-batch-check-models]");
    if (batchCheck) {
      batchCheckSelectedModels();
      return;
    }
    const batchDelete = target.closest<HTMLElement>("[data-batch-delete-models]");
    if (batchDelete) {
      batchDeleteSelectedModels(batchDelete);
      return;
    }
    const clearSelection = target.closest<HTMLElement>("[data-clear-model-selection]");
    if (clearSelection) {
      state.modelSelected.clear();
      refreshModelResults();
      return;
    }
    const pager = target.closest<HTMLElement>('[data-page-kind="models"]');
    if (!pager) return;
    const delta = Number(pager.dataset.pageDelta || 0);
    if (!delta) return;
    const pages = currentModelPage().slice.pages;
    state.modelPage = Math.min(pages, Math.max(1, state.modelPage + delta));
    refreshModelResults();
  });
  modelResults?.addEventListener("change", event => {
    if (!(event.target instanceof HTMLInputElement)) return;
    const input = event.target;
    if (input.dataset.selectModel) {
      toggleModelSelection(state.modelSelected, input.dataset.selectModel, input.checked);
      refreshModelResults();
      return;
    }
    if (input.hasAttribute("data-select-models-page")) {
      selectModelIDs(state.modelSelected, currentModelPage().pageIDs, input.checked);
      refreshModelResults();
      return;
    }
    const providerID = input.dataset.selectModelGroup;
    if (providerID !== undefined) {
      const group = currentModelPage().groups.find(item => item.providerId === providerID);
      selectModelIDs(state.modelSelected, group ? group.items.map(item => item.id) : [], input.checked);
      refreshModelResults();
    }
  });
  document.querySelectorAll<HTMLElement>("[data-page-kind]").forEach(button => button.addEventListener("click", () => {
    const kind = button.dataset.pageKind || "";
    if (!kind || kind === "models") return;
    const delta = Number(button.dataset.pageDelta || 0);
    if (!delta) return;
    if (kind === "providers") {
      const pages = paginateItems(state.providers, state.providerPage, PROVIDER_PAGE_SIZE).pages;
      state.providerPage = Math.min(pages, Math.max(1, state.providerPage + delta));
    } else if (kind === "codex-accounts") {
      const pages = paginateItems(state.codexAccounts, state.codexAccountPage, CODEX_ACCOUNT_PAGE_SIZE).pages;
      state.codexAccountPage = Math.min(pages, Math.max(1, state.codexAccountPage + delta));
    }
    render();
  }));
  document.querySelector<HTMLSelectElement>("#project-type")?.addEventListener("change", syncProjectTypeFields);
  document.querySelector<HTMLSelectElement>("#ws-locality")?.addEventListener("change", syncWorkspaceFields);
  document.querySelector<HTMLSelectElement>("#ws-transport")?.addEventListener("change", syncWorkspaceFields);
  document.querySelector<HTMLSelectElement>('[name="ssh_auth"]')?.addEventListener("change", syncWorkspaceFields);
  document.querySelector<HTMLSelectElement>('#workspace-takeover-dialog [name="transport"]')?.addEventListener("change", syncWorkspaceTakeoverFields);
  document.querySelector<HTMLInputElement>('[name="clear_ssh_password"]')?.addEventListener("change", syncWorkspaceFields);
  document.querySelectorAll<HTMLInputElement>("#provider-name, #provider-base-url, #model-edit-name, #model-edit-wire-model").forEach(input => {
    input.addEventListener("input", () => setModelFormFieldError(input, ""));
  });
  document.querySelectorAll<HTMLElement>("[data-close]").forEach(button => button.addEventListener("click", () => {
    const dialog = button.closest("dialog") as HTMLDialogElement | null;
    if (dialog?.dataset.modelSaving) return;
    if (dialog?.id === "agent-config-dialog" && !confirmAgentConfigClose(dialog)) return;
    dialog?.close();
  }));
  document.querySelectorAll<HTMLElement>("[data-open-project-workspaces]").forEach(button => button.addEventListener("click", () => {
    const project = state.projects.find(item => item.id === button.dataset.openProjectWorkspaces);
    if (project) projectListPage.loaded()?.showProjectWorkspaces(project, state.workspaces, {escapeHTML, workspaceEntryHTML}, bindWorkspaceEntries);
  }));
  document.querySelectorAll<HTMLElement>("[data-project-tasks], [data-workspace-tasks]").forEach(button => button.onclick = event => {
    event.stopPropagation();
    previewProjectTasks(button);
  });
  document.querySelectorAll<HTMLElement>("[data-new-task-workspace]").forEach(button => button.onclick = () => {
    const ws = state.workspaces.find(item => item.id === button.dataset.newTaskWorkspace);
    const project = state.selectedProject;
    if (!project || !canCreateInProject(project) || !ws || ws.project_id !== project.id ||
        ws.system_builtin || ws.read_only || ws.channel_retired || ws.health !== "ready") return;
    void openTaskCreateDialog(undefined, ws).catch(error => setMessage("error", errorText(error)));
  });
  bindWorkspaceFolders();
  document.querySelectorAll<HTMLElement>("[data-project]").forEach(element => element.addEventListener("click", event => {
    if ((event.target as Element).closest("[data-open-project-workspaces], [data-workspace-entry]")) return;
    const id = element.dataset.project!;
    state.selectedProject = state.projects.find(item => item.id === id) || null;
    state.dialogProjectID = id;
    state.selectedTask = null;
    clearTaskCardFocusReturn();
    closeEvents();
    const target = (event.target as HTMLElement).closest<HTMLElement>("[data-workspace-focus]")?.dataset.workspaceFocus;
    const first = (event.target as HTMLElement).closest("[data-first-workspace]");
    render();
    if (first) openWorkspaceDialog(null);
    if (target) document.querySelector<HTMLElement>(`[data-workspace-row="${CSS.escape(target)}"]`)?.focus();
  }));
  document.querySelector("#back-projects")?.addEventListener("click", () => {
    state.selectedProject = null;
    state.dialogProjectID = "";
    render();
  });
  bindForm("#project-form", async form => {
    const payload = Object.fromEntries(form.entries()) as Record<string, string>;
    const editId = payload["project_edit_id"] || "";
    delete payload["project_edit_id"];
    const result = editId ? await api.updateProject(editId, payload) : await api.createProject(payload);
    state.projects = editId
      ? state.projects.map(item => item.id === result.project.id ? result.project : item)
      : [result.project, ...state.projects.filter(item => item.id !== result.project.id)];
    if (!editId || state.selectedProject?.id === result.project.id) {
      state.selectedProject = result.project;
      state.dialogProjectID = result.project.id;
    }
    setMessage("notice", editId ? "项目已更新" : "项目已创建");
  }, "保存中", false);
  bindForm("#workspace-form", async form => {
    const payload = Object.fromEntries(form.entries()) as Record<string, string>;
    const editId = payload["ws_edit_id"] || "";
    delete payload["ws_edit_id"];
    if (editId) delete payload["project_id"];
    const body = {
      ...payload,
      ssh_port: Number(payload.ssh_port || 22),
    };
    delete body.ws_edit_id;
    let result, notice;
    if (editId) {
      result = await api.updateWorkspace(editId, {
        ...body,
        clear_ssh_password: payload.clear_ssh_password === "on",
      });
    } else {
      delete body.clear_ssh_password;
      result = await api.createWorkspace(body);
      // Only a replayed guide create that sent an SSH password has a notice:
      // the workspace exists, the password sent now was not saved.
      notice = result.notice;
    }
    state.workspaces = editId
      ? state.workspaces.map(item => item.id === result.workspace.id ? result.workspace : item)
      : [result.workspace, ...state.workspaces.filter(item => item.id !== result.workspace.id)];
    setMessage("notice", notice || (editId ? "Workspace 已更新" : "Workspace 已创建"));
  }, "保存中", false);
  document.querySelectorAll<HTMLButtonElement>("#save-provider, #save-provider-and-add").forEach(button => {
    button.addEventListener("click", () => saveProviderFromDialog(button));
  });
  document.querySelectorAll<HTMLElement>("[data-delete-provider]").forEach(button => button.addEventListener("click", async event => {
    event.stopPropagation();
    const id = button.dataset.deleteProvider!;
    if (!window.confirm("删除该 Provider 及其模型和凭据？使用这些模型的任务会暂停输入，进入任务后可重新选择模型。")) return;
    void runWithFeedback(button, "删除中", async () => {
      const result = await api.deleteProvider(id);
      if (state.modelProviderFilter === id) {
        state.modelProviderFilter = "";
        state.modelPage = 1;
      }
      forgetAllModelHealth();
      setMessage("notice", result.warning || "Provider 已删除");
      await loadAll();
      render();
    });
  }));
  document.querySelectorAll<HTMLElement>("[data-delete-project]").forEach(button => button.addEventListener("click", async event => {
    event.stopPropagation();
    const id = button.dataset.deleteProject!;
		const project = state.projects.find(item => item.id === id);
		if (project?.channel_retired) {
			void runWithFeedback(button, "永久删除中", async () => {
				if (await purgeArchivedChannelProject(project)) render();
			});
			return;
		}
    if (!window.confirm("删除该项目及其所有 Workspace / 任务？已绑定知识库会自动解绑并保留。此操作不可恢复。")) return;
    void runWithFeedback(button, "删除中", async () => {
      await api.deleteProject(id);
			forgetProject(id);
      setMessage("notice", "项目已删除");
      render();
    });
  }));
  document.querySelectorAll<HTMLElement>("[data-delete-workspace]").forEach(button => button.addEventListener("click", async event => {
    event.stopPropagation();
    const id = button.dataset.deleteWorkspace!;
    if (!window.confirm("删除该 Workspace 及其所有任务？此操作不可恢复。")) return;
    void runWithFeedback(button, "删除中", async () => {
      await api.deleteWorkspace(id);
      state.workspaces = state.workspaces.filter(item => item.id !== id);
      state.tasks = state.tasks.filter(item => item.workspace_id !== id);
      setMessage("notice", "Workspace 已删除");
      render();
    });
  }));
  document.querySelector("#delete-project")?.addEventListener("click", () => {
    if (!state.selectedProject) return;
		const project = state.selectedProject;
    const id = project.id;
		const button = document.querySelector<HTMLElement>("#delete-project");
		if (project.channel_retired) {
			void runWithFeedback(button, "永久删除中", async () => {
				if (await purgeArchivedChannelProject(project)) render();
			});
			return;
		}
    if (!window.confirm("删除该项目及其所有 Workspace / 任务？已绑定知识库会自动解绑并保留。此操作不可恢复。")) return;
    void runWithFeedback(button, "删除中", async () => {
      await api.deleteProject(id);
			forgetProject(id);
      setMessage("notice", "项目已删除");
      render();
    });
  });
  // Model row actions are handled by the delegated #model-results listener so
  // the same handlers survive search-result refreshes.
  document.querySelector("#model-edit-backend")?.addEventListener("change", () => syncModelEditWireOptions());
  document.querySelector<HTMLButtonElement>("#save-model-edit")?.addEventListener("click", event => {
    saveModelFromDialog(event.currentTarget as HTMLButtonElement);
  });
  document.querySelector("#task-project")?.addEventListener("change", () => {
    syncTaskWorkspaces(Boolean(runtimeWorkspaceLoginSource("task")));
  });
  // Both Agent dialogs render the skill picker. The search input filters the
  // already-rendered options in place so a search never drops checkbox state.
  bindTaskSkillSearch(document.querySelector<HTMLElement>("#task-dialog"));
  bindTaskSkillSearch(document.querySelector<HTMLElement>("#agent-config-dialog"));
  // The collapsed summaries report what is selected inside them, so they must
  // follow every checkbox change, not just the initial render.
  document.querySelector<HTMLElement>("#task-dialog")?.addEventListener("change", event => {
    const target = event.target;
    if (target instanceof HTMLInputElement && target.type === "checkbox") {
      if (target.name === "skill_ids") taskSkillsDirty = true;
      syncTaskFormFoldCounts();
    } else if (target instanceof HTMLSelectElement) {
      // A model change can disable Fast; keep the summary on what is submitted.
      syncTaskFormFoldCounts();
    }
  });
  document.querySelector("#task-workspace")?.addEventListener("change", () => {
    const worktreeDir = document.querySelector<HTMLInputElement>("#task-worktree-dir");
    if (worktreeDir) worktreeDir.value = "";
    syncTaskBackend(Boolean(runtimeWorkspaceLoginSource("task")));
    syncTaskGitIsolation();
  });
  document.querySelector("#takeover-task-workspace")?.addEventListener("change", () => {
    syncTakeoverTaskBackend(Boolean(runtimeWorkspaceLoginSource("takeover-task")));
  });
  document.querySelector("#takeover-task")?.addEventListener("click", () => {
    syncTakeoverTaskBackend();
    document.querySelector<HTMLDialogElement>("#task-takeover-dialog")?.showModal();
  });
  document.querySelector("#task-isolation")?.addEventListener("change", syncTaskGitIsolation);
  bindForm("#task-form", async form => {
    assertClaudeOfficialReady("task");
    assertCodexWorkspaceReady("task");
    const payload = Object.fromEntries(form.entries()) as Record<string, string>;
    const {stream_idle_timeout_seconds: streamIdleTimeoutSeconds, account_choice: accountChoice, ...taskPayload} = payload;
    const modelSource = String(form.get("model_source") || "env");
    const account = runtimeAccountPayload(modelSource, accountChoice);
    const modelID = modelSource === "env" ? String(form.get("model_id") || "") : String(form.get("wire_model") || "");
    const configErrors = validateAgentConfigInput({
      backend: String(form.get("backend") || ""),
      modelSource,
      modelID,
      reasoningEffort: String(form.get("reasoning_effort") || ""),
      effortLevels: runtimeEffortChoices("task"),
      skillIDs: form.getAll("skill_ids").map(String),
      availableSkillIDs: [...document.querySelectorAll<HTMLInputElement>('#task-skills-fold input[name="skill_ids"]')].map(input => input.value),
      mcpIDs: form.getAll("mcp_server_ids").map(String),
      availableMCPIDs: [...document.querySelectorAll<HTMLInputElement>('#task-mcp-fold input[name="mcp_server_ids"]')].map(input => input.value),
    });
    if (configErrors.length) throw new Error(configErrors[0]);
    // Channels to continue are checked before the Task is created, so an
    // empty or stale pick is reported here and nothing is left behind.
    const handoff = document.querySelector<HTMLElement>("#task-channel-handoff");
    const handoffModule = taskChannelHandoffPage.loaded();
    // The setup guide marks its create with an operation id; a retry of that
    // operation is answered by the server as the same create.
    const operation = String(payload.onboarding_operation_id || "").trim();
    const channelHandoff = handoff && handoffModule ? await handoffModule.taskChannelHandoffPayload(handoff, String(payload.start_mode || ""), operation) : {};
    const result = await api.createTask({
      ...taskPayload,
      ...channelHandoff,
      ...account,
      skill_ids: form.getAll("skill_ids").map(String),
      apply_auto_skills: false,
      mcp_server_ids: form.getAll("mcp_server_ids").map(String),
      max_agents: Number(payload.max_agents || 3),
      proxy_enabled: proxyEnabledFrom(payload.proxy_enabled),
      ...fastModePayload("task"),
      stream_idle_timeout_ms: Number(streamIdleTimeoutSeconds || 120) * 1000,
      stream_max_retries: Number(payload.stream_max_retries || 0),
    }).catch(async (error: unknown) => {
      const outcome = createTaskOutcome(error);
      const handedOff = Boolean(handoff && handoffModule && "clone_channel" in channelHandoff);
      if (operation && outcome.kind === "unknown") {
        // The guide's create may have happened and moved the groups: keep the
        // picks as sent, so sending the form again repeats this operation.
        if (handedOff) handoffModule!.holdTaskChannelHandoff(handoff!, operation, channelHandoff);
        unknownCreate = {operation, message: `${tr("创建结果还不确定，任务可能已经建好")}：${errorText(error)}。${tr("可以再点一次“创建任务”重试，同一次操作不会重复创建；也可以先到任务列表中查看")}`};
        throw new Error(unknownCreate.message);
      }
      // A sure answer settles the operation: nothing is kept to repeat it, and
      // this happens before the refresh below, so whatever the refresh shows
      // (or if it fails), the next submit checks the source again.
      const current = handoff && handoffModule ? handoffModule.settleTaskChannelHandoff(handoff, operation, channelHandoff) : true;
      if (outcome.kind === "made") {
        // The operation already made its Task; this attempt changed nothing.
        throw Object.assign(new Error(errorText(error)), {openTaskID: outcome.taskID});
      }
      // The server refused the handoff before creating anything; show the
      // source's current channels so the owner can pick again.
      if (handedOff && current) await handoffModule!.refreshTaskChannelHandoff(handoff!);
      throw error;
    });
    try {
      safeLocalStorage()?.setItem(recentTaskProjectKey, payload.project_id);
    } catch {
      // A storage quota or browser preference must not interrupt task creation.
    }
    if (handoff && handoffModule) handoffModule.settleTaskChannelHandoff(handoff, operation, channelHandoff);
    settleUnknownCreate(operation);
    state.tasks = [result.task, ...state.tasks.filter(item => item.id !== result.task.id)];
    await openTask(result.task.id);
    // The server's start state, in its words: "started" only when it is;
    // preparing, start_failed and start_unknown are not.
    const startProblem = /^(start_|prep)/.test(result.start_state || "");
    setMessage(startProblem ? "error" : "notice", result.start_message || "任务已创建");
    // The Task exists now; say so, so a failed handoff is not retried as a second create.
    // Whether it started and whether its channels moved are separate facts:
    // keep a start problem said just above next to the handoff warning.
    if (result.clone_warnings?.length) {
      // The handoff module names each part that was not copied; it sent the
      // handoff, so it is loaded (without it, the warnings as sent, still
      // saying the Task exists, so they are not read as a reason to create again).
      const module = await taskChannelHandoffPage.load();
      const warning = module ? module.cloneWarningsText(result.clone_warnings) : `${tr("任务已创建")}：${result.clone_warnings.join("；")}`;
      setMessage("error", startProblem && state.error ? `${state.error}；${warning}` : warning);
    }
  }, "创建中", false, {perOpening: true});
  document.querySelector<HTMLElement>("#start-task")?.addEventListener("click", () => {
    if (!state.selectedTask) return;
    const taskID = state.selectedTask.task.id;
    const button = document.querySelector<HTMLElement>("#start-task");
    void runWithFeedback(button, "启动中", async () => {
      const result = await api.startTask(taskID);
      await openTask(taskID);
      setMessage("notice", "任务已启动");
      if (result.start_error) setMessage("error", `任务已启动，但首个 Turn 启动失败：${result.start_error}`);
      render();
    });
  });
  document.querySelectorAll<HTMLElement>("[data-detect]").forEach(button => button.addEventListener("click", () => {
    const id = button.dataset.detect!;
    void runWithFeedback(button, "检测中", async () => {
      try {
        const result = await detectWorkspaceWithHostKeyTrust(id);
        if (!result) return;
        setMessage("notice", `状态已刷新：${statusLabel(result.workspace.health)}`);
      } finally {
        await loadAll();
        render();
      }
    });
  }));
  bindTaskAgentControls();
  bindReopenTaskControls();
  document.querySelector<HTMLSelectElement>("#composer-agent")?.addEventListener("change", async event => {
    await selectTaskAgent(event.currentTarget.value);
    render();
  });
  document.querySelector<HTMLInputElement>('[name="inherit_main"]')?.addEventListener("change", () => syncAgentConfigFields());
  // Esc closes a native dialog without going through [data-close]; it must ask
  // the same question when there are unsaved edits.
  document.querySelector<HTMLDialogElement>("#agent-config-dialog")?.addEventListener("cancel", event => {
    const dialog = event.currentTarget as HTMLDialogElement;
    if (!confirmAgentConfigClose(dialog)) event.preventDefault();
  });
  // Collapsed summaries report what is selected inside them.
  document.querySelector<HTMLElement>("#agent-config-dialog")?.addEventListener("change", event => {
    const target = event.target;
    if ((target instanceof HTMLInputElement && target.type === "checkbox") || target instanceof HTMLSelectElement) syncAgentFoldCounts();
  });
  const configForm = document.querySelector<HTMLFormElement>("#agent-config-form");
  bindForm("#agent-config-form", async form => {
    const session = configForm && agentConfigSessions.get(configForm);
    const agentID = String(form.get("agent_id") || "");
    if (!configForm || !state.selectedTask || !session?.current() || agentID !== state.selectedTaskAgent) {
      throw new Error(t("task.config.expired"));
    }
    const taskID = state.selectedTask.task.id;
    const editableSkills = [...configForm.querySelectorAll<HTMLInputElement>('input[name="skill_ids"]:enabled')].map(input => input.value);
    const selectedSkills = form.getAll("skill_ids").map(String);
    assertClaudeOfficialReady("agent-config");
    assertCodexWorkspaceReady("agent-config");
    const inheritMain = agentID !== "main" && form.get("inherit_main") === "on";
    const backend = String(form.get("backend") || "");
    const modelSource = String(form.get("model_source") || "env");
    const account = inheritMain ? {} : runtimeAccountPayload(modelSource, form.get("account_choice"));
    // Read the live switch with the rest of the form, before the first await:
    // the owner can change the model while the Task PATCH runs.
    const fast = fastModePayload("agent-config");
    if (!inheritMain) {
      const modelID = modelSource === "env" ? String(form.get("model_id") || "") : String(form.get("wire_model") || "");
      const errors = validateAgentConfigInput({
        backend,
        modelSource,
        modelID,
        reasoningEffort: String(form.get("reasoning_effort") || ""),
        effortLevels: runtimeEffortChoices("agent-config"),
        skillIDs: agentID === "main" ? selectedSkills : [],
        availableSkillIDs: agentID === "main" ? editableSkills : undefined,
        mcpIDs: agentID === "main" ? form.getAll("mcp_server_ids").map(String) : [],
        availableMCPIDs: agentID === "main"
          ? [...document.querySelectorAll<HTMLInputElement>('#agent-config-mcp-fold input[name="mcp_server_ids"]')].map(input => input.value)
          : undefined,
      });
      if (errors.length) throw new Error(errors[0]);
    }
    if (agentID === "main") {
      await api.updateTask(taskID, {
        mcp_server_ids: form.getAll("mcp_server_ids").map(String),
        collaboration_mode: String(form.get("collaboration_mode") || "auto"),
        max_agents: Number(form.get("max_agents") || 3),
        knowledge_policy: String(form.get("knowledge_policy") || "enabled"),
        ...agentSkillPatch(session.boundSkills, editableSkills, selectedSkills),
      });
      if (!session.current()) return;
    }
    await api.updateTaskAgent(taskID, agentID, inheritMain ? {
      inherit_main: true,
    } : {
      inherit_main: false,
      backend,
      model_source: modelSource,
      model_id: String(form.get("model_id") || ""),
      wire_model: String(form.get("wire_model") || ""),
      ...account,
      reasoning_effort: String(form.get("reasoning_effort") || ""),
      stream_idle_timeout_ms: Number(form.get("stream_idle_timeout_seconds") || 300) * 1000,
      stream_max_retries: Number(form.get("stream_max_retries") || 0),
      filesystem: String(form.get("filesystem") || ""),
      approval: String(form.get("approval") || ""),
      proxy_enabled: proxyEnabledFrom(form.get("proxy_enabled")),
      ...fast,
    });
    if (!session.current()) return;
    await refreshTaskRuntime(taskID);
    if (!session.current()) return;
    agentConfigBaseline = "";
    setMessage("notice", `${agentID} 配置已更新，下一个 Turn 生效`);
  });
  document.querySelector("#back-tasks")?.addEventListener("click", () => closeTaskDetail());
  document.querySelector("#retry-task-open")?.addEventListener("click", () => {
    if (!openingTaskID && taskOpenError && state.selectedTask) void openTask(state.selectedTask.task.id, state.selectedTask.task);
  });
  document.querySelector("#task-refresh-warning button")?.addEventListener("click", () => {
    if (!taskRefreshPending && state.selectedTask) void refreshTaskRuntime(state.selectedTask.task.id);
  });
  bindWorkspaceEntries();
  document.querySelector<HTMLFormElement>("#task-takeover-form")?.addEventListener("submit", event => {
    event.preventDefault();
    if (!state.selectedTask?.task.read_only) return;
    try {
      assertClaudeOfficialReady("takeover-task");
      assertCodexWorkspaceReady("takeover-task");
    } catch (error) {
      setMessage("error", error instanceof Error ? error.message : String(error));
      return;
    }
    const element = event.currentTarget;
    const form = new FormData(element);
    const groups = [...element.querySelectorAll<HTMLElement>(".takeover-hardware")].map(group => {
      const value = (name: string) => group.querySelector<HTMLInputElement>(`[data-field="${name}"]`)?.value || "";
      const checked = (name: string) => Boolean(group.querySelector<HTMLInputElement>(`[data-field="${name}"]`)?.checked);
      return {
        id: value("id"), description: value("description"), mode: value("mode"),
        serial: {device: value("serial-device"), baudrate: Number(value("serial-baudrate") || 115200)},
        network: {host: value("network-host"), port: Number(value("network-port") || 0), protocol: value("network-protocol"), ssh_auth: value("network-ssh-auth"), adb_connection: value("network-adb-connection"), adb_serial: value("network-adb-serial")},
        username: value("username"), password: value("password"), reuse_remote_credential: checked("reuse-remote-credential"), access: "read_write",
      };
    });
    const taskID = state.selectedTask.task.id;
    const button = element.querySelector<HTMLElement>('button[type="submit"]');
    void runWithFeedback(button, "接管中", async () => {
      const result = await api.takeoverTask(taskID, {
        workspace_id: String(form.get("workspace_id") || ""), title: String(form.get("title") || ""), request: String(form.get("request") || ""),
        backend: String(form.get("backend") || ""), model_source: String(form.get("model_source") || "env"), model_id: String(form.get("model_id") || ""),
        wire_model: String(form.get("wire_model") || ""),
        ...runtimeAccountPayload(String(form.get("model_source") || "env"), form.get("account_choice")),
        reasoning_effort: String(form.get("reasoning_effort") || "medium"),
        stream_idle_timeout_ms: Number(form.get("stream_idle_timeout_seconds") || 120) * 1000,
        stream_max_retries: Number(form.get("stream_max_retries") || 0),
        filesystem: String(form.get("filesystem") || "workspace-write"), approval: String(form.get("approval") || "never"), collaboration_mode: String(form.get("collaboration_mode") || "auto"),
        ...fastModePayload("takeover-task"),
        max_agents: Number(form.get("max_agents") || 3), groups,
      });
      element.closest<HTMLDialogElement>("dialog")?.close();
      setMessage("notice", "已创建可编辑的本机 Task，远端 Task 保持只读");
      await loadAll();
      await openTask(result.task.id);
      render();
    });
  });
  document.querySelector<HTMLButtonElement>("[data-channel-project-export]")?.addEventListener("click", event => {
    const button = event.currentTarget;
    const instanceID = button.dataset.channelProjectExport || "";
    if (!instanceID) return;
    button.disabled = true;
    void exportRetiredChannelInstance(instanceID).then(() => {
      setMessage("notice", "归档 JSON 已生成并开始下载");
    }).catch(error => {
      setMessage("error", error instanceof Error ? error.message : String(error));
    }).finally(() => {
      button.disabled = false;
    });
  });
  bindForm("#change-password-form", async form => {
    const currentPassword = String(form.get("current_password") || "");
    const newPassword = String(form.get("new_password") || "");
    if (newPassword !== String(form.get("confirm_password") || "")) throw new Error("两次输入的新密码不一致");
    if (newPassword === currentPassword) throw new Error("新密码不能与当前密码相同");
    try {
      await api.changePassword({current_password: currentPassword, new_password: newPassword});
    } catch (error) {
      throw new Error(authErrorMessage(error, "密码修改失败"));
    }
    setMessage("notice", "密码已修改，其他登录会话已退出");
  }, "修改中");
  bindForm("#origin-validation-form", async form => {
    const validateOrigin = form.get("validate_origin") === "on";
    if (!validateOrigin && !window.confirm("确认关闭 Origin 校验？仅应在可信反向代理环境中使用。")) return;
    const response = await api.updateSecuritySettings({validate_origin: validateOrigin, access_scope: state.securitySettings.access_scope});
    state.securitySettings = response.security;
    setMessage("notice", validateOrigin ? "Origin 校验已启用" : "Origin 校验已关闭");
  }, "保存中");
  bindForm("#access-scope-form", async form => {
    const accessScope = String(form.get("access_scope") || "lan");
    if (accessScope === "local" && state.securitySettings.access_scope !== "local" &&
      !window.confirm("改为“仅本机”后，局域网内其他设备将立即无法访问 AHA2。确定继续？")) return;
    const response = await api.updateSecuritySettings({
      validate_origin: state.securitySettings.validate_origin,
      access_scope: accessScope,
    });
    state.securitySettings = response.security;
    setMessage("notice", accessScope === "local" ? "访问范围已改为仅本机" : "访问范围已改为本机与局域网");
  }, "保存中");
  const workspaceTerminal = workspaceTerminalPage.loaded();
  if (workspaceTerminal) {
    bindForm("#workspace-terminal-settings-form", async form => {
      state.securitySettings = await workspaceTerminal.saveWorkspaceTerminalSettings(form, state.securitySettings);
      setMessage("notice", workspaceTerminal.terminalLabel("settingsSaved"));
    }, workspaceTerminal.terminalLabel("settingsSaving"), false);
  }
  bindForm("#agent-api-override-form", async form => {
    const url = String(form.get("url") || "").trim();
    const response = await api.updateAgentAPISettings({url});
    state.agentAPISettings = response.agent_api;
    setMessage("notice", t(url ? "settings.savedOverride" : "settings.clearedOverride"));
  }, "保存中");
  document.querySelector("#clear-agent-api-override")?.addEventListener("click", () => {
    const form = document.querySelector<HTMLFormElement>("#agent-api-override-form");
    const input = form?.querySelector<HTMLInputElement>('[name="url"]');
    if (!form || !input) return;
    input.value = "";
    form.requestSubmit();
  });
  bindForm("#listen-address-form", async form => {
    const listenAddress = String(form.get("listen_address") || "").trim();
    if (listenAddress && state.networkSettings.startup_listen_address &&
      listenAddress !== state.networkSettings.startup_listen_address &&
      !window.confirm(t("settings.listenConfirm", {address: listenAddress}))) return;
    const response = await api.updateNetworkSettings(listenAddress);
    state.networkSettings = response.network;
    setMessage("notice", t("settings.listenSaved") + (response.network.restart_required ? ` · ${t("settings.restart")}` : ""));
  }, "保存中");
	bindForm("#backend-settings-form", async form => {
		const idleTimeoutSeconds = Math.round(Number(form.get("idle_timeout_minutes") || 0) * 60);
		const turnTimeoutSeconds = Math.round(Number(form.get("turn_timeout_hours") || 0) * 60 * 60);
		const response = await api.updateBackendSettings({
			idle_timeout_seconds: idleTimeoutSeconds,
			turn_timeout_seconds: turnTimeoutSeconds,
		});
		state.backendSettings = response.backend;
		setMessage("notice", "Backend 超时设置已保存，将对后续执行生效");
	}, "保存中");
  document.querySelector<HTMLFormElement>("#workspace-takeover-form")?.addEventListener("submit", event => {
    event.preventDefault();
    const element = event.currentTarget;
    const form = new FormData(element);
    const sourceID = String(form.get("source_id") || "");
    const button = element.querySelector<HTMLElement>('button[type="submit"]');
    void runWithFeedback(button, "接管中", async () => {
      await api.takeoverWorkspace(sourceID, {
        name: String(form.get("name") || ""), locality: String(form.get("transport")) === "ssh" ? "remote" : "local", transport: String(form.get("transport") || "native"),
        root_path: String(form.get("root_path") || ""), ssh_host: String(form.get("ssh_host") || ""),
        ssh_user: String(form.get("ssh_user") || ""), ssh_port: Number(form.get("ssh_port") || 22),
        ssh_auth: String(form.get("ssh_auth") || "auto"), ssh_password: String(form.get("ssh_password") || ""),
        distro: String(form.get("distro") || ""), reuse_remote_credential: form.get("reuse_remote_credential") === "on",
      });
      element.closest<HTMLDialogElement>("dialog")?.close();
      setMessage("notice", "已创建本机 Workspace，远端镜像保持只读");
      await loadAll();
      render();
    });
  });
  bindMessageComposer();
  bindTaskToolbar();
  bindTaskToolsAndPanels();
}

function bindMessageAttachments(composer: HTMLFormElement): void {
  const input = composer.querySelector<HTMLInputElement>("#message-attachment-input");
  const button = composer.querySelector<HTMLButtonElement>("#message-attachment-pick");
  const hint = composer.querySelector<HTMLElement>(".composer-attachment-drop-hint");
  if (!input || !button || !hint) return;
  const blockedReason = () => messageAttachmentBlockedReason(input.disabled, currentAttachmentDrafts().length);
  const showError = (message: string) => setMessage("error", message);
  const upload = (files: File[]) => {
    if (!files.length) return;
    const reason = blockedReason();
    if (reason) showError(reason);
    else void uploadMessageAttachments(files);
  };
  button.addEventListener("click", () => input.click());
  input.addEventListener("change", () => {
    const files = Array.from(input.files || []);
    input.value = "";
    upload(files);
  });
  composer.querySelector("textarea")?.addEventListener("paste", event => {
    const files = clipboardImageFiles(event);
    if (!files.length) return;
    event.preventDefault();
    upload(files);
  });
  bindRemoveAttachmentButtons();
  const drop = taskAttachmentDropPage.loaded();
  if (drop) {
    drop.bindTaskAttachmentDrop(composer, hint, blockedReason, upload, showError);
  } else {
    void taskAttachmentDropPage.load().then(module => {
      if (composer.isConnected) module?.bindTaskAttachmentDrop(composer, hint, blockedReason, upload, showError);
    });
    // Keep the browser from navigating to the local file while Task detail loads
    // or if the optional drop module is unavailable.
    for (const type of ["dragover", "drop"] as const) {
      composer.addEventListener(type, event => {
        if (event.dataTransfer?.types.includes("Files")) event.preventDefault();
      });
    }
  }
}

// The composer element is replaced whenever the Task freezes or reopens, so
// its listeners are attached from one place that can be re-run on a new node.
function bindMessageComposer(): void {
  const composer = document.querySelector("#message-form");
  if (!(composer instanceof HTMLFormElement)) return;
  bindMessageAttachments(composer);
  composer.addEventListener("submit", async event => {
    event.preventDefault();
    if (messageSubmitPending || messageAttachmentUploadPending) return;
    const form = new FormData(event.currentTarget);
    const content = String(form.get("content") || "").trim();
    if (!state.selectedTask) return;
    const taskID = state.selectedTask.task.id;
    const agentID = state.selectedTaskAgent;
    const attachments = [...currentAttachmentDrafts()];
    if (!content && attachments.length === 0) return;
    messageSubmitPending = true;
    if (taskID === "task_pet") notifyPetTaskThinking();
    // Clearing is scoped to this Task (and agent); every other Task keeps its
    // own draft untouched.
    state.taskDraftStore = clearTaskDraft(state.taskDraftStore, taskID, agentID);
    if (state.selectedTask.task.id === taskID && state.selectedTaskAgent === agentID) state.taskDraft = "";
    persistTaskDrafts();
    const clearTextarea = document.querySelector<HTMLTextAreaElement>("#message-form textarea");
    if (clearTextarea) {
      clearTextarea.value = "";
      clearTextarea.style.height = "auto";
    }
    refreshMessageAttachmentDOM();
    persistNavigationState();
    let accepted = false;
    let refreshAfterSend = false;
    try {
      const handled = attachments.length === 0 && await executeTaskSlashCommand(content);
      accepted = handled;
      if (!handled) {
        const submission = await api.agentMessage(taskID, agentID, content, attachments.map(item => item.id));
        accepted = true;
        if (state.selectedTask?.task.id === taskID && state.selectedTaskAgent === agentID) {
          if (!submission.started) setMessage("notice", `${agentID} 正在执行，消息已排队；输入 /interrupt 可中断当前 Round`);
          requestConversationBottom();
          updateTaskLiveRegions();
          refreshAfterSend = true;
        }
      }
      const menu = document.querySelector<HTMLElement>("#slash-command-menu");
      if (menu) menu.hidden = true;
    } catch (error) {
      if (!accepted) {
        // The request failed, so the Task that owned this composer gets its
        // draft back even if the owner already switched to another Task. Only
        // the visible composer is repopulated when it is still the same one.
        state.taskDraftStore = writeTaskDraft(state.taskDraftStore, taskID, agentID, {text: content, attachments});
        persistTaskDrafts();
        if (state.selectedTask?.task.id === taskID && state.selectedTaskAgent === agentID) {
          state.taskDraft = content;
          const currentTextarea = document.querySelector<HTMLTextAreaElement>("#message-form textarea");
          if (currentTextarea) currentTextarea.value = content;
        }
      }
      persistNavigationState();
      const message = error instanceof Error ? error.message : String(error);
      setMessage("error", accepted ? `消息已发送，但刷新失败：${message}` : message);
    } finally {
      messageSubmitPending = false;
      refreshMessageAttachmentDOM();
    }
    // The write has settled. A slow detail or context read must not keep
    // the composer locked, or unlock a later submission when it finishes.
    if (!refreshAfterSend) return;
    const textarea = document.querySelector<HTMLTextAreaElement>("#message-form textarea:enabled");
    if (textarea && !textarea.value) textarea.placeholder = tr("已发送");
    try {
      await refreshTaskRuntime(taskID);
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      setMessage("error", `消息已发送，但刷新失败：${message}`);
    }
  });
  document.querySelector<HTMLTextAreaElement>("#message-form textarea")?.addEventListener("input", event => {
    const textarea = event.target as HTMLTextAreaElement;
    state.taskDraft = textarea.value;
    if (state.selectedTask) {
      state.taskDraftStore = writeTaskDraft(state.taskDraftStore, state.selectedTask.task.id, state.selectedTaskAgent, {
        text: textarea.value,
        attachments: currentAttachmentDrafts(),
      });
      scheduleTaskDraftsPersist();
    }
    persistNavigationState();
    slashCommandSelection = 0;
    slashCommandDismissed = false;
    syncTaskComposerState(textarea);
  });
  document.querySelector<HTMLTextAreaElement>("#message-form textarea")?.addEventListener("focus", () => {
    const list = document.querySelector<HTMLElement>("#conversation-list");
    composerFocusWasAtBottom = Boolean(list && conversationIsAtBottom(list));
    document.body.classList.add("composer-focused");
    syncVisualViewportHeight();
    restoreComposerConversationBottom();
    window.setTimeout(() => {
      syncVisualViewportHeight();
      restoreComposerConversationBottom();
    }, 180);
    syncTaskComposerState(document.querySelector<HTMLTextAreaElement>("#message-form textarea"));
  });
  document.querySelector<HTMLTextAreaElement>("#message-form textarea")?.addEventListener("keydown", event => {
    if (event.isComposing || event.keyCode === 229) return;
    const textarea = event.currentTarget;
    const commands = document.querySelector("#slash-command-menu:not([hidden])") ? matchingTaskSlashCommands(textarea.value) : [];
    if (commands.length && event.key === "ArrowDown") {
      event.preventDefault();
      slashCommandSelection = (slashCommandSelection + 1) % commands.length;
      renderTaskSlashCommandMenu(textarea);
      return;
    }
    if (commands.length && event.key === "ArrowUp") {
      event.preventDefault();
      slashCommandSelection = (slashCommandSelection + commands.length - 1) % commands.length;
      renderTaskSlashCommandMenu(textarea);
      return;
    }
    if (commands.length && event.key === "Tab") {
      event.preventDefault();
      setTaskComposerText(commands[slashCommandSelection].insert);
      return;
    }
    if (composerEnterSubmits(event, layoutViewportWidth(), pointerEnvironment())) {
      event.preventDefault();
      if (commands.length && !exactTaskSlashCommand(textarea.value)) {
        setTaskComposerText(commands[slashCommandSelection].insert);
      } else {
        event.currentTarget.form?.requestSubmit();
      }
    }
  });
  document.querySelector<HTMLElement>("#slash-command-menu")?.addEventListener("pointerdown", event => {
    const button = event.target instanceof Element ? event.target.closest<HTMLElement>("[data-slash-command]") : null;
    if (!button) return;
    event.preventDefault();
    setTaskComposerText(button.dataset.slashCommand || "");
  });
  document.querySelector<HTMLTextAreaElement>("#message-form textarea")?.addEventListener("blur", () => {
    window.setTimeout(() => {
      if (!(document.activeElement instanceof HTMLTextAreaElement && document.activeElement.closest("#message-form"))) {
        document.body.classList.remove("composer-focused");
        composerFocusWasAtBottom = false;
        dismissTaskSlashCommands();
      }
      syncVisualViewportHeight();
      flushDeferredRender();
    }, 0);
  });
  syncTaskComposerState(document.querySelector<HTMLTextAreaElement>("#message-form textarea"));
}

// The toolbar outlives the replaceable form, including frozen visits.
function bindTaskToolbar(): void {
  document.querySelector("#task-frozen-slot")?.addEventListener("click", event => {
    const button = (event.target as HTMLElement).closest<HTMLButtonElement>("#mark-complete");
    if (!button || !state.selectedTask || !completeAction(state.selectedTask) || !window.confirm(t("flow.confirm"))) return;
    void runWithFeedback(button, t("common.loading"), async () => {
      await executeTaskSlashCommand("/complete");
    });
  });
  document.querySelector("#review-evidence")?.addEventListener("click", event => {
    const id = (event.target as HTMLElement).closest<HTMLElement>("[data-review-task]")?.dataset.reviewTask;
    if (id && id === state.selectedTask?.memory?.view?.review?.task_id && !state.selectedTask.task.read_only) {
      void openTask(id).catch(error => setMessage("error", String(error)));
    }
  });
  document.querySelector(".conversation-filter-trigger")?.addEventListener("click", event => {
    if (!(event.currentTarget as Element).closest("details")?.open) dismissTaskSlashCommands();
  });
  document.querySelectorAll<HTMLElement>("[data-conversation-category]").forEach(button => button.addEventListener("click", async () => {
    const category = button.dataset.conversationCategory as ConversationCategory;
    const previous = {...state.taskCategories};
    state.taskCategories[category] = !state.taskCategories[category];
    if (!selectedConversationCategories().length) state.taskCategories.chat = true;
    await reloadConversation(() => { state.taskCategories = previous; });
    render();
  }));
  bindConversationLiveControls();
  document.querySelectorAll<HTMLElement>("[data-task-tool]").forEach(button => button.addEventListener("click", async () => {
    // Old layouts could still carry a permissions entry; it resolves to the
    // channel page that now hosts the approval section.
    const tool = (button.dataset.taskTool === "permissions" ? "channel" : button.dataset.taskTool) as TaskTool;
    stopTaskToolPanels();
    if (state.taskTool === tool) {
      if (state.taskToolPinned === tool) {
        state.taskToolPinned = "";
        persistTaskToolLayout();
      }
      state.taskTool = "";
      render();
      return;
    }
    state.taskTool = tool;
    if (state.taskToolPinned) {
      state.taskToolPinned = tool;
      persistTaskToolLayout();
    }
    if (tool === "channel") {
      // The channel page shows approvals, so refresh them with the route data.
      if (state.selectedTask) {
        try {
          const detail = await api.task(state.selectedTask.task.id);
          if (state.selectedTask && state.selectedTask.task.id === detail.task.id) {
            state.selectedTask.permission_requests = detail.permission_requests || [];
          }
        } catch (error) {
          setMessage("error", error instanceof Error ? error.message : String(error));
        }
      }
      if (state.selectedTask && taskChannelRouteEditable(state.selectedTask)) {
        try {
          await reloadTaskChannelState();
        } catch (error) {
          setMessage("error", error instanceof Error ? error.message : String(error));
        }
      } else {
        render();
      }
      return;
    }
    if (tool !== "context" || !state.selectedTask) {
      render();
      return;
    }
    if (state.selectedTask.task.status === "draft") {
      state.taskContext = null;
      render();
      return;
    }
    state.taskContext = null;
    render();
    try {
      await loadTaskContext(state.selectedTask.task.id, state.selectedTaskAgent);
    } catch (error) {
      setMessage("error", error instanceof Error ? error.message : String(error));
    }
    render();
  }));
  bindSessionActions();
  bindTurnInterruptButton(document);
  bindMemoryGoalToggle(document);
  const taskToolBackdrop = document.querySelector<HTMLButtonElement>("[data-task-tool-backdrop]");
  if (taskToolBackdrop) taskToolBackdrop.onclick = () => {
    if (!state.taskTool) return;
    if (layoutViewportWidth() > 900 && state.taskToolPinned === state.taskTool) return;
    stopTaskToolPanels();
    state.taskTool = "";
    render();
  };
  const pinTaskTool = document.querySelector<HTMLButtonElement>("#pin-task-tool");
  if (pinTaskTool) pinTaskTool.onclick = event => {
    event.stopPropagation();
    if (!state.taskTool) return;
    state.taskToolPinned = state.taskToolPinned === state.taskTool ? "" : state.taskTool;
    persistTaskToolLayout();
    const pinned = state.taskToolPinned === state.taskTool;
    const label = tr(pinned ? "取消固定" : "固定面板");
    pinTaskTool.classList.toggle("active", pinned);
    pinTaskTool.title = label;
    pinTaskTool.setAttribute("aria-label", label);
    pinTaskTool.setAttribute("aria-pressed", String(pinned));
  };
}

function bindTaskToolsAndPanels(): void {
  bindTaskToolLayout();
  if (state.taskTool === "mail" && state.selectedTask) bindTaskMailPanel(state.selectedTask, state.taskMailOptions, taskMailActions());
  if (state.taskTool === "hardware" && state.selectedTask) {
    const detail = state.selectedTask;
    bindHardwarePanel(detail, setMessage, () => {
      if (state.selectedTask?.task.id === detail.task.id) syncTaskHardwareIndicator(detail);
    });
  }
  if (state.taskTool === "browser" && state.selectedTask) {
    const taskID = state.selectedTask.task.id;
    desktopTaskPage.loaded()?.bindDesktopPanel(
      state.selectedTask,
      setMessage,
      update => applyTaskSharedControlUpdate(taskID, update),
      taskSharedControlProbed ? taskSharedControlProbe : {appShared: taskSharedControlProbe.appShared ?? false},
    );
  }
  if (state.taskTool === "channel" && state.selectedTask) bindTaskChannelPanel();
  if (state.view === "knowledge" && !state.selectedProject && !state.selectedTask) {
    bindKnowledgeVaultPage({render, setMessage, announce: announceStatus, openDraft: openKnowledgeTriageDraft, onSkillsChanged: invalidateTaskSkills});
  }
  if (state.view === "mcp") bindMCPView();
  if (state.view === "advanced") {
    bindLanguageSetting();
    bindPerfPanelSetting();
  }
  systemUpdatePage.loaded()?.bindSystemUpdate();
  if (state.view === "data") bindDataManagementPage();
  if (state.view === "vault") bindKnowledgeVaultSettingsPanel();
  if (state.view === "pet-workbench") void bindPetWorkbenchPage().catch(showPetWorkbenchBindFailure);
  if (state.view === "prompts") bindPromptAdmin(render, setMessage);
  if (state.view === "resources") bindResourcesPage({
    tab: state.resourcesTab,
    hardware: state.hardwareResources,
    mail: mailResourcesData(),
    browser: browserResourcesData(),
  }, {
    reloadHardware: reloadHardwareResources,
    mail: {reload: reloadMailResources, notify: setMessage},
    browser: {reload: reloadBrowserResources, notify: setMessage},
    notify: setMessage,
  });
}

function bindTurnInterruptButton(root: ParentNode = document): void {
  root.querySelectorAll<HTMLButtonElement>("[data-interrupt-round]").forEach(button => {
    if (button.dataset.interruptBound === "true") return;
    button.dataset.interruptBound = "true";
    button.addEventListener("click", event => {
      event.preventDefault();
      event.stopPropagation();
      const roundID = button.dataset.interruptRound || "";
      const taskID = state.selectedTask?.task.id || "";
      if (!roundID || !taskID) return;
      void runWithFeedback(button, t("round.interrupting"), async () => {
        await api.interruptRound(roundID);
        await refreshTaskRuntime(taskID);
      });
    });
  });
}

function bindMemoryGoalToggle(root: ParentNode = document): void {
  root.querySelectorAll<HTMLButtonElement>("[data-memory-goal-toggle]").forEach(button => {
    if (button.dataset.goalToggleBound === "true") return;
    button.dataset.goalToggleBound = "true";
    button.addEventListener("click", () => {
      const body = button.closest(".memory-goal")?.querySelector<HTMLElement>(".memory-goal-body");
      if (!body) return;
      const expanded = button.getAttribute("aria-expanded") === "true";
      const next = !expanded;
      body.classList.toggle("clamped", !next);
      button.setAttribute("aria-expanded", String(next));
      button.textContent = next ? tr("收起") : tr("展开完整目标");
    });
  });
}

function bindSessionActions(): void {
  document.querySelectorAll<HTMLButtonElement>("[data-copy-session-id]").forEach(button => {
    button.onclick = () => { void copyText(button.dataset.copySessionId || "").catch(error => setMessage("error", String(error))); };
  });
  document.querySelectorAll<HTMLElement>("[data-session-action]").forEach(button => button.addEventListener("click", () => {
    if (!state.selectedTask) return;
    const action = button.dataset.sessionAction === "reset" ? "reset" : "compact";
    void runWithFeedback(button, action === "compact" ? "压缩中" : "重置中", async () => {
      const changed = await executeAgentSessionAction(api, state.selectedTask!.task.id, state.selectedTaskAgent, action);
      if (!changed) return;
      await loadTaskContext(state.selectedTask!.task.id, state.selectedTaskAgent);
      await refreshTaskRuntime(state.selectedTask!.task.id);
      const content = document.querySelector<HTMLElement>("#task-tool-panel-body");
      if (content) {
        content.innerHTML = renderTaskToolContent(state.taskTool, state.selectedTask!, taskCtxHtml(), taskChannelPanelHTML(), taskMailPanelHTML(state.selectedTask!), state.selectedTaskAgent);
        bindSessionActions();
        if (state.taskTool === "channel") bindTaskChannelPanel();
        if (state.taskTool === "mail") bindTaskMailPanel(state.selectedTask!, state.taskMailOptions, taskMailActions());
      }
    });
  }));
}

// Re-renders only the approval section. Deciding a request or switching to
// history must not redraw the member form and discard unsaved role edits.
function refreshTaskPermissionSection(): void {
  const detail = state.selectedTask;
  const current = document.querySelector<HTMLElement>("#task-channel-permissions");
  if (!detail || !current) return;
  const template = document.createElement("template");
  template.innerHTML = taskPermissionSectionHtml(detail);
  const next = template.content.firstElementChild;
  if (!next) return;
  current.replaceWith(next);
  bindTaskPermissionSection(next);
  syncTaskPermissionIndicators(detail);
}

function bindTaskPermissionHistoryToggle(): void {
  document.querySelector<HTMLButtonElement>("#toggle-task-permission-history")?.addEventListener("click", () => {
    state.taskPermissionHistory = !state.taskPermissionHistory;
    refreshTaskPermissionSection();
  });
}

function bindTaskPermissionSection(root: ParentNode = document): void {
  bindTaskPermissionActions(root);
  bindTaskPermissionHistoryToggle();
}

function bindTaskPermissionActions(root: ParentNode = document): void {
  const task = state.selectedTask;
  if (!task) return;
  root.querySelectorAll<HTMLButtonElement>("[data-task-permission-decision]").forEach(button => {
    button.addEventListener("click", async () => {
      const requestID = button.dataset.taskPermissionId || "";
      const decision = button.dataset.taskPermissionDecision as "approve" | "reject";
      if (!requestID || !decision) return;
      button.disabled = true;
      try {
        const result = await api.resolveTaskPermissionRequest(task.task.id, requestID, decision);
        if (state.selectedTask && state.selectedTask.task.id === task.task.id) {
          // Keep the panel open and patch the decided request in place instead
          // of reloading the whole Task, which would close an unpinned panel.
          const requests = state.selectedTask.permission_requests || [];
          const index = requests.findIndex(item => item.id === requestID);
          if (index >= 0) requests[index] = result.request;
          else requests.unshift(result.request);
          state.selectedTask.permission_requests = requests;
          refreshTaskPermissionSection();
        }
      } catch (error) {
        button.disabled = false;
        setMessage("error", error instanceof Error ? error.message : String(error));
      }
    });
  });
}

function bindTaskChannelPanel(): void {
  const taskID = state.selectedTask?.task.id;
  if (!taskID) return;
  const module = taskChannelPanelPage.loaded();
  if (module && taskChannelRouteEditable(state.selectedTask)) {
    const reportError = (error: unknown) => setMessage("error", error instanceof Error ? error.message : String(error));
    // Callbacks can finish after the page moved to another Task; they only
    // act on the Task the panel was drawn for.
    const current = () => state.selectedTask?.task.id === taskID;
    module.bindTaskChannelPanel(taskID, state.taskChannelState, {
      reload: conversationID => current() ? reloadTaskChannelState(true, conversationID) : Promise.resolve(),
      selected: () => current() ? state.taskChannelSelected : "",
      select: conversationID => {
        if (!current()) return;
        state.taskChannelSelected = conversationID;
        state.taskChannelMemberQuery = "";
        void reloadTaskChannelState(true, conversationID).catch(reportError);
      },
      setMemberQuery: value => { state.taskChannelMemberQuery = value; },
      notify: (type, message) => setMessage(type, message),
      runWithFeedback,
      confirm: message => window.confirm(message),
    });
  }
  bindTaskPermissionSection();
}

// The last guide create whose result was not known, as the page said it.
let unknownCreate = {operation: "", message: ""};

// The create of that operation succeeded: its "not known" note no longer
// holds. (A refusal or conflict replaces the note with its own message.)
// An answer for another operation leaves it.
function settleUnknownCreate(operation: string): void {
  if (!operation || unknownCreate.operation !== operation) return;
  if (state.error === unknownCreate.message) state.error = "";
  unknownCreate = {operation: "", message: ""};
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

// What a failed create says about the Task. "made": the server names the Task
// this operation already created (a guide retry with other content, or a
// create whose later steps failed). "unknown": no answer (network, gateway or
// server error) or an attempt still in progress, so it may have been created.
// "refused": the server turned it down and created nothing.
function createTaskOutcome(error: unknown): {kind: "made"; taskID: string} | {kind: "unknown" | "refused"} {
  const failure = error as {status?: unknown; code?: unknown; body?: Record<string, unknown>} | null;
  const status = typeof failure?.status === "number" ? failure.status : 0;
  const body = failure?.body || {};
  if (body.kind === "task" && typeof body.object_id === "string" && body.object_id) return {kind: "made", taskID: body.object_id};
  if (!status || status >= 500 || failure?.code === "onboarding_operation_in_progress") return {kind: "unknown"};
  return {kind: "refused"};
}

// How many times each dialog has closed. A submit whose dialog closed while
// it was out (the owner may have opened it again since) answers an opening
// that is gone.
const dialogClosings = new WeakMap<HTMLDialogElement, number>();
document.addEventListener("close", event => {
  if (event.target instanceof HTMLDialogElement) dialogClosings.set(event.target, (dialogClosings.get(event.target) || 0) + 1);
}, true);

// perOpening: an error that comes back after the dialog was closed (and maybe
// opened again) is only announced; it is not written into the form, which may
// already hold what the owner typed for a new attempt.
function bindForm(selector: string, action: (form: FormData) => Promise<void>, pendingLabel = "提交中", refreshAfter = true, options: {perOpening?: boolean} = {}): void {
  document.querySelector<HTMLFormElement>(selector)?.addEventListener("submit", async event => {
    event.preventDefault();
    const form = event.currentTarget;
    if (form.dataset.submitting === "true") return;
    const dialog = form.closest("dialog");
    const opening = dialog ? dialogClosings.get(dialog) || 0 : 0;
    const submitButton = event.submitter instanceof HTMLButtonElement
      ? event.submitter
      : form.querySelector<HTMLButtonElement>('button[type="submit"]');
    const originalButtonHTML = submitButton?.innerHTML || "";
    form.dataset.submitting = "true";
    form.setAttribute("aria-busy", "true");
    if (submitButton) {
      submitButton.disabled = true;
      submitButton.innerHTML = `${icon("spinner", true)}<span>${pendingLabel}</span>`;
    }
    form.querySelector<HTMLElement>("[data-form-error]")?.remove();
    try {
      const payload = new FormData(form);
      if (submitButton?.name) payload.set(submitButton.name, submitButton.value);
      await action(payload);
      dialog?.close();
      if (refreshAfter) await refresh();
      else render();
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      setMessage("error", message);
      const sameOpening = !options.perOpening || !dialog || (dialogClosings.get(dialog) || 0) === opening;
      if (dialog?.open && !sameOpening) {
        // Opened again while this was out: the form is the owner's new attempt.
      } else if (dialog?.open) {
        const feedback = document.createElement("div");
        feedback.className = "form-error";
        feedback.dataset.formError = "true";
        feedback.setAttribute("role", "alert");
        feedback.textContent = message;
        // A create the server already made elsewhere offers that Task.
        const openTaskID = (error as {openTaskID?: unknown} | null)?.openTaskID;
        if (typeof openTaskID === "string" && openTaskID) {
          const open = document.createElement("button");
          open.type = "button";
          open.className = "link-button";
          open.dataset.openOriginalTask = openTaskID;
          open.textContent = tr("打开原任务");
          open.addEventListener("click", () => {
            dialog?.close();
            void openTask(openTaskID);
          });
          feedback.append(" ", open);
        }
        form.querySelector(".dialog-actions")?.before(feedback);
      } else {
        render();
      }
    } finally {
      // The form stays busy across closing and opening its dialog again (a
      // second submit waits for this one), so this only ends this submit.
      delete form.dataset.submitting;
      form.removeAttribute("aria-busy");
      if (submitButton?.isConnected) {
        submitButton.disabled = false;
        submitButton.innerHTML = originalButtonHTML;
      }
    }
  });
}

function updateRealtimeState(value: State["taskRealtimeState"]): void {
  state.taskRealtimeState = value;
  const element = document.querySelector<HTMLElement>("[data-realtime-state]");
  if (element) {
    element.className = `realtime-state ${value}`;
    element.textContent = value === "live" ? "SSE 实时" : value === "fallback" ? "增量拉取兜底" : "连接中";
  }
  const badge = document.querySelector<HTMLElement>("[data-round-channel]");
  if (badge) {
    badge.className = `round-channel ${value}`;
    badge.textContent = value === "live" ? "SSE" : value === "fallback" ? "2s" : "...";
  }
}

function scheduleTaskRefresh(taskID: string): void {
  if (!events || state.selectedTask?.task.id !== taskID || taskRetryTimer !== null) return;
  if (taskRefreshPending || conversationLoading) {
    taskRefreshQueued = true;
    return;
  }
  // Keep the trailing debounce for bursts, but a continuous stream cannot
  // postpone the first pending update indefinitely.
  const now = performance.now();
  if (taskRefreshTimer === null) taskRefreshDeadline = now + 1000;
  else window.clearTimeout(taskRefreshTimer);
  const source = events;
  taskRefreshTimer = window.setTimeout(async () => {
    taskRefreshTimer = null;
    try {
      await refreshTaskRuntime(taskID);
    } catch {
      if (events === source) startTaskFallback(taskID);
    }
  }, Math.min(100, Math.max(0, taskRefreshDeadline - now)));
}

function stopTaskFallback(): void {
  if (taskFallbackTimer !== null) window.clearInterval(taskFallbackTimer);
  taskFallbackTimer = null;
}

function startTaskFallback(taskID: string, announce = true, immediate = true): void {
  if (state.selectedTask?.task.id !== taskID) return;
  if (announce) updateRealtimeState("fallback");
  if (taskFallbackTimer !== null) return;
  const refresh = async () => {
    if (state.selectedTask?.task.id !== taskID || taskRefreshPending || taskRefreshTimer !== null || taskRetryTimer !== null) return;
    try {
      await refreshTaskRuntime(taskID);
    } catch {
      // Keep the existing UI and retry while the task remains open.
    }
  };
  // A connection attempt starts the timer as a safety net, but refreshing right
  // away would repeat the Task detail and conversation requests the open just
  // issued. The 2s tick still covers a stream that never connects.
  if (immediate) void refresh();
  taskFallbackTimer = window.setInterval(() => void refresh(), 2000);
}

function noteTaskStreamSignal(taskID: string): void {
  if (state.selectedTask?.task.id !== taskID) return;
  taskLastSignalAt = Date.now();
  stopTaskFallback();
  updateRealtimeState("live");
}

async function loadOlderConversation(): Promise<void> {
  if (!state.selectedTask || !state.taskConversationBefore || loadingOlderConversation || conversationLoading) return;
  const version = conversationVersion;
  loadingOlderConversation = true;
  try {
    const page = await api.agentConversation(state.selectedTask.task.id, state.selectedTaskAgent, {
      before: state.taskConversationBefore,
      limit: 50,
      categories: selectedConversationCategories(),
    });
    if (version !== conversationVersion) return;
    const older = page.conversation.items || [];
    const seen = new Set(state.taskConversation.map(item => item.sequence));
    state.taskConversation = [...older.filter(item => !seen.has(item.sequence)), ...state.taskConversation];
    if (state.taskConversation.length > 300) {
      state.taskConversation = state.taskConversation.slice(0, 300);
    }
    state.taskConversationHasMore = page.conversation.has_more && state.taskConversation.length < 300;
    state.taskConversationBefore = page.conversation.next_before || 0;
    const list = document.querySelector<HTMLElement>("#conversation-list");
    if (list) {
      measureConversationChrome(list);
      const viewport = liveConversationViewport(list);
      const {window} = conversationWindowFor(viewport);
      const nextHTML = conversationListHtml(viewport);
      patchConversationList(list, nextHTML, window);
      conversationRenderedHTML.set(list, nextHTML);
      // The patch anchored on the first visible row before the prepend and
      // restored it after; prepended rows above it never move the viewport.
    }
    const count = document.querySelector<HTMLElement>("#conversation-filter-loaded");
    if (count) count.textContent = `${state.taskConversation.length} 条已加载`;
  } catch (error) {
    if (version === conversationVersion && !handleTaskAccessError(error)) setMessage("error", t("task.openFailed"));
  } finally {
    if (version === conversationVersion) loadingOlderConversation = false;
  }
}

const boundConversationLoadOlder = new WeakSet<Element>();
const boundConversationNewMessages = new WeakSet<Element>();

function bindConversationLiveControls(): void {
  const list = document.querySelector<HTMLElement>("#conversation-list");
  bindMessageBubbleControls(list || document);
  // Live patches call this repeatedly; bind the pagination button once.
  const loadOlder = document.querySelector("#load-older-conversation");
  if (loadOlder && !boundConversationLoadOlder.has(loadOlder)) {
    boundConversationLoadOlder.add(loadOlder);
    loadOlder.addEventListener("click", () => {
      void loadOlderConversation();
    });
  }
  const newMessages = document.querySelector<HTMLButtonElement>("#conversation-new-messages");
  if (newMessages && !boundConversationNewMessages.has(newMessages)) {
    boundConversationNewMessages.add(newMessages);
    newMessages.addEventListener("click", () => {
      requestConversationBottom();
      updateTaskLiveRegions();
      syncConversationNewMessagesHint();
    });
  }
  if (list && list.dataset.heightChangesBound !== "true") {
    list.dataset.heightChangesBound = "true";
    // Expansion happens in the message control itself and may not change the
    // window HTML, so the patching path cannot be relied on to re-arm the
    // observer. Re-observe before the default toggle action (click) and after
    // a details element changes (toggle).
    const rearm = () => {
      observeConversationRows(list);
      scheduleConversationWindowUpdate();
    };
    list.addEventListener("click", event => {
      const target = event.target instanceof Element ? event.target.closest("[data-toggle-message], [data-collapse-message], summary") : null;
      if (target) rearm();
    });
    list.addEventListener("toggle", rearm, true);
  }
  if (list) observeConversationRows(list);
  if (list && list.dataset.paginationBound !== "true") {
    list.dataset.paginationBound = "true";
    let previousTop = list.scrollTop;
    list.addEventListener("scroll", () => {
      const currentTop = list.scrollTop;
      // Reaching for the scrollback during a gesture ends auto-follow, and
      // returning to the bottom resumes it. Recording intent here, rather than
      // inferring it from position at render time, is what lets a reader leave
      // the bottom band at all.
      // A scroll is the reader's own while a drag is in progress or shortly after
      // wheel input; anything else is the app restoring a position, which must
      // not be read as intent.
      const userDriven = composingConversationTouch || Date.now() < conversationUserScrollUntil;
      if (currentTop < previousTop - 2 && userDriven) conversationFollowBottom = false;
      else if (conversationIsAtBottom(list)) {
        conversationFollowBottom = true;
        if (conversationUnreadMessages) {
          conversationUnreadMessages = 0;
          syncConversationNewMessagesHint();
        }
      }
      if (currentTop < previousTop && currentTop <= 80 && state.taskConversationHasMore) {
        void loadOlderConversation();
      }
      previousTop = currentTop;
      scheduleConversationWindowUpdate();
    }, {passive: true});
  }
  if (list && list.dataset.bottomPinBound !== "true") {
    list.dataset.bottomPinBound = "true";
    // Wheel is tracked by a window, not as a gesture: it has no end event, so a
    // gesture flag set here would never be cleared and new messages would stop
    // following for the rest of the session.
    list.addEventListener("wheel", noteConversationWheel, {passive: true});
    for (const eventName of ["touchstart", "pointerdown"] as const) {
      list.addEventListener(eventName, beginConversationGesture, {passive: true});
    }
    // touchend/touchcancel close the touch gesture; pointerup/pointercancel do
    // the same for mouse and pen. Without these the suppression would outlive the
    // gesture and new messages would stop following while the reader sits at the
    // bottom.
    for (const eventName of ["touchend", "touchcancel", "pointerup", "pointercancel"] as const) {
      list.addEventListener(eventName, endConversationGesture, {passive: true});
    }
  }
}

function openEvents(taskID: string, after = 0): void {
  closeEvents();
  taskLastSignalAt = Date.now();
  updateRealtimeState("connecting");
  taskMonitorTimer = window.setInterval(() => {
    if (state.selectedTask?.task.id === taskID && Date.now() - taskLastSignalAt > 15000) {
      startTaskFallback(taskID);
    }
    // A primary cooldown can end with no server event: once the one on screen
    // has passed, redraw so the return button appears.
    const cooling = document.querySelector<HTMLElement>("#task-model-slot [data-cooling-until]");
    if (state.selectedTask?.task.id === taskID && cooling && Number(cooling.dataset.coolingUntil) <= Date.now()) {
      syncTaskModelSlot(state.selectedTask);
    }
  }, 5000);
  events = new EventSource(`/api/v1/tasks/${taskID}/events?after=${after}`);
  const source = events;
  if (state.selectedTask) syncTaskClock(state.selectedTask);
  startTaskFallback(taskID, false, false);
  let reconnecting = false;
  events.addEventListener("open", () => {
    if (events !== source) return;
    noteTaskStreamSignal(taskID);
    if (reconnecting) {
      void probeTaskApps(taskID, true);
      scheduleTaskRefresh(taskID);
    }
    reconnecting = false;
  });
  events.addEventListener("heartbeat", () => {
    if (events !== source) return;
    noteTaskStreamSignal(taskID);
  });
  events.addEventListener("error", () => {
    if (events !== source) return;
    reconnecting = true;
    startTaskFallback(taskID);
  });
  // This hint is live only. Never queue it behind a render, load a panel,
  // or refresh the conversation while the owner is typing.
  const opened = new Map<string, number>();
  const onTask = () => events === source && state.selectedTask?.task.id === taskID
    && !state.selectedTask.task.read_only && !state.taskDetailLoading && state.taskTool === "browser"
    && (!openingTaskID || openingTaskID === taskID);
  events.addEventListener("app_opened", event => {
    if (events !== source || reconnecting || state.selectedTask?.task.id !== taskID) return;
    let hint: {task_id: string; id: string; opened_at_us: number};
    try { hint = JSON.parse((event as MessageEvent).data); }
    catch { return; }
    if (hint?.task_id !== taskID || typeof hint.id !== "string" || !Number.isSafeInteger(hint.opened_at_us)
      || hint.opened_at_us <= (opened.get(hint.id) ?? 0)) return;
    opened.set(hint.id, hint.opened_at_us);
    if (onTask() && !document.hidden) desktopTaskPage.loaded()?.followTaskApp(taskID, hint.id, hint.opened_at_us, onTask);
  });
  events.addEventListener("update", event => {
    if (events !== source || state.selectedTask?.task.id !== taskID) return;
    noteTaskStreamSignal(taskID);
    try {
      const payload = JSON.parse((event as MessageEvent).data) as {sequence?: number; type?: string};
      const sequence = Number(payload.sequence || 0);
      const eventType = String(payload.type || "");
      if (eventType === "app_grant_changed" && !(sequence && sequence <= state.taskEventCursor)) void probeTaskApps(taskID, true);
      if (eventType.startsWith("mail_")) mailRefreshRequested = true;
      if (eventType === "channel_routes_changed" && !(sequence && sequence <= state.taskEventCursor)) refreshTaskChannelRoutes(taskID);
      if ((eventType.startsWith("desktop_") || eventType.startsWith("browser_")) && !(sequence && sequence <= state.taskEventCursor) && state.selectedTask) {
        void probeTaskSharedControl(state.selectedTask, taskOpenVersion);
      }
      if (sequence && sequence <= state.taskEventCursor) return;
      state.taskEventCursor = Math.max(state.taskEventCursor, sequence);
    } catch {
      // The incremental refresh below remains authoritative.
    }
    scheduleTaskRefresh(taskID);
  });
}

function closeEvents(): void {
  clearTaskRetry();
  taskRefreshFailures = 0;
  events?.close();
  events = null;
  taskRefreshVersion++;
  conversationVersion++;
  api.resetTaskReads();
  taskRefreshPending = false;
  taskRefreshQueued = false;
  taskLivePending = false;
  conversationLoading = false;
  if (taskCheckTimer !== null) window.clearTimeout(taskCheckTimer);
  taskCheckTimer = null;
  if (taskRefreshTimer !== null) window.clearTimeout(taskRefreshTimer);
  if (taskClockFrame !== null) window.cancelAnimationFrame(taskClockFrame);
  if (taskMonitorTimer !== null) window.clearInterval(taskMonitorTimer);
  stopTaskFallback();
  taskRefreshTimer = null;
  taskClockFrame = null;
  taskClockSecond = -1;
  taskMonitorTimer = null;
  taskLastSignalAt = 0;
  document.body.classList.remove("composer-focused");
}

// If a render was deferred while a dialog was open, apply it once the dialog
// closes so the UI never goes stale but the dialog is never yanked away.
function flushDeferredRender(): void {
  if (taskLivePending && !appPointerActive) updateTaskLiveRegions();
  if (!state.renderPending || document.querySelector("dialog[open]")) return;
  if (appPointerActive || hasActiveTextEditor()) return;
  if (document.activeElement instanceof HTMLTextAreaElement && document.activeElement.closest("#message-form")) return;
  if (state.view === "sync" && isSyncSettingsFormEditing(document.querySelector<HTMLFormElement>("#sync-settings-form"), document.activeElement)) return;
  render();
}

document.addEventListener("pointerdown", event => {
  if (!(event.target instanceof Element)) return;
  for (const popover of document.querySelectorAll<HTMLDetailsElement>(".conversation-filter-popover[open]")) {
    if (!popover.contains(event.target)) popover.open = false;
  }
  if (!event.target.closest("#slash-command-menu, #message-form textarea") &&
      document.querySelector("#slash-command-menu:not([hidden])")) dismissTaskSlashCommands();
});


document.addEventListener("cancel", event => {
  if (!(event.target instanceof HTMLDialogElement)) return;
  if (event.target.dataset.modelSaving) {
    event.preventDefault();
  }
}, true);
document.addEventListener("close", event => {
  if (!(event.target instanceof HTMLDialogElement) || event.target.open) return;
  flushDeferredRender();
}, true);
document.addEventListener("focusout", () => window.setTimeout(flushDeferredRender, 0), true);

// Route chunks are retryable without a page reload. The button lives inside the
// failed page's card, so re-rendering immediately swaps it for the loading card.
document.addEventListener("click", event => {
  const target = event.target instanceof Element ? event.target.closest<HTMLElement>("[data-chunk-retry]") : null;
  if (!target) return;
  if (!retryLazyPage(target.dataset.chunkRetry || "")) return;
  event.preventDefault();
  if (target instanceof HTMLButtonElement) target.disabled = true;
  render();
});

// Event-driven list refresh: one global SSE stream keeps the task list (and
// project/workspace labels) fresh without polling. The task detail view keeps
// its own per-task SSE, so global list refreshes are coalesced and deferred
// while a detail is open instead of resetting the list underneath it.
let globalEvents: EventSource | null = null;

function refreshListData(): void {
  listRefreshScheduler.request();
}

// Called by render(): once the detail view closes there is no pending timer for
// a refresh that was held back, so run it now (the scheduler keeps it pending
// when a task is still open or the page is hidden).
function flushDeferredListRefresh(): void {
  if (!listRefreshScheduler.pending() || listRefreshScheduler.scheduled()) return;
  listRefreshScheduler.flush();
}

// Only the scheduler calls this, and it never starts a second request while
// `listRefreshInFlight` is set, so there is no in-flight guard here that could
// silently drop a pending refresh.
async function performListRefresh(): Promise<void> {
  listRefreshInFlight = true;
  const owner = state.auth;
  const requestedBandRevision = bandRevision;
  const deletionVersion = taskDeletionVersion;
  perfMetrics.listRefreshRequests++;
  const startedAt = performance.now();
  try {
    const [tasks, projects, workspaces] = await Promise.all([api.tasks("", {limit: taskRefreshLimit(), order: taskListOrder}), api.projects({limit: projectRefreshLimit()}), api.workspaces()]);
    if (taskDeletionVersion !== deletionVersion) return;
    state.tasks = tasks.tasks || [];
    const selected = state.selectedTask;
    if (selected && !state.taskDetailLoading) {
      const row = state.tasks.find(item => item.id === selected.task.id);
      // The detail may have moved on while this global snapshot was in flight.
      if (row && !row.read_only && !selected.task.read_only) {
        if (requestedBandRevision !== bandRevision) Object.assign(row, selected.task);
        else if (row.status === selected.task.status && selected.memory?.view) row.needs_decision = selected.task.needs_decision;
      }
    }
    taskLoadMoreNoMatch = false;
    if (tasks.counts) state.taskFacetCounts = tasks.counts;
    state.projects = projects.projects || [];
    projectActiveTaskCount = projects.active_task_count;
    state.workspaces = workspaces.workspaces || [];
    listPages.projects = {cursor: projects.next_cursor || "", hasMore: Boolean(projects.has_more), loadingMore: false};
    listPages.tasks = {cursor: tasks.next_cursor || "", hasMore: Boolean(tasks.has_more), loadingMore: false};
    commandPalette.rebuildIfOpen();
    if (state.view === "tasks" && (!projectTaskVisit || projectTaskVisit.restoreFilters) && scopedTasks()) void refreshTaskSearch(false, true);
    const listPageVisible = state.view === "projects" || state.view === "tasks" || Boolean(state.selectedProject);
    if (state.selectedTask || openingTaskID) {
      // The list itself stays parked behind the detail; only the band follows
      // the new state.tasks snapshot. A detail that has not rendered yet has
      // no band to patch, and its first render will use the fresh state.
      patchTaskBand();
    } else if (listPageVisible) {
      // An in-row title editor is a live text control the row patch cannot
      // carry over: replacing its row drops the typed value and focus. Hold the
      // patch until the editor closes; finish() re-renders the list with the
      // already-fresh state instead.
      if (taskListPointerActive || hasActiveTextEditor()) state.renderPending = true;
      else if (!patchTaskList()) render();
    }
  } catch (error) {
    // A global read may be the first one to notice an expired session.
    const status = (error as {status?: number} | null)?.status;
    if (owner === state.auth && state.selectedTask && (status === 401 || status === 403)) handleTaskAccessError(error);
    // Transient failures are retried by a queued event or SSE reconnect.
  } finally {
    listRefreshInFlight = false;
    const elapsed = performance.now() - startedAt;
    perfMetrics.listRefreshLastMs = Math.round(elapsed);
    perfMetrics.listRefreshTotalMs += elapsed;
    if (perfEnabled) console.debug(`[aha-perf] list refresh ${perfMetrics.listRefreshLastMs}ms`);
  }
}

// A hidden page pauses refresh traffic; on return, one coalesced catch-up runs.
document.addEventListener("visibilitychange", () => {
  if (document.hidden) return;
  notifyPetDesk("wake");
  void refreshOnboarding();
  if (globalEvents) void taskDeleteJob.refresh();
  resumePetNavigation();
  if (listRefreshScheduler.pending()) listRefreshScheduler.request();
  if (!secondaryPrefetchDone) prefetchSecondaryData();
});

app?.addEventListener("pointerdown", event => {
  if (event.isPrimary) appPointerActive = true;
});
window.addEventListener("pointerup", () => {
  if (!appPointerActive) return;
  appPointerActive = false;
  window.setTimeout(flushDeferredRender, 0);
});
window.addEventListener("pointercancel", () => {
  appPointerActive = false;
  flushDeferredRender();
});
window.addEventListener("focus", () => notifyPetDesk("wake"));
window.addEventListener("blur", () => {
  appPointerActive = false;
  taskListPointerActive = false;
  flushDeferredRender();
});

window.addEventListener("pointerup", () => {
  if (!taskListPointerActive) return;
  taskListPointerActive = false;
  window.setTimeout(flushDeferredRender, 0);
});
window.addEventListener("pointercancel", () => {
  taskListPointerActive = false;
  flushDeferredRender();
});

function openGlobalEvents(): void {
  if (globalEvents) return;
  globalEvents = new EventSource("/api/v1/events");
  void taskDeleteJob.refresh();
  void refreshPetPendingApprovalCount();
  petPendingApprovalTimer = window.setInterval(() => void refreshPetPendingApprovalCount(), 60_000);
  globalEvents.addEventListener("update", event => {
    let type = "";
    let data: unknown = null;
    try {
      const payload = JSON.parse((event as MessageEvent).data) as {type?: string; data?: unknown};
      type = String(payload.type || "");
      data = payload.data ?? null;
    } catch {
      return;
    }
    // The global stream is the page's single long-lived SSE: pet events ride on
    // it so the assistant does not open a second connection per page.
    if (type === "pet_state" || type === "pet_action") {
      handlePetStreamEvent(type, data);
      return;
    }
    if (type === "pet_approval") refreshPetApprovalState();
    if (type === "task_delete_job") {
      void taskDeleteJob.refresh();
      return;
    }
    // A refresher only exists once the desk chunk has loaded, so the event
    // classifier is read from the chunk too.
    if (petDeskRefreshers.size && petDeskPage.loaded()?.petDeskRefreshEvent(type)) notifyPetDesk("event");
    if (eventRefreshesTaskList(type)) {
      refreshListData();
    }
    if (type.startsWith("mail_") && state.view === "resources" && state.resourcesTab === "mail") {
      void reloadMailResources();
    }
  });
  // The stream auto-reconnects; refresh on (re)open so events missed while
  // disconnected are caught up.
  globalEvents.addEventListener("open", () => {
    refreshListData();
    refreshPetApprovalState();
    void taskDeleteJob.refresh();
    // Events may have been missed while disconnected.
    notifyPetDesk("wake");
    // A background Turn may have queued an open_task while no tab was
    // connected; claim it now that this session has a live event stream.
    resumePetNavigation();
  });
}

function closeGlobalEvents(): void {
  taskDeleteJob.stop();
  globalEvents?.close();
  globalEvents = null;
  window.clearInterval(petPendingApprovalTimer);
  petPendingApprovalTimer = 0;
}

window.addEventListener("aha-resources-tab", event => {
  const value = (event as CustomEvent).detail;
  const tab: ResourcesTab = value === "apps" ? "apps" : value === "mail" ? "mail" : value === "browser" ? "browser" : "hardware";
  state.resourcesTab = tab;
  // Tab switches are display-only; the address bar stays untouched. The tab is
  // also not persisted, so a refresh starts at the default hardware tab.
  // Render immediately: the new panel must not wait for slow or pending
  // resource reads (a missing browser host used to leave the click inert).
  render();
  void ensureViewData("resources").then(() => render());
});
window.addEventListener("aha-mail-subtab", event => {
  const tab = String((event as CustomEvent).detail || "accounts");
  state.mailSubTab = tab === "templates" || tab === "sent" ? tab : "accounts";
});
window.addEventListener("aha-mail-show-archived", event => {
  state.mailShowArchived = Boolean((event as CustomEvent).detail);
});
// Route the current hash. A top-level link followed from a task or project
// detail (e.g. 前往资源页创建 Profile → #resources?tab=browser) must leave the
// detail exactly like the sidebar does; otherwise render() keeps showing the
// selected task. Any change of top-level view takes the same path. A hash
// within the current view (a workbench tab) only updates that page.
// applyLocationHash has already applied the requested resources/workbench
// tab, which switchView leaves untouched.
function navigateToLocationHash(): void {
  const leaving = state.selectedTask || state.selectedProject, previousView = state.view;
  if (!applyLocationHash()) return;
  if (leaving || state.view !== previousView) return switchView(state.view);
  if (state.view === "pet-workbench" && window.location.hash.startsWith("#pet-workbench?tab=")) {
    petWorkbenchPageKeeper.binding?.show?.(petWorkbenchTab);
  }
  void ensureViewData(state.view).then(() => render());
}

window.addEventListener("hashchange", navigateToLocationHash);
// data-view-link entries navigate on click, so a link to the hash the address
// bar already shows still works, and panels that re-render themselves need no
// per-element binding.
document.addEventListener("click", event => {
  const hash = viewLinkClickHash(event, viewFromName);
  if (!hash) return;
  event.preventDefault();
  if (window.location.hash !== hash) window.history.pushState(null, "", hash);
  navigateToLocationHash();
});
syncVisualViewportHeight();
window.addEventListener("resize", syncVisualViewportHeight);
// Crossing the auto-collapse breakpoint re-renders the band so the detail can
// reclaim the width immediately. The saved preference is deliberately left
// alone: widening the window restores whatever the owner chose.
let collapsedForViewport = taskBandNarrow();
window.addEventListener("resize", () => {
  const collapsed = taskBandNarrow();
  if (collapsed === collapsedForViewport) return;
  collapsedForViewport = collapsed;
  state.taskBandNarrowOpen = false;
  if (state.selectedTask) render();
});
window.addEventListener("pagehide", persistTaskDrafts);
window.visualViewport?.addEventListener("resize", () => {
  syncVisualViewportHeight();
  restoreComposerConversationBottom();
});
window.visualViewport?.addEventListener("scroll", () => {
  syncVisualViewportHeight();
  restoreComposerConversationBottom();
});
window.setInterval(updateSystemUptime, 30_000);
window.addEventListener("aha:open-vault-settings", () => {
  // The blocked vault page sends the Owner here. The settings panel is lazy, so
  // wait for its first render before scrolling it into view.
  switchView("vault");
  void knowledgeVaultSettingsPage.load().then(() => {
    const deadline = Date.now() + 5000;
    const reveal = () => {
      if (state.view !== "vault") return;
      const panel = document.querySelector<HTMLElement>(".knowledge-vault-settings-panel");
      if (panel) {
        panel.scrollIntoView({block: "start", behavior: "smooth"});
        // Move keyboard/reader focus to the panel heading, not just the scroll
        // position, so the destination is announced after the CTA jump.
        panel.querySelector<HTMLElement>("#knowledge-vault-settings-title")?.focus({preventScroll: true});
        return;
      }
      if (Date.now() < deadline) requestAnimationFrame(reveal);
    };
    requestAnimationFrame(reveal);
  });
});
window.addEventListener("aha:open-pet-settings", () => {
  cancelTaskOpen();
  petWorkbenchTab = "settings";
  state.view = "pet-workbench";
  state.selectedTask = null;
  clearTaskCardFocusReturn();
  state.selectedProject = null;
  closeEvents();
  render();
  void ensureViewData("advanced").then(() => render());
});
window.addEventListener("aha:open-advanced", () => {
  cancelTaskOpen();
  state.view = "advanced";
  state.selectedTask = null;
  clearTaskCardFocusReturn();
  state.selectedProject = null;
  closeEvents();
  render();
  void ensureViewData("advanced").then(() => render());
});
window.addEventListener("aha:runtime-workspace-changed", () => {
  resourceStates.workspaces.loaded = false;
});
window.addEventListener("aha:pet-reset", event => {
  delete petWorkbenchSnapshots.overview;
  delete petWorkbenchSnapshots.records;
  const detail = (event as CustomEvent<{tasks?: number; workspaces?: number; warnings?: string[]}>).detail;
  const warning = detail?.warnings?.length ? `，${detail.warnings.length} 项文件清理警告` : "";
  setMessage("notice", `宠物本机数据已重置：清理 ${detail?.tasks ?? 0} 个本机 Task、${detail?.workspaces ?? 0} 个本机 Workspace；宠物项目和其他设备数据保留${warning}`);
  void loadAll().then(() => render()).catch(error => {
    setMessage("error", error instanceof Error ? error.message : String(error));
    render();
  });
});
window.addEventListener("aha:task-apps-invalidated", event => {
  void probeTaskApps((event as CustomEvent<string>).detail, true);
});
window.addEventListener("aha:assistant-open-task", event => {
  const taskID = (event as CustomEvent<string>).detail;
  if (taskID) void openTask(taskID);
});
document.addEventListener("click", event => {
  if (!(event.target instanceof Element) || !event.target.closest("[data-pet-settings]")) return;
  window.dispatchEvent(new CustomEvent("aha:pet-settings"));
});
startUITranslationObserver();
installDialogEntryFocus();
render();
if (perfEnabled) startPerfPanel();
void bootstrap();

function loadMCPServers(force = false): Promise<void> {
  return loadResource("mcp", force, async () => {
    try {
      const result = await api.mcpServers();
      state.mcpServers = result.servers || [];
    } catch {
      state.mcpServers = [];
    }
  });
}

function mcpView(): string {
  return advancedSubview(renderMCPPage(state.mcpServers));
}

function bindMCPView(): void {
  const mcpPage = document.querySelector<HTMLElement>(".mcp-page");
  if (!mcpPage) return;
  bindMCPPage({
    servers: state.mcpServers,
    reload: () => loadMCPServers(true),
    render,
    setMessage,
  });
}

function petWorkbenchSkeleton(): string {
  return `<div class="pet-workbench-skeleton field-help" role="status">${escapeHTML(t("common.loading"))}</div>`;
}

function petWorkbenchView(): string {
  return `<section class="page pet-workbench-page" data-pet-workbench-active="${normalizedPetWorkbenchTab()}">
    <header class="page-head"><div><h1>${t("petWorkbench.title")}</h1><p>${t("petWorkbench.subtitle")}</p></div>
    <div class="pet-workbench-tabs" role="tablist">
      <button type="button" role="tab" class="active" data-pet-workbench-tab="overview">${t("petWorkbench.overview")}</button>
      <button type="button" role="tab" data-pet-workbench-tab="records">${t("petWorkbench.records")}</button>
      <button type="button" role="tab" data-pet-workbench-tab="settings">${t("petWorkbench.settings")}</button>
    </div></header>
    <div id="pet-workbench-body" class="pet-workbench-body">${petWorkbenchSkeleton()}</div>
  </section>`;
}

// petWorkbenchBindCurrent reports whether the live workbench body already has
// its loader attached. bindPetWorkbenchPage assigns the binding synchronously,
// so a missing current binding right after bindCommon means binding failed.
function petWorkbenchBindCurrent(): boolean {
  return petWorkbenchPageKeeper.owns(document.querySelector<HTMLElement>("#pet-workbench-body"));
}

// showPetWorkbenchBindFailure replaces the template's "loading" placeholder
// with a retryable error when binding itself throws, for example from an
// earlier binding in bindCommon; the async loader never got to start there, so
// without this fallback the body would sit on "loading" forever.
function showPetWorkbenchBindFailure(error: unknown): void {
  const body = document.querySelector<HTMLElement>("#pet-workbench-body");
  if (!body) return;
  petWorkbenchPageKeeper.release();
  const message = error instanceof Error ? error.message : String(error);
  body.innerHTML = renderPetWorkbenchLoadError(message, t);
  body.querySelector<HTMLButtonElement>("[data-pet-workbench-retry]")?.addEventListener("click", () => render());
}

// Legacy names fold into the three tabs: "approvals" and "ideas" open the
// records tab's approval history, and the old five-tab names
// (core/worklog/inspection/follows) map as before.
function normalizedPetWorkbenchTab(): string {
  return mapPetWorkbenchTab(petWorkbenchTab);
}

function closePetWorkbenchDialogs(): void {
  const dialog = petWorkbenchDialog;
  petWorkbenchDialog = null;
  if (!dialog) return;
  if (dialog.open) dialog.close();
  dialog.remove();
}

async function bindPetWorkbenchPage(): Promise<void> {
  const body = document.querySelector<HTMLElement>("#pet-workbench-body");
  const tabs = Array.from(document.querySelectorAll<HTMLButtonElement>("[data-pet-workbench-tab]"));
  if (!body || tabs.length === 0) return;
  // render() carries the live page across same-view renders, so this exact
  // connected body is already wired and must keep its in-flight loader. Only a
  // genuinely new body starts a new request.
  if (petWorkbenchPageKeeper.owns(body)) return;
  // Fetch the renderer chunk alongside the workbench data, not after it.
  void petDeskPage.load();
  // An old approvals/ideas link opens the records tab on its approval history.
  if (petWorkbenchTab !== "records" && normalizedPetWorkbenchTab() === "records") petRecordsGroup = petRecordGroupFor(petWorkbenchTab);
  let active = mapPetWorkbenchTab(petWorkbenchTab);
  let recordFile = "";
  let recordDate = "";
  const writeWorkbenchHash = (replace = false) => {
    const hash = petWorkbenchHash(active, petRecordsGroup);
    if (window.location.hash === hash) return;
    if (replace) window.history.replaceState(null, "", hash);
    else {
      if (!window.location.hash || window.location.hash === "#pet-workbench") window.history.replaceState(null, "", petWorkbenchHash("overview", "tasks"));
      window.history.pushState(null, "", hash);
    }
  };
  if (active === "records") writeWorkbenchHash(true);
  petWorkbenchTab = active;
  const activeScope = () => active === "records" ? "records" : "overview";
  let viewScope = activeScope();
  let view = petWorkbenchSnapshots[viewScope]?.view ?? null;
  let loadError = "";
  // The approval history and the worklog both page 30 rows at a time.
  let approvalLimit = 30;
  let worklogLimit = 30;
  let loadingMore: "approval" | "worklog" | null = null;
  let approvalRefreshQueued = false;

  // `t` resolves catalog keys; legacy Chinese literals still go through `tr`
  // so the English locale never shows a mixed sentence.
  const petApprovalText = (key: string, values: Record<string, string | number> = {}): string => {
    const value = t(key, values);
    return value === key ? tr(key) : value;
  };
  const taskStatusText = (status: string): string => {
    const literal = statusLabel(status);
    const legacy = tr(literal);
    if (legacy !== literal) return legacy;
    // A couple of task literals have no legacy translation; keep the overview
    // fully translated through its own keys instead of leaking Chinese.
    const key = `petWorkbench.status.${status}`;
    const label = t(key);
    return label === key ? literal : label;
  };

  const loadMoreFooter = (kind: "worklog", shown: number, total: number): string => {
    if (!total || shown >= total) return "";
    const loading = loadingMore === kind;
    return `<div class="knowledge-list-footer"><span>${t("petWorkbench.loadedCount", {shown: String(shown), total: String(total)})}</span><button type="button" class="knowledge-load-more" data-pet-load-more="${kind}" ${loading ? "disabled" : ""}>${loading ? `${icon("spinner", true)}${t("petWorkbench.loadingMore")}` : t("petWorkbench.loadMore")}</button></div>`;
  };

  // The approval footer is derived from the active kind/status filter. Using
  // approval_total here would keep advertising "load more" while the pending
  // filter had already shown every pending row.
  const approvalLoadMoreFooter = (): string => {
    if (!view) return "";
    const page = petApprovalPage(view.approvals || [], {
      kind: petApprovalFilter,
      status: petApprovalStatusFilter,
      counts: view.approval_counts,
      total: view.approval_total ?? (view.approvals || []).length,
      pendingTotal: view.inspection?.pending_approvals,
      maxItems: PET_APPROVAL_MAX_LIMIT,
    });
    // The server ignores approval_limit above 200, so stop offering a next
    // page there and say why instead of leaving a dead button.
    const capped = approvalLimit >= PET_APPROVAL_MAX_LIMIT && page.total > page.shown;
    return renderPetApprovalLoadMore(page, loadingMore === "approval", t, icon("spinner", true), capped);
  };

  const bindLoadMore = () => {
    body.querySelectorAll<HTMLButtonElement>("[data-pet-load-more]").forEach(button => button.addEventListener("click", () => {
      const kind = button.dataset.petLoadMore;
      if (kind !== "approval" && kind !== "worklog") return;
      // A full load (document save, retry) may already be in flight; folding a
      // bigger limit into it is impossible, so wait for the next click.
      if (loadingMore || loader.busy()) return;
      if (kind === "approval") approvalLimit = Math.min(approvalLimit + 30, PET_APPROVAL_MAX_LIMIT);
      else worklogLimit += 30;
      loadingMore = kind;
      // Repaint so the button shows the same disabled/spinner state as the
      // task list; the in-flight guard prevents a double request.
      renderTab();
      void load().finally(() => {
        // onData/onError already repaint when the request finishes; only a
        // superseded or disposed load reaches here with the flag still set.
        if (loadingMore !== kind) return;
        loadingMore = null;
        if (body.isConnected && petWorkbenchPageKeeper.binding === binding) renderTab();
      });
    }));
  };

  const showLoadState = () => {
    if (loadError) {
      body.innerHTML = renderPetWorkbenchLoadError(loadError, t);
    } else {
      body.innerHTML = petWorkbenchSkeleton();
    }
  };

  // The "last 7 days" block is filled after the desk renders. Each overview
  // paint starts at most one request, a newer paint aborts the older one, and
  // a result only lands in the placeholder of the paint that asked for it, so
  // a repaint or a tab switch can neither leave a stale block nor write into a
  // detached node. A finished result is reused for repaints of this page.
  let insights: PetInsights | null | undefined;
  let insightsController: AbortController | null = null;
  const loadInsights = (module: PetDeskModule): void => {
    const host = body.querySelector<HTMLElement>("[data-pet-insights]");
    if (!host) return;
    const paint = (value: PetInsights | null) => {
      const footer = host.dataset.petInsights === "footer";
      const previousScroll = footer ? host.querySelector<HTMLElement>(".pet-desk-scroll") : null;
      const top = previousScroll?.scrollTop;
      const focused = previousScroll !== null && previousScroll === document.activeElement;
      host.innerHTML = module.renderPetInsightsBody(value, {translate: t, formatTime: formatDateTime, footer});
      if (previousScroll) {
        const scroll = host.querySelector<HTMLElement>(".pet-desk-scroll");
        if (scroll && top !== undefined) scroll.scrollTop = top;
        if (focused) scroll?.focus({preventScroll: true});
      }
      const week = body.querySelector<HTMLElement>("[data-pet-progress-week]");
      if (week) week.innerHTML = module.renderPetProgressWeek(value, t);
    };
    if (insights !== undefined) {
      paint(insights);
      return;
    }
    insightsController?.abort();
    const controller = new AbortController();
    insightsController = controller;
    const timer = window.setTimeout(() => controller.abort(), PET_WORKBENCH_TIMEOUT_MS);
    void api.petWorkbenchInsights(controller.signal)
      .then(result => result?.insights ?? null, () => null)
      .then(value => {
        window.clearTimeout(timer);
        if (insightsController === controller) insightsController = null;
        // Aborted by a newer paint or by leaving: that paint owns the block.
        if (controller.signal.aborted && insightsController !== null) return;
        if (!host.isConnected || petWorkbenchPageKeeper.binding !== binding) return;
        // A timeout or failure is not cached: the next overview paint retries.
        if (value) {
          insights = value;
          insightsReadAt = Date.now();
        }
        paint(value);
      });
  };

  // The records tab loads correction history and ledger counts on demand
  // with ?records=1. Same guards as the overview
  // block: one request per paint, aborted on leaving, written only into the
  // live nodes of the current binding, and a finished result is reused.
  let recordsData: PetInsights | null | undefined;
  let recordsController: AbortController | null = null;
  const clearRecordsData = () => {
    recordsController?.abort();
    recordsController = null;
    recordsData = undefined;
  };
  const loadRecordsData = (module: PetDeskModule): void => {
    const paint = (value: PetInsights | null) => {
      const corrections = body.querySelector<HTMLElement>("[data-pet-record-corrections]");
      if (corrections) corrections.innerHTML = module.renderPetCorrectionHistory(value && !value.corrections_error ? value.correction_history : null, {translate: t, formatTime: formatDateTime});
      body.querySelectorAll<HTMLElement>("[data-pet-ledger-counts]").forEach(slot => {
        const counts = module.renderPetLedgerCounts(value?.ledgers?.find(item => item?.name === slot.dataset.petLedgerCounts), t);
        if (counts) slot.innerHTML = counts;
        else slot.textContent = module.petRecordsText(t)("petWorkbench.records.ledgerUnavailable");
      });
      const correctionCount = body.querySelector<HTMLElement>('[data-pet-record-count="corrections"]');
      if (correctionCount) correctionCount.textContent = module.petRecordCorrectionCount(value);
    };
    if (recordsData !== undefined) {
      paint(recordsData);
      return;
    }
    if (recordsController) return;
    const controller = new AbortController();
    recordsController = controller;
    const timer = window.setTimeout(() => controller.abort(), PET_WORKBENCH_TIMEOUT_MS);
    void api.petWorkbenchInsights(controller.signal, {records: true})
      .then(result => result?.insights ?? null, () => null)
      .then(value => {
        window.clearTimeout(timer);
        if (recordsController !== controller) return;
        recordsController = null;
        if (!body.isConnected || petWorkbenchPageKeeper.binding !== binding || active !== "records") return;
        recordsData = value;
        paint(value);
      });
  };

  // The overview follows the system: debounced events, a minimum interval,
  // no stacked reads, a one-minute fallback poll and a 30-second tick for
  // elapsed times, all only while the overview is showing and the document
  // is visible. Records and settings stop it.
  // `binding` and `loader` are assigned below, before the first load; the
  // refresher only calls these after that.
  const overviewLive = (): boolean => body.isConnected && petWorkbenchPageKeeper.binding === binding && active === "overview" && !document.hidden;
  // Created from the route chunk on the first overview paint (the timing
  // logic lives there, off the first screen).
  let deskRefresher: PetDeskRefresher | null = null;
  const ensureDeskRefresher = (module: PetDeskModule): PetDeskRefresher => {
    if (deskRefresher) return deskRefresher;
    deskRefresher = module.createPetDeskRefresher({
      active: overviewLive,
      refresh: async () => {
        if (loader.busy()) return;
        backgroundRead = true;
        try { await loader.load(); } finally { backgroundRead = false; }
      },
      tick: () => module.tickPetDeskElapsed(body, Date.now(), t),
    });
    petDeskRefreshers.add(deskRefresher);
    return deskRefresher;
  };

  // Freshness of the data on screen and whether the latest background
  // refresh failed; painted into the desk's status row.
  let fetchedAt = petWorkbenchSnapshots[viewScope]?.at ?? 0;
  let updating = false;
  let refreshFailed = false;
  let backgroundRead = false;
  let insightsReadAt = 0;
  const paintFreshness = (): void => {
    petDeskPage.loaded()?.paintPetDeskUpdated(body, fetchedAt, refreshFailed, updating);
  };

  // A background refresh repaints the overview without disturbing what the
  // owner is doing: every block's scroll position, the open "later" list and
  // last reply, the focused control and any inline reject input survive, and
  // an open dialog is left alone (dialogs live outside the body).
  const repaintOverviewKeepingState = (): void => {
    const module = petDeskPage.loaded();
    if (!module) {
      renderTab();
      return;
    }
    const saved = module.capturePetDeskState(body);
    const inline = captureInlineDecision();
    renderTab();
    module.restorePetDeskState(body, saved, true);
    if (inline) restoreInlineDecision(inline);
  };
  // The inline approve/reject controls on the overview (from the chunk).
  let deskDecisions: ReturnType<PetDeskModule["createPetDeskDecisions"]> | null = null;
  const ensureDeskDecisions = (module: PetDeskModule) => {
    deskDecisions ??= module.createPetDeskDecisions({
      root: body,
      resolve: async (approvalID, decision, reason) => {
        const result = await api.resolvePetApproval(approvalID, decision, reason);
        await refreshPetPendingApprovalCount(true);
        if (result.status === "executing") scheduleApprovalExecutionPoll();
      },
      done: () => { void load(); },
    });
    return deskDecisions;
  };
  let deskContinue: ReturnType<PetDeskModule["createPetDeskContinue"]> | undefined;
  const captureInlineDecision = (): unknown => deskDecisions?.capture() ?? null;
  const restoreInlineDecision = (state: unknown): void => {
    if (state) deskDecisions?.restore(state as Parameters<NonNullable<typeof deskDecisions>["restore"]>[0]);
  };

  const bindWorkbenchLifecycle = (module: PetDeskModule, tab: "overview" | "records"): void => {
      module.bindPetDeskLifecycle(body, {
        createDialog: () => createWorkbenchDialog("pet-lifecycle-dialog", ""),
        read: async (id, signal) => (await api.taskLifecycle(id, signal)).lifecycle,
        timeoutMs: PET_WORKBENCH_TIMEOUT_MS,
        openTask: openOverviewTask,
        close: closePetWorkbenchDialogs,
        canReturnFocus: () => active === tab && !petWorkbenchDialog,
        formatTime: formatDateTime,
        formatDuration,
        statusLabel: taskStatusText,
        translate: t,
      });
  };

  let disposeRecordLedger: (() => void) | undefined;
  const renderTab = () => {
    disposeRecordLedger?.();
    disposeRecordLedger = undefined;
    active = mapPetWorkbenchTab(active);
    if (viewScope !== activeScope()) {
      viewScope = activeScope();
      view = petWorkbenchSnapshots[viewScope]?.view ?? null;
      fetchedAt = petWorkbenchSnapshots[viewScope]?.at ?? 0;
      refreshFailed = false;
      loadError = "";
    }
    if (active !== "overview") {
      insightsController?.abort();
      insightsController = null;
      // Records and settings do not refresh on a timer.
      deskRefresher?.stop();
    }
    if (active !== "records") clearRecordsData();
    body.closest(".pet-workbench-page")?.setAttribute("data-pet-workbench-active", active);
    tabs.forEach(tab => {
      const selected = tab.dataset.petWorkbenchTab === active;
      tab.classList.toggle("active", selected);
      tab.setAttribute("aria-selected", String(selected));
    });
    if (!view) {
      showLoadState();
      return;
    }
    // Overview and records render from the pet_desk route chunk. Until it
    // arrives the body shows the shared loading card; a failed chunk shows a
    // retryable error instead of a blank tab.
    const deskModule = active === "overview" || active === "records" ? petDeskPage.loaded() : null;
    if ((active === "overview" || active === "records") && !deskModule) {
      if (petDeskPage.status() === "failed") {
        body.innerHTML = chunkErrorHTML(petDeskPage.key, t("petWorkbench.desk.chunkFailed"), petDeskPage.error(), t("common.retry"));
      } else {
        body.innerHTML = chunkLoadingHTML(t("chunk.loading"));
        void petDeskPage.load();
      }
      return;
    }
    if (active === "overview" && deskModule) {
      deskContinue ??= deskModule.createPetDeskContinue({
        root: body,
        send: (taskID, message) => api.message(taskID, message),
        done: () => {
          if (!body.isConnected || active !== "overview") return;
          repaintOverviewKeepingState();
          if (loader.busy()) void load().then(() => deskRefresher?.wake());
          else deskRefresher?.wake();
        },
      });
      body.innerHTML = deskModule.renderPetOverview({
        inspection: view.inspection,
        approvals: view.approvals || [],
        watches: view.watches || [],
        channels: view.channels || [],
        channelTotal: view.channel_total,
        pendingApprovals: petApprovalCounter.pending,
        translate: t,
        formatTime: formatDateTime,
        statusLabel: taskStatusText,
        desk: deskContinue.visible(view.desk),
        insights,
        now: Date.now(),
        // Unknown owner-decision options still require the detail dialog.
        // The server supplies recommendations for desk rows outside the newest page.
        approvalRecommendation: approvalID => {
          const known = view?.approvals.find(item => item.id === approvalID);
          return known ? petApprovalRecommendation(known) : view?.desk_approval_recommendations?.[approvalID] || "";
        },
        approvalNeedsChoice: approvalID => {
          const known = view?.approvals.find(item => item.id === approvalID);
          if (known) return petApprovalOptions(known).length > 0;
          const need = (view?.desk?.needs_owner || []).find(item => item.approval_id === approvalID);
          const attached = view?.desk?.progress?.find(item => item.approval?.id === approvalID)?.approval;
          return (need?.approval_kind ?? attached?.kind) === "owner_decision";
        },
      });
      deskModule.bindPetDesk(body);
      ensureDeskDecisions(deskModule).bind();
      deskContinue.restore();
      bindOverviewActions();
      bindWorkbenchLifecycle(deskModule, "overview");
      bindPetWatchActions();
      const footer = body.querySelector<HTMLDetailsElement>("#pet-progress-footer");
      if (footer) {
        let requested = false;
        const read = () => {
          if (requested || !footer.isConnected || active !== "overview") return;
          requested = true;
          loadInsights(deskModule);
        };
        footer.addEventListener("toggle", () => { if (footer.open) read(); });
        if (window.requestIdleCallback) window.requestIdleCallback(read, {timeout: 2500});
        else window.setTimeout(read, 600);
      } else loadInsights(deskModule);
      paintFreshness();
      ensureDeskRefresher(deskModule).start();
      if (petWorkbenchFocusNeeds) {
        petWorkbenchFocusNeeds = false;
        // "Handle pending approvals": bring the "for you" list into view and
        // put focus on it, so the keyboard starts there.
        const needs = body.querySelector<HTMLElement>("#pet-desk-needs") ?? body.querySelector<HTMLElement>("#pet-progress-table");
        needs?.scrollIntoView({block: "nearest"});
        petWorkbenchFocusTarget = needs?.querySelector<HTMLElement>(".pet-desk-scroll") || needs?.querySelector<HTMLElement>("h3[tabindex]") || null;
        petWorkbenchFocusTarget?.focus({preventScroll: true});
      }
    } else if (active === "records" && deskModule) {
      body.innerHTML = deskModule.renderPetRecords(view.core, view.worklog, {
        translate: t,
        emptyCore: t("petWorkbench.emptyCore"),
        emptyWorklog: t("petWorkbench.emptyWorklog"),
        group: petRecordsGroup, file: recordFile, date: recordDate, counts: recordsData,
        approvalTotal: view.approval_total ?? view.approvals?.length,
        worklogTotal: view.worklog_total,
        worklogMore: petRecordsGroup === "worklog" ? loadMoreFooter("worklog", view.worklog.length, view.worklog_total ?? view.worklog.length) : "",
        tasks: {watches: view.watches, desk: view.desk, translate: t, formatTime: formatDateTime, statusLabel: taskStatusText},
        workspaceEntry: workspaceEntryHTML,
      });
      bindWorkspaceEntries(body);
      if (loadError) body.querySelector(".pet-record-scroll")?.insertAdjacentHTML("afterbegin", renderPetWorkbenchLoadError(loadError, t));
      deskModule.bindPetDocEditorButtons(body, {
        translate: t,
        save: (section, name, content) => api.savePetWorkbenchDocument(section, name, content),
        reload: () => { clearRecordsData(); return load(); },
        cancel: renderTab,
      });
      bindOverviewActions();
      bindPetWatchActions();
      bindWorkbenchLifecycle(deskModule, "records");
      bindRecordToc();
      disposeRecordLedger = deskModule.bindPetRecordLedger(body, t);
      loadRecordsData(deskModule);
      // The approval history group: the old approvals tab's filters and
      // paging, inside the records tab.
      const toolbar = body.querySelector<HTMLElement>("[data-pet-approval-toolbar]");
      if (toolbar) {
        toolbar.innerHTML = `<button type="button" class="pet-approval-filter-button" data-pet-approval-filters-open>${icon("filter")}<span>${escapeHTML(t("petWorkbench.filterButton"))}</span><span class="pet-approval-filter-count" data-pet-approval-filter-count>${petApprovalFilterCount(petApprovalFilter, petApprovalStatusFilter)}</span></button>`;
        toolbar.querySelector<HTMLButtonElement>("[data-pet-approval-filters-open]")?.addEventListener("click", openApprovalFilters);
      }
      renderApprovalRows();
      if (petRecordsGroup === "worklog") bindLoadMore();
      paintFreshness();
    } else if (active === "settings") {
      body.innerHTML = `<div id="pet-settings-host" class="pet-workbench-settings"></div>`;
      void showPetSettings(view.desk?.last_reply?.text);
    }
    deskModule?.bindPetLedgerActions(body, (name, hash, line, status) => api.closePetLedgerEntry(name, hash, line, status), () => {
      delete petWorkbenchSnapshots.overview;
      delete petWorkbenchSnapshots.records;
      clearRecordsData();
      return loadForScope();
    });
  };

  let binding: PetWorkbenchPageBinding | null = null;
  const pendingWatchTasks = new Set<string>();
  const recentWatchChanges = new Map<string, {state: PetWatchState; revision: number}>();
  let watchRevision = 0;
  let requestedScope = activeScope();
  const loader = createPetWorkbenchLoader({
    read: async signal => {
      const revision = watchRevision;
      const scope = activeScope();
      const scopeChanged = requestedScope !== scope;
      requestedScope = scope;
      const value = await api.petWorkbench({approvalLimit, worklogLimit, overviewOnly: scope === "overview"}, signal);
      return {value, scope, scopeChanged, revision};
    },
    // A render replaces the body; a superseded loader must not write its result
    // or error into the detached node, and must not clear the new loader's state.
    isCurrent: () => body.isConnected && petWorkbenchPageKeeper.binding === binding,
    onLoading: () => {
      loadError = "";
      updating = true;
      if (!view) showLoadState();
      else paintFreshness();
    },
    onData: ({value, scope, scopeChanged, revision}) => {
      petWorkbenchSnapshots[scope] = {view: value, at: Date.now()};
      if (scope !== activeScope()) return;
      updating = false;
      for (const [id, change] of recentWatchChanges) {
        if (change.revision > revision) petDeskPage.loaded()?.applyPetWatchState(value, id, change.state);
        else recentWatchChanges.delete(id);
      }
      view = value;
      deskContinue?.accept(view.desk);
      loadingMore = null;
      fetchedAt = petWorkbenchSnapshots[scope].at;
      refreshFailed = false;
      // A full reload re-reads the week. A background overview refresh
      // re-reads it at most once a minute.
      const minimum = petDeskPage.loaded()?.PET_DESK_REFRESH.insightsMinMs ?? 0;
      if (scope === "overview" && !scopeChanged && (!backgroundRead || Date.now() - insightsReadAt >= minimum)) insights = undefined;
      void refreshPetPendingApprovalCount();
      if (active === "overview" || (active === "records" && petRecordsGroup === "tasks")) repaintOverviewKeepingState();
      else renderTab();
      if ((view.approvals || []).some(item => item.status === "executing")) scheduleApprovalExecutionPoll();
    },
    onError: message => {
      if (requestedScope !== activeScope()) return;
      updating = false;
      loadingMore = null;
      loadError = message;
      // A failed refresh of the records tab keeps the last good documents and
      // approval history on screen with an inline error. A failed background
      // refresh of the overview keeps the desk and says so in the status row;
      // the refresher tries again on the next event or poll. Other cases keep
      // the original full retry state.
      if (view && active === "overview") {
        loadError = "";
        refreshFailed = true;
        paintFreshness();
      } else if (view && active === "records") renderTab();
      else {
        view = null;
        showLoadState();
      }
    },
    timeoutMessage: t("petWorkbench.loadTimeout"),
  });
  // Leaving the view releases the binding; that aborts the workbench read and
  // the last-7-days read together.
  const pageRequests = {dispose: () => {
    if (deskRefresher) {
      deskRefresher.stop();
      petDeskRefreshers.delete(deskRefresher);
    }
    insightsController?.abort();
    insightsController = null;
    clearRecordsData();
    disposeRecordLedger?.();
    loader.dispose();
  }};
  binding = petWorkbenchPageKeeper.adopt(body, body.closest<HTMLElement>(".pet-workbench-page"), pageRequests, active);
  // An approval event while another tab is open cannot patch the hidden
  // history rows; remember it so entering records re-reads once.
  let approvalEventMissed = false;
  binding.refresh = () => {
    if (active === "records") refreshApprovals();
    else approvalEventMissed = true;
  };
  binding.show = (tab: string) => {
    if (!body.isConnected || petWorkbenchPageKeeper.binding !== binding) return;
    const next = mapPetWorkbenchTab(tab);
    const previousScope = activeScope();
    closePetWorkbenchDialogs();
    active = next;
    petWorkbenchTab = next;
    if (binding) binding.tab = next;
    if (next === "records" && tab !== "records") {
      petRecordsGroup = petRecordGroupFor(tab);
      writeWorkbenchHash();
    }
    renderTab();
    if (previousScope !== activeScope() || (next === "records" && approvalEventMissed)) {
      approvalEventMissed = false;
      void loadForScope().then(() => {
        if (active === "records" && tab !== "records") focusRecordHeading();
      });
    } else if (next === "records" && tab !== "records") focusRecordHeading();
  };
  // Only the tabs that render from the chunk repaint when it settles; the
  // approvals and settings tabs keep their mounted state.
  binding.repaint = () => {
    if (!body.isConnected || petWorkbenchPageKeeper.binding !== binding) return;
    if (active === "overview" || active === "records") renderTab();
  };
  const load = () => loader.load();
  const loadForScope = () => {
    const scope = activeScope();
    return loader.busy() ? load().then(() => activeScope() === scope ? load() : undefined) : load();
  };

  // Live approval events use the same loader as user actions. An event during
  // an in-flight request queues exactly one follow-up so a commit that landed
  // after the read is not missed.
  const refreshApprovals = (): void => {
    if (active === "records") clearRecordsData();
    if (loader.busy()) {
      // The in-flight request may have read the database before this event's
      // commit; attach one follow-up instead of dropping the event.
      if (approvalRefreshQueued) return;
      approvalRefreshQueued = true;
      void load().then(() => {
        approvalRefreshQueued = false;
        refreshApprovals();
      });
      return;
    }
    void load();
  };

  // A heavy delete is executed in the background after the resolve returns
  // 202, so the card is refreshed until the approval leaves "executing".
  // Polling stops as soon as the page is detached or no execution remains.
  let approvalPollTimer: ReturnType<typeof setTimeout> | null = null;
  function scheduleApprovalExecutionPoll(): void {
    if (approvalPollTimer !== null) return;
    approvalPollTimer = setTimeout(async () => {
      approvalPollTimer = null;
      if (!body.isConnected || !binding || petWorkbenchPageKeeper.binding !== binding) return;
      if (!(view?.approvals || []).some(item => item.status === "executing")) return;
      await load();
      if (body.isConnected && binding && petWorkbenchPageKeeper.binding === binding &&
          (view?.approvals || []).some(item => item.status === "executing")) {
        scheduleApprovalExecutionPoll();
      }
    }, 3000);
  }

  // Dialogs live outside #app so a background refresh cannot detach them while
  // the owner is reading an approval or adjusting filters.
  const createWorkbenchDialog = (className: string, html: string): HTMLDialogElement => {
    const trigger = document.activeElement;
    closePetWorkbenchDialogs();
    const dialog = document.createElement("dialog");
    dialog.className = className;
    dialog.innerHTML = `<div class="pet-approval-dialog-body">${html}</div>`;
    document.body.appendChild(dialog);
    petWorkbenchDialog = dialog;
    anchorViewportDialog(dialog, trigger);
    dialog.addEventListener("cancel", event => {
      event.preventDefault();
      closePetWorkbenchDialogs();
    });
    dialog.addEventListener("click", event => {
      if (event.target === dialog) closePetWorkbenchDialogs();
    });
    return dialog;
  };

  const showDialogError = (dialog: HTMLDialogElement, message: string): void => {
    const host = dialog.querySelector<HTMLElement>("[data-pet-approval-error]");
    if (!host) return;
    host.hidden = false;
    host.className = "field-help pet-approval-error";
    host.setAttribute("role", "alert");
    host.textContent = message;
    host.scrollIntoView({block: "nearest"});
  };

  const openOverviewTask = (taskID: string): void => {
    if (!taskID) return;
    closePetWorkbenchDialogs();
    switchView("tasks");
    void openTask(taskID).catch(error => {
      setMessage("error", error instanceof Error ? error.message : String(error));
      render();
    });
  };

  const openApprovalDetail = (approvalID: string, known?: PetApproval): void => {
    const approval = known ?? view?.approvals.find(item => item.id === approvalID);
    if (!approval) return;
    const dialog = createWorkbenchDialog("pet-approval-detail-dialog", renderPetApprovalDetail(approval, {
      translate: petApprovalText,
      recommendationLabel: petDeskPage.loaded()?.petDeskRecommendationLabel(),
      now: Date.now(),
    }));
    dialog.querySelector<HTMLButtonElement>("[data-pet-approval-detail-close]")?.addEventListener("click", closePetWorkbenchDialogs);
    dialog.querySelectorAll<HTMLButtonElement>("[data-pet-approval-decision]").forEach(button => {
      button.addEventListener("click", async () => {
        const decision = button.dataset.petApprovalDecision as "approve" | "reject" | "cancel";
        if (!decision) return;
        let decisionReason = "";
        if (decision === "approve") {
          // Owner-decision approvals with payload options require a choice; the
          // chosen option value is the note so the pet knows which plan won.
          const options = petApprovalOptions(approval);
          if (options.length) {
            const select = [...dialog.querySelectorAll<HTMLSelectElement>("[data-pet-approval-option]")]
              .find(item => item.dataset.petApprovalOption === approvalID);
            decisionReason = selectedPetApprovalOption(options, select?.value);
            if (!decisionReason) {
              showDialogError(dialog, tr("请先选择一个方案再批准。"));
              select?.focus();
              return;
            }
          }
        }
        if (decision === "reject") {
          decisionReason = (window.prompt(t("petApproval.rejectReasonPrompt")) || "").trim();
          if (!decisionReason) return;
        }
        const buttons = [...dialog.querySelectorAll<HTMLButtonElement>("[data-pet-approval-decision]")];
        buttons.forEach(item => { item.disabled = true; });
        try {
          const result = await api.resolvePetApproval(approvalID, decision, decisionReason);
          closePetWorkbenchDialogs();
          await refreshPetPendingApprovalCount(true);
          refreshApprovals();
          if (result.status === "executing") scheduleApprovalExecutionPoll();
        } catch (error) {
          buttons.forEach(item => { item.disabled = false; });
          showDialogError(dialog, error instanceof Error ? error.message : String(error));
        }
      });
    });
    dialog.showModal();
  };

  // The desk lists the oldest pending approvals first, but the workbench loads
  // only the newest page of approvals (10 rows until "load more"), so an
  // approval on the desk may be missing from view.approvals. Read that one
  // approval by ID. If it is gone (resolved and purged, or the server is
  // older and has no such route), the approvals tab is the honest fallback.
  let overviewApprovalOpening = "";
  const openOverviewApproval = async (approvalID: string): Promise<void> => {
    if (!approvalID || overviewApprovalOpening) return;
    let approval = view?.approvals.find(item => item.id === approvalID);
    if (!approval) {
      overviewApprovalOpening = approvalID;
      try {
        approval = (await api.petApproval(approvalID, AbortSignal.timeout(PET_WORKBENCH_TIMEOUT_MS))).approval;
      } catch {
        approval = undefined;
      } finally {
        overviewApprovalOpening = "";
      }
    }
    if (!body.isConnected || petWorkbenchPageKeeper.binding !== binding || active !== "overview") return;
    if (approval) {
      openApprovalDetail(approvalID, approval);
      return;
    }
    // Gone or unreadable: show it in the approval history instead.
    showApprovalHistory();
    void load();
  };

  const renderApprovalRows = (): void => {
    if (!view) return;
    const deskModule = petDeskPage.loaded();
    const host = body.querySelector<HTMLElement>("#pet-approval-rows-host");
    if (host && deskModule) {
      const items = (view.approvals || []).filter(item => petApprovalMatches(item, petApprovalFilter, petApprovalStatusFilter));
      const filtering = petApprovalFilter !== "all" || petApprovalStatusFilter !== "all";
      host.innerHTML = deskModule.renderPetApprovalHistory(items, {
        translate: petApprovalText,
        now: Date.now(),
        formatTime: formatDateTime,
        empty: filtering ? t("petWorkbench.emptyFiltered") : deskModule.petRecordsText(t)("petWorkbench.records.approvalsEmpty"),
      });
      host.querySelectorAll<HTMLButtonElement>("[data-pet-approval-open]").forEach(button => {
        button.addEventListener("click", () => openApprovalDetail(button.dataset.petApprovalOpen || ""));
      });
      host.querySelectorAll("[data-pet-record-approval-row]").forEach(row => row.addEventListener("click", event => {
        if (event.target instanceof Element && !event.target.closest("button")) row.querySelector("button")?.click();
      }));
    }
    const more = body.querySelector<HTMLElement>("#pet-approval-more-host");
    if (more) more.innerHTML = approvalLoadMoreFooter();
    const badge = body.querySelector<HTMLElement>("[data-pet-approval-filter-count]");
    if (badge) badge.textContent = String(petApprovalFilterCount(petApprovalFilter, petApprovalStatusFilter));
    bindLoadMore();
  };

  const openApprovalFilters = (): void => {
    const dialog = createWorkbenchDialog("pet-approval-filter-dialog", renderPetApprovalFilters(
      petApprovalFilter,
      petApprovalStatusFilter,
      petApprovalText,
    ));
    dialog.querySelector<HTMLButtonElement>("[data-pet-approval-filters-close]")?.addEventListener("click", closePetWorkbenchDialogs);
    const syncCount = (): void => {
      const count = petApprovalFilterCount(petApprovalFilter, petApprovalStatusFilter);
      const summary = dialog.querySelector<HTMLElement>(".pet-approval-filter-summary");
      if (summary) summary.textContent = petApprovalText("petWorkbench.filterActive", {count: String(count)});
      const badge = body.querySelector<HTMLElement>("[data-pet-approval-filter-count]");
      if (badge) badge.textContent = String(count);
    };
    dialog.querySelectorAll<HTMLButtonElement>("[data-pet-approval-filter]").forEach(button => {
      button.addEventListener("click", () => {
        const next = button.dataset.petApprovalFilter;
        if (next !== "all" && next !== "idea" && next !== "decision") return;
        petApprovalFilter = next;
        dialog.querySelectorAll("[data-pet-approval-filter]").forEach(other => other.classList.toggle("active", other === button));
        syncCount();
        renderApprovalRows();
      });
    });
    dialog.querySelectorAll<HTMLButtonElement>("[data-pet-approval-status-filter]").forEach(button => {
      button.addEventListener("click", () => {
        const next = button.dataset.petApprovalStatusFilter;
        if (next !== "all" && next !== "pending" && next !== "approved" && next !== "rejected" && next !== "cancelled") return;
        petApprovalStatusFilter = next;
        dialog.querySelectorAll("[data-pet-approval-status-filter]").forEach(other => other.classList.toggle("active", other === button));
        syncCount();
        renderApprovalRows();
      });
    });
    dialog.showModal();
  };

  const bindOverviewActions = (): void => {
    body.querySelectorAll<HTMLButtonElement>("[data-pet-overview-jump]").forEach(button => {
      button.addEventListener("click", () => {
        const jump = button.dataset.petOverviewJump;
        if (jump === "approvals") {
          // The legacy overview's pending card: the queue is the overview's
          // "for you" list now, but the legacy overview has none, so it opens
          // the approval history (filtered to pending).
          petApprovalStatusFilter = "pending";
          showApprovalHistory();
        } else if (jump === "channels") {
          switchView("channels");
        } else if (jump === "records") {
          showRecordGroup("promises");
        } else {
          // The legacy overview's anomaly card jumps to the watch list, which
          // is always open; bring it into view and move focus to it.
          const follows = document.getElementById("pet-overview-follows");
          follows?.scrollIntoView({block: "start", behavior: "smooth"});
          follows?.querySelector<HTMLElement>(".pet-follow-body[tabindex]")?.focus({preventScroll: true});
        }
      });
    });
    body.querySelectorAll<HTMLButtonElement>("[data-pet-approval-open]").forEach(button => {
      button.addEventListener("click", () => void openOverviewApproval(button.dataset.petApprovalOpen || ""));
    });
    body.querySelectorAll<HTMLButtonElement>("[data-pet-overview-task]").forEach(button => {
      button.addEventListener("click", () => openOverviewTask(button.dataset.petOverviewTask || ""));
    });
  };

  const focusRecordHeading = (): void => {
    petWorkbenchFocusTarget = body.querySelector<HTMLElement>(".pet-record-section h3");
    petWorkbenchFocusTarget?.focus({preventScroll: true});
  };

  const showRecordGroup = (group: PetRecordGroup): void => {
    const changedScope = activeScope() !== "records";
    closePetWorkbenchDialogs();
    active = "records";
    petWorkbenchTab = active;
    petRecordsGroup = group;
    if (binding) binding.tab = active;
    writeWorkbenchHash();
    renderTab();
    if (changedScope) void loadForScope().then(() => { if (active === "records") focusRecordHeading(); });
    else focusRecordHeading();
  };
  const showApprovalHistory = (): void => showRecordGroup("approvals");

  const bindRecordToc = (): void => {
    const buttons = Array.from(body.querySelectorAll<HTMLButtonElement>("[data-pet-record-group]"));
    buttons.forEach((button, index) => {
      button.addEventListener("click", () => {
        const group = petRecordGroupFor(button.dataset.petRecordGroup);
        showRecordGroup(group);
        body.querySelector<HTMLButtonElement>(`[data-pet-record-group="${group}"]`)?.focus();
      });
      button.addEventListener("keydown", event => {
        const delta = event.key === "ArrowDown" ? 1 : event.key === "ArrowUp" ? -1 : 0;
        if (!delta) return;
        event.preventDefault();
        buttons[(index + delta + buttons.length) % buttons.length].focus();
      });
    });
    for (const field of ["file", "date"] as const) {
      body.querySelectorAll<HTMLButtonElement>(`[data-pet-record-${field}]`).forEach(button => {
        button.addEventListener("click", () => {
          const key = button.getAttribute("data-pet-record-" + field) ?? "";
          if (field === "file") recordFile = key;
          else recordDate = key;
          renderTab();
          body.querySelector<HTMLButtonElement>(`[data-pet-record-${field}][aria-pressed="true"]`)?.focus();
        });
      });
    }
  };

  const bindPetWatchActions = () => {
    body.querySelectorAll<HTMLButtonElement>("button[data-pet-watch-task]").forEach(button => {
      button.addEventListener("click", async () => {
        const taskID = button.dataset.petWatchTask || "";
        if (!taskID || pendingWatchTasks.has(taskID)) return;
        const follow = button.hasAttribute("data-pet-watch-follow");
        const unfollow = button.hasAttribute("data-pet-watch-unfollow");
        const ignored = button.dataset.petWatchIgnore === "true";
        const state: PetWatchState = follow ? "followed" : ignored ? "ignored" : "unfollowed";
        pendingWatchTasks.add(taskID);
        button.setAttribute("aria-busy", "true");
        try {
          if (follow) await api.followPetTask(taskID);
          else if (unfollow) await api.removePetTaskWatch(taskID);
          else await api.setPetTaskWatchIgnored(taskID, ignored);
          if (!view || !body.isConnected || petWorkbenchPageKeeper.binding !== binding) return;
          recentWatchChanges.set(taskID, {state, revision: ++watchRevision});
          petDeskPage.loaded()?.applyPetWatchState(view, taskID, state);
          if (active === "overview" || (active === "records" && petRecordsGroup === "tasks")) repaintOverviewKeepingState();
          // A pre-mutation read can be in flight. Keep the local transition
          // through that repaint, then get a fresh server order and counts.
          void (loader.busy() ? load().then(load) : load());
        } catch (error) {
          if (body.isConnected && petWorkbenchPageKeeper.binding === binding) {
            body.insertAdjacentHTML("afterbegin", `<div class="field-help" role="alert" data-i18n-ignore>${escapeHTML(error instanceof Error ? error.message : String(error))}</div>`);
          }
        } finally {
          pendingWatchTasks.delete(taskID);
          button.removeAttribute("aria-busy");
        }
      });
    });
  };

  body.addEventListener("click", event => {
    if (!(event.target instanceof Element) || !event.target.closest("[data-pet-workbench-retry]")) return;
    loadError = "";
    void load();
  });
  tabs.forEach(tab => tab.addEventListener("click", () => {
    const wasRecords = active === "records";
    active = mapPetWorkbenchTab(tab.dataset.petWorkbenchTab);
    if (wasRecords || active === "records") writeWorkbenchHash();
    petWorkbenchTab = active;
    closePetWorkbenchDialogs();
    if (binding) binding.tab = active;
    renderTab();
    // Entering records re-reads its approval history when an approval event
    // arrived while another tab was open: those cannot patch hidden rows.
    if (wasRecords !== (active === "records") || (active === "records" && approvalEventMissed)) {
      approvalEventMissed = false;
      void loadForScope();
    }
  }));
  renderTab();
  await load();
}

