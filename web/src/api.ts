import type {TaskDeleteCandidate, TaskDeleteJob, TaskDeleteScope, TaskDeleteTarget} from "./task_filters.js";
import type {
  AgentAPISettings,
	BackendSettings,
  Attachment,
  AssistantToolEvent,
  AuthStatus,
  CodexAccount,
  ClaudeAccount,
  LocalLoginStatus,
  AgyAccount,
  AgyImportResult,
  AgyLocalLogin,
  AgyLocalUsage,
  AgyLogin,
  AgyUsage,
  CodexImportResult,
  CodexLogin,
  ChannelContact,
  ChannelConversationSummary,
  ChannelGroupWorkspaceOption,
  ChannelDestination,
  ChannelGroupMember,
  ChannelEndpoint,
  ChannelDelivery, DeadLetterPage, DeadLetterRef,
  ChannelDeliveryAttempt,
  ChannelHandoff,
  ChannelInstance,
  ChannelOnboardingOptions,
  ChannelOnboardingSession,
  ChannelPlugin,
  ChannelPurgePreview,
  ChannelTaskRoute,
  TaskChannelTopic,
  TaskChannelRouteView,
  DataCleanupResult,
  DataInventory,
  DataBackupPreview,
  DatabaseStats,
  OfflineCompactionInfo,
  DatabasePurgeProgress,
  ConversationRetentionSettings,
  ConversationPurgePlan,
  ConversationPurgeResult,
  DetectedModel,
  EnvGroup,
  FallbackModel,
  GeneralSettings,
  Knowledge,
  KnowledgeLibrary,
  KnowledgeProposal,
  KnowledgeReviewSettings,
  KnowledgeVaultDoc,
  KnowledgeVaultFileList,
  KnowledgeVaultFileResponse,
  KnowledgeVaultOpenInfo,
  KnowledgeVaultDiffResponse,
  KnowledgeVaultInbox,
  KnowledgeVaultHealth,
  KnowledgeVaultInitResponse,
  KnowledgeVaultLibraries,
  KnowledgeVaultRecent,
  KnowledgeVaultRebuildResponse,
  KnowledgeVaultSearch,
  KnowledgeVaultSettingsResponse,
  KnowledgeVaultSkill,
  KnowledgeVaultSkills,
  KnowledgeVaultTree,
  Model,
  ModelHealth,
  OnboardingView,
  OwnerAssistant,
  OwnerAssistantView,
  AssistantHint,
  AssistantMessage,
  AssistantModelOption,
  PetState,
  PetStatePatch,
  PetBrainResult,
  PetLayout,
  PetEvent,
  PetNavigationAction,
  PetPrompts,
  PetResetResult,
  Project,
  ProductLine,
  Provider,
  ProxySettings,
  ManagedProxyView,
  SecuritySettings,
  SyncSettings,
  SyncPreview,
	SyncRunProgress,
  SyncState,
  SyncConflict,
  PromptTemplate,
  PromptAnchorPreview,
  PromptEntry,
  PromptMigrationPreview,
  PromptScenarioPreview,
  SystemInfo,
  Task,
  TaskContextDetail,
  TaskDetail,
  TaskAgent,
  TaskFacetCounts,
  ConversationCategory,
  ConversationPage,
  HardwareGroup,
  HardwareIOPage,
  HardwareIOPurgePlan,
  HardwareIOPurgeResult,
  HardwareIORetentionSettings,
  HardwareResource,
  ADBUSBDevice,
  HardwareTerminalStatus,
  BrowserBookmark,
  BrowserFrame,
  BrowserPageAction,
  BrowserProfile,
  BrowserSession,
  BrowserTab,
  BrowserTaskAutoOpen,
  BrowserTaskGrant,
  BrowserHostView,
  TaskBrowserState,
  SerialPort,
	SSHHostKeyInfo,
  Workspace,
  Skill,
  MailAccount,
  MailAttachment,
  MailBinding,
  MailDelivery,
  MailDeliveryAttempt,
  MailMessage,
  MailTemplate,
  MailTemplateVersion,
  TaskMailOptions,
} from "./types.js";

export interface APIRequestSample {
  method: string;
  path: string;
  status: number;
  durationMs: number;
  ok: boolean;
}

export type APIRequestObserver = (sample: APIRequestSample) => void;

/**
 * Wraps each write: called as it goes out with the method and path (never
 * the body or headers) and the send itself; what it returns is what the
 * caller gets. The setup guide uses it to follow the saves of the forms its
 * walk opened, and to keep a form's late answer from reaching another use of
 * that form.
 */
export type APIWriteHook = <T>(method: string, path: string, send: () => Promise<T>) => Promise<T>;

let writeHook: APIWriteHook | null = null;

export function setAPIWriteHook(hook: APIWriteHook | null): void {
  writeHook = hook;
}

let requestObserver: APIRequestObserver | null = null;

// Request timing is strictly opt-in. `?perf=1` installs an observer from main;
// every other visit leaves this null so `request` allocates no sample and keeps
// its original fetch behavior.
export function setAPIRequestObserver(observer: APIRequestObserver | null): void {
  requestObserver = observer;
}

// Only the pathname is recorded. Query strings carry setup tokens, file names,
// and search terms; bodies and headers carry credentials and content. None of
// those belong in performance metrics, and dropping the query also folds
// requests for the same endpoint into one Top-5 entry.
function requestPath(path: string): string {
  const query = path.indexOf("?");
  return query < 0 ? path : path.slice(0, query);
}

export type DesktopActionInit = RequestInit & {checkDesktopInput?: () => void};

class APIClient {
  private csrf = "";
  // One page load used to issue the same Task detail and conversation request
  // several times: the initial open, an SSE fallback tick and an event refresh
  // overlap. Callers that ask for the exact same read while it is still in
  // flight share that promise; a later call after it settles fetches again, so
  // this never serves data older than one request.
  private inFlightReads = new Map<string, Promise<unknown>>();
  // A read started before a write may be about to return pre-write data.
  // Bumping the generation when a write starts keeps that read out of the
  // coalescing map for reads requested afterwards. It has to move again when
  // the write settles: a read requested while the write was still in flight
  // already took the bumped generation, and a refresh triggered by the write's
  // completion would otherwise join it and receive a snapshot the server may
  // have produced before the write committed.
  private readGeneration = 0;
  private taskVisit = new AbortController();

  setCSRF(value?: string): void {
    this.csrf = value || "";
  }

  csrfToken(): string {
    return this.csrf;
  }

  // Reopening the same Task or switching away and back to an Agent must
  // not join a snapshot that belongs to the previous view.
  resetTaskReads(): void {
    this.readGeneration++;
    this.taskVisit.abort();
    this.taskVisit = new AbortController();
  }

  private readOnce<T>(path: string, timeoutMs = 15_000, visit?: AbortSignal): Promise<T> {
    const key = `${this.readGeneration}\n${path}`;
    const existing = this.inFlightReads.get(key) as Promise<T> | undefined;
    if (existing) return existing;
    // Task snapshots require a complete body. A timeout after the headers
    // must reject the shared read before either half of the snapshot is used.
    const deadline = AbortSignal.timeout(timeoutMs);
    const signal = visit ? AbortSignal.any([visit, deadline]) : deadline;
    const forget = () => {
      if (this.inFlightReads.get(key) === tracked) this.inFlightReads.delete(key);
    };
    const tracked = this.send<T>(path, {signal}, "GET", true).finally(() => {
      visit?.removeEventListener("abort", forget);
      forget();
    });
    // A new visit can start before the canceled fetch settles.
    visit?.addEventListener("abort", forget, {once:true});
    this.inFlightReads.set(key, tracked);
    return tracked;
  }

  request<T>(path: string, options: RequestInit = {}): Promise<T> {
    const method = (options.method || "GET").toUpperCase();
    const send = () => this.send<T>(path, options, method);
    return writeHook && method !== "GET" && method !== "HEAD" ? writeHook(method, requestPath(path), send) : send();
  }

