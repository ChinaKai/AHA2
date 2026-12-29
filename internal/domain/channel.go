package domain

import (
	"strings"
	"time"
)

const (
	ChannelEndpointAssistantDM       = "assistant_dm"
	ChannelEndpointGroupDigitalHuman = "group_digital_human"
)

func ChannelBotDisplayName(config map[string]any, fallback string) string {
	for _, key := range []string{
		"runtime_bot_provider_display_name",
		"runtime_bot_display_name",
	} {
		if value := strings.TrimSpace(stringValue(config[key])); value != "" {
			return value
		}
	}
	if fallback = strings.TrimSpace(fallback); fallback != "" {
		return fallback
	}
	return "当前渠道机器人"
}

func stringValue(value any) string {
	typed, _ := value.(string)
	return typed
}

type ChannelPlugin struct {
	ID               string         `json:"id"`
	ProviderKey      string         `json:"provider_key"`
	DisplayName      string         `json:"display_name"`
	ManifestVersion  int            `json:"manifest_version"`
	PackageVersion   string         `json:"package_version"`
	ProtocolMin      int            `json:"protocol_min"`
	ProtocolMax      int            `json:"protocol_max"`
	ExecutablePath   string         `json:"-"`
	ExecutableSHA256 string         `json:"executable_sha256,omitempty"`
	Manifest         map[string]any `json:"manifest,omitempty"`
	InstallState     string         `json:"install_state"`
	Enabled          bool           `json:"enabled"`
	Revision         int            `json:"revision"`
	LastError        string         `json:"last_error,omitempty"`
	DiscoveredAt     time.Time      `json:"discovered_at,omitempty"`
	UpdatedAt        time.Time      `json:"updated_at"`
	Available        bool           `json:"available"`
}