  private async send<T>(path: string, options: RequestInit, method: string, requireJSON = false): Promise<T> {
    const isWrite = method !== "GET" && method !== "HEAD";
    if (isWrite) this.readGeneration++;
    const observer = requestObserver;
    const startedAt = observer ? performance.now() : 0;
    const headers = new Headers(options.headers || {});
    if (options.body && !(options.body instanceof FormData) && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    if (this.csrf && options.method && !["GET", "HEAD"].includes(options.method)) {
      headers.set("X-CSRF-Token", this.csrf);
    }
    let status = 0;
    let ok = false;
    try {
      // A desktop input may expire during the write hook or header setup.
      // Keep its final check local and out of the fetch options.
      if (method === "POST" && path.endsWith("/desktop/actions")) {
        const {checkDesktopInput, ...init} = options as DesktopActionInit;
        options = init;
        checkDesktopInput?.();
      }
      const response = await fetch(path, {...options, headers, credentials: "same-origin", cache: "no-store"});
      status = response.status;
      ok = response.ok;
      const body = await response.json().catch(error => {
        if (requireJSON && response.ok) {
          ok = false;
          throw error;
        }
        return {};
      }) as Record<string, unknown>;
      if (!response.ok) {
        // Mail routes use {"ok":false,"error":{"code","message"}}; other routes
        // use a string error code. Normalize both so callers can branch on code.
        const nested = body.error && typeof body.error === "object" ? body.error as Record<string, unknown> : null;
        const error = new Error(String(body.message || nested?.message || body.error || `HTTP ${response.status}`)) as Error & {code?: string; status?: number; body?: Record<string, unknown>};
        error.code = String(nested?.code || (typeof body.error === "string" ? body.error : ""));
        error.status = response.status;
        error.body = body;
        throw error;
      }
      return body as T;
    } finally {
      // A read requested while this write was in flight may have been answered
      // from the pre-commit state. Move to a new generation when the write
      // settles so a refresh issued now cannot reuse that read's promise.
      if (isWrite) this.readGeneration++;
      // A failed fetch has no response; recording status 0 / ok false keeps the
      // failure visible without inventing an HTTP status.
      if (observer) {
        observer({
          method,
          path: requestPath(path),
          status,
          durationMs: performance.now() - startedAt,
          ok,
        });
      }
    }
  }

  authStatus(): Promise<AuthStatus> {
    return this.request<AuthStatus>("/api/v1/auth/status");
  }

  register(payload: Record<string, string>): Promise<AuthStatus> {
    return this.request<AuthStatus>("/api/v1/auth/register", {method: "POST", body: JSON.stringify(payload)});
  }

  login(payload: Record<string, string>): Promise<AuthStatus> {
    return this.request<AuthStatus>("/api/v1/auth/login", {method: "POST", body: JSON.stringify(payload)});
  }

  recoverPassword(payload: {setup_token: string; username: string; new_password: string}): Promise<AuthStatus> {
    return this.request<AuthStatus>("/api/v1/auth/recover", {method: "POST", body: JSON.stringify(payload)});
  }

  changePassword(payload: {current_password: string; new_password: string}): Promise<{ok: boolean}> {
    return this.request("/api/v1/auth/password", {method: "POST", body: JSON.stringify(payload)});
  }

  logout(): Promise<{ok: boolean}> {
    return this.request("/api/v1/auth/logout", {method: "POST", body: "{}"});
  }

  system(): Promise<{system: SystemInfo}> {
    return this.request("/api/v1/system");
  }

  dataInventory(): Promise<{ok: boolean; inventory: DataInventory}> {
    return this.request("/api/v1/system/data");
  }

  cleanupData(payload: {category: string; confirm: boolean}): Promise<{ok: boolean; result: DataCleanupResult}> {
    return this.request("/api/v1/system/data/cleanup", {method: "POST", body: JSON.stringify(payload)});
  }

  // The preview walks every backup directory. A stalled filesystem must fail
  // into the retryable dialog instead of leaving the Web on "reading" forever.
  previewBackupCleanup(timeoutMs = 20_000): Promise<{ok: boolean; preview: DataBackupPreview}> {
    return this.request("/api/v1/system/data/backups", {signal: AbortSignal.timeout(timeoutMs)});
  }

  updateConversationRetention(payload: {retention_days: number; purge_tool: boolean; purge_update: boolean}): Promise<{ok: boolean; retention: ConversationRetentionSettings}> {
    return this.request("/api/v1/system/data/conversation/retention", {method: "PUT", body: JSON.stringify(payload)});
  }

  previewConversationPurge(payload: {retention_days: number; purge_tool: boolean; purge_update: boolean}): Promise<{ok: boolean; plan: ConversationPurgePlan}> {
    return this.request("/api/v1/system/data/conversation/preview", {method: "POST", body: JSON.stringify(payload)});
  }

  purgeConversation(payload: {retention_days: number; purge_tool: boolean; purge_update: boolean; confirm: boolean}): Promise<{ok: boolean; result: ConversationPurgeResult; database?: DatabaseStats}> {
    return this.request("/api/v1/system/data/conversation/purge", {method: "POST", body: JSON.stringify(payload)});
  }

  conversationPurgeProgress(): Promise<{ok: boolean; progress: DatabasePurgeProgress}> {
    return this.request("/api/v1/system/data/conversation/purge/progress");
  }

  offlineCompactionInfo(timeoutMs = 10_000): Promise<{ok: boolean; info: OfflineCompactionInfo}> {
    return this.request("/api/v1/system/data/database/offline-compaction", {signal: AbortSignal.timeout(timeoutMs)});
  }

  databaseStats(refresh = false): Promise<{ok: boolean; database: DatabaseStats}> {
    return this.request(`/api/v1/system/data/database${refresh ? "?refresh=1" : ""}`);
  }

  updateHardwareIORetention(payload: {retention_days: number; max_delete_rows: number}): Promise<{ok: boolean; retention: HardwareIORetentionSettings}> {
    return this.request("/api/v1/system/data/hardware-io/retention", {method: "PUT", body: JSON.stringify(payload)});
  }

  previewHardwareIOPurge(payload: {retention_days: number; max_delete_rows: number}): Promise<{ok: boolean; plan: HardwareIOPurgePlan}> {
    return this.request("/api/v1/system/data/hardware-io/preview", {method: "POST", body: JSON.stringify(payload)});
  }

  purgeHardwareIO(payload: {retention_days: number; max_delete_rows: number; confirm: boolean}): Promise<{ok: boolean; result: HardwareIOPurgeResult; database?: DatabaseStats}> {
    return this.request("/api/v1/system/data/hardware-io/purge", {method: "POST", body: JSON.stringify(payload)});
  }

  hardwareIOPurgeProgress(): Promise<{ok: boolean; progress: DatabasePurgeProgress}> {
    return this.request("/api/v1/system/data/hardware-io/purge/progress");
  }

  proxySettings(): Promise<{proxy: ProxySettings; managed?: ManagedProxyView}> {
    return this.request("/api/v1/settings/proxy");
  }

  updateProxySettings(payload: ProxySettings): Promise<{proxy: ProxySettings}> {
    return this.request("/api/v1/settings/proxy", {method: "PUT", body: JSON.stringify(payload)});
  }

  testProxySettings(payload: ProxySettings): Promise<{ok: boolean; status_code: number; elapsed_ms: number}> {
    return this.request("/api/v1/settings/proxy/test", {method: "POST", body: JSON.stringify(payload)});
  }

  importProxySubscription(payload: {profile_id?: string; name?: string; subscription_url?: string; subscription_yaml?: string; selected_node_id?: string; refresh_interval_minutes?: number}): Promise<{proxy: ProxySettings; managed: ManagedProxyView}> {
    return this.request("/api/v1/settings/proxy/subscription", {method: "POST", body: JSON.stringify(payload)});
  }

  refreshProxySubscription(): Promise<{proxy: ProxySettings; managed: ManagedProxyView}> {
    return this.request("/api/v1/settings/proxy/subscription/refresh", {method: "POST", body: "{}"});
  }

  refreshProxyProfile(id: string): Promise<{proxy: ProxySettings; managed: ManagedProxyView}> {
    return this.request(`/api/v1/settings/proxy/profiles/${encodeURIComponent(id)}/refresh`, {method: "POST", body: "{}"});
  }

  updateProxyProfile(id: string, payload: {name?: string; selected_node_id?: string; refresh_interval_minutes?: number}): Promise<{proxy: ProxySettings; managed: ManagedProxyView}> {
    return this.request(`/api/v1/settings/proxy/profiles/${encodeURIComponent(id)}`, {method: "PATCH", body: JSON.stringify(payload)});
  }

  activateProxyProfile(id: string): Promise<{proxy: ProxySettings; managed: ManagedProxyView}> {
    return this.request(`/api/v1/settings/proxy/profiles/${encodeURIComponent(id)}/activate`, {method: "POST", body: "{}"});
  }

  deleteProxyProfile(id: string): Promise<{proxy: ProxySettings; managed: ManagedProxyView}> {
    return this.request(`/api/v1/settings/proxy/profiles/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  testProxyNode(profileID: string, nodeID: string): Promise<{ok: boolean; status_code: number; elapsed_ms: number}> {
    return this.request(`/api/v1/settings/proxy/profiles/${encodeURIComponent(profileID)}/nodes/${encodeURIComponent(nodeID)}/test`, {method: "POST", body: "{}"});
  }

  securitySettings(): Promise<{security: SecuritySettings}> {
    return this.request("/api/v1/settings/security");
  }

  updateSecuritySettings(payload: {validate_origin: boolean; access_scope: string}): Promise<{security: SecuritySettings}> {
    return this.request("/api/v1/settings/security", {method: "PUT", body: JSON.stringify(payload)});
  }

  updateWorkspaceTerminalSettings(payload: {workspace_terminal_lan?: boolean; workspace_terminal_external_origin?: string}): Promise<{security: SecuritySettings}> {
    return this.request("/api/v1/settings/security/workspace-terminal", {
      method: "PUT", body: JSON.stringify(payload),
    });
  }

  networkSettings(): Promise<{network: NetworkSettings}> {
    return this.request("/api/v1/settings/network");
  }

  updateNetworkSettings(listenAddress: string): Promise<{network: NetworkSettings}> {
    return this.request("/api/v1/settings/network", {method: "PUT", body: JSON.stringify({listen_address: listenAddress})});
  }

  agentAPISettings(): Promise<{agent_api: AgentAPISettings}> {
    return this.request("/api/v1/settings/agent-api");
  }

  updateAgentAPISettings(payload: {url: string}): Promise<{agent_api: AgentAPISettings}> {
    return this.request("/api/v1/settings/agent-api", {method: "PUT", body: JSON.stringify(payload)});
  }

  backendSettings(): Promise<{backend: BackendSettings}> {
		return this.request("/api/v1/settings/backend");
	}

  generalSettings(): Promise<{ok: boolean; general: GeneralSettings}> {
    return this.request("/api/v1/settings/general");
  }

  // A partial update: keys left out keep their saved value.
  updateGeneralSettings(patch: Partial<GeneralSettings>): Promise<{ok: boolean; general: GeneralSettings}> {
    return this.request("/api/v1/settings/general", {method: "PUT", body: JSON.stringify(patch)});
  }

	updateBackendSettings(payload: {idle_timeout_seconds: number; turn_timeout_seconds: number}): Promise<{backend: BackendSettings}> {
		return this.request("/api/v1/settings/backend", {method: "PUT", body: JSON.stringify(payload)});
	}

  syncSettings(): Promise<{sync: SyncSettings}> {
    return this.request("/api/v1/settings/sync");
  }

  updateSyncSettings(payload: Record<string, unknown>): Promise<{sync: SyncSettings}> {
    return this.request("/api/v1/settings/sync", {method: "PUT", body: JSON.stringify(payload)});
  }

  syncStatus(): Promise<{state: SyncState; pending: number; run: SyncRunProgress; next_run_at?: string}> {
    return this.request("/api/v1/settings/sync/status");
  }

  channelProviders(): Promise<{providers: ChannelPlugin[]}> {
    return this.request("/api/v1/channel-providers");
  }

  updateChannelPlugin(id: string, enabled: boolean, revision: number): Promise<{plugin: ChannelPlugin}> {
    return this.request(`/api/v1/channel-plugins/${encodeURIComponent(id)}`, {
      method: "PATCH",
      headers: {"If-Match": `"${revision}"`},
      body: JSON.stringify({enabled}),
    });
  }

  channelInstances(): Promise<{instances: ChannelInstance[]}> {
    return this.request("/api/v1/channel-instances");
  }

  channelInstance(id: string): Promise<{instance: ChannelInstance; endpoints: ChannelEndpoint[]}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}`);
  }

  createChannelInstance(pluginID: string, name: string): Promise<{instance: ChannelInstance}> {
    const idempotencyKey = globalThis.crypto?.randomUUID?.() || `${Date.now()}-${Math.random()}`;
    return this.request("/api/v1/channel-instances", {
      method: "POST",
      headers: {"Idempotency-Key": idempotencyKey},
      body: JSON.stringify({plugin_id: pluginID, name}),
    });
  }

  updateChannelInstance(id: string, payload: {name?: string; config?: Record<string, unknown>; runtime_workspace_id?: string}, revision: number): Promise<{instance: ChannelInstance}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}`, {
      method: "PATCH",
      headers: {"If-Match": `"${revision}"`},
      body: JSON.stringify(payload),
    });
  }

  setChannelInstanceEnabled(id: string, enabled: boolean, revision: number): Promise<{instance: ChannelInstance}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}`, {method: "PATCH", headers: {"If-Match": `"${revision}"`}, body: JSON.stringify({enabled})});
  }

  resetChannelBinding(id: string, revision: number): Promise<{instance: ChannelInstance}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/reset-binding`, {
      method: "POST", headers: {"If-Match": `"${revision}"`}, body: "{}",
    });
  }

  archiveChannelInstance(id: string, revision: number): Promise<{instance: ChannelInstance}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/archive`, {
      method: "POST", headers: {"If-Match": `"${revision}"`}, body: "{}",
    });
  }

  channelInstancePurgePreview(id: string): Promise<{preview: ChannelPurgePreview}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/purge-preview`);
  }

  purgeChannelInstance(id: string, confirmationName: string, revision: number): Promise<{ok: boolean}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/purge`, {
      method: "POST", headers: {"If-Match": `"${revision}"`}, body: JSON.stringify({confirmation_name: confirmationName}),
    });
  }

  updateChannelCredentials(id: string, appID: string, appSecret: string, revision: number): Promise<{instance: ChannelInstance}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/credentials`, {
      method: "PUT",
      headers: {"If-Match": `"${revision}"`},
      body: JSON.stringify({app_id: appID, app_secret: appSecret}),
    });
  }

  channelOnboardingOptions(id: string): Promise<{options: ChannelOnboardingOptions}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/onboarding-options`);
  }

  resetChannelRuntimeMenus(id: string, revision: number): Promise<{command: {id: string; kind: string; state: string}}> {
    const idempotencyKey = globalThis.crypto?.randomUUID?.() || `${Date.now()}-${Math.random()}`;
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/runtime-menus/reset`, {
      method: "POST", headers: {"If-Match": `"${revision}"`, "Idempotency-Key": idempotencyKey}, body: "{}",
    });
  }

  startChannelOnboarding(id: string, payload: {permission_ids: string[]}): Promise<{onboarding: ChannelOnboardingSession}> {
    const idempotencyKey = globalThis.crypto?.randomUUID?.() || `${Date.now()}-${Math.random()}`;
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/onboarding-sessions`, {
      method: "POST", headers: {"Idempotency-Key": idempotencyKey}, body: JSON.stringify(payload),
    });
  }

  channelOnboarding(id: string): Promise<{onboarding: ChannelOnboardingSession}> {
    return this.request(`/api/v1/channel-onboarding-sessions/${encodeURIComponent(id)}`);
  }

  cancelChannelOnboarding(id: string): Promise<{onboarding: ChannelOnboardingSession}> {
    return this.request(`/api/v1/channel-onboarding-sessions/${encodeURIComponent(id)}/cancel`, {method: "POST", body: "{}"});
  }

  channelConversations(id: string): Promise<{conversations: ChannelConversationSummary[]; workspace_options?: ChannelGroupWorkspaceOption[]}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/conversations`);
  }

  channelHandoffs(id: string): Promise<{handoffs: ChannelHandoff[]}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/handoffs`);
  }

  channelDeadLetters(id: string, cursor = "", conversation = ""): Promise<DeadLetterPage> {
    const query = new URLSearchParams({cursor, conversation_id: conversation, limit: conversation ? "100" : "25"});
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/dead-letters?${query}`);
  }

  skipChannelDeadLetters(id: string, conversation: string, items: DeadLetterRef[]): Promise<{
    batch_id: string; skipped: number; already_processed: number; rejected: number; remaining: number;
  }> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/dead-letters/skip`, {
      method: "POST", body: JSON.stringify({conversation_id: conversation, items, confirm_skip_without_resend: true}),
    });
  }

  channelDeliveries(id: string): Promise<{deliveries: ChannelDelivery[]}> {
    return this.request(`/api/v1/channel-instances/${encodeURIComponent(id)}/deliveries`);
  }

  channelDeliveryAttempts(id: string): Promise<{attempts: ChannelDeliveryAttempt[]}> {
    return this.request(`/api/v1/channel-deliveries/${encodeURIComponent(id)}/attempts`);
  }

  replayChannelDelivery(id: string): Promise<{delivery: ChannelDelivery}> {
    return this.request(`/api/v1/channel-deliveries/${encodeURIComponent(id)}/replay`, {method: "POST", body: "{}"});
  }

  skipChannelDelivery(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/channel-deliveries/${encodeURIComponent(id)}/skip`, {method: "POST", body: "{}"});
  }

  syncPreview(): Promise<{preview: SyncPreview}> {
    return this.request("/api/v1/settings/sync/preview");
  }

  runSync(): Promise<{ok: boolean; run?: SyncRunProgress}> {
    return this.request("/api/v1/settings/sync/run", {method: "POST", body: "{}"});
  }

  syncConflicts(): Promise<{conflicts: SyncConflict[]}> {
    return this.request("/api/v1/settings/sync/conflicts");
  }

  resolveSyncConflict(id: string, action: "local" | "remote" | "ignore"): Promise<{ok: boolean}> {
    return this.request(`/api/v1/settings/sync/conflicts/${encodeURIComponent(id)}/resolve`, {method: "POST", body: JSON.stringify({action})});
  }

  projects(options: {limit?: number; cursor?: string; summary?: boolean} = {}): Promise<{projects: Project[]; active_task_count?: number; has_more?: boolean; next_cursor?: string}> {
    const query = new URLSearchParams();
    if (options.limit) query.set("limit", String(options.limit));
    if (options.cursor) query.set("cursor", options.cursor);
    if (options.summary) query.set("summary", "true");
    return this.request(`/api/v1/projects${query.size ? `?${query}` : ""}`);
  }

  createProject(payload: Record<string, string>): Promise<{project: Project}> {
    return this.request("/api/v1/projects", {method: "POST", body: JSON.stringify(payload)});
  }

  deleteProject(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/projects/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  updateProject(id: string, payload: Record<string, string>): Promise<{project: Project}> {
    return this.request(`/api/v1/projects/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  workspaces(projectID = ""): Promise<{workspaces: Workspace[]}> {
    const query = projectID ? `?project_id=${encodeURIComponent(projectID)}` : "";
    return this.request(`/api/v1/workspaces${query}`);
  }

  // notice: a replayed guide create that sent an SSH password says the
  // password was not saved (ssh_password_saved false).
  createWorkspace(payload: Record<string, unknown>): Promise<{workspace: Workspace; notice?: string; ssh_password_saved?: boolean}> {
    return this.request("/api/v1/workspaces", {method: "POST", body: JSON.stringify(payload)});
  }

  detectWorkspace(id: string): Promise<{workspace: Workspace}> {
    return this.request(`/api/v1/workspaces/${id}/detect`, {method: "POST", body: "{}"});
  }

  workspaceHostKey(id: string): Promise<{host_key: SSHHostKeyInfo}> {
    return this.request(`/api/v1/workspaces/${encodeURIComponent(id)}/host-key`);
  }

  trustWorkspaceHostKey(id: string, fingerprint: string): Promise<{host_key: SSHHostKeyInfo}> {
    return this.request(`/api/v1/workspaces/${encodeURIComponent(id)}/host-key/trust`, {
      method: "POST", body: JSON.stringify({fingerprint}),
    });
  }

  deleteWorkspace(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/workspaces/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  retireRemoteWorkspaceMirror(id: string): Promise<{ok: boolean; owner_device_id: string; synchronized: boolean}> {
    return this.request(`/api/v1/workspaces/${encodeURIComponent(id)}/remote-mirror`, {method: "DELETE"});
  }

  updateWorkspace(id: string, payload: Record<string, unknown>): Promise<{workspace: Workspace}> {
    return this.request(`/api/v1/workspaces/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  takeoverWorkspace(id: string, payload: Record<string, unknown>): Promise<{workspace: Workspace}> {
    return this.request(`/api/v1/workspaces/${encodeURIComponent(id)}/takeover`, {method: "POST", body: JSON.stringify(payload)});
  }

  models(): Promise<{models: Model[]}> {
    return this.request("/api/v1/models");
  }

  createModel(payload: Record<string, unknown>): Promise<{model: Model}> {
    return this.request("/api/v1/models", {method: "POST", body: JSON.stringify(payload)});
  }

  envGroups(): Promise<{env_groups: EnvGroup[]}> {
    return this.request("/api/v1/env-groups");
  }

  createEnvGroup(payload: Record<string, unknown>): Promise<{env_group: EnvGroup}> {
    return this.request("/api/v1/env-groups", {method: "POST", body: JSON.stringify(payload)});
  }

  detectModels(payload: Record<string, unknown>, options: {signal?: AbortSignal} = {}): Promise<{models: DetectedModel[]; auth_style: string; anthropic_base_url?: string}> {
    return this.request("/api/v1/providers/detect-models", {method: "POST", body: JSON.stringify(payload), signal: options.signal});
  }

  probeModel(providerID: string, modelID: string, authStyle: string, signal?: AbortSignal): Promise<{model: DetectedModel; anthropic_base_url?: string; protocol_errors?: Record<string, string>}> {
    return this.request(`/api/v1/providers/${encodeURIComponent(providerID)}/model-probes`, {
      method: "POST", body: JSON.stringify({model_id: modelID, auth_style: authStyle}), signal,
    });
  }

  addModels(payload: Record<string, unknown>): Promise<{models: Model[]; provider_id: string; skipped?: number}> {
    return this.request("/api/v1/providers/add-models", {method: "POST", body: JSON.stringify(payload)});
  }

  providers(): Promise<{providers: Provider[]}> {
    return this.request("/api/v1/providers");
  }

  createProvider(payload: Record<string, string>): Promise<{provider: Provider}> {
    return this.request("/api/v1/providers", {method: "POST", body: JSON.stringify(payload)});
  }

  deleteProvider(id: string): Promise<{ok: boolean; warning?: string}> {
    return this.request(`/api/v1/providers/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  updateProvider(id: string, payload: Record<string, unknown>): Promise<{provider: Provider}> {
    return this.request(`/api/v1/providers/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  deleteModel(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/models/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  requestBatchDeleteModels(modelIDs: string[]): Promise<{ok: boolean; approval: {id: string; kind: string; title: string; status: string}}> {
    return this.request("/api/v1/models/batch-delete", {method: "POST", body: JSON.stringify({model_ids: modelIDs})});
  }

  updateModel(id: string, payload: Record<string, unknown>): Promise<{model: Model}> {
    return this.request(`/api/v1/models/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  checkModelHealth(id: string): Promise<{health: ModelHealth}> {
    return this.request(`/api/v1/models/${encodeURIComponent(id)}/health-check`, {method: "POST"});
  }

  onboarding(): Promise<OnboardingView> {
    return this.request("/api/v1/onboarding");
  }

  dismissOnboarding(): Promise<{ok: boolean}> {
    return this.request("/api/v1/onboarding/dismiss", {method: "PUT"});
  }

  createOnboardingWorkspace(name: string, rootPath?: string): Promise<{workspace: Workspace}> {
    return this.request("/api/v1/onboarding/workspace", {
      method: "POST", body: JSON.stringify({name, root_path: rootPath}),
    });
  }

  createOnboardingTask(payload: {workspace_id: string; model_id: string; title: string; request: string}): Promise<{task: Task}> {
    return this.request("/api/v1/onboarding/task", {method: "POST", body: JSON.stringify(payload)});
  }

  async claudeAccounts(checkHost = false): Promise<{
    accounts: ClaudeAccount[];
    host?: string;
    host_os?: string;
    host_user?: string;
    local_account_id?: string;
    local_login?: LocalLoginStatus;
    switch_token?: string;
    switch_token_expires_at?: string;
  }> {
    const result = await this.request<{
      accounts: ClaudeAccount[];
      host?: string;
      host_os?: string;
      host_user?: string;
      local_account_id?: string;
      local_login?: LocalLoginStatus;
      switch_token?: string;
      switch_token_expires_at?: string;
    }>("/api/v1/claude-accounts", {headers: checkHost ? {"X-AHA-Check-Local": "1"} : {}});
    return {
      ...result,
      accounts: (result.accounts || []).map(account => ({
        ...account,
        host: result.host,
        host_os: result.host_os,
        host_user: result.host_user,
        local_login: account.id === result.local_account_id,
      })),
    };
  }

  async agyAccounts(): Promise<{accounts: AgyAccount[]; local_login: AgyLocalLogin | null; local_usage: AgyLocalUsage | null}> {
    const result = await this.request<{accounts: AgyAccount[]; host?: string; switch_supported?: boolean; local_login: AgyLocalLogin | null; local_usage: AgyLocalUsage | null}>("/api/v1/agy-accounts");
    return {...result, accounts: (result.accounts || []).map(account => ({...account, host: result.host, switch_supported: result.switch_supported}))};
  }

  checkLocalAgyUsage(email: string): Promise<{usage: AgyUsage}> {
    return this.request("/api/v1/agy-accounts/local-usage", {method: "POST", body: JSON.stringify({email})});
  }

  checkManagedAgyUsage(id: string, email: string): Promise<{account_id: string; usage: AgyUsage}> {
    return this.request(`/api/v1/agy-accounts/${encodeURIComponent(id)}/usage`, {method: "POST", body: JSON.stringify({email})});
  }

  switchLocalAgyAccount(id: string, source: string, target: string): Promise<{ok: boolean; local_login: AgyLocalLogin; switched_at: string | null}> {
    return this.request(`/api/v1/agy-accounts/${encodeURIComponent(id)}/switch-local`, {method: "POST", body: JSON.stringify({source, target})});
  }

  importAgyAccount(json: string): Promise<AgyImportResult> {
    return this.request("/api/v1/agy-accounts/import-json", {method: "POST", body: json});
  }

  deleteAgyAccount(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/agy-accounts/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  importLocalAgyAccount(): Promise<{account: AgyAccount}> {
    return this.request("/api/v1/agy-accounts/import-local", {method: "POST", body: "{}"});
  }

  startAgyLogin(): Promise<{login: AgyLogin}> {
    return this.request("/api/v1/agy-accounts/login", {method: "POST", body: "{}"});
  }

  agyLoginStatus(id: string): Promise<{login: AgyLogin}> {
    return this.request(`/api/v1/agy-accounts/login/${encodeURIComponent(id)}`);
  }

  submitAgyCallback(id: string, callbackURL: string, label: string): Promise<{login: AgyLogin; account: AgyAccount}> {
    return this.request(`/api/v1/agy-accounts/login/${encodeURIComponent(id)}/callback`, {
      method: "POST", body: JSON.stringify({callback_url: callbackURL, label}),
    });
  }

  cancelAgyLogin(id: string): Promise<{ok: boolean; login: AgyLogin}> {
    return this.request(`/api/v1/agy-accounts/login/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  async codexAccounts(): Promise<{
    accounts: CodexAccount[];
    host?: string;
    host_os?: string;
    host_user?: string;
    local_account_id?: string;
    local_login?: LocalLoginStatus;
    switch_token?: string;
    switch_token_expires_at?: string;
  }> {
    const result = await this.request<{
      accounts: CodexAccount[];
      host?: string;
      host_os?: string;
      host_user?: string;
      local_account_id?: string;
      local_login?: LocalLoginStatus;
      switch_token?: string;
      switch_token_expires_at?: string;
    }>("/api/v1/codex-accounts");
    return {
      ...result,
      accounts: (result.accounts || []).map(account => ({
        ...account,
        host: result.host,
        host_os: result.host_os,
        host_user: result.host_user,
        local_login: account.id === result.local_account_id,
      })),
    };
  }

  importLocalCodexAccount(): Promise<{account: CodexAccount}> {
    return this.request("/api/v1/codex-accounts/import-local", {method: "POST", body: "{}"});
  }

  importCodexAccountsJSON(json: string, label: string): Promise<CodexImportResult> {
    return this.request("/api/v1/codex-accounts/import-json", {method: "POST", body: JSON.stringify({json, label})});
  }

  startCodexLogin(proxyEnabled: boolean): Promise<{login: CodexLogin}> {
    return this.request("/api/v1/codex-accounts/login", {
      method: "POST", body: JSON.stringify({proxy_enabled: proxyEnabled}),
    });
  }

  submitCodexCallback(id: string, callbackURL: string, label: string): Promise<{login: CodexLogin; account: CodexAccount}> {
    return this.request(`/api/v1/codex-accounts/login/${encodeURIComponent(id)}/callback`, {
      method: "POST", body: JSON.stringify({callback_url: callbackURL, label}),
    });
  }

  deleteCodexAccount(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/codex-accounts/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  switchLocalAccount(
    provider: "Codex" | "Claude",
    id: string,
    payload: {
      host: string;
      host_os: string;
      host_user: string;
      email: string;
      scope: string;
      local_state: string;
      switch_token: string;
      confirmed: true;
    },
    signal?: AbortSignal,
  ): Promise<{ok: boolean; account_id: string; switched: boolean; switched_at: string | null; local_account_id?: string; local_state?: string; store?: string}> {
    const body = JSON.stringify(payload);
    return provider === "Codex"
      ? this.request(`/api/v1/codex-accounts/${encodeURIComponent(id)}/switch-local`, {method: "POST", body, signal})
      : this.request(`/api/v1/claude-accounts/${encodeURIComponent(id)}/switch-local`, {method: "POST", body, signal});
  }

  refreshCodexAccount(id: string, local = false): Promise<{account: CodexAccount; warnings?: string[]}> {
    return this.request(`/api/v1/codex-accounts/${encodeURIComponent(id)}/refresh`, {
      headers: local ? {"X-AHA-Local-Login": "1"} : {},
      method: "POST", body: "{}",
    });
  }

  // order "attention" lists every non-completed Task before the completed ones,
  // newest first within each group. A cursor only continues the order that
  // minted it; the server answers invalid_cursor otherwise.
  tasks(projectID = "", options: {
    limit?: number; cursor?: string; summary?: boolean; order?: "attention"; search?: string;
    searchProjects?: Iterable<string>; searchWorkspace?: string; searchStatuses?: Iterable<string>; searchDevices?: Iterable<string>;
  } = {}): Promise<{
    tasks: Task[];
    has_more?: boolean;
    next_cursor?: string;
    // Totals for the filter popovers. The response is paged, so these count the
    // whole set and must not be re-derived from the loaded tasks.
    counts?: TaskFacetCounts;
    scope?: {status: Record<string, number>; matched: number; hidden?: Pick<Task, "id" | "status" | "code" | "owner_device_id" | "read_only">[]};
  }> {
    const query = new URLSearchParams();
    if (projectID) query.set("project_id", projectID);
    if (options.limit) query.set("limit", String(options.limit));
    if (options.cursor) query.set("cursor", options.cursor);
    if (options.summary) query.set("summary", "true");
    if (options.order) query.set("order", options.order);
    if (options.searchWorkspace) query.set("search_workspace", options.searchWorkspace);
    if (options.search !== undefined) {
      query.set("scope", "1");
      if (options.search) query.set("q", options.search);
      for (const value of options.searchProjects || []) query.append("search_project", value);
      for (const value of options.searchStatuses || []) query.append("search_status", value);
      for (const value of options.searchDevices || []) query.append("search_device", value);
    }
    return this.request(`/api/v1/tasks${query.size ? `?${query}` : ""}`);
  }

  taskCloneSources(): Promise<{tasks: Task[]; channel_routes?: Record<string, import("./types").TaskChannelRouteTarget[]>}> {
    return this.request("/api/v1/task-clone-sources");
  }

  petPendingApprovalCount(): Promise<{ok: boolean; pending: number}> {
    return this.request("/api/v1/pet/approvals/pending-count", {signal: AbortSignal.timeout(10_000)});
  }

  petWorkbench(options: {approvalLimit?: number; worklogLimit?: number; overviewOnly?: boolean} = {}, signal?: AbortSignal): Promise<import("./types").PetWorkbench & {ok: boolean}> {
    const query = new URLSearchParams();
    if (options.approvalLimit) query.set("approval_limit", String(options.approvalLimit));
    if (options.worklogLimit) query.set("worklog_limit", String(options.worklogLimit));
    if (options.overviewOnly) query.set("view", "overview");
    const suffix = query.toString();
    return this.request(`/api/v1/pet/workbench${suffix ? `?${suffix}` : ""}`, {signal});
  }

  petWorkbenchInsights(signal?: AbortSignal, options: {records?: boolean} = {}): Promise<{ok: boolean; insights: import("./types").PetInsights}> {
    return this.request(`/api/v1/pet/workbench/insights${options.records ? "?records=1" : ""}`, {signal});
  }

  petApproval(id: string, signal?: AbortSignal): Promise<{ok: boolean; approval: import("./types").PetApproval}> {
    return this.request(`/api/v1/pet/approvals/${encodeURIComponent(id)}`, {signal});
  }

  savePetWorkbenchDocument(section: string, name: string, content: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/pet/workbench/${encodeURIComponent(section)}/${encodeURIComponent(name)}`, {
      method: "PUT", body: JSON.stringify({content}),
    });
  }

  closePetLedgerEntry(name: string, hash: string, line: number, status: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/pet/workbench/core/${encodeURIComponent(name)}/close-entry`, {
      method: "POST", body: JSON.stringify({hash, line, status}),
    });
  }

  followPetTask(taskID: string): Promise<{ok: boolean; watch: import("./types").PetTaskWatch}> {
    return this.request(`/api/v1/pet/watches/${encodeURIComponent(taskID)}`, {method: "POST"});
  }

  removePetTaskWatch(taskID: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/pet/watches/${encodeURIComponent(taskID)}`, {method: "DELETE"});
  }

  setPetTaskWatchIgnored(taskID: string, ignored: boolean): Promise<{ok: boolean; watch: import("./types").PetTaskWatch}> {
    return this.request(`/api/v1/pet/watches/${encodeURIComponent(taskID)}`, {
      method: "PATCH", body: JSON.stringify({ignored}),
    });
  }

  // Heavy deletes answer 202 with status "executing"; the approval is absent
  // from that response because the background execution has not finished yet.
  resolvePetApproval(id: string, decision: "approve" | "reject" | "cancel", note = ""): Promise<{ok: boolean; status?: string; approval?: import("./types").PetApproval}> {
    return this.request(`/api/v1/pet/approvals/${encodeURIComponent(id)}/resolve`, {
      method: "POST", body: JSON.stringify({decision, note}),
    });
  }

  mcpServers(): Promise<{servers: import("./types").MCPServer[]}> {
    return this.request("/api/v1/mcp-servers");
  }

  mcpServer(id: string): Promise<{server: import("./types").MCPServer}> {
    return this.request(`/api/v1/mcp-servers/${encodeURIComponent(id)}`);
  }

  testMCPServer(id: string): Promise<{server: import("./types").MCPServer}> {
    return this.request("/api/v1/mcp-servers/test", {method: "POST", body: JSON.stringify({id})});
  }

  saveMCPServer(payload: Record<string, unknown>): Promise<{server: import("./types").MCPServer}> {
    return this.request("/api/v1/mcp-servers", {method: "POST", body: JSON.stringify(payload)});
  }

  deleteMCPServer(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/mcp-servers/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  setTaskMCPServers(id: string, serverIDs: string[]): Promise<{task: import("./types").Task}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/mcp-servers`, {method: "PUT", body: JSON.stringify({server_ids: serverIDs})});
  }

  // start_state: draft | started | preparing | start_failed | start_unknown;
  // start_message says it (the page shows that, never "started" from a 2xx).
  createTask(payload: Record<string, unknown>): Promise<{task: Task; turn?: {id: string}; started?: boolean; start_state?: string; start_message?: string; start_error?: string; clone_warnings?: string[]}> {
    return this.request("/api/v1/tasks", {method: "POST", body: JSON.stringify(payload)});
  }

  startTask(id: string): Promise<{task: Task; turn?: {id: string}; started: boolean; start_error?: string}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/start`, {method: "POST", body: "{}"});
  }

  task(id: string): Promise<TaskDetail> {
    return this.readOnce(`/api/v1/tasks/${id}`, 15_000, this.taskVisit.signal);
  }

  taskLifecycle(id: string, signal: AbortSignal): Promise<{ok: boolean; lifecycle: import("./types").TaskLifecycle}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/lifecycle`, {signal});
  }

  resolveTaskPermissionRequest(taskID: string, requestID: string, decision: "approve" | "reject", reason = ""): Promise<{ok: boolean; request: import("./types").TaskPermissionRequest}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/permission-requests/${encodeURIComponent(requestID)}/resolve`, {
      method: "POST", body: JSON.stringify({decision, reason}),
    });
  }

  conversation(
    id: string,
    options: {before?: number; after?: number; limit?: number; categories?: ConversationCategory[]} = {},
  ): Promise<{conversation: ConversationPage}> {
    const query = new URLSearchParams();
    if (options.before) query.set("before", String(options.before));
    if (options.after) query.set("after", String(options.after));
    if (options.limit) query.set("limit", String(options.limit));
    if (options.categories?.length) query.set("categories", options.categories.join(","));
    return this.readOnce(`/api/v1/tasks/${id}/conversation?${query}`, 15_000, this.taskVisit.signal);
  }

  agentConversation(
    id: string,
    agentID: string,
    options: {before?: number; after?: number; limit?: number; categories?: ConversationCategory[]} = {},
  ): Promise<{conversation: ConversationPage; event_cursor?: number}> {
    const query = new URLSearchParams();
    if (options.before) query.set("before", String(options.before));
    if (options.after) query.set("after", String(options.after));
    if (options.limit) query.set("limit", String(options.limit));
    if (options.categories?.length) query.set("categories", options.categories.join(","));
    return this.readOnce(`/api/v1/tasks/${id}/agents/${encodeURIComponent(agentID)}/conversation?${query}`, 15_000, this.taskVisit.signal);
  }

  taskContext(id: string): Promise<TaskContextDetail> {
    return this.request(`/api/v1/tasks/${id}/context`);
  }

  agentContext(id: string, agentID: string): Promise<TaskContextDetail> {
    return this.request(`/api/v1/tasks/${id}/agents/${encodeURIComponent(agentID)}/context`);
  }

  taskAgents(id: string): Promise<{agents: TaskAgent[]}> {
    return this.request(`/api/v1/tasks/${id}/agents`);
  }

  previewTaskDeletion(scope: TaskDeleteScope): Promise<{ok: boolean; tasks: TaskDeleteCandidate[]; limit: number}> {
    return this.request("/api/v1/tasks/batch-delete-preview", {method: "POST", body: JSON.stringify(scope)});
  }

  // Accepts the batch; the server deletes it in the background.
  deleteTasks(scope: TaskDeleteScope, targets: TaskDeleteTarget[]): Promise<{ok: boolean; job: TaskDeleteJob}> {
    return this.request("/api/v1/tasks/batch-delete", {method: "POST", body: JSON.stringify({scope, targets})});
  }

  taskDeleteJob(): Promise<{ok: boolean; job: TaskDeleteJob | null}> {
    return this.request("/api/v1/tasks/batch-delete/job");
  }

  dismissTaskDeleteJob(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/tasks/batch-delete/job/${encodeURIComponent(id)}/dismiss`, {method: "POST"});
  }

  deleteTask(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  retireRemoteTaskMirror(id: string): Promise<{ok: boolean; source_task_id: string; owner_device_id: string}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/remote-mirror`, {method: "DELETE"});
  }

  takeoverTask(id: string, payload: Record<string, unknown>): Promise<{task: Task; hardware: HardwareGroup[]}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/takeover`, {method: "POST", body: JSON.stringify(payload)});
  }

  // conversationID selects which bound group the contacts, members and topics
  // belong to; the server falls back to the first bound route.
  taskChannelRoutes(id: string, conversationID = ""): Promise<{destinations: ChannelDestination[]; route?: ChannelTaskRoute | null; routes?: TaskChannelRouteView[]; selected_conversation_id?: string; shared_context_notice?: string; contacts: ChannelContact[]; members: ChannelGroupMember[]; topics: TaskChannelTopic[]}> {
    const query = conversationID ? `?conversation_id=${encodeURIComponent(conversationID)}` : "";
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/channel-routes${query}`);
  }

  bindTaskChannelRoute(id: string, conversationID: string, options: {takeover_from_task_id?: string; replace_existing?: boolean; replace_route_ids?: string[]; shared_context_acknowledged?: boolean} = {}): Promise<{route: ChannelTaskRoute; previous_task_id?: string; released?: ChannelTaskRoute[]; unchanged?: boolean}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/channel-routes`, {
      method: "POST", body: JSON.stringify({conversation_id: conversationID, ...options}),
    });
  }

  unbindTaskChannelRoute(id: string, routeID: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/channel-routes/${encodeURIComponent(routeID)}`, {method: "DELETE"});
  }

  refreshTaskChannelMembers(id: string, conversationID = ""): Promise<{ok: boolean; completed: boolean; command: {id: string; state: string}; members?: ChannelGroupMember[]}> {
    const query = conversationID ? `?conversation_id=${encodeURIComponent(conversationID)}` : "";
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/channel-members:refresh${query}`, {method: "POST"});
  }

  updateTaskChannelContacts(id: string, contacts: Array<{identity_link_id: string; collaboration_role: string}>, conversationID = "", routeID = ""): Promise<{contacts: ChannelContact[]}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/channel-contacts`, {
      method: "PUT", body: JSON.stringify(routeID ? {contacts, conversation_id: conversationID, route_id: routeID} : {contacts, conversation_id: conversationID}),
    });
  }

  message(taskID: string, content: string): Promise<{turn: {id: string}}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/messages`, {method: "POST", body: JSON.stringify({content})});
  }

  agentMessage(taskID: string, agentID: string, content: string, attachmentIDs: string[] = []): Promise<{turn?: {id: string}; queued: boolean; started: boolean}> {
    return this.request(`/api/v1/tasks/${taskID}/agents/${encodeURIComponent(agentID)}/messages`, {
      method: "POST",
      body: JSON.stringify({content, attachment_ids: attachmentIDs}),
    });
  }

  uploadAttachment(taskID: string, file: File): Promise<{attachment: Attachment}> {
    const form = new FormData();
    form.set("file", file, file.name);
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/attachments`, {method: "POST", body: form});
  }

  deleteAttachment(taskID: string, attachmentID: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/attachments/${encodeURIComponent(attachmentID)}`, {method: "DELETE"});
  }

  completeTask(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/tasks/${id}/complete`, {method: "POST", body: "{}"});
  }

  reopenTask(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/tasks/${id}/reopen`, {method: "POST", body: "{}"});
  }

  updateTaskTitle(id: string, title: string): Promise<{task: Task}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}`, {method: "PATCH", body: JSON.stringify({title})});
  }

  updateTask(id: string, payload: Record<string, unknown>): Promise<{task: Task}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}`, {method: "PATCH", body: JSON.stringify(payload)});
  }

  updateTaskAgent(id: string, agentID: string, payload: Record<string, unknown>): Promise<{agent: TaskAgent}> {
    return this.request(`/api/v1/tasks/${id}/agents/${encodeURIComponent(agentID)}`, {
      method: "PATCH",
      body: JSON.stringify(payload),
    });
  }

  compactAgentSession(id: string, agentID: string): Promise<{old_backend_session_id: string; status: string}> {
    return this.request(`/api/v1/tasks/${id}/agents/${encodeURIComponent(agentID)}/session/compact`, {
      method: "POST", body: "{}",
    });
  }

  returnTaskToPrimaryModel(id: string): Promise<{agents: TaskAgent[]}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/model:primary`, {method: "POST", body: "{}"});
  }

  resetAgentSession(id: string, agentID: string): Promise<{old_backend_session_id: string; status: string}> {
    return this.request(`/api/v1/tasks/${id}/agents/${encodeURIComponent(agentID)}/session/reset`, {
      method: "POST", body: "{}",
    });
  }

  serialPorts(): Promise<{ports: SerialPort[]}> {
    return this.request("/api/v1/hardware/serial-ports");
  }

  hostedApps(visit: AbortSignal, mode?: "summary" | string[]): Promise<import("./app_resources.js").Inventory> {
    const query = new URLSearchParams();
    if (mode === "summary") query.set("summary", "1");
    if (Array.isArray(mode)) for (const id of mode) query.append("retry", id);
    // Leave time for the server's 15s list deadline and per-instance errors.
    return this.readOnce("/api/v1/apps" + (query.size ? "?" + query : ""), 20_000, visit);
  }

  hardwareResources(): Promise<{resources: HardwareResource[]}> {
    return this.request("/api/v1/hardware-resources");
  }

  testHardwareResource(id: string): Promise<{checks: Record<string, boolean>}> {
    return this.request(`/api/v1/hardware-resources/${encodeURIComponent(id)}/test`, {method: "POST"});
  }

  createHardwareResource(payload: Record<string, unknown>): Promise<{resource: HardwareResource}> {
    return this.request("/api/v1/hardware-resources", {
      method: "POST", body: JSON.stringify(payload),
    });
  }

  updateHardwareResource(id: string, payload: Record<string, unknown>): Promise<{resource: HardwareResource}> {
    return this.request(`/api/v1/hardware-resources/${encodeURIComponent(id)}`, {
      method: "PUT", body: JSON.stringify(payload),
    });
  }

  deleteHardwareResource(id: string): Promise<{deleted_bindings: number}> {
    return this.request(`/api/v1/hardware-resources/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  // Resource-sheet reads are bounded: a missing or wedged host must surface as
  // an explicit error instead of leaving the browser tab pending forever.
  browserProfiles(timeoutMs = 10_000): Promise<{profiles: BrowserProfile[]}> {
    return this.request("/api/v1/browser/profiles", {signal: AbortSignal.timeout(timeoutMs)});
  }

  createBrowserProfile(payload: {name: string; browser_kind: string}): Promise<{profile: BrowserProfile}> {
    return this.request("/api/v1/browser/profiles", {method: "POST", body: JSON.stringify(payload)});
  }

  renameBrowserProfile(id: string, name: string): Promise<{profile: BrowserProfile}> {
    return this.request(`/api/v1/browser/profiles/${encodeURIComponent(id)}`, {
      method: "PATCH", body: JSON.stringify({name}),
    });
  }

  deleteBrowserProfile(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/browser/profiles/${encodeURIComponent(id)}?confirm=1`, {method: "DELETE"});
  }

  openBrowserLoginWindow(id: string): Promise<{session: BrowserSession; reused: boolean}> {
    return this.request(`/api/v1/browser/profiles/${encodeURIComponent(id)}/login-window`, {
      method: "POST", body: "{}",
    });
  }

  closeBrowserProfileSession(id: string): Promise<{session: BrowserSession | null}> {
    return this.request(`/api/v1/browser/profiles/${encodeURIComponent(id)}/session`, {method: "DELETE"});
  }

  browserHost(timeoutMs = 10_000): Promise<{host: BrowserHostView}> {
    return this.request("/api/v1/browser/host", {signal: AbortSignal.timeout(timeoutMs)});
  }

  taskBrowser(taskID: string, signal?: AbortSignal): Promise<{browser: TaskBrowserState}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/browser`, signal ? {signal} : {});
  }

  updateTaskBrowserAutoOpen(
    taskID: string,
    payload: {enabled: boolean; profile_id?: string},
  ): Promise<{auto_open: BrowserTaskAutoOpen; has_active_session?: boolean}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/browser/auto-open`, {
      method: "PUT", body: JSON.stringify(payload),
    });
  }

  // Read-only preview frame. The endpoint returns image/jpeg and is never
  // cached; callers own the object URL and must revoke it when they stop. The
  // viewport headers describe the CSS page size that belongs to this image, so
  // the panel never has to guess a device scale factor when mapping a click.
  async browserTabFrame(grantID: string, tabID: string, signal?: AbortSignal): Promise<BrowserFrame> {
    return this.browserFrameAt(`/api/v1/browser-grants/${encodeURIComponent(grantID)}/tabs/${encodeURIComponent(tabID)}/frame`, signal);
  }

  async browserFrameAt(path: string, signal?: AbortSignal): Promise<BrowserFrame> {
    const response = await fetch(path,
      {method: "GET", credentials: "same-origin", cache: "no-store", signal},
    );
    if (!response.ok) {
      const body = await response.json().catch(() => ({})) as {error?: unknown; message?: string};
      const nested = body.error && typeof body.error === "object" ? body.error as {code?: string; message?: string} : null;
      const error = new Error(String(nested?.message || body.message || `HTTP ${response.status}`)) as Error & {code?: string; status?: number};
      error.code = String(nested?.code || (typeof body.error === "string" ? body.error : ""));
      error.status = response.status;
      throw error;
    }
    const dimension = (name: string): number => {
      const value = Number.parseInt(response.headers.get(name) || "", 10);
      return Number.isSafeInteger(value) && value > 0 && value <= 100000 ? value : 0;
    };
    return {
      blob: await response.blob(),
      documentEpoch: Number(response.headers.get("X-AHA2-Document")) || 0,
      editorId: Number(response.headers.get("X-AHA2-Editor")) || 0,
      pasteTarget: Number(response.headers.get("X-AHA2-Paste-Target")) || 0,
      supportsSecondClick: response.headers.get("X-AHA2-Second-Click") === "1",
      viewportWidth: dimension("X-AHA2-Viewport-Width"),
      viewportHeight: dimension("X-AHA2-Viewport-Height"),
    };
  }

  // Owner Web input. This is the session-authenticated counterpart of the
  // Agent /actions route: same grant/lease/fence/input slot, owner actor and
  // audit source, plus right-click, typing-at-focus and drag.
  ownerBrowserAction(grantID: string, tabID: string, action: BrowserPageAction, width = 0, height = 0, documentEpoch = 0): Promise<{ok: boolean; action?: Record<string, unknown>}> {
    return this.request(`/api/v1/browser-grants/${encodeURIComponent(grantID)}/tabs/${encodeURIComponent(tabID)}/actions`, {
      headers: {
        ...(width && height ? {"X-AHA2-Viewport-Width": String(width), "X-AHA2-Viewport-Height": String(height)} : {}),
        ...(documentEpoch ? {"X-AHA2-Document": String(documentEpoch)} : {}),
      },
      method: "POST", body: JSON.stringify(action),
    });
  }

  createTaskBrowserGrant(taskID: string, payload: {profile_id: string; shared_window?: boolean; capabilities?: string[]; expires_in_seconds?: number}): Promise<{grant: BrowserTaskGrant; session: BrowserSession | null}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/browser-sessions`, {
      method: "POST", body: JSON.stringify(payload),
    });
  }

  openTaskBrowserTab(grantID: string, url: string): Promise<{tab: BrowserTab}> {
    return this.request(`/api/v1/browser-grants/${encodeURIComponent(grantID)}/tabs`, {
      method: "POST", body: JSON.stringify({url}),
    });
  }

  closeTaskBrowserTab(grantID: string, tabID: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/browser-grants/${encodeURIComponent(grantID)}/tabs/${encodeURIComponent(tabID)}`, {
      method: "DELETE",
    });
  }

  activateTaskBrowserTab(grantID: string, tabID: string): Promise<{tab: BrowserTab}> {
    return this.request(`/api/v1/browser-grants/${encodeURIComponent(grantID)}/tabs/${encodeURIComponent(tabID)}/activate`, {
      method: "POST", body: "{}",
    });
  }

  taskBrowserBookmarks(grantID: string): Promise<{bookmarks: BrowserBookmark[]}> {
    return this.request(`/api/v1/browser-grants/${encodeURIComponent(grantID)}/bookmarks`);
  }

  releaseTaskBrowserGrant(grantID: string): Promise<{grant: BrowserTaskGrant}> {
    return this.request(`/api/v1/browser-grants/${encodeURIComponent(grantID)}`, {method: "DELETE"});
  }

  transferBrowserProfile(profileID: string, taskID: string): Promise<{grant: BrowserTaskGrant; session: BrowserSession | null}> {
    return this.request(`/api/v1/browser/profiles/${encodeURIComponent(profileID)}/transfer`, {
      method: "POST", body: JSON.stringify({task_id: taskID}),
    });
  }

  adbUSBDevices(): Promise<{devices: ADBUSBDevice[]; other_count: number}> {
    return this.request("/api/v1/hardware/adb/usb-devices", {method: "POST", body: "{}"});
  }

  pairHardwareADB(id: string, pairingPort: number, pairingCode: string): Promise<{message: string; output: string; resource: HardwareResource}> {
    return this.request(`/api/v1/hardware-resources/${encodeURIComponent(id)}/adb/pair`, {
      method: "POST", body: JSON.stringify({pairing_port: pairingPort, pairing_code: pairingCode}),
    });
  }

  updateTaskHardware(id: string, groups: Record<string, unknown>[]): Promise<{groups: HardwareGroup[]}> {
    return this.request(`/api/v1/tasks/${id}/hardware`, {
      method: "PUT", body: JSON.stringify({groups}),
    });
  }

  updateTaskHardwareBindings(id: string, bindings: Record<string, unknown>[]): Promise<{groups: HardwareGroup[]; resources: HardwareResource[]}> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(id)}/hardware-bindings`, {
      method: "PUT", body: JSON.stringify({bindings}),
    });
  }

  hardwareTerminal(
    taskID: string,
    hardwareID: string,
    transport: "serial" | "network",
    after = 0,
  ): Promise<{group: HardwareGroup; status: HardwareTerminalStatus; stream: HardwareIOPage}> {
    const query = new URLSearchParams({transport, limit: "1000"});
    if (after > 0) query.set("after", String(after));
    return this.request(`/api/v1/tasks/${taskID}/hardware/${encodeURIComponent(hardwareID)}/terminal?${query}`);
  }

  connectHardware(
    taskID: string,
    hardwareID: string,
    transport: "serial" | "network",
  ): Promise<{status: HardwareTerminalStatus}> {
    return this.request(`/api/v1/tasks/${taskID}/hardware/${encodeURIComponent(hardwareID)}/connect?transport=${transport}`, {
      method: "POST", body: "{}",
    });
  }

  hardwareHostKey(taskID: string, hardwareID: string): Promise<{host_key: SSHHostKeyInfo}> {
    return this.request(`/api/v1/tasks/${taskID}/hardware/${encodeURIComponent(hardwareID)}/host-key?transport=network`);
  }

  trustHardwareHostKey(taskID: string, hardwareID: string, fingerprint: string): Promise<{host_key: SSHHostKeyInfo}> {
    return this.request(`/api/v1/tasks/${taskID}/hardware/${encodeURIComponent(hardwareID)}/host-key/trust?transport=network`, {
      method: "POST", body: JSON.stringify({fingerprint}),
    });
  }

  disconnectHardware(
    taskID: string,
    hardwareID: string,
    transport: "serial" | "network",
  ): Promise<{status: HardwareTerminalStatus}> {
    return this.request(`/api/v1/tasks/${taskID}/hardware/${encodeURIComponent(hardwareID)}/disconnect?transport=${transport}`, {
      method: "POST", body: "{}",
    });
  }

  sendHardware(
    taskID: string,
    hardwareID: string,
    transport: "serial" | "network",
    data: string,
    encoding: "text" | "hex" | "base64",
  ): Promise<{ok: boolean}> {
    return this.request(`/api/v1/tasks/${taskID}/hardware/${encodeURIComponent(hardwareID)}/send?transport=${transport}`, {
      method: "POST", body: JSON.stringify({data, encoding}),
    });
  }

  interruptTurn(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/turns/${id}/interrupt`, {method: "POST", body: "{}"});
  }

  interruptRound(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/rounds/${id}/interrupt`, {method: "POST", body: "{}"});
  }

  knowledge(scope = "", projectID = "", status = "", options: {limit?: number; cursor?: string; summary?: boolean; includeProposals?: boolean} = {}): Promise<{knowledge: Knowledge[]; proposals?: KnowledgeProposal[]; review_settings?: KnowledgeReviewSettings; has_more?: boolean; next_cursor?: string}> {
    const query = new URLSearchParams();
    if (scope) query.set("scope", scope);
    if (projectID) query.set("project_id", projectID);
    if (status) query.set("status", status);
    if (options.limit) query.set("limit", String(options.limit));
    if (options.cursor) query.set("cursor", options.cursor);
    if (options.summary) query.set("summary", "true");
    if (options.includeProposals === false) query.set("include_proposals", "false");
    return this.request(`/api/v1/knowledge?${query}`);
  }

  knowledgeProposals(options: {status?: "pending" | "approved" | "rejected" | "all"; page?: number; limit?: number; scope?: string; projectID?: string} = {}): Promise<{proposals: KnowledgeProposal[]; total: number; page: number; pages: number; has_more: boolean}> {
    const query = new URLSearchParams();
    query.set("status", options.status || "all");
    if (options.page) query.set("page", String(options.page));
    if (options.limit !== undefined) query.set("limit", String(options.limit));
    if (options.scope) query.set("scope", options.scope);
    if (options.projectID) query.set("project_id", options.projectID);
    return this.request(`/api/v1/knowledge/proposals?${query}`);
  }

  knowledgeEntry(id: string): Promise<{knowledge: Knowledge}> {
    return this.request(`/api/v1/knowledge/${encodeURIComponent(id)}`);
  }

  knowledgeVaultLibraries(): Promise<KnowledgeVaultLibraries> {
    return this.request("/api/v1/knowledge-vault/libraries");
  }

  knowledgeVaultTree(library: string, projectID = ""): Promise<KnowledgeVaultTree> {
    const query = new URLSearchParams();
    if (library) query.set("library", library);
    if (projectID) query.set("project", projectID);
    return this.request(`/api/v1/knowledge-vault/tree?${query}`);
  }

  knowledgeVaultFiles(path = ""): Promise<KnowledgeVaultFileList> {
    const query = path ? `?path=${encodeURIComponent(path)}` : "";
    return this.request(`/api/v1/knowledge-vault/files${query}`);
  }

  knowledgeVaultFile(path: string): Promise<KnowledgeVaultFileResponse> {
    return this.request(`/api/v1/knowledge-vault/file?path=${encodeURIComponent(path)}`);
  }

  knowledgeVaultFileDownloadURL(path: string): string {
    return `/api/v1/knowledge-vault/file/download?path=${encodeURIComponent(path)}`;
  }

  knowledgeVaultOpenInfo(): Promise<KnowledgeVaultOpenInfo> {
    return this.request("/api/v1/knowledge-vault/open-info");
  }

  revealKnowledgeVaultPath(path: string): Promise<{ok: boolean; path: string}> {
    return this.request(`/api/v1/knowledge-vault/reveal?path=${encodeURIComponent(path)}`, {method: "POST"});
  }

  knowledgeVaultDoc(id: string): Promise<{ok: boolean; doc: KnowledgeVaultDoc}> {
    return this.request(`/api/v1/knowledge-vault/doc/${encodeURIComponent(id)}`);
  }

  knowledgeVaultDiff(id: string): Promise<KnowledgeVaultDiffResponse> {
    return this.request(`/api/v1/knowledge-vault/doc/${encodeURIComponent(id)}/diff`);
  }

  knowledgeVaultSearch(options: {q?: string; library?: string; project?: string; type?: string; status?: string; tag?: string; limit?: number; includeArchives?: boolean} = {}): Promise<KnowledgeVaultSearch> {
    const query = new URLSearchParams();
    for (const key of ["q", "library", "project", "type", "status", "tag"] as const) {
      const value = options[key];
      if (value) query.set(key, value);
    }
    if (options.limit) query.set("limit", String(options.limit));
    // Archive entries are part of the searchable knowledge base; results keep
    // their archive marker. Callers can still opt out explicitly.
    query.set("include_archives", options.includeArchives === false ? "false" : "true");
    return this.request(`/api/v1/knowledge-vault/search?${query}`);
  }

  knowledgeVaultRecent(projectID = "", limit = 120, includeUnchanged = false): Promise<KnowledgeVaultRecent> {
    const query = new URLSearchParams();
    if (projectID) query.set("project", projectID);
    if (limit) query.set("limit", String(limit));
    if (includeUnchanged) query.set("include_unchanged", "true");
    return this.request(`/api/v1/knowledge-vault/recent?${query}`);
  }

  knowledgeVaultInbox(projectID = ""): Promise<KnowledgeVaultInbox> {
    const query = new URLSearchParams();
    if (projectID) query.set("project", projectID);
    return this.request(`/api/v1/knowledge-vault/inbox?${query}`);
  }

  knowledgeVaultHealth(): Promise<KnowledgeVaultHealth> {
    return this.request("/api/v1/knowledge-vault/health");
  }

  knowledgeVaultSkills(projectID = ""): Promise<KnowledgeVaultSkills> {
    const query = projectID ? `?project_id=${encodeURIComponent(projectID)}` : "";
    return this.request(`/api/v1/knowledge-vault/skills${query}`);
  }

  knowledgeVaultSkillManifest(key: string): Promise<{content: string}> {
    return this.request(`/api/v1/knowledge-vault/skills/${encodeURIComponent(key)}/manifest`);
  }

  // Only the auto-attach preference is written; vault files and the legacy
  // skills table are untouched. A global enable needs confirmGlobal, mirroring
  // the server-side second confirmation rule.
  updateKnowledgeVaultSkillAutoAttach(key: string, autoAttach: boolean, confirmGlobal = false): Promise<{ok: boolean; skill: KnowledgeVaultSkill}> {
    return this.request("/api/v1/knowledge-vault/skills/auto-attach", {
      method: "PUT",
      body: JSON.stringify({key, auto_attach: autoAttach, confirm_global: confirmGlobal}),
    });
  }

  // Phase 3 runtime settings. The toggle answers with the live status, so the
  // panel never has to guess whether the vault/index is ready.
  knowledgeVaultSettings(): Promise<KnowledgeVaultSettingsResponse> {
    return this.request("/api/v1/settings/knowledge-vault");
  }

  updateKnowledgeVaultSettings(enabled: boolean): Promise<KnowledgeVaultSettingsResponse> {
    return this.request("/api/v1/settings/knowledge-vault", {method: "PUT", body: JSON.stringify({enabled})});
  }

  updateKnowledgeVaultAutoSync(enabled: boolean): Promise<KnowledgeVaultSettingsResponse> {
    return this.request("/api/v1/settings/knowledge-vault", {method: "PUT", body: JSON.stringify({auto_sync: enabled})});
  }

  initializeKnowledgeVaultSamples(samples = true): Promise<KnowledgeVaultInitResponse> {
    return this.request("/api/v1/settings/knowledge-vault/init", {method: "POST", body: JSON.stringify({samples})});
  }

  rebuildKnowledgeVaultIndex(): Promise<KnowledgeVaultRebuildResponse> {
    return this.request("/api/v1/settings/knowledge-vault/rebuild", {method: "POST"});
  }

  knowledgeLibraries(): Promise<{libraries: KnowledgeLibrary[]}> {
    return this.request("/api/v1/knowledge/libraries");
  }

  // Every project that has a verified knowledge root, independent of any page of
  // entries. Scoping UI must use this: a page is recency-ordered, so it reports
  // only the projects whose knowledge changed most recently.
  knowledgeIndexes(): Promise<{indexes: Knowledge[]}> {
    return this.request("/api/v1/knowledge/indexes");
  }

  bindKnowledgeLibrary(id: string, projectID: string, bindingMode: "project" | "external"): Promise<{ok: boolean}> {
    return this.request(`/api/v1/knowledge/libraries/${encodeURIComponent(id)}/bind`, {method: "POST", body: JSON.stringify({project_id: projectID, binding_mode: bindingMode})});
  }

  unbindKnowledgeLibrary(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/knowledge/libraries/${encodeURIComponent(id)}/unbind`, {method: "POST", body: "{}"});
  }

  deleteKnowledgeLibrary(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/knowledge/libraries/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  detachProjectKnowledge(projectID: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/projects/${encodeURIComponent(projectID)}/knowledge/detach`, {method: "POST", body: "{}"});
  }

  deleteProjectKnowledge(projectID: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/projects/${encodeURIComponent(projectID)}/knowledge`, {method: "DELETE"});
  }

  approveKnowledgeProposal(id: string): Promise<{ok: boolean; knowledge?: Knowledge; proposal?: KnowledgeProposal}> {
    return this.request(`/api/v1/knowledge/proposals/${encodeURIComponent(id)}/approve`, {method: "POST", body: "{}"});
  }

  rejectKnowledgeProposal(id: string): Promise<{ok: boolean; proposal?: KnowledgeProposal}> {
    return this.request(`/api/v1/knowledge/proposals/${encodeURIComponent(id)}/reject`, {method: "POST", body: "{}"});
  }

  updateKnowledgeReviewSettings(autoApprove: boolean): Promise<{review_settings: KnowledgeReviewSettings}> {
    return this.request("/api/v1/settings/knowledge-review", {method: "PUT", body: JSON.stringify({auto_approve: autoApprove})});
  }

  batchKnowledgeProposals(payload: {action: "approve" | "reject"; proposal_ids: string[]; legacy_ids: string[]; decision_reason?: string}): Promise<{ok: boolean; processed: string[]; failures: Array<{id: string; error: string}>}> {
    return this.request("/api/v1/knowledge/proposals/batch", {method: "POST", body: JSON.stringify(payload)});
  }

  createKnowledge(payload: Record<string, unknown>): Promise<{knowledge: Knowledge}> {
    return this.request("/api/v1/knowledge", {method: "POST", body: JSON.stringify(payload)});
  }

  updateKnowledge(id: string, payload: Record<string, unknown>): Promise<{knowledge: Knowledge}> {
    return this.request(`/api/v1/knowledge/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  deleteKnowledge(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/knowledge/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  verifyKnowledge(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/knowledge/${id}/verify`, {method: "POST", body: "{}"});
  }

  feedbackKnowledge(id: string, kind: "helped" | "stale" | "wrong"): Promise<{knowledge: Knowledge}> {
    return this.request(`/api/v1/knowledge/${encodeURIComponent(id)}/feedback`, {method: "POST", body: JSON.stringify({kind})});
  }

  productLines(projectID: string): Promise<{product_lines: ProductLine[]}> {
    return this.request(`/api/v1/projects/${encodeURIComponent(projectID)}/product-lines`);
  }

  createProductLine(projectID: string, payload: Record<string, unknown>): Promise<{product_line: ProductLine}> {
    return this.request(`/api/v1/projects/${encodeURIComponent(projectID)}/product-lines`, {method: "POST", body: JSON.stringify(payload)});
  }

  deleteProductLine(projectID: string, id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/projects/${encodeURIComponent(projectID)}/product-lines/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  skills(scope = "", projectID = ""): Promise<{skills: Skill[]}> {
    const query = new URLSearchParams();
    if (scope) query.set("scope", scope);
    if (projectID) query.set("project_id", projectID);
    return this.request(`/api/v1/skills?${query}`);
  }

  promptTemplates(): Promise<{templates: PromptTemplate[]}> {
    return this.request("/api/v1/prompts/templates");
  }

  promptEntries(): Promise<{ok: boolean; entries: PromptEntry[]}> {
    return this.request("/api/v1/prompts/entries");
  }

  promptEntryPreview(entryID: string, anchor: string): Promise<{ok: boolean; preview: PromptAnchorPreview}> {
    return this.request(`/api/v1/prompts/entries/${encodeURIComponent(entryID)}/anchors/${encodeURIComponent(anchor)}`);
  }

  promptMigrationPreview(): Promise<{ok: boolean; migration: PromptMigrationPreview}> {
    return this.request("/api/v1/prompts/migration-preview");
  }

  // The scenario preview is a read-only GET. The editor never sends its draft:
  // the server always renders the currently saved template content.
  promptScenarioPreview(scenario: string, message: string, source: string): Promise<{ok: boolean; preview: PromptScenarioPreview}> {
    const query = new URLSearchParams({scenario, message, source});
    return this.request(`/api/v1/prompts/scenario-preview?${query.toString()}`);
  }

  updatePromptTemplate(id: string, content: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/prompts/templates/${encodeURIComponent(id)}`, {
      method: "PUT", body: JSON.stringify({content}),
    });
  }

  resetPromptTemplate(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/prompts/templates/${encodeURIComponent(id)}/reset`, {method: "POST", body: "{}"});
  }

  ownerAssistant(): Promise<{ok: boolean} & OwnerAssistantView> {
    return this.request("/api/v1/assistant");
  }

  updateOwnerAssistant(payload: {model_id?: string; name?: string; character?: string}): Promise<{ok: boolean; assistant: OwnerAssistant; models: AssistantModelOption[]; model_name?: string}> {
    return this.request("/api/v1/assistant", {method: "PUT", body: JSON.stringify(payload)});
  }
  petState(): Promise<{ok: boolean; state: PetState}> {
    return this.request("/api/v1/pet");
  }

  updatePetState(patch: PetStatePatch): Promise<{ok: boolean; state: PetState}> {
    return this.request("/api/v1/pet", {method: "PUT", body: JSON.stringify(patch)});
  }
  controlPet(payload: {say: string; actions: Array<{type: string; name?: string; zone?: string; task?: string}>}): Promise<{ok: boolean; say: string; actions: unknown[]}> {
    return this.request("/api/v1/pet/control", {method: "POST", body: JSON.stringify(payload)});
  }

  claimPetNavigation(payload: {session_id: string; ids?: string[]}): Promise<{ok: boolean; actions: PetNavigationAction[]; expired: number}> {
    return this.request("/api/v1/pet/navigation/claim", {method: "POST", body: JSON.stringify(payload)});
  }

  petBrain(payload: {page: string; idle_seconds: number; device_id: string; layout?: PetLayout}): Promise<PetBrainResult> {
    return this.request("/api/v1/pet/brain", {method: "POST", body: JSON.stringify(payload)});
  }

  petPrompts(): Promise<{ok: boolean; chat: string; brain: string}> {
    return this.request("/api/v1/pet/prompts");
  }

  petActivity(limit = 20): Promise<{ok: boolean; events: PetEvent[]}> {
    return this.request(`/api/v1/pet/activity?limit=${limit}`);
  }

  updatePetSettings(payload: {enabled: boolean; character: string; chat_model_id?: string; brain_model_id?: string; pet_model_source?: string; pet_model_id?: string; pet_wire_model?: string; pet_codex_account_id?: string; pet_claude_account_id?: string; pet_agy_account_id?: string; pet_fallback_models?: FallbackModel[]; pet_workspace_id?: string; actions: string[]; identity?: string; principles?: string; idle_minutes: number; pet_wake_mode?: OwnerAssistant["pet_wake_mode"]; quiet_start: number; quiet_end: number; hourly_limit: number; free_daily_turns?: number; allow_view_tasks?: boolean; allow_create_tasks?: boolean; allow_create_workspaces?: boolean; allow_message_tasks?: boolean; allow_delegate_answers?: boolean; allow_manage_models?: boolean; allow_manage_knowledge?: boolean; allow_manage_channels?: boolean; allow_manage_system?: boolean}): Promise<{ok: boolean; assistant: OwnerAssistant; models: AssistantModelOption[]; model_name?: string; brain_model_name?: string; pet_model_id?: string; pet_model_source?: string; pet_wire_model?: string; pet_codex_account_id?: string; pet_claude_account_id?: string; pet_agy_account_id?: string; pet_model_name?: string; pet_account_name?: string; pet_model_label?: string; pet_model_available?: boolean; pet_model_unavailable_reason?: string; pet_workspace_id?: string} & Pick<OwnerAssistantView, "pet_last_brain_at" | "pet_next_brain_at" | "pet_brain_runs">> {
    return this.request("/api/v1/pet/settings", {method: "PUT", body: JSON.stringify(payload)});
  }

  resetPet(confirm: string): Promise<{ok: boolean; result: PetResetResult}> {
    return this.request("/api/v1/pet/reset", {method: "POST", body: JSON.stringify({confirm})});
  }

  askOwnerAssistant(content: string, layout?: PetLayout): Promise<{ok: boolean; message: AssistantMessage; reply: AssistantMessage; tool_events?: AssistantToolEvent[]; actions?: PetBrainAction[]}> {
    return this.request("/api/v1/assistant/messages", {method: "POST", body: JSON.stringify({content, layout})});
  }

  assistantHints(): Promise<{ok: boolean; hints: AssistantHint[]}> {
    return this.request("/api/v1/assistant/hints");
  }

  dismissAssistantHint(kind: string, targetID: string): Promise<{ok: boolean}> {
    return this.request("/api/v1/assistant/hints/dismiss", {
      method: "POST", body: JSON.stringify({kind, target_id: targetID}),
    });
  }

  mailAccounts(): Promise<{ok: boolean; accounts: MailAccount[]}> {
    return this.request("/api/v1/mail-accounts");
  }

  createMailAccount(payload: Record<string, unknown>): Promise<{ok: boolean; account: MailAccount}> {
    return this.request("/api/v1/mail-accounts", {method: "POST", body: JSON.stringify(payload)});
  }

  updateMailAccount(id: string, payload: Record<string, unknown>): Promise<{ok: boolean; account: MailAccount}> {
    return this.request(`/api/v1/mail-accounts/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  deleteMailAccount(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/mail-accounts/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  testMailAccount(id: string): Promise<{ok: boolean; level?: string; error_code?: string; message?: string; duration_ms?: number}> {
    return this.request(`/api/v1/mail-accounts/${encodeURIComponent(id)}/test`, {method: "POST", body: "{}"});
  }

  mailTemplates(params: {scope?: string; project_id?: string; limit?: number} = {}): Promise<{ok: boolean; templates: MailTemplate[]}> {
    const query = new URLSearchParams();
    if (params.scope) query.set("scope", params.scope);
    if (params.project_id) query.set("project_id", params.project_id);
    if (params.limit) query.set("limit", String(params.limit));
    const suffix = query.toString() ? `?${query}` : "";
    return this.request(`/api/v1/mail-templates${suffix}`);
  }

  createMailTemplate(payload: Record<string, unknown>): Promise<{ok: boolean; template: MailTemplate}> {
    return this.request("/api/v1/mail-templates", {method: "POST", body: JSON.stringify(payload)});
  }

  updateMailTemplate(id: string, payload: Record<string, unknown>): Promise<{ok: boolean; template: MailTemplate}> {
    return this.request(`/api/v1/mail-templates/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  archiveMailTemplate(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/mail-templates/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  purgeMailTemplate(id: string): Promise<{ok: boolean; purged: boolean}> {
    return this.request(`/api/v1/mail-templates/${encodeURIComponent(id)}?purge=1`, {method: "DELETE"});
  }

  mailTemplateVersions(id: string): Promise<{ok: boolean; versions: MailTemplateVersion[]}> {
    return this.request(`/api/v1/mail-templates/${encodeURIComponent(id)}/versions`);
  }

  previewMailTemplate(id: string, payload: Record<string, unknown>): Promise<{ok: boolean; preview: Record<string, unknown>}> {
    return this.request(`/api/v1/mail-templates/${encodeURIComponent(id)}/preview`, {method: "POST", body: JSON.stringify(payload)});
  }

  previewMailTemplateContent(payload: Record<string, unknown>): Promise<{ok: boolean; preview: Record<string, unknown>}> {
    return this.request("/api/v1/mail-templates/preview", {method: "POST", body: JSON.stringify(payload)});
  }

  mailBindings(scopeType: string, scopeID: string): Promise<{ok: boolean; bindings: MailBinding[]}> {
    const query = new URLSearchParams({scope_type: scopeType, scope_id: scopeID});
    return this.request(`/api/v1/mail-bindings?${query}`);
  }

  createMailBinding(payload: Record<string, unknown>): Promise<{ok: boolean; binding: MailBinding}> {
    return this.request("/api/v1/mail-bindings", {method: "POST", body: JSON.stringify(payload)});
  }

  updateMailBinding(id: string, payload: Record<string, unknown>): Promise<{ok: boolean; binding: MailBinding}> {
    return this.request(`/api/v1/mail-bindings/${encodeURIComponent(id)}`, {method: "PUT", body: JSON.stringify(payload)});
  }

  deleteMailBinding(id: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/mail-bindings/${encodeURIComponent(id)}`, {method: "DELETE"});
  }

  mailMessages(params: {task_id?: string; status?: string; account_id?: string; limit?: number} = {}): Promise<{ok: boolean; messages: MailMessage[]}> {
    const query = new URLSearchParams();
    if (params.task_id) query.set("task_id", params.task_id);
    if (params.status) query.set("status", params.status);
    if (params.account_id) query.set("account_id", params.account_id);
    if (params.limit) query.set("limit", String(params.limit));
    const suffix = query.toString() ? `?${query}` : "";
    return this.request(`/api/v1/mail-messages${suffix}`);
  }

  createMailMessage(payload: Record<string, unknown>): Promise<{ok: boolean; message: MailMessage; attachments: MailAttachment[]; deduplicated: boolean}> {
    return this.request("/api/v1/mail-messages", {method: "POST", body: JSON.stringify(payload)});
  }

  mailMessage(id: string): Promise<{ok: boolean; message: MailMessage; attachments: MailAttachment[]; deliveries: MailDelivery[]}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(id)}`);
  }

  approveMailMessage(id: string, expectedDigest: string, note = ""): Promise<{ok: boolean; message: MailMessage; delivery: MailDelivery}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(id)}/approve`, {
      method: "POST", body: JSON.stringify({expected_digest: expectedDigest, note}),
    });
  }

  rejectMailMessage(id: string, reason: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(id)}/reject`, {
      method: "POST", body: JSON.stringify({reason}),
    });
  }

  cancelMailMessage(id: string): Promise<{ok: boolean; message: MailMessage}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(id)}/cancel`, {method: "POST", body: "{}"});
  }

  retryMailMessage(id: string, reason = ""): Promise<{ok: boolean; delivery: MailDelivery}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(id)}/retry`, {
      method: "POST", body: JSON.stringify({reason}),
    });
  }

  mailMessageAttempts(id: string): Promise<{ok: boolean; deliveries: Array<{delivery: MailDelivery; attempts: MailDeliveryAttempt[]}>}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(id)}/attempts`);
  }

  mailMessageDownloadLinks(id: string): Promise<{ok: boolean; links: MailAttachment[]}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(id)}/download-links`);
  }

  revokeMailDownloadLink(messageID: string, attachmentID: string): Promise<{ok: boolean}> {
    return this.request(`/api/v1/mail-messages/${encodeURIComponent(messageID)}/download-links/${encodeURIComponent(attachmentID)}/revoke`, {method: "POST", body: "{}"});
  }

  taskMail(taskID: string): Promise<TaskMailOptions> {
    return this.request(`/api/v1/tasks/${encodeURIComponent(taskID)}/mail`);
  }

}

export const api = new APIClient();

export function workspaceViewerEndpoints(task: string, workspace: string): {view: string; terminal: string} {
  if (task) {
    const base = `/api/v1/tasks/${encodeURIComponent(task)}`;
    return {
      view: `${base}/${workspace ? `workspace-target/${encodeURIComponent(workspace)}` : "workspace"}`,
      terminal: `${base}/workspace-terminal${workspace ? `?${new URLSearchParams({workspace})}` : ""}`,
    };
  }
  const base = `/api/v1/workspaces/${encodeURIComponent(workspace)}`;
  return {view: `${base}/viewer`, terminal: `${base}/workspace-terminal`};
}