type ChannelInstance struct {
	ID                    string         `json:"id"`
	PluginID              string         `json:"plugin_id"`
	ProviderKey           string         `json:"provider_key,omitempty"`
	OwnerID               string         `json:"owner_id"`
	RuntimeDeviceID       string         `json:"runtime_device_id"`
	Name                  string         `json:"name"`
	Status                string         `json:"status"`
	EffectiveAvailability string         `json:"effective_availability"`
	Revision              int            `json:"revision"`
	AppID                 string         `json:"app_id,omitempty"`
	ProviderTenantID      string         `json:"provider_tenant_id,omitempty"`
	CredentialRef         string         `json:"-"`
	CredentialConfigured  bool           `json:"credential_configured"`
	OwnerBound            bool           `json:"owner_bound"`
	HostProjectID         string         `json:"host_project_id"`
	HostWorkspaceID       string         `json:"host_workspace_id"`
	RuntimeWorkspaceID    string         `json:"runtime_workspace_id,omitempty"`
	Config                map[string]any `json:"config,omitempty"`
	LastSeenAt            time.Time      `json:"last_seen_at,omitempty"`
	RetiredAt             time.Time      `json:"retired_at,omitempty"`
	Retired               bool           `json:"retired"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
}

func (item ChannelInstance) ExecutionWorkspaceID() string {
	if item.RuntimeWorkspaceID != "" {
		return item.RuntimeWorkspaceID
	}
	return item.HostWorkspaceID
}

type ChannelEndpoint struct {
	ID         string         `json:"id"`
	InstanceID string         `json:"instance_id"`
	Kind       string         `json:"kind"`
	Enabled    bool           `json:"enabled"`
	Config     map[string]any `json:"config,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

type ChannelPurgePreview struct {
	InstanceID    string `json:"instance_id"`
	Name          string `json:"name"`
	Tasks         int    `json:"tasks"`
	Conversations int    `json:"conversations"`
	Messages      int    `json:"messages"`
	Attachments   int    `json:"attachments"`
}

type ChannelIdentityLink struct {
	ID               string    `json:"id"`
	InstanceID       string    `json:"instance_id"`
	OwnerID          string    `json:"owner_id,omitempty"`
	ProviderTenantID string    `json:"provider_tenant_id,omitempty"`
	ExternalUserID   string    `json:"-"`
	UnionID          string    `json:"-"`
	Role             string    `json:"role"`
	DisplayName      string    `json:"display_name,omitempty"`
	Status           string    `json:"status"`
	LinkedAt         time.Time `json:"linked_at"`
	RevokedAt        time.Time `json:"revoked_at,omitempty"`
}

type ChannelConversation struct {
	ID                  string    `json:"id"`
	InstanceID          string    `json:"instance_id"`
	EndpointID          string    `json:"endpoint_id"`
	ScopeKeyVersion     int       `json:"scope_key_version"`
	ScopeKey            string    `json:"-"`
	ExternalChatID      string    `json:"-"`
	ExternalSenderID    string    `json:"-"`
	DisplayName         string    `json:"display_name"`
	OwnerIdentityLinkID string    `json:"owner_identity_link_id,omitempty"`
	HostTaskID          string    `json:"host_task_id"`
	Status              string    `json:"status"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type ChannelSession struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversation_id"`
	Generation     int       `json:"generation"`
	Mode           string    `json:"mode"`
	Status         string    `json:"status"`
	InboundCursor  int64     `json:"inbound_cursor"`
	OutboundCursor int64     `json:"outbound_cursor"`
	StartedAt      time.Time `json:"started_at"`
	ClosedAt       time.Time `json:"closed_at,omitempty"`
}

type ChannelTaskRoute struct {
	ID              string    `json:"id"`
	InstanceID      string    `json:"instance_id"`
	ConversationID  string    `json:"conversation_id"`
	TargetTaskID    string    `json:"target_task_id"`
	State           string    `json:"state"`
	Revision        int       `json:"revision"`
	PendingActionID string    `json:"pending_action_id,omitempty"`
	ActivatedAt     time.Time `json:"activated_at,omitempty"`
	ExitedAt        time.Time `json:"exited_at,omitempty"`
	ExitReason      string    `json:"exit_reason,omitempty"`
}

type ChannelDestination struct {
	ExternalChatID string    `json:"-"`
	ConversationID string    `json:"conversation_id"`
	InstanceID     string    `json:"instance_id"`
	InstanceName   string    `json:"instance_name"`
	ProviderKey    string    `json:"provider_key"`
	EndpointKind   string    `json:"endpoint_kind"`
	DisplayName    string    `json:"display_name"`
	Status         string    `json:"status"`
	RouteID        string    `json:"route_id,omitempty"`
	RouteRevision  int       `json:"route_revision,omitempty"`
	TargetTaskID   string    `json:"target_task_id,omitempty"`
	TargetTaskCode string    `json:"target_task_code,omitempty"`
	TargetTaskName string    `json:"target_task_name,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type ChannelContact struct {
	IdentityLinkID    string    `json:"identity_link_id"`
	DisplayName       string    `json:"display_name"`
	Role              string    `json:"role"`
	CollaborationRole string    `json:"collaboration_role,omitempty"`
	IsBot             bool      `json:"is_bot"`
	LastSeenAt        time.Time `json:"last_seen_at"`
}

type ChannelGroupMember struct {
	IdentityLinkID string    `json:"identity_link_id"`
	DisplayName    string    `json:"display_name"`
	IsBot          bool      `json:"is_bot"`
	Source         string    `json:"source"`
	IsSelf         bool      `json:"is_self,omitempty"`
	LastSeenAt     time.Time `json:"last_seen_at,omitempty"`
}

type ChannelSubscription struct {
	ID             string         `json:"id"`
	InstanceID     string         `json:"instance_id"`
	ConversationID string         `json:"conversation_id"`
	RouteID        string         `json:"route_id,omitempty"`
	SourceTaskID   string         `json:"source_task_id,omitempty"`
	Kind           string         `json:"kind"`
	FilterVersion  int            `json:"filter_version"`
	Filter         map[string]any `json:"filter,omitempty"`
	SourceCursor   int64          `json:"source_cursor"`
	State          string         `json:"state"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

type ChannelPendingAction struct {
	ID                  string         `json:"id"`
	InstanceID          string         `json:"instance_id"`
	ConversationID      string         `json:"conversation_id"`
	ActorIdentityLinkID string         `json:"actor_identity_link_id"`
	Operation           string         `json:"operation"`
	TargetType          string         `json:"target_type"`
	TargetID            string         `json:"target_id,omitempty"`
	Intent              map[string]any `json:"intent"`
	Preview             map[string]any `json:"preview"`
	Precondition        map[string]any `json:"precondition"`
	PreconditionHash    string         `json:"-"`
	Status              string         `json:"status"`
	ProviderMessageID   string         `json:"-"`
	ExpiresAt           time.Time      `json:"expires_at"`
	ConsumedAt          time.Time      `json:"consumed_at,omitempty"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
}

type ChannelInboxReceipt struct {
	ID                string         `json:"id"`
	InstanceID        string         `json:"instance_id"`
	ExternalEventID   string         `json:"external_event_id"`
	EventType         string         `json:"event_type"`
	PayloadDigest     string         `json:"payload_digest"`
	NormalizedPayload map[string]any `json:"normalized_payload"`
	State             string         `json:"state"`
	LeaseID           string         `json:"-"`
	LeaseUntil        time.Time      `json:"lease_until,omitempty"`
	ConversationID    string         `json:"conversation_id,omitempty"`
	AHAMessageID      string         `json:"aha_message_id,omitempty"`
	Outcome           string         `json:"outcome,omitempty"`
	OccurredAt        time.Time      `json:"occurred_at"`
	ReceivedAt        time.Time      `json:"received_at"`
	ProcessedAt       time.Time      `json:"processed_at,omitempty"`
}

type ChannelMention struct {
	Key            string `json:"key,omitempty"`
	FeishuBotAppID string `json:"feishu_bot_app_id,omitempty"` // Verified raw bot Open ID, scoped to this app.
	ExternalUserID string `json:"external_user_id"`
	DisplayName    string `json:"display_name"`
	IsBot          bool   `json:"is_bot"`
}

type ChannelReplySender struct {
	DisplayName string `json:"display_name,omitempty"`
	IsBot       bool   `json:"is_bot,omitempty"`
}

type ChannelReplyResource struct {
	Type     string `json:"type"`
	FileName string `json:"file_name,omitempty"`
}

type ChannelReplyContext struct {
	ParentMessageID string                 `json:"parent_message_id,omitempty"`
	RootMessageID   string                 `json:"root_message_id,omitempty"`
	ThreadID        string                 `json:"thread_id,omitempty"`
	MessageType     string                 `json:"message_type,omitempty"`
	Sender          ChannelReplySender     `json:"sender,omitempty"`
	Content         string                 `json:"content,omitempty"`
	Resources       []ChannelReplyResource `json:"resources,omitempty"`
	Status          string                 `json:"status"`
	ErrorCode       string                 `json:"error_code,omitempty"`
}

// FeishuWake identifies a structured bot mention. Only the core may
// promote it to MentionedBot after checking the current group binding.
type FeishuWake struct {
	BindingID string `json:"binding_id,omitempty"` // Stamped by the core on acceptance.
	AppID     string `json:"app_id"`
	BotID     string `json:"bot_id"`
}

func (e ChannelInboundEnvelope) GroupMention() bool { return e.MentionedBot || e.MentionedOwner }

type ChannelInboundEnvelope struct {
	FeishuWake        *FeishuWake          `json:"feishu_wake,omitempty"`
	SchemaVersion     int                  `json:"schema_version"`
	RequestID         string               `json:"request_id"`
	InstanceID        string               `json:"instance_id"`
	ExternalEventID   string               `json:"external_event_id"`
	EventType         string               `json:"event_type"`
	OccurredAt        time.Time            `json:"occurred_at"`
	ChatType          string               `json:"chat_type"`
	ExternalChatID    string               `json:"external_chat_id"`
	ExternalSenderID  string               `json:"external_sender_id"`
	ExternalMessageID string               `json:"external_message_id"`
	Content           string               `json:"content"`
	ChatDisplayName   string               `json:"chat_display_name,omitempty"`
	SenderDisplayName string               `json:"sender_display_name,omitempty"`
	ThreadID          string               `json:"thread_id,omitempty"`
	RootID            string               `json:"root_id,omitempty"`
	SenderType        string               `json:"sender_type,omitempty"`
	SenderIsBot       bool                 `json:"sender_is_bot,omitempty"`
	Mentions          []ChannelMention     `json:"mentions,omitempty"`
	MentionedOwner    bool                 `json:"mentioned_owner,omitempty"`
	MentionedBot      bool                 `json:"mentioned_bot"`
	ReplyContext      *ChannelReplyContext `json:"reply_context,omitempty"`
	Resources         []map[string]any     `json:"resources,omitempty"`
	CardAction        map[string]any       `json:"card_action,omitempty"`
	MenuAction        map[string]any       `json:"menu_action,omitempty"`
}

type TaskChannelTopic struct {
	ThreadID       string    `json:"thread_id"`
	SenderName     string    `json:"sender_name,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	LastActivityAt time.Time `json:"last_activity_at"`
	InboundCount   int       `json:"inbound_count"`
	OutboundCount  int       `json:"outbound_count"`
}

type ChannelSourceEvent struct {
	Sequence           int64          `json:"sequence"`
	ID                 string         `json:"id"`
	SourceKey          string         `json:"source_key"`
	SourceRevision     int            `json:"source_revision"`
	TaskID             string         `json:"task_id"`
	RoundID            string         `json:"round_id,omitempty"`
	TurnID             string         `json:"turn_id,omitempty"`
	ConversationItemID string         `json:"conversation_item_id,omitempty"`
	EventClass         string         `json:"event_class"`
	EventType          string         `json:"event_type"`
	SemanticPayload    map[string]any `json:"semantic_payload"`
	OccurredAt         time.Time      `json:"occurred_at"`
}

type ChannelConversationSummary struct {
	ID                    string                 `json:"id"`
	EndpointKind          string                 `json:"endpoint_kind"`
	DisplayName           string                 `json:"display_name"`
	Status                string                 `json:"status"`
	BoundTaskID           string                 `json:"bound_task_id,omitempty"`
	BoundTaskCode         string                 `json:"bound_task_code,omitempty"`
	BoundTaskTitle        string                 `json:"bound_task_title,omitempty"`
	InboundCount          int                    `json:"inbound_count"`
	OutboundCount         int                    `json:"outbound_count"`
	LastInboundAt         string                 `json:"last_inbound_at,omitempty"`
	LastInboundState      string                 `json:"last_inbound_state,omitempty"`
	LastInboundOutcome    string                 `json:"last_inbound_outcome,omitempty"`
	LastMentionInbound    *ChannelInboundSummary `json:"last_mention_inbound,omitempty"`
	LastNonMentionInbound *ChannelInboundSummary `json:"last_non_mention_inbound,omitempty"`
	Group                 *FeishuGroup           `json:"group,omitempty"`
	// GroupAccess is the group digital human's per-group access. It is set on
	// every group conversation; ManagedByTask marks a group an ordinary Task
	// is bound to, whose Task then owns Workspace and knowledge.
	GroupAccess       *ChannelGroupAccess `json:"group_access,omitempty"`
	NotInBotGroupList bool                `json:"not_in_bot_group_list,omitempty"`
	LastOutboundAt    string              `json:"last_outbound_at,omitempty"`
	LastOutboundState string              `json:"last_outbound_state,omitempty"`
	LastOutboundError string              `json:"last_outbound_error,omitempty"`
}

// ChannelGroupAccess is one group's read-only business Workspace and its
// project-knowledge switch, as shown to the owner. The zero value is the
// default: no business Workspace, knowledge off. WorkspaceAvailable is false
// when a saved Workspace is gone or no longer selectable; the group then reads
// no business code and no knowledge until the owner picks again.
type ChannelGroupAccess struct {
	ChatID             string `json:"chat_id"`
	WorkspaceID        string `json:"workspace_id"`
	WorkspaceName      string `json:"workspace_name,omitempty"`
	ProjectID          string `json:"project_id,omitempty"`
	ProjectName        string `json:"project_name,omitempty"`
	Transport          string `json:"transport,omitempty"`
	KnowledgeEnabled   bool   `json:"knowledge_enabled"`
	WorkspaceAvailable bool   `json:"workspace_available"`
	ManagedByTask      bool   `json:"managed_by_task,omitempty"`
	UpdatedAt          string `json:"updated_at,omitempty"`
}

// ChannelGroupWorkspaceOption is one Workspace a group may select.
type ChannelGroupWorkspaceOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Transport   string `json:"transport"`
	Locality    string `json:"locality,omitempty"`
}

// ChannelGroupWorkspaceSelectable reports whether a group digital human may
// read workspace as its business Workspace: a writable-here Workspace of an
// ordinary business Project. Channel, system (pet) and knowledge-library
// Projects are infrastructure, and a read-only mirror of another device's
// Workspace cannot run a Turn here.
func ChannelGroupWorkspaceSelectable(project Project, workspace Workspace) bool {
	if workspace.ID == "" || workspace.ProjectID != project.ID || workspace.ReadOnly || workspace.SystemBuiltIn {
		return false
	}
	if workspace.ChannelInstanceID != "" || IsSystemManagedProject(project) || project.ProjectType == "knowledge" {
		return false
	}
	return workspace.RootPath != ""
}

type ChannelInboundSummary struct {
	At      string `json:"at"`
	State   string `json:"state"`
	Outcome string `json:"outcome,omitempty"`
}

const (
	FeishuTopicWakeFull    = "full"
	FeishuTopicWakeMention = "mention"
)

type FeishuGroup struct {
	ChatID             string `json:"chat_id"`
	DisplayName        string `json:"display_name,omitempty"`
	ReceiveAllMessages bool   `json:"receive_all_messages"`
	WakeOnOwnerMention bool   `json:"wake_on_owner_mention"`
	TopicWakeMode      string `json:"topic_wake_mode"`
	UpdatedAt          string `json:"updated_at,omitempty"`
	UpdatedBy          string `json:"updated_by,omitempty"`
}

const ChannelOutreachOwnerRequest = "owner_request"

type ChannelDelivery struct {
	CheckFeishuWebhook bool `json:"-"`

	ID                  string            `json:"id"`
	InstanceID          string            `json:"instance_id"`
	ConversationID      string            `json:"conversation_id"`
	SubscriptionID      string            `json:"subscription_id,omitempty"`
	SourceEventSequence int64             `json:"source_event_sequence"`
	StreamSequence      int64             `json:"stream_sequence"`
	ReplayGeneration    int               `json:"replay_generation"`
	ReplayOfID          string            `json:"replay_of_id,omitempty"`
	IdempotencyKey      string            `json:"idempotency_key"`
	CoalesceKey         string            `json:"coalesce_key,omitempty"`
	PayloadVersion      int               `json:"payload_version"`
	SemanticPayload     map[string]any    `json:"semantic_payload"`
	Target              map[string]string `json:"target,omitempty"`
	State               string            `json:"state"`
	Attempts            int               `json:"attempts"`
	FirstAttemptAt      time.Time         `json:"first_attempt_at,omitempty"`
	AvailableAt         time.Time         `json:"available_at"`
	LeaseID             string            `json:"lease_id,omitempty"`
	LeaseUntil          time.Time         `json:"lease_until,omitempty"`
	ProviderMessageID   string            `json:"provider_message_id,omitempty"`
	LastErrorCode       string            `json:"last_error_code,omitempty"`
	// OutcomeCertainty distinguishes provider acceptance from client receipt.
	// "provider_accepted" means the provider created or updated the message and
	// returned an ID; it does not prove the recipient's client displayed it.
	// Failures use "confirmed_failure" or "unknown".
	OutcomeCertainty string    `json:"outcome_certainty,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	// DeliveredAt is the provider-acceptance timestamp, not a client delivery
	// receipt.
	DeliveredAt time.Time `json:"delivered_at,omitempty"`
}

// ChannelOutboxHealth is a sanitized, per-instance summary of the outbound
// delivery queue. It contains counters, timestamps and error codes only;
// message payloads and credentials never cross this boundary.
type ChannelOutboxHealth struct {
	InstanceID                 string    `json:"instance_id"`
	Pending                    int       `json:"pending"`
	StuckPending               int       `json:"stuck_pending"`
	QueuedPending              int       `json:"queued_pending"`
	AttemptedPending           int       `json:"attempted_pending"`
	OldestPendingAt            time.Time `json:"oldest_pending_at,omitempty"`
	OldestUnattemptedPendingAt time.Time `json:"oldest_unattempted_pending_at,omitempty"`
	OldestQueuedPendingAt      time.Time `json:"oldest_queued_pending_at,omitempty"`
	OldestAttemptedPendingAt   time.Time `json:"oldest_attempted_pending_at,omitempty"`
	ExpiredLeases              int       `json:"expired_leases"`
	OldestExpiredLeaseAt       time.Time `json:"oldest_expired_lease_at,omitempty"`
	DeadLetter                 int       `json:"dead_letter"`
	LastErrorCode              string    `json:"last_error_code,omitempty"`
}

type ChannelDeliveryAttempt struct {
	Transport         string    `json:"transport,omitempty"`
	AppError          string    `json:"app_error,omitempty"`
	ID                string    `json:"id"`
	DeliveryID        string    `json:"delivery_id"`
	AttemptNo         int       `json:"attempt_no"`
	LeaseID           string    `json:"-"`
	Outcome           string    `json:"outcome"`
	ErrorCode         string    `json:"error_code,omitempty"`
	RetryAfterMS      int64     `json:"retry_after_ms,omitempty"`
	ProviderRequestID string    `json:"provider_request_id,omitempty"`
	StartedAt         time.Time `json:"started_at"`
	FinishedAt        time.Time `json:"finished_at,omitempty"`
}

type ChannelServiceCapability struct {
	ID             string    `json:"id"`
	PluginID       string    `json:"plugin_id"`
	InstanceID     string    `json:"instance_id"`
	TokenHash      string    `json:"-"`
	TokenSecretRef string    `json:"-"`
	Scopes         []string  `json:"scopes"`
	Status         string    `json:"status"`
	IssuedAt       time.Time `json:"issued_at"`
	ExpiresAt      time.Time `json:"expires_at"`
	// TTLSeconds is the lifetime granted at issuance. Authenticated use slides
	// ExpiresAt forward by this amount so a live plugin keeps its capability.
	TTLSeconds    int       `json:"ttl_seconds,omitempty"`
	LastUsedAt    time.Time `json:"last_used_at,omitempty"`
	RevokedAt     time.Time `json:"revoked_at,omitempty"`
	RotatedFromID string    `json:"rotated_from_id,omitempty"`
}

type ChannelHandoff struct {
	ID                      string         `json:"id"`
	InstanceID              string         `json:"instance_id"`
	OriginConversationID    string         `json:"origin_conversation_id"`
	OriginInboxID           string         `json:"origin_inbox_id"`
	RequesterIdentityLinkID string         `json:"requester_identity_link_id"`
	OwnerConversationID     string         `json:"owner_conversation_id,omitempty"`
	Summary                 string         `json:"summary"`
	Details                 string         `json:"details,omitempty"`
	Source                  map[string]any `json:"source,omitempty"`
	State                   string         `json:"state"`
	Decision                string         `json:"decision,omitempty"`
	AcceptedActionID        string         `json:"accepted_action_id,omitempty"`
	CreatedTaskID           string         `json:"created_task_id,omitempty"`
	CreatedAt               time.Time      `json:"created_at"`
	UpdatedAt               time.Time      `json:"updated_at"`
	ResolvedAt              time.Time      `json:"resolved_at,omitempty"`
}

type ChannelPluginCommand struct {
	ID             string         `json:"id"`
	InstanceID     string         `json:"instance_id"`
	Kind           string         `json:"kind"`
	IdempotencyKey string         `json:"idempotency_key"`
	Payload        map[string]any `json:"payload"`
	Progress       map[string]any `json:"progress,omitempty"`
	State          string         `json:"state"`
	Attempts       int            `json:"attempts"`
	AvailableAt    time.Time      `json:"available_at"`
	LeaseID        string         `json:"lease_id,omitempty"`
	LeaseUntil     time.Time      `json:"lease_until,omitempty"`
	Result         map[string]any `json:"result,omitempty"`
	LastErrorCode  string         `json:"last_error_code,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	CompletedAt    time.Time      `json:"completed_at,omitempty"`
}

type ChannelOnboardingSession struct {
	ID                    string    `json:"id"`
	InstanceID            string    `json:"instance_id"`
	OwnerSessionID        string    `json:"-"`
	Mode                  string    `json:"mode"`
	RegistrationCommandID string    `json:"registration_command_id"`
	VerificationURLRef    string    `json:"-"`
	VerificationURL       string    `json:"verification_url,omitempty"`
	Status                string    `json:"status"`
	Step                  string    `json:"step"`
	SecretStageRef        string    `json:"-"`
	ScannerExternalUserID string    `json:"-"`
	ExpiresAt             time.Time `json:"expires_at"`
	ConsumedAt            time.Time `json:"consumed_at,omitempty"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

type ChannelOnboardingPermission struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
	Sensitive   bool   `json:"sensitive,omitempty"`
	Enabled     bool   `json:"enabled"`
}

type ChannelOnboardingOptions struct {
	Mode                     string                        `json:"mode"`
	PermissionCatalogVersion int                           `json:"permission_catalog_version"`
	Permissions              []ChannelOnboardingPermission `json:"permissions"`
}
