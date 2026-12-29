package channel

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/agentapi"
	"github.com/ChinaKai/AHA2/internal/app"
	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/store"
	workspacepkg "github.com/ChinaKai/AHA2/internal/workspace"
)

type SecretStore interface {
	Get(string) (string, bool)
	PutMany(map[string]string) error
	DeleteMany([]string) error
}

type Service struct {
	hookTransport      http.RoundTripper
	deliveryProviders  map[string]DeliveryProvider
	store              *store.Store
	application        *app.Service
	secrets            SecretStore
	pluginsRoot        string
	instancesRoot      string
	runtimeDeviceID    string
	logger             *slog.Logger
	now                func() time.Time
	createMu           sync.Mutex
	capabilityTouchMu  sync.Mutex
	capabilityTouches  map[string]time.Time
	runtimeWorkspaceMu sync.RWMutex
	scopeKeyMu         sync.Mutex
	pluginRefreshMu    sync.Mutex
	pluginsRefreshedAt time.Time
	wakeInbound        chan struct{}
	processMu          sync.Mutex
	processes          map[string]*managedPluginProcess
	processRetry       map[string]time.Time
	processFailures    map[string]int
	runtimeBaseURL     string
	runCtx             context.Context
	claudeNativeAuth   func(ctx context.Context, workspaceID string) (available bool, detail string)
	// beforeFinishedPrivateChatRelease runs between reading a finished Task's
	// private chat binding and releasing it. Tests use it to put terminal
	// cleanup or an Owner rebinding in that gap; it is nil otherwise.
	beforeFinishedPrivateChatRelease func()
}

var (
	ErrCapabilityInvalid = errors.New("capability_invalid")
	ErrCapabilityScope   = errors.New("capability_scope_denied")
)

const (
	capabilityTouchInterval = 2 * time.Minute
	maxCapabilityTouches    = 4096
)

type RuntimeClaims struct {
	CapabilityID string
	PluginID     string
	InstanceID   string
	Scopes       map[string]bool
	ExpiresAt    time.Time
}

type ActionPreviewInput struct {
	Operation string         `json:"operation"`
	TargetID  string         `json:"target_id,omitempty"`
	Intent    map[string]any `json:"intent,omitempty"`
	// InboundReceiptID names the Owner private-chat message the action answers.
	// It is required when the Turn holds messages from several sources.
	InboundReceiptID string `json:"inbound_receipt_id,omitempty"`
}

type AgentOutreachInput struct {
	RequestID string `json:"request_id"`
	Purpose   string `json:"purpose"`
	// ConversationID names the target group. It is required when the Task is
	// bound to more than one group.
	ConversationID         string   `json:"conversation_id,omitempty"`
	Message                string   `json:"message"`
	MentionIdentityLinkIDs []string `json:"mention_identity_link_ids"`
	AttachmentIDs          []string `json:"attachment_ids,omitempty"`
	ThreadAnchorReceiptID  string   `json:"thread_anchor_receipt_id,omitempty"`
}

type OwnerChannelOutreachInput struct {
	RequestID              string   `json:"request_id"`
	ConversationID         string   `json:"conversation_id,omitempty"`
	Message                string   `json:"message"`
	MentionIdentityLinkIDs []string `json:"mention_identity_link_ids"`
	AttachmentIDs          []string `json:"attachment_ids"`
	ThreadAnchorReceiptID  string   `json:"thread_anchor_receipt_id,omitempty"`
}

type AgentChannelReplyInput struct {
	RequestID        string   `json:"request_id"`
	InboundReceiptID string   `json:"inbound_receipt_id"`
	Message          string   `json:"message"`
	AttachmentIDs    []string `json:"attachment_ids,omitempty"`
	// MentionIdentityLinkIDs are extra people to @ in a group reply, besides
	// the message's sender, who is always mentioned.
	MentionIdentityLinkIDs []string `json:"mention_identity_link_ids,omitempty"`
}

type Config struct {
	FeishuWebhookTransport http.RoundTripper
	// DeliveryProviders overrides the built-in provider delivery adapters when
	// non-nil. Leave nil for standard assembly (DefaultDeliveryProviders); pass
	// a non-nil empty slice to disable built-in adapters in wiring tests.
	DeliveryProviders []DeliveryProvider
	Store             *store.Store
	App               *app.Service
	Secrets           SecretStore
	DataDir           string
	PluginsRoot       string
	Logger            *slog.Logger
	RuntimeDevice     string
	// ClaudeNativeAuth reports whether workspaceID can authenticate the Claude
	// Code native runtime right now. It is injected so the channel service can
	// reuse the workspace login probe without importing the workspace package.
	// detail is a short, redacted explanation used when the answer is false.
	// A nil probe means "cannot verify", which runtime selection treats as
	// unavailable.
	ClaudeNativeAuth func(ctx context.Context, workspaceID string) (available bool, detail string)
}

func New(config Config) *Service {
	pluginsRoot := config.PluginsRoot
	if pluginsRoot == "" {
		pluginsRoot = filepath.Join(config.DataDir, "plugins", "channels")
	}
	device := strings.TrimSpace(config.RuntimeDevice)
	if device == "" {
		digest := sha256.Sum256([]byte(filepath.Clean(config.DataDir)))
		device = "local-" + hex.EncodeToString(digest[:6])
	}
	logger := config.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		hookTransport:     config.FeishuWebhookTransport,
		deliveryProviders: indexDeliveryProviders(config.DeliveryProviders),
		store:             config.Store, application: config.App, secrets: config.Secrets, pluginsRoot: pluginsRoot,
		instancesRoot: filepath.Join(config.DataDir, "channels", "instances"), runtimeDeviceID: device,
		logger: logger, now: time.Now, wakeInbound: make(chan struct{}, 1), processes: map[string]*managedPluginProcess{}, processRetry: map[string]time.Time{}, processFailures: map[string]int{},
		claudeNativeAuth: config.ClaudeNativeAuth,
	}
}

func (s *Service) Start(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	s.processMu.Lock()
	s.runCtx = ctx
	s.processMu.Unlock()
	if err := s.store.SkipEphemeralMenuCards(ctx, s.now().UTC()); err != nil {
		s.logger.Warn("skip stale channel menu cards failed", "error", err)
	}
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var lastListeningPrune time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-s.wakeInbound:
			}
			if err := s.reconcileTerminalTaskRoutes(ctx); err != nil && !errors.Is(err, context.Canceled) {
				s.logger.Warn("channel terminal route cleanup failed", "error", err)
			}
			if err := s.processInboundBatch(ctx); err != nil && !errors.Is(err, context.Canceled) {
				s.logger.Warn("channel inbound processing failed", "error", err)
			}
			if err := s.maintainGroupScheduling(ctx, &lastListeningPrune); err != nil && !errors.Is(err, context.Canceled) {
				s.logger.Warn("channel group maintenance failed", "error", err)
			}
			s.reconcileProcesses(ctx)
		}
	}()
}

func (s *Service) SetRuntimeBaseURL(value string) {
	s.processMu.Lock()
	s.runtimeBaseURL = strings.TrimRight(strings.TrimSpace(value), "/")
	s.processMu.Unlock()
}

func (s *Service) RefreshPlugins(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	s.pluginRefreshMu.Lock()
	defer s.pluginRefreshMu.Unlock()
	err := Discover(ctx, s.store, s.pluginsRoot, s.now().UTC())
	if err == nil {
		s.pluginsRefreshedAt = s.now().UTC()
	}
	return err
}

func (s *Service) Providers(ctx context.Context) ([]domain.ChannelPlugin, error) {
	s.pluginRefreshMu.Lock()
	stale := s.pluginsRefreshedAt.IsZero() || s.now().UTC().Sub(s.pluginsRefreshedAt) >= 5*time.Second
	s.pluginRefreshMu.Unlock()
	if stale {
		if err := s.RefreshPlugins(ctx); err != nil {
			s.logger.Warn("channel plugin discovery failed", "error", err)
		}
	}
	return s.store.ChannelPlugins(ctx)
}

func (s *Service) Instances(ctx context.Context, ownerID string) ([]domain.ChannelInstance, error) {
	return s.store.ChannelInstances(ctx, ownerID)
}

func (s *Service) Instance(ctx context.Context, ownerID, id string) (domain.ChannelInstance, []domain.ChannelEndpoint, error) {
	item, err := s.store.ChannelInstance(ctx, id)
	if err != nil || item.OwnerID != ownerID {
		if err == nil {
			err = sql.ErrNoRows
		}
		return domain.ChannelInstance{}, nil, err
	}
	endpoints, err := s.store.ChannelEndpoints(ctx, id)
	return item, endpoints, err
}

func (s *Service) reconcileTerminalTaskRoutes(ctx context.Context) error {
	routes, err := s.store.TerminalChannelTaskRoutes(ctx)
	if err != nil {
		return err
	}
	for _, route := range routes {
		if err := s.store.ExitTerminalChannelTaskRoute(ctx, route.ID, route.TargetTaskID, s.now().UTC()); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				s.logger.Warn("terminal channel route cleanup failed", "route_id", route.ID, "task_id", route.TargetTaskID, "error", err)
			}
			continue
		}
		s.adoptLatestReusableChannelTask(ctx, route.ConversationID, route.TargetTaskID)
	}
	return nil
}

// adoptLatestReusableChannelTask moves the conversation's default host to the
// most recently bound non-terminal channel-owned Task after an unbind. The
// excluded Task is the one the caller just released, so an unbind never
// immediately re-selects itself. When no reusable channel Task remains, the
// host pointer stays in place and the normal continuation path applies.
func (s *Service) adoptLatestReusableChannelTask(ctx context.Context, conversationID, excludeTaskID string) {
	if strings.TrimSpace(conversationID) == "" {
		return
	}
	taskID, err := s.store.LatestReusableChannelTask(ctx, conversationID, excludeTaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		s.logger.Warn("channel fallback lookup failed", "conversation_id", conversationID, "error", err)
		return
	}
	if err := s.store.AdoptChannelConversationHost(ctx, conversationID, taskID, s.now().UTC()); err != nil {
		s.logger.Warn("channel fallback adoption failed", "conversation_id", conversationID, "task_id", taskID, "error", err)
	}
}

// TaskChannelRoutes lists the destinations the Owner can bind and every
// active route of the Task, in binding order.
func (s *Service) TaskChannelRoutes(ctx context.Context, ownerID, taskID string) ([]domain.ChannelDestination, []domain.ChannelTaskRoute, error) {
	task, err := s.store.Task(ctx, taskID)
	if err != nil || task.ReadOnly || s.store.IsManagedChannelTask(ctx, taskID) {
		if err == nil {
			err = fmt.Errorf("task is not eligible for a primary channel")
		}
		return nil, nil, err
	}
	destinations, err := s.store.ChannelDestinations(ctx, ownerID)
	if err != nil {
		return nil, nil, err
	}
	routes, err := s.store.ActiveChannelTaskRoutesForTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	// Routes on another Owner's instances are never listed, even when their
	// destination is no longer selectable (disabled instance, archived group).
	owners := map[string]bool{}
	for _, route := range routes {
		owned, seen := owners[route.InstanceID]
		if !seen {
			instance, instanceErr := s.store.ChannelInstance(ctx, route.InstanceID)
			owned = instanceErr == nil && instance.OwnerID == ownerID
			owners[route.InstanceID] = owned
		}
		if !owned {
			return nil, nil, fmt.Errorf("task channel route belongs to another owner")
		}
	}
	return destinations, routes, nil
}

// ownerTaskRoute resolves the route an Owner panel action targets. An
// explicit conversation must be one of the Task's routes; without one the
// Task's only route is used and several routes are refused.
func (s *Service) ownerTaskRoute(ctx context.Context, ownerID, taskID, conversationID string) (domain.ChannelTaskRoute, domain.ChannelDestination, error) {
	route, _, err := s.store.ResolveTaskChannelRoute(ctx, taskID, conversationID, false)
	if err != nil {
		return domain.ChannelTaskRoute{}, domain.ChannelDestination{}, err
	}
	destination, err := s.store.ChannelDestination(ctx, ownerID, route.ConversationID)
	if err != nil {
		return domain.ChannelTaskRoute{}, domain.ChannelDestination{}, err
	}
	return route, destination, nil
}

func (s *Service) OwnerTaskChannelContacts(ctx context.Context, ownerID, taskID, conversationID string) ([]domain.ChannelContact, error) {
	route, destination, err := s.ownerTaskRoute(ctx, ownerID, taskID, conversationID)
	if err != nil {
		return nil, err
	}
	if destination.EndpointKind != domain.ChannelEndpointGroupDigitalHuman {
		return []domain.ChannelContact{}, nil
	}
	return s.store.TaskChannelContacts(ctx, taskID, route.InstanceID, route.ConversationID)
}

func (s *Service) OwnerTaskChannelMembers(ctx context.Context, ownerID, taskID, conversationID string) ([]domain.ChannelGroupMember, error) {
	route, destination, err := s.ownerTaskRoute(ctx, ownerID, taskID, conversationID)
	if err != nil {
		return nil, err
	}
	if destination.EndpointKind != domain.ChannelEndpointGroupDigitalHuman {
		return []domain.ChannelGroupMember{}, nil
	}
	return s.store.ChannelMembersForConversation(ctx, route.InstanceID, route.ConversationID)
}

func (s *Service) OwnerTaskChannelTopics(ctx context.Context, ownerID string, route domain.ChannelTaskRoute) ([]domain.TaskChannelTopic, error) {
	destination, err := s.store.ChannelDestination(ctx, ownerID, route.ConversationID)
	if err != nil {
		return nil, err
	}
	if destination.ProviderKey != "feishu" || destination.EndpointKind != domain.ChannelEndpointGroupDigitalHuman || destination.RouteID != route.ID {
		return []domain.TaskChannelTopic{}, nil
	}
	return s.store.TaskChannelTopics(ctx, route)
}

// SetOwnerTaskChannelContacts replaces one group's contacts. A non-empty
// expectedRouteID is the binding the form was drawn for; a save from before
// an unbind and rebind of the same group is refused instead of landing on the
// new binding.
func (s *Service) SetOwnerTaskChannelContacts(ctx context.Context, ownerID, taskID, conversationID, expectedRouteID string, contacts []store.TaskChannelContactInput) ([]domain.ChannelContact, error) {
	route, destination, err := s.ownerTaskRoute(ctx, ownerID, taskID, conversationID)
	if err != nil {
		return nil, err
	}
	if expectedRouteID != "" && route.ID != expectedRouteID {
		return nil, store.ErrContactsRouteChanged
	}
	if destination.EndpointKind != domain.ChannelEndpointGroupDigitalHuman {
		return nil, fmt.Errorf("task channel is not a group chat")
	}
	// The early check gives a quick answer; the store repeats it in the
	// transaction that writes, which is the one that counts.
	if err := s.store.ReplaceTaskChannelContactsOnRoute(ctx, taskID, route.InstanceID, route.ConversationID, expectedRouteID, contacts, s.now().UTC()); err != nil {
		return nil, err
	}
	return s.store.TaskChannelContacts(ctx, taskID, route.InstanceID, route.ConversationID)
}

func (s *Service) RefreshOwnerTaskChannelMembers(ctx context.Context, ownerID, taskID, conversationID string) (domain.ChannelPluginCommand, error) {
	route, destination, err := s.ownerTaskRoute(ctx, ownerID, taskID, conversationID)
	if err != nil {
		return domain.ChannelPluginCommand{}, err
	}
	if destination.EndpointKind != domain.ChannelEndpointGroupDigitalHuman {
		return domain.ChannelPluginCommand{}, fmt.Errorf("task channel is not a group chat")
	}
	conversation, err := s.store.ChannelConversation(ctx, route.ConversationID)
	if err != nil || strings.TrimSpace(conversation.ExternalChatID) == "" {
		return domain.ChannelPluginCommand{}, fmt.Errorf("group chat destination is unavailable")
	}
	return s.enqueueChannelMemberSync(ctx, route, conversation)
}

func (s *Service) enqueueChannelMemberSync(ctx context.Context, route domain.ChannelTaskRoute, conversation domain.ChannelConversation) (domain.ChannelPluginCommand, error) {
	return s.EnqueueCommand(ctx, route.InstanceID, "sync_chat_members", domain.NewID("channel_member_sync"), map[string]any{
		"conversation_id":  conversation.ID,
		"external_chat_id": conversation.ExternalChatID,
	})
}

// BindTaskChannelOptions carries the Owner confirmations for a bind.
type BindTaskChannelOptions struct {
	// ExpectedOccupantTaskID is the Task the Owner saw on the conversation
	// ("" when it was free). nil is the legacy request without a takeover
	// precondition.
	ExpectedOccupantTaskID *string
	// ReplaceExclusive confirms releasing this Task's previous Owner private
	// chat when another private chat is bound.
	ReplaceExclusive bool
	// ReplaceRouteIDs are the routes the confirmation named; only those are
	// released. nil (an older client) releases nothing that conflicts and
	// asks for a confirmation with the current list instead.
	ReplaceRouteIDs *[]string
	// SharedContextAcknowledged confirms ChannelSharedContextNotice when the
	// Task already has another conversation.
	SharedContextAcknowledged bool
}

type BindTaskChannelResult struct {
	Route          domain.ChannelTaskRoute   `json:"route"`
	PreviousTaskID string                    `json:"previous_task_id,omitempty"`
	Released       []domain.ChannelTaskRoute `json:"released,omitempty"`
	Unchanged      bool                      `json:"unchanged,omitempty"`
}

func confirmedReleases(options BindTaskChannelOptions) *[]string {
	if options.ReplaceRouteIDs != nil {
		return options.ReplaceRouteIDs
	}
	return &[]string{}
}

// BindTaskChannelRoute adds a conversation to the Task. A repeat is
// idempotent, the other conversations stay bound, and a takeover moves only this
// conversation from its previous Task.
func (s *Service) BindTaskChannelRoute(ctx context.Context, ownerID, taskID, conversationID string, options BindTaskChannelOptions) (BindTaskChannelResult, error) {
	task, err := s.store.Task(ctx, taskID)
	if err != nil || task.ReadOnly || s.store.IsManagedChannelTask(ctx, taskID) || !taskRouteEligible(task.Status) {
		return BindTaskChannelResult{}, fmt.Errorf("task is not eligible for a primary channel")
	}
	destination, err := s.store.ChannelDestination(ctx, ownerID, conversationID)
	if err != nil {
		return BindTaskChannelResult{}, fmt.Errorf("channel destination is not available")
	}
	instance, err := s.store.ChannelInstance(ctx, destination.InstanceID)
	if err != nil || (instance.Status != "ready" && instance.Status != "degraded") {
		return BindTaskChannelResult{}, fmt.Errorf("channel destination is not eligible for this task")
	}
	bound, err := s.store.BindOwnerChannelTaskRoute(ctx, store.ChannelRouteBindInput{
		OwnerID: ownerID, TaskID: taskID, ConversationID: conversationID,
		ExpectedOccupantTaskID:    options.ExpectedOccupantTaskID,
		ReplaceExclusive:          options.ReplaceExclusive,
		ConfirmedReleaseRouteIDs:  confirmedReleases(options),
		SharedContextAcknowledged: options.SharedContextAcknowledged,
		RequireSharedContextAck:   true,
		CopyContacts:              true,
	}, s.now().UTC())
	if err != nil {
		return BindTaskChannelResult{}, err
	}
	result := BindTaskChannelResult{Route: bound.Route, PreviousTaskID: bound.PreviousTaskID, Released: bound.Released, Unchanged: bound.Unchanged}
	for _, released := range bound.Released {
		s.adoptLatestReusableChannelTask(ctx, released.ConversationID, taskID)
	}
	if !bound.Unchanged {
		s.publishChannelRoutesChanged(ctx, taskID, bound.PreviousTaskID)
	}
	if !bound.Unchanged && destination.EndpointKind == domain.ChannelEndpointGroupDigitalHuman {
		if conversation, conversationErr := s.store.ChannelConversation(ctx, conversationID); conversationErr == nil {
			_, _ = s.enqueueChannelMemberSync(ctx, bound.Route, conversation)
		}
	}
	return result, nil
}

type channelHandoffItem struct {
	route       domain.ChannelTaskRoute
	destination domain.ChannelDestination
}

// handoffSelection resolves the source Task's routes a handoff would move.
// Every named conversation must be one of the source's active routes on a
// ready instance; without a selection only a single-route source qualifies,
// and a source with several routes reports the choice. Nothing is moved here,
// so a refused selection leaves both Tasks untouched. routeIDs, when given,
// pairs each conversation with the route the Owner picked; a conversation
// whose active route is no longer that one (also when it was bound to the
// source again) refuses the selection.
func (s *Service) handoffSelection(ctx context.Context, ownerID, sourceTaskID string, conversationIDs, routeIDs []string) ([]channelHandoffItem, error) {
	// One reading of the lists for every step: lookups and the route
	// comparison below use the same trimmed group IDs.
	selection, err := NormalizeHandoffSelection(conversationIDs, routeIDs)
	if err != nil {
		return nil, err
	}
	picked := map[string]string{}
	for index, conversationID := range selection.ConversationIDs {
		if selection.RouteIDs != nil {
			picked[conversationID] = selection.RouteIDs[index]
		}
	}
	selected := selection.ConversationIDs
	if len(selected) == 0 {
		route, _, err := s.store.ResolveTaskChannelRoute(ctx, sourceTaskID, "", false)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		selected = []string{route.ConversationID}
	}
	items := make([]channelHandoffItem, 0, len(selected))
	for _, conversationID := range selected {
		sourceRoute, _, err := s.store.ResolveTaskChannelRoute(ctx, sourceTaskID, conversationID, false)
		if err != nil {
			return nil, err
		}
		destination, err := s.store.ChannelDestination(ctx, ownerID, sourceRoute.ConversationID)
		if err != nil || destination.InstanceID != sourceRoute.InstanceID {
			return nil, fmt.Errorf("channel destination is not available")
		}
		instance, err := s.store.ChannelInstance(ctx, destination.InstanceID)
		if err != nil || (instance.Status != "ready" && instance.Status != "degraded") {
			return nil, fmt.Errorf("channel destination is not eligible for this task")
		}
		if want, ok := picked[conversationID]; ok && want != sourceRoute.ID {
			return nil, &store.ChannelRouteError{
				Code: store.ChannelRouteErrorRouteChanged, Message: "来源任务的渠道绑定已变化，没有转移任何渠道，请重新选择",
				Targets: []store.ChannelRouteTarget{{
					RouteID: sourceRoute.ID, ConversationID: sourceRoute.ConversationID, InstanceID: sourceRoute.InstanceID,
					InstanceName: destination.InstanceName, EndpointKind: destination.EndpointKind, DisplayName: destination.DisplayName,
				}},
			}
		}
		items = append(items, channelHandoffItem{route: sourceRoute, destination: destination})
	}
	return items, nil
}

// ValidateTaskChannelHandoff checks a handoff selection before the new Task
// exists, so a missing or stale group choice is refused in place instead of
// after a Task was created. It returns the picks pinned to the routes checked
// here, for HandoffTaskChannelRoute to move exactly those.
func (s *Service) ValidateTaskChannelHandoff(ctx context.Context, ownerID, sourceTaskID string, conversationIDs, routeIDs []string) ([]store.ChannelRouteHandoff, error) {
	items, err := s.handoffSelection(ctx, ownerID, sourceTaskID, conversationIDs, routeIDs)
	if err != nil {
		return nil, err
	}
	picks := make([]store.ChannelRouteHandoff, 0, len(items))
	for _, item := range items {
		picks = append(picks, store.ChannelRouteHandoff{ConversationID: item.route.ConversationID, RouteID: item.route.ID})
	}
	return picks, nil
}

// HandoffTaskChannelRoute lets a newly-created Task inherit conversations of
// another local Task. Only the conversations named in conversationIDs move;
// without a selection the source's only route moves, and a source with
// several routes moves nothing and reports the choice. The whole selection is
// checked first and then moved in one transaction: a group that changed hands
// since the check refuses the handoff and no group moves. Either refusal of a
// changed binding says handoffChangedAfterCreate and names the changed picks.
func (s *Service) HandoffTaskChannelRoute(ctx context.Context, ownerID, sourceTaskID, targetTaskID string, conversationIDs, routeIDs []string) ([]domain.ChannelTaskRoute, error) {
	target, err := s.store.Task(ctx, targetTaskID)
	if err != nil || target.ReadOnly || s.store.IsManagedChannelTask(ctx, targetTaskID) || !taskRouteEligible(target.Status) {
		return nil, fmt.Errorf("task is not eligible for a primary channel")
	}
	// Lists that do not pair up are refused as they are, not as a binding
	// that changed after the check.
	selection, err := NormalizeHandoffSelection(conversationIDs, routeIDs)
	if err != nil {
		return nil, err
	}
	conversationIDs, routeIDs = selection.ConversationIDs, selection.RouteIDs
	items, err := s.handoffSelection(ctx, ownerID, sourceTaskID, conversationIDs, routeIDs)
	if _, isRouteErr := store.IsChannelRouteError(err); isRouteErr && len(routeIDs) > 0 && len(routeIDs) == len(conversationIDs) {
		// The picks were checked and pinned to their routes before the new
		// Task was created, so a refusal now means a picked group changed
		// since. Say that and name only those groups, not the source's other
		// groups as if the choice were still open.
		return nil, s.handoffPicksChanged(ctx, ownerID, sourceTaskID, conversationIDs, routeIDs)
	}
	if err != nil || len(items) == 0 {
		return nil, err
	}
	// The transaction checks each pick's route again, so a group bound
	// again after this check still refuses the whole handoff.
	selected := make([]store.ChannelRouteHandoff, 0, len(items))
	for _, item := range items {
		selected = append(selected, store.ChannelRouteHandoff{ConversationID: item.route.ConversationID, RouteID: item.route.ID})
	}
	moved, err := s.store.TransferOwnerChannelTaskRoutes(ctx, ownerID, sourceTaskID, targetTaskID, selected, s.now().UTC())
	if routeErr, ok := store.IsChannelRouteError(err); ok {
		if routeErr.Code == store.ChannelRouteErrorRouteChanged {
			routeErr.Message = handoffChangedAfterCreate
		}
		// Name the group with the labels the Owner chose from.
		for index, refused := range routeErr.Targets {
			for _, item := range items {
				if item.route.ConversationID == refused.ConversationID {
					routeErr.Targets[index] = store.ChannelRouteTarget{
						RouteID: item.route.ID, ConversationID: item.route.ConversationID, InstanceID: item.route.InstanceID,
						InstanceName: item.destination.InstanceName, EndpointKind: item.destination.EndpointKind, DisplayName: item.destination.DisplayName,
					}
				}
			}
		}
		return nil, routeErr
	}
	if err != nil {
		return nil, err
	}
	s.publishChannelRoutesChanged(ctx, sourceTaskID, targetTaskID)
	for index, route := range moved {
		if items[index].destination.EndpointKind == domain.ChannelEndpointGroupDigitalHuman {
			if conversation, conversationErr := s.store.ChannelConversation(ctx, route.ConversationID); conversationErr == nil {
				_, _ = s.enqueueChannelMemberSync(ctx, route, conversation)
			}
		}
	}
	return moved, nil
}

// handoffChangedAfterCreate is what a handoff refused because a picked
// group's binding changed says. The new Task already exists by then, so it
// says what happened and does not ask to pick again: another create would
// make another Task. Before the create, the selection check still asks to
// choose again.
const handoffChangedAfterCreate = "交接期间渠道绑定已变化，没有转移任何渠道"

// handoffPicksChanged is the refusal for a pinned handoff selection that no
// longer resolves: nothing moved, and the groups named are the picked ones
// whose binding on the source is not the pinned route any more.
func (s *Service) handoffPicksChanged(ctx context.Context, ownerID, sourceTaskID string, conversationIDs, routeIDs []string) error {
	changed := []store.ChannelRouteTarget{}
	seen := map[string]bool{}
	for index, raw := range conversationIDs {
		conversationID, routeID := strings.TrimSpace(raw), strings.TrimSpace(routeIDs[index])
		if conversationID == "" || seen[conversationID] {
			continue
		}
		seen[conversationID] = true
		if current, err := s.store.ActiveChannelTaskRouteForTaskConversation(ctx, sourceTaskID, conversationID); err == nil && current.ID == routeID {
			continue
		}
		target := store.ChannelRouteTarget{RouteID: routeID, ConversationID: conversationID}
		if destination, err := s.store.ChannelDestination(ctx, ownerID, conversationID); err == nil {
			target.InstanceID, target.InstanceName = destination.InstanceID, destination.InstanceName
			target.EndpointKind, target.DisplayName = destination.EndpointKind, destination.DisplayName
		}
		changed = append(changed, target)
	}
	return &store.ChannelRouteError{
		Code: store.ChannelRouteErrorRouteChanged, Message: handoffChangedAfterCreate, Targets: changed,
	}
}

func (s *Service) UnbindTaskChannelRoute(ctx context.Context, ownerID, taskID, routeID string) error {
	route, err := s.store.ChannelRouteOwnedBy(ctx, routeID, ownerID)
	if err != nil || route.TargetTaskID != taskID || route.State != "active" {
		return fmt.Errorf("active task channel route was not found")
	}
	if err := s.store.ExitOwnerChannelTaskRoute(ctx, route.ID, taskID, s.now().UTC()); err != nil {
		return err
	}
	s.adoptLatestReusableChannelTask(ctx, route.ConversationID, taskID)
	s.publishChannelRoutesChanged(ctx, taskID)
	return nil
}

func (s *Service) publishChannelRoutesChanged(ctx context.Context, taskIDs ...string) {
	if s.application != nil {
		s.application.PublishChannelRoutesChanged(ctx, taskIDs...)
	}
}

func (s *Service) SetPluginEnabled(ctx context.Context, id string, enabled bool, revision int) (domain.ChannelPlugin, error) {
	item, err := s.store.UpdateChannelPluginEnabled(ctx, id, enabled, revision, s.now().UTC())
	if err != nil || enabled {
		return item, err
	}
	instances, _ := s.store.ChannelInstances(ctx, "")
	for _, instance := range instances {
		if instance.PluginID != id {
			continue
		}
		s.stopPluginProcess(instance.ID)
		_ = s.RevokeCapabilities(ctx, instance.ID)
	}
	return item, nil
}

func (s *Service) CreateInstance(ctx context.Context, ownerID, pluginID, name, idempotencyKey string) (domain.ChannelInstance, error) {
	name = strings.TrimSpace(name)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if ownerID == "" || name == "" || idempotencyKey == "" {
		return domain.ChannelInstance{}, fmt.Errorf("owner, channel instance name, and idempotency key are required")
	}
	plugin, err := s.store.ChannelPlugin(ctx, pluginID)
	if err != nil {
		return domain.ChannelInstance{}, fmt.Errorf("channel provider not found")
	}
	if !plugin.Available {
		return domain.ChannelInstance{}, fmt.Errorf("channel provider is unavailable")
	}
	s.createMu.Lock()
	defer s.createMu.Unlock()
	now := s.now().UTC()
	instanceID := stableID("channel_instance", ownerID, pluginID, idempotencyKey)
	projectID := stableID("project", instanceID)
	workspaceID := stableID("workspace", instanceID)
	if existing, existingErr := s.store.ChannelInstance(ctx, instanceID); existingErr == nil {
		if existing.OwnerID != ownerID || existing.PluginID != pluginID || existing.Name != name {
			return domain.ChannelInstance{}, fmt.Errorf("idempotency key was already used with a different request")
		}
		if s.legacyKnowledgeRootsEnabled(existing.HostProjectID) {
			if root, rootErr := s.store.EnsureKnowledgeRoot(ctx, "project", existing.HostProjectID); rootErr == nil {
				_ = s.store.EnsureChannelKnowledgePolicies(ctx, existing.ID, root.ID, now)
			}
		}
		return existing, nil
	} else if !errors.Is(existingErr, sql.ErrNoRows) {
		return domain.ChannelInstance{}, existingErr
	}
	root := filepath.Join(s.instancesRoot, instanceID, "workspace")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return domain.ChannelInstance{}, fmt.Errorf("create channel workspace: %w", err)
	}
	project := domain.Project{
		ID: projectID, Name: "渠道 · " + plugin.DisplayName + " · " + name,
		Description: "AHA2 系统管理的渠道运行宿主；请在“渠道”页面管理。", ProjectType: "channel",
		DefaultWorkspaceID: workspaceID, KnowledgePolicy: "enabled", CreatedAt: now, UpdatedAt: now,
	}
	workspace := domain.Workspace{
		ID: workspaceID, ProjectID: projectID, Name: "Channel Runtime", Locality: "local", Transport: "native",
		RootPath: root, Platform: runtime.GOOS, Health: "ready", Capabilities: map[string]any{"channel_managed": true},
		CreatedAt: now, UpdatedAt: now, AgentAPIMode: "auto", AgentAPIStatus: "unknown",
	}
	item := domain.ChannelInstance{
		ID: instanceID, PluginID: plugin.ID, ProviderKey: plugin.ProviderKey, OwnerID: ownerID,
		RuntimeDeviceID: s.runtimeDeviceID, Name: name, Status: "draft", EffectiveAvailability: "available", Revision: 1,
		HostProjectID: projectID, HostWorkspaceID: workspaceID, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now,
	}
	endpoints := []domain.ChannelEndpoint{
		{ID: domain.NewID("channel_endpoint"), InstanceID: instanceID, Kind: domain.ChannelEndpointAssistantDM, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now},
		{ID: domain.NewID("channel_endpoint"), InstanceID: instanceID, Kind: domain.ChannelEndpointGroupDigitalHuman, Enabled: true, Config: map[string]any{}, CreatedAt: now, UpdatedAt: now},
	}
	if err := s.store.CreateChannelInstanceWithHost(ctx, project, workspace, item, endpoints); err != nil {
		return domain.ChannelInstance{}, err
	}
	// Model A: infrastructure projects (channel hosts and the pet's system
	// project) do not own a vault space. Channel knowledge comes from
	// knowledge_bindings and global knowledge, so no space is provisioned here.
	if s.legacyKnowledgeRootsEnabled(projectID) {
		knowledgeRoot, err := s.store.EnsureKnowledgeRoot(ctx, "project", projectID)
		if err != nil {
			return domain.ChannelInstance{}, fmt.Errorf("create channel knowledge root: %w", err)
		}
		if err := s.store.EnsureChannelKnowledgePolicies(ctx, item.ID, knowledgeRoot.ID, now); err != nil {
			return domain.ChannelInstance{}, fmt.Errorf("create channel knowledge policies: %w", err)
		}
	}
	return s.store.ChannelInstance(ctx, instanceID)
}

// legacyKnowledgeRootsEnabled follows the same live vault gate the app installs
// on the store. A new channel host project must not seed the legacy knowledge
// tables once the vault is the read source; the legacy root is still created
// lazily if a legacy fallback ever writes.
func (s *Service) legacyKnowledgeRootsEnabled(projectID string) bool {
	if s == nil || s.application == nil {
		return true
	}
	return s.application.LegacyKnowledgeRootsEnabled(projectID)
}

func stableID(prefix string, values ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return prefix + "_" + hex.EncodeToString(digest[:12])
}

func safeChannelDisplayName(value, fallbackPrefix, instanceID, externalID string) string {
	if value = domain.SanitizeChannelDisplayName(value); value != "" {
		return value
	}
	return domain.ChannelFallbackDisplayName(fallbackPrefix, instanceID, externalID)
}

func (s *Service) UpdateInstance(ctx context.Context, ownerID, id, name string, config map[string]any, expectedRevision int, runtimeWorkspaceID ...string) (domain.ChannelInstance, error) {
	s.runtimeWorkspaceMu.Lock()
	defer s.runtimeWorkspaceMu.Unlock()
	item, err := s.store.ChannelInstance(ctx, id)
	if err != nil || item.OwnerID != ownerID {
		if err == nil {
			err = sql.ErrNoRows
		}
		return domain.ChannelInstance{}, err
	}
	if item.Retired {
		return domain.ChannelInstance{}, fmt.Errorf("channel instance is archived")
	}
	previousConfig := item.Config
	if strings.TrimSpace(name) != "" {
		item.Name = strings.TrimSpace(name)
	}
	if len(runtimeWorkspaceID) > 0 {
		if workspaceID := strings.TrimSpace(runtimeWorkspaceID[0]); workspaceID != "" {
			workspace, err := s.store.Workspace(ctx, workspaceID)
			if err != nil || workspace.ProjectID != item.HostProjectID || workspace.ReadOnly {
				return domain.ChannelInstance{}, store.ErrInvalidRuntimeWorkspace
			}
			item.RuntimeWorkspaceID = workspaceID
		}
	}
	if config != nil {
		merged := map[string]any{}
		for key, value := range item.Config {
			merged[key] = value
		}
		for key, value := range config {
			if key == "tenant_brand" || key == "runtime_bot_open_id" || key == "runtime_bot_scope" {
				continue
			}
			merged[key] = value
		}
		// Operation scope was removed: clean legacy keys on the next settings save
		// instead of leaving dead configuration in the instance JSON.
		for _, key := range []string{
			"operation_scope_mode", "allowed_project_ids", "allowed_workspace_ids",
			"group_operation_scope_mode", "group_allowed_project_ids", "group_allowed_workspace_ids",
			"bot_dialogue_max_turns", "runtime_bot_display_name_override",
		} {
			delete(merged, key)
		}
		if err := s.validateChannelInstanceConfig(ctx, item, merged); err != nil {
			return domain.ChannelInstance{}, err
		}
		item.Config = merged
	}
	previousPrimary := channelPrimaryIdentity(previousConfig)
	if config != nil && channelRuntimeSelectionMoved(previousConfig, item.Config) {
		if err := s.checkGroupsAllowRuntime(ctx, item); err != nil {
			return domain.ChannelInstance{}, err
		}
	}
	item.UpdatedAt = s.now().UTC()
	updated, err := s.store.UpdateChannelInstance(ctx, item, expectedRevision)
	if err != nil {
		return updated, err
	}
	// A new primary model 0 applies to the active host Tasks from their next
	// Turn, like a manual model change; running Turns are not interrupted.
	if primary := channelPrimaryIdentity(updated.Config); primary != "" && primary != previousPrimary && s.application != nil {
		s.application.SyncChannelHostPrimary(ctx, updated)
	}
	return updated, nil
}

// channelRuntimeSelectionMoved reports whether a settings save changes which
// model the channel resolves as its primary: another explicit primary, or a
// switch between inheriting and an explicit choice.
func channelRuntimeSelectionMoved(previous, next map[string]any) bool {
	previousRuntime, _ := mapField(previous, "runtime_default")
	nextRuntime, _ := mapField(next, "runtime_default")
	if boolField(previousRuntime, "inherit") != boolField(nextRuntime, "inherit") {
		return true
	}
	return channelPrimaryIdentity(previous) != channelPrimaryIdentity(next)
}

// channelPrimaryIdentity names the explicit primary of runtime_default, or ""
// when the instance inherits or has no explicit selection.
func channelPrimaryIdentity(config map[string]any) string {
	runtimeConfig, _ := mapField(config, "runtime_default")
	if runtimeConfig == nil || boolField(runtimeConfig, "inherit") {
		return ""
	}
	identity := channelFallbackIdentity(channelRuntimePrimaryItem(runtimeConfig))
	if identity == "provider|" {
		return ""
	}
	return identity
}

func (s *Service) ResetRuntimeMenus(ctx context.Context, ownerID, id, idempotencyKey string, expectedRevision int) (domain.ChannelPluginCommand, error) {
	item, err := s.store.ChannelInstance(ctx, id)
	if err != nil || item.OwnerID != ownerID {
		if err == nil {
			err = sql.ErrNoRows
		}
		return domain.ChannelPluginCommand{}, err
	}
	if item.Retired {
		return domain.ChannelPluginCommand{}, fmt.Errorf("channel instance is archived")
	}
	if item.Revision != expectedRevision {
		return domain.ChannelPluginCommand{}, store.ErrChannelRevision
	}
	plugin, err := s.store.ChannelPlugin(ctx, item.PluginID)
	if err != nil {
		return domain.ChannelPluginCommand{}, err
	}
	if plugin.ProviderKey != "feishu" || !plugin.Available {
		return domain.ChannelPluginCommand{}, fmt.Errorf("channel menu initialization is not available")
	}
	if !item.CredentialConfigured || item.AppID == "" {
		return domain.ChannelPluginCommand{}, fmt.Errorf("channel application is not ready")
	}
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return domain.ChannelPluginCommand{}, fmt.Errorf("idempotency key is required")
	}
	permissionIDs, present := stringListField(item.Config, "channel_permission_ids")
	if !present {
		permissionIDs = nil
	}
	selection, err := resolveOnboardingSelection(item, plugin, permissionIDs)
	if err != nil {
		return domain.ChannelPluginCommand{}, err
	}
	return s.EnqueueCommand(ctx, item.ID, "reset_menu", "reset-menu:"+idempotencyKey, map[string]any{
		"app_id": item.AppID, "reset_existing": true, "tenant_scopes": selection.TenantScopes,
	})
}

func (s *Service) validateChannelInstanceConfig(ctx context.Context, instance domain.ChannelInstance, config map[string]any) error {
	if _, present := config["feishu_group_message_allowlist"]; present {
		return fmt.Errorf("Feishu group reception must be updated on the conversation")
	}
	if _, present := config["channel_permission_ids"]; present {
		values, valid := stringListField(config, "channel_permission_ids")
		existing, existingPresent := stringListField(instance.Config, "channel_permission_ids")
		if !valid || !existingPresent || !sameStringSet(values, existing) {
			return fmt.Errorf("channel permissions must be updated through onboarding")
		}
	}
	// Channel runtime is configured once per instance. Retired endpoint
	// overrides are ignored instead of blocking an otherwise valid save. The
	// normalized map is written back so the stored row always says which source
	// and account are actually in effect.
	if runtimeConfig, present := mapField(config, "runtime_default"); present {
		existing, existingPresent := mapField(instance.Config, "runtime_default")
		if existingPresent && sameChannelRuntimeSelection(runtimeConfig, existing) {
			// The selection is unchanged. Re-normalizing would reject an
			// instance whose stored account/model was deleted later and block
			// unrelated settings saves. Keep the stored canonical identity but
			// still persist non-identity changes from this request.
			config["runtime_default"] = mergeUnchangedChannelRuntime(runtimeConfig, existing)
		} else {
			var normalized map[string]any
			var err error
			if existingPresent {
				normalized, err = s.normalizeChannelRuntimeConfig(ctx, instance.ExecutionWorkspaceID(), runtimeConfig, existing)
			} else {
				normalized, err = s.normalizeChannelRuntimeConfig(ctx, instance.ExecutionWorkspaceID(), runtimeConfig)
			}
			if err != nil {
				return err
			}
			config["runtime_default"] = normalized
		}
	}
	return nil
}

// mergeUnchangedChannelRuntime keeps the stored canonical source/model/account
// values while preserving other request fields such as proxy or reasoning
// effort. Inherit mode stays exactly as stored.
func mergeUnchangedChannelRuntime(incoming, stored map[string]any) map[string]any {
	if boolField(stored, "inherit") {
		return stored
	}
	merged := make(map[string]any, len(incoming)+4)
	for key, value := range incoming {
		merged[key] = value
	}
	for _, key := range []string{"model_source", "model_id", "wire_model", "codex_account_id", "agy_account_id", "fallback_models"} {
		if value, ok := stored[key]; ok {
			merged[key] = value
		} else {
			delete(merged, key)
		}
	}
	return merged
}

// sameChannelRuntimeSelection compares the identity fields channel runtime
// normalization validates. Source is resolved first: an empty incoming source
// inherits the stored source, and an empty pair is treated as provider.
// Official and claude_native derive the model id server-side, so an empty
// incoming model_id keeps the stored one there. A provider model id is literal:
// empty means the explicit "automatic" choice and must be compared, never
// inherited. Other empty identity fields keep inheriting the stored value.
// agy_account_id is different: a missing key means an older client that does
// not know the field (keep the stored account), while an explicitly submitted
// "" is the Workspace login and must be treated as a change.
func sameChannelRuntimeSelection(incoming, stored map[string]any) bool {
	if boolField(incoming, "inherit") != boolField(stored, "inherit") {
		return false
	}
	if boolField(incoming, "inherit") {
		return true
	}
	incomingSource, incomingSourceOK := domain.NormalizeModelSource(stringField(incoming, "model_source"))
	storedSource, storedSourceOK := domain.NormalizeModelSource(stringField(stored, "model_source"))
	if !incomingSourceOK {
		incomingSource = ""
	}
	if !storedSourceOK {
		storedSource = ""
	}
	if incomingSource != "" && storedSource != "" && incomingSource != storedSource {
		return false
	}
	effectiveSource := incomingSource
	if effectiveSource == "" {
		effectiveSource = storedSource
	}
	if effectiveSource == "" {
		effectiveSource = domain.ModelSourceProvider
	}

	compare := func(key string, inherit bool) bool {
		left := strings.TrimSpace(stringField(incoming, key))
		right := strings.TrimSpace(stringField(stored, key))
		if inherit && left == "" {
			left = right
		}
		return left == right
	}
	if !compare("model_id", effectiveSource != domain.ModelSourceProvider) {
		return false
	}
	for _, key := range []string{"wire_model", "codex_account_id"} {
		if !compare(key, true) {
			return false
		}
	}
	if _, present := incoming["agy_account_id"]; present {
		if strings.TrimSpace(stringField(incoming, "agy_account_id")) != strings.TrimSpace(stringField(stored, "agy_account_id")) {
			return false
		}
	} else if effectiveSource != domain.ModelSourceAgyNative && strings.TrimSpace(stringField(stored, "agy_account_id")) != "" {
		// A non-agy selection has no account to inherit; a stale stored value
		// must be normalized away instead of copied back by the merge.
		return false
	}
	if !sameChannelFallbackModels(incoming, stored) {
		return false
	}
	return true
}

// normalizeChannelRuntimeConfig validates one saved channel runtime selection
// and returns its canonical form, including the ordered fallback chain. stored
// carries the previously saved runtime_default so unchanged fallback entries
// keep working even if their account/model was deleted later.
func (s *Service) normalizeChannelRuntimeConfig(ctx context.Context, workspaceID string, config map[string]any, stored ...map[string]any) (map[string]any, error) {
	normalized, err := s.normalizeChannelPrimaryRuntimeConfig(ctx, workspaceID, config)
	if err != nil {
		return nil, err
	}
	if boolField(config, "inherit") {
		return normalized, nil
	}
	var storedConfig map[string]any
	if len(stored) > 0 && stored[0] != nil {
		storedConfig = stored[0]
	}
	submitted, present, parseErr := fallbackModelsField(config)
	if parseErr != nil {
		return nil, parseErr
	}
	if !present {
		// An older client did not know the field: keep the stored chain.
		if _, storedPresent, _ := fallbackModelsField(storedConfig); storedPresent {
			items, _, _ := fallbackModelsField(storedConfig)
			normalized["fallback_models"] = fallbackModelsPayload(items)
		}
		return normalized, nil
	}
	storedItems, _, _ := fallbackModelsField(storedConfig)
	items, err := s.normalizeChannelFallbackModels(ctx, workspaceID, submitted, storedItems)
	if err != nil {
		return nil, err
	}
	normalized["fallback_models"] = fallbackModelsPayload(items)
	return normalized, nil
}

func fallbackModelsPayload(items []domain.FallbackModel) []any {
	result := make([]any, 0, len(items))
	for _, item := range items {
		item = item.Normalized()
		result = append(result, map[string]any{
			"model_source":      item.ModelSource,
			"model_id":          item.ModelID,
			"wire_model":        item.WireModel,
			"codex_account_id":  item.CodexAccountID,
			"claude_account_id": item.ClaudeAccountID,
			"agy_account_id":    item.AgyAccountID,
			"reasoning_effort":  item.ReasoningEffort,
		})
	}
	return result
}

// normalizeChannelPrimaryRuntimeConfig validates the primary selection only.
// Runtime resolution uses this variant: a historical invalid fallback entry must
// not stop an otherwise valid primary from running; the failover path skips
// entries it cannot resolve.
func (s *Service) normalizeChannelPrimaryRuntimeConfig(ctx context.Context, workspaceID string, config map[string]any) (map[string]any, error) {
	if boolField(config, "inherit") {
		return map[string]any{"inherit": true}, nil
	}
	requestedSource, ok := domain.NormalizeModelSource(stringField(config, "model_source"))
	if !ok {
		return nil, fmt.Errorf("model_source 必须是 provider、official、claude_native 或 agy_native")
	}
	modelID := strings.TrimSpace(stringField(config, "model_id"))
	wireModel := strings.TrimSpace(stringField(config, "wire_model"))
	accountID := strings.TrimSpace(stringField(config, "codex_account_id"))
	agyAccountID := strings.TrimSpace(stringField(config, "agy_account_id"))
	if modelID == "" && wireModel == "" && accountID == "" && agyAccountID == "" &&
		(requestedSource == "" || requestedSource == domain.ModelSourceProvider) {
		return map[string]any{"model_id": "", "codex_account_id": "", "agy_account_id": ""}, nil
	}

	executionWorkspace, _ := s.store.Workspace(ctx, workspaceID)
	var selected domain.Model
	modelFound := false
	// A channel can save a native model before any Task has materialized it.
	if modelID != "" && !(requestedSource == domain.ModelSourceAgyNative && wireModel != "" && modelID == domain.AgyNativeModelID(wireModel)) {
		model, err := s.store.Model(ctx, modelID)
		if err != nil {
			return nil, fmt.Errorf("所选模型不存在或已删除")
		}
		if strings.TrimSpace(model.Source) == "" {
			model.Source = domain.ModelSourceProvider
		}
		selected, modelFound = model, true
		if requestedSource != "" && selected.Source != requestedSource {
			return nil, fmt.Errorf("模型 %q 属于模型源 %s，不能通过 model_source=%s 选择", modelID, selected.Source, requestedSource)
		}
		if requestedSource == "" {
			requestedSource = selected.Source
		}
	}
	if requestedSource == "" {
		requestedSource = domain.ModelSourceProvider
	}

	switch requestedSource {
	case domain.ModelSourceProvider:
		if err := workspacepkg.CheckBackendProbe(executionWorkspace, selected.Backend); err != nil {
			return nil, err
		}
		if !modelFound {
			return nil, fmt.Errorf("provider 模型源必须提供 model_id")
		}
		if selected.Source != domain.ModelSourceProvider {
			return nil, fmt.Errorf("模型 %q 不是 Provider 模型", modelID)
		}
		if wireModel != "" && selected.WireModel != "" && wireModel != selected.WireModel {
			return nil, fmt.Errorf("wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selected.WireModel)
		}
		if accountID != "" {
			return nil, fmt.Errorf("Provider 模型不能绑定 Codex 官方账号")
		}
		if agyAccountID != "" {
			return nil, fmt.Errorf("Provider 模型不能绑定 Antigravity 账号")
		}
		return map[string]any{
			"model_source": domain.ModelSourceProvider, "model_id": selected.ID,
			"wire_model": "", "codex_account_id": "", "agy_account_id": "",
		}, nil

	case domain.ModelSourceOfficial:
		if err := workspacepkg.CheckBackendProbe(executionWorkspace, "codex"); err != nil {
			return nil, err
		}
		if modelFound && selected.Source != domain.ModelSourceOfficial {
			return nil, fmt.Errorf("模型 %q 不是 Codex 官方模型", modelID)
		}
		if wireModel == "" && modelFound {
			wireModel = selected.WireModel
		}
		if wireModel == "" {
			return nil, fmt.Errorf("official 模型源必须提供 wire_model")
		}
		if modelFound && selected.WireModel != "" && wireModel != selected.WireModel {
			return nil, fmt.Errorf("wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selected.WireModel)
		}
		if accountID == "" && modelFound {
			accountID = selected.CodexAccountID
		}
		if accountID == "" {
			resolved, err := s.channelCodexAccountForWireModel(ctx, wireModel)
			if err != nil {
				return nil, err
			}
			accountID = resolved
		}
		account, err := s.store.CodexAccount(ctx, accountID)
		if err != nil {
			return nil, fmt.Errorf("Codex 官方账号不存在")
		}
		if !account.CredentialConfigured {
			return nil, fmt.Errorf("Codex 官方账号 %q 尚未配置凭据", account.Label)
		}
		if account.Status != "ready" {
			return nil, fmt.Errorf("Codex 官方账号 %q 当前不可用（%s）", account.Label, account.Status)
		}
		if !codexAccountOffersModel(account, wireModel) {
			return nil, fmt.Errorf("所选模型 %q 不在 Codex 官方账号 %q 的可用模型列表中", wireModel, account.Label)
		}
		if agyAccountID != "" {
			return nil, fmt.Errorf("Codex 官方模型不能绑定 Antigravity 账号")
		}
		return map[string]any{
			"model_source": domain.ModelSourceOfficial, "model_id": domain.OfficialCodexModelID(account.ID, wireModel),
			"wire_model": wireModel, "codex_account_id": account.ID, "agy_account_id": "",
		}, nil

	case domain.ModelSourceClaudeNative:
		if err := workspacepkg.CheckBackendProbe(executionWorkspace, "claude"); err != nil {
			return nil, err
		}
		if modelFound && selected.Source != domain.ModelSourceClaudeNative {
			return nil, fmt.Errorf("模型 %q 不是 Claude native 模型", modelID)
		}
		if wireModel == "" && modelFound {
			wireModel = selected.WireModel
		}
		if wireModel == "" {
			return nil, fmt.Errorf("claude_native 模型源必须提供 wire_model")
		}
		if modelFound && selected.WireModel != "" && !strings.EqualFold(selected.WireModel, wireModel) {
			return nil, fmt.Errorf("wire_model=%s 与模型 %q 的 wire_model=%s 不一致", wireModel, modelID, selected.WireModel)
		}
		if accountID != "" {
			return nil, fmt.Errorf("Claude native 模型不能绑定 Codex 官方账号")
		}
		if agyAccountID != "" {
			return nil, fmt.Errorf("Claude native 模型不能绑定 Antigravity 账号")
		}
		return map[string]any{
			"model_source": domain.ModelSourceClaudeNative, "model_id": domain.ClaudeNativeModelID(wireModel),
			"wire_model": wireModel, "codex_account_id": "", "agy_account_id": "",
		}, nil
	case domain.ModelSourceAgyNative:
		if accountID != "" {
			return nil, fmt.Errorf("Antigravity CLI 不能绑定 Codex 官方账号")
		}
		wireModel = firstNonEmpty(wireModel, selected.WireModel, "default")
		if modelID != "" && modelID != domain.AgyNativeModelID(wireModel) {
			return nil, fmt.Errorf("所选 agy 模型与 wire_model 不一致")
		}
		if err := s.checkChannelAgyModel(ctx, workspaceID, wireModel); err != nil {
			return nil, err
		}
		if err := s.validateChannelAgyAccount(ctx, agyAccountID); err != nil {
			return nil, err
		}
		return map[string]any{
			"model_source": domain.ModelSourceAgyNative, "model_id": domain.AgyNativeModelID(wireModel),
			"wire_model": wireModel, "codex_account_id": "", "agy_account_id": agyAccountID,
		}, nil
	}
	return nil, fmt.Errorf("model_source 必须是 provider、official、claude_native 或 agy_native")
}

// validateChannelAgyAccount checks a saved managed Antigravity account. An
// empty ID is the Workspace login and needs no account row.
func (s *Service) validateChannelAgyAccount(ctx context.Context, accountID string) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil
	}
	account, err := s.store.AgyAccount(ctx, accountID)
	if err != nil || account.DeletionPending || account.Status == domain.AgyAccountDeleted {
		return fmt.Errorf("所选 Antigravity 账号已删除，请重新选择账号")
	}
	if !account.CredentialConfigured {
		return fmt.Errorf("所选 Antigravity 账号尚未配置凭据")
	}
	return nil
}

func (s *Service) checkChannelAgyModel(ctx context.Context, workspaceID, wireModel string) error {
	item, err := s.store.Workspace(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("找不到渠道运行 Workspace，请检查渠道宿主设置")
	}
	if err != nil {
		return fmt.Errorf("渠道运行 Workspace 不可用：%w", err)
	}
	return workspacepkg.CheckAgyModel(item, wireModel)
}

func (s *Service) channelCodexAccountForWireModel(ctx context.Context, wireModel string) (string, error) {
	accounts, err := s.store.ListCodexAccounts(ctx)
	if err != nil {
		return "", err
	}
	candidates := []domain.CodexAccount{}
	for _, account := range accounts {
		if !account.CredentialConfigured || account.Status != "ready" {
			continue
		}
		if codexAccountOffersModel(account, wireModel) {
			candidates = append(candidates, account)
		}
	}
	switch len(candidates) {
	case 0:
		return "", fmt.Errorf("没有可用的 Codex 官方账号提供模型 %q", wireModel)
	case 1:
		return candidates[0].ID, nil
	default:
		return "", fmt.Errorf("多个 Codex 官方账号提供模型 %q，请明确选择账号", wireModel)
	}
}

func codexAccountOffersModel(account domain.CodexAccount, wireModel string) bool {
	for _, option := range account.AvailableModels {
		if option.WireModel == wireModel {
			return true
		}
	}
	return false
}

func sameStringSet(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	leftSet, rightSet := sliceSet(left), sliceSet(right)
	if len(leftSet) != len(rightSet) {
		return false
	}
	for value := range leftSet {
		if !rightSet[value] {
			return false
		}
	}
	return true
}

func (s *Service) SetInstanceEnabled(ctx context.Context, ownerID, id string, enabled bool, expectedRevision int) (domain.ChannelInstance, error) {
	item, err := s.store.ChannelInstance(ctx, id)
	if err != nil || item.OwnerID != ownerID {
		return domain.ChannelInstance{}, sql.ErrNoRows
	}
	if item.Retired {
		return domain.ChannelInstance{}, fmt.Errorf("channel instance is archived")
	}
	if !enabled {
		item.Status = "disabled"
	} else if item.CredentialConfigured && item.OwnerBound {
		item.Status = "degraded"
	} else {
		item.Status = "draft"
	}
	item.UpdatedAt = s.now().UTC()
	updated, err := s.store.UpdateChannelInstance(ctx, item, expectedRevision)
	if err != nil {
		return domain.ChannelInstance{}, err
	}
	if !enabled {
		s.stopPluginProcess(id)
		_ = s.RevokeCapabilities(ctx, id)
	} else {
		s.processMu.Lock()
		delete(s.processRetry, id)
		delete(s.processFailures, id)
		s.processMu.Unlock()
		s.reconcileProcesses(ctx)
	}
	return updated, nil
}

func (s *Service) clearLifecycleSecrets(ctx context.Context, instanceID string, refs []string) error {
	if s.secrets != nil && len(refs) > 0 {
		if err := s.secrets.DeleteMany(uniqueStrings(refs)); err != nil {
			return err
		}
	}
	return s.store.ClearChannelSecretRefs(ctx, instanceID)
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

func (s *Service) ResetBinding(ctx context.Context, ownerID, id string, expectedRevision int) (domain.ChannelInstance, error) {
	s.stopPluginProcess(id)
	item, refs, err := s.store.ResetChannelBinding(ctx, id, ownerID, expectedRevision, s.now().UTC())
	if err != nil {
		return domain.ChannelInstance{}, err
	}
	if err := s.clearLifecycleSecrets(ctx, id, refs); err != nil {
		return domain.ChannelInstance{}, err
	}
	return s.store.ChannelInstance(ctx, item.ID)
}

func (s *Service) ArchiveInstance(ctx context.Context, ownerID, id string, expectedRevision int) (domain.ChannelInstance, error) {
	if active, err := s.store.ChannelInstanceHasActiveTurn(ctx, id); err != nil || active {
		if err != nil {
			return domain.ChannelInstance{}, err
		}
		return domain.ChannelInstance{}, store.ErrActiveTurn
	}
	s.stopPluginProcess(id)
	item, refs, err := s.store.RetireChannelInstance(ctx, id, ownerID, expectedRevision, s.now().UTC())
	if err != nil {
		return domain.ChannelInstance{}, err
	}
	if err := s.clearLifecycleSecrets(ctx, id, refs); err != nil {
		return domain.ChannelInstance{}, err
	}
	return s.store.ChannelInstance(ctx, item.ID)
}

func (s *Service) PurgePreview(ctx context.Context, ownerID, id string) (domain.ChannelPurgePreview, error) {
	return s.store.ChannelPurgePreview(ctx, id, ownerID)
}

func (s *Service) PurgeInstance(ctx context.Context, ownerID, id string, expectedRevision int) (domain.ChannelInstance, error) {
	if active, err := s.store.ChannelInstanceHasActiveTurn(ctx, id); err != nil || active {
		if err != nil {
			return domain.ChannelInstance{}, err
		}
		return domain.ChannelInstance{}, store.ErrActiveTurn
	}
	current, err := s.store.ChannelInstance(ctx, id)
	if err != nil {
		return domain.ChannelInstance{}, err
	}
	if current.OwnerID != ownerID {
		return domain.ChannelInstance{}, sql.ErrNoRows
	}
	workspaces, err := s.store.ListWorkspaces(ctx, current.HostProjectID)
	if err != nil {
		return domain.ChannelInstance{}, err
	}
	s.stopPluginProcess(id)
	item, err := s.store.PurgeRetiredChannelInstance(ctx, id, ownerID, expectedRevision)
	if err != nil {
		return domain.ChannelInstance{}, err
	}
	if s.secrets != nil {
		var refs []string
		for _, workspace := range workspaces {
			if workspace.SSHCredentialRef != "" {
				refs = append(refs, workspace.SSHCredentialRef)
			}
		}
		if len(refs) > 0 {
			if err := s.secrets.DeleteMany(refs); err != nil {
				s.logger.Warn("clean archived channel workspace credentials", "instance_id", item.ID, "error", err)
			}
		}
	}
	root := filepath.Clean(filepath.Join(s.instancesRoot, item.ID))
	prefix := filepath.Clean(s.instancesRoot) + string(os.PathSeparator)
	if strings.HasPrefix(root+string(os.PathSeparator), prefix) {
		_ = os.RemoveAll(root)
	}
	return item, nil
}

func (s *Service) OwnerHandoffs(ctx context.Context, ownerID, instanceID string) ([]domain.ChannelHandoff, error) {
	instance, err := s.store.ChannelInstance(ctx, instanceID)
	if err != nil || instance.OwnerID != ownerID {
		return nil, sql.ErrNoRows
	}
	return s.store.ChannelHandoffs(ctx, instanceID)
}

func (s *Service) OwnerDeliveries(ctx context.Context, ownerID, instanceID string) ([]domain.ChannelDelivery, error) {
	instance, err := s.store.ChannelInstance(ctx, instanceID)
	if err != nil || instance.OwnerID != ownerID {
		return nil, sql.ErrNoRows
	}
	items, err := s.store.ChannelDeliveries(ctx, instanceID, 100)
	for index := range items {
		items[index].LeaseID = ""
		items[index].Target = nil
	}
	return items, err
}

// OwnerDeliveryAttempts exposes the per-attempt audit trail for one delivery.
// The caller must own the delivery's channel instance.
func (s *Service) OwnerDeliveryAttempts(ctx context.Context, ownerID, deliveryID string) ([]domain.ChannelDeliveryAttempt, error) {
	delivery, err := s.store.ChannelDelivery(ctx, deliveryID)
	if err != nil {
		return nil, err
	}
	instance, err := s.store.ChannelInstance(ctx, delivery.InstanceID)
	if err != nil || instance.OwnerID != ownerID {
		return nil, sql.ErrNoRows
	}
	return s.store.ChannelDeliveryAttempts(ctx, deliveryID)
}

func (s *Service) OwnerConversationSummaries(ctx context.Context, ownerID, instanceID string) ([]domain.ChannelConversationSummary, error) {
	instance, err := s.store.ChannelInstance(ctx, instanceID)
	if err != nil || instance.OwnerID != ownerID {
		return nil, sql.ErrNoRows
	}
	items, err := s.store.ChannelConversationSummaries(ctx, ownerID, instance)
	if err != nil {
		return nil, err
	}
	if err := s.decorateGroupAccess(ctx, instance, items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Service) ReplayOwnerDelivery(ctx context.Context, ownerID, id string) (domain.ChannelDelivery, error) {
	delivery, err := s.store.ChannelDelivery(ctx, id)
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	instance, err := s.store.ChannelInstance(ctx, delivery.InstanceID)
	if err != nil || instance.OwnerID != ownerID {
		return domain.ChannelDelivery{}, sql.ErrNoRows
	}
	if instance.Retired {
		return domain.ChannelDelivery{}, fmt.Errorf("channel instance is archived")
	}
	return s.store.ReplayChannelDelivery(ctx, id, instance.ID, s.now().UTC())
}

func (s *Service) SkipOwnerDelivery(ctx context.Context, ownerID, id string) error {
	delivery, err := s.store.ChannelDelivery(ctx, id)
	if err != nil {
		return err
	}
	instance, err := s.store.ChannelInstance(ctx, delivery.InstanceID)
	if err != nil || instance.OwnerID != ownerID {
		return sql.ErrNoRows
	}
	if instance.Retired {
		return fmt.Errorf("channel instance is archived")
	}
	return s.store.SkipChannelDelivery(ctx, id, instance.ID, s.now().UTC())
}

func (s *Service) StoreExistingCredential(ctx context.Context, ownerID, id, appID, secret string, expectedRevision int) (domain.ChannelInstance, error) {
	item, err := s.store.ChannelInstance(ctx, id)
	if err != nil || item.OwnerID != ownerID {
		if err == nil {
			err = sql.ErrNoRows
		}
		return domain.ChannelInstance{}, err
	}
	if item.Retired {
		return domain.ChannelInstance{}, fmt.Errorf("channel instance is archived")
	}
	appID, secret = strings.TrimSpace(appID), strings.TrimSpace(secret)
	if appID == "" || secret == "" {
		return domain.ChannelInstance{}, fmt.Errorf("app_id and app_secret are required")
	}
	if s.secrets == nil {
		return domain.ChannelInstance{}, fmt.Errorf("secret store is unavailable")
	}
	previousRef, previousAppID := item.CredentialRef, item.AppID
	ref := "channel/" + item.ID + "/" + item.ProviderKey + "/app_secret/" + domain.NewID("version")
	if err := s.secrets.PutMany(map[string]string{ref: secret}); err != nil {
		return domain.ChannelInstance{}, err
	}
	item.AppID, item.CredentialRef, item.CredentialConfigured = appID, ref, true
	item.Status, item.UpdatedAt = "onboarding", s.now().UTC()
	updated, err := s.store.UpdateChannelInstance(ctx, item, expectedRevision)
	if err != nil {
		_ = s.secrets.DeleteMany([]string{ref})
		return domain.ChannelInstance{}, err
	}
	if previousRef != "" && previousRef != ref {
		_ = s.secrets.DeleteMany([]string{previousRef})
	}
	s.stopPluginProcess(item.ID)
	_ = s.RevokeCapabilities(ctx, item.ID)
	if previousAppID != "" && previousAppID != appID {
		_ = s.store.ResetChannelExternalBinding(ctx, item.ID, s.now().UTC())
		return s.store.ChannelInstance(ctx, item.ID)
	}
	s.processMu.Lock()
	delete(s.processRetry, item.ID)
	delete(s.processFailures, item.ID)
	s.processMu.Unlock()
	s.reconcileProcesses(ctx)
	return updated, nil
}

func IsRevisionConflict(err error) bool {
	return errors.Is(err, store.ErrChannelRevision)
}

func (s *Service) IssueCapability(ctx context.Context, instanceID string, scopes []string, ttl time.Duration) (string, domain.ChannelServiceCapability, error) {
	instance, err := s.store.ChannelInstance(ctx, instanceID)
	if err != nil {
		return "", domain.ChannelServiceCapability{}, err
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	refs, err := s.store.RevokeChannelCapabilities(ctx, instanceID, s.now().UTC())
	if err != nil {
		return "", domain.ChannelServiceCapability{}, err
	}
	if s.secrets != nil && len(refs) > 0 {
		_ = s.secrets.DeleteMany(refs)
	}
	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return "", domain.ChannelServiceCapability{}, err
	}
	raw := base64.RawURLEncoding.EncodeToString(rawBytes)
	digest := sha256.Sum256([]byte(raw))
	now := s.now().UTC()
	item := domain.ChannelServiceCapability{
		ID: domain.NewID("channel_capability"), PluginID: instance.PluginID, InstanceID: instance.ID,
		TokenHash: hex.EncodeToString(digest[:]), Scopes: uniqueScopes(scopes), Status: "active", IssuedAt: now, ExpiresAt: now.Add(ttl),
		TTLSeconds: int(ttl / time.Second),
	}
	item.TokenSecretRef = "channel/" + instance.ID + "/runtime/capability/" + item.ID
	if s.secrets == nil {
		return "", domain.ChannelServiceCapability{}, fmt.Errorf("secret store is unavailable")
	}
	if err := s.secrets.PutMany(map[string]string{item.TokenSecretRef: raw}); err != nil {
		return "", domain.ChannelServiceCapability{}, err
	}
	if err := s.store.CreateChannelCapability(ctx, item); err != nil {
		_ = s.secrets.DeleteMany([]string{item.TokenSecretRef})
		return "", domain.ChannelServiceCapability{}, err
	}
	return raw, item, nil
}

func uniqueScopes(scopes []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" || seen[scope] {
			continue
		}
		seen[scope] = true
		result = append(result, scope)
	}
	return result
}

func (s *Service) AuthenticateCapability(ctx context.Context, raw, requiredScope string) (RuntimeClaims, error) {
	if raw == "" {
		return RuntimeClaims{}, ErrCapabilityInvalid
	}
	digest := sha256.Sum256([]byte(raw))
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	item, err := s.store.ChannelCapabilityByHash(lookupCtx, hex.EncodeToString(digest[:]))
	cancel()
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return RuntimeClaims{}, err
	}
	now := s.now().UTC()
	if errors.Is(err, sql.ErrNoRows) || item.Status != "active" || !item.ExpiresAt.After(now) {
		return RuntimeClaims{}, ErrCapabilityInvalid
	}
	scopes := map[string]bool{}
	for _, scope := range item.Scopes {
		scopes[scope] = true
	}
	if requiredScope != "" && !scopes[requiredScope] {
		return RuntimeClaims{}, ErrCapabilityScope
	}
	expiresAt := item.ExpiresAt
	// Use a fraction of the original lifetime for short-lived capabilities.
	ttl := time.Duration(item.TTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = item.ExpiresAt.Sub(item.IssuedAt)
	}
	interval := min(capabilityTouchInterval, ttl/4)
	if interval > 0 && !now.Before(item.LastUsedAt.Add(interval)) && s.reserveCapabilityTouch(item.ID, now, interval) {
		touchCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		renewed := now.Add(ttl)
		if renewed.Before(expiresAt) {
			renewed = expiresAt
		}
		if err := s.store.TouchChannelCapability(touchCtx, item.ID, now, renewed); err == nil {
			expiresAt = renewed
		}
	}
	return RuntimeClaims{CapabilityID: item.ID, PluginID: item.PluginID, InstanceID: item.InstanceID, Scopes: scopes, ExpiresAt: expiresAt}, nil
}

// Reserve an attempt before writing, including when the previous write failed.
func (s *Service) reserveCapabilityTouch(id string, now time.Time, interval time.Duration) bool {
	s.capabilityTouchMu.Lock()
	defer s.capabilityTouchMu.Unlock()
	if now.Before(s.capabilityTouches[id]) {
		return false
	}
	if len(s.capabilityTouches) >= maxCapabilityTouches {
		for id, next := range s.capabilityTouches {
			if !now.Before(next) {
				delete(s.capabilityTouches, id)
			}
		}
		if len(s.capabilityTouches) >= maxCapabilityTouches {
			return false
		}
	}
	if s.capabilityTouches == nil {
		s.capabilityTouches = make(map[string]time.Time)
	}
	s.capabilityTouches[id] = now.Add(interval)
	return true
}

func (s *Service) RevokeCapabilities(ctx context.Context, instanceID string) error {
	refs, err := s.store.RevokeChannelCapabilities(ctx, instanceID, s.now().UTC())
	if err != nil {
		return err
	}
	if s.secrets != nil {
		return s.secrets.DeleteMany(refs)
	}
	return nil
}

func (s *Service) EnqueueCommand(ctx context.Context, instanceID, kind, key string, payload map[string]any) (domain.ChannelPluginCommand, error) {
	if containsSensitiveField(payload) {
		return domain.ChannelPluginCommand{}, fmt.Errorf("command payload contains forbidden sensitive fields")
	}
	now := s.now().UTC()
	return s.store.EnqueueChannelCommand(ctx, domain.ChannelPluginCommand{
		ID: domain.NewID("channel_command"), InstanceID: instanceID, Kind: strings.TrimSpace(kind), IdempotencyKey: strings.TrimSpace(key),
		Payload: payload, Progress: map[string]any{}, Result: map[string]any{}, State: "pending", AvailableAt: now, CreatedAt: now,
	})
}

func (s *Service) ClaimCommands(ctx context.Context, claims RuntimeClaims, limit int) ([]domain.ChannelPluginCommand, error) {
	if !claims.Scopes["channel.command.claim"] {
		return nil, ErrCapabilityScope
	}
	return s.store.ClaimChannelCommands(ctx, claims.InstanceID, limit, s.now().UTC(), 30*time.Second)
}

func (s *Service) CommandProgress(ctx context.Context, claims RuntimeClaims, id, leaseID string, progress map[string]any) error {
	if !claims.Scopes["channel.command.progress"] {
		return ErrCapabilityScope
	}
	if containsSensitiveField(progress) {
		return fmt.Errorf("invalid_envelope")
	}
	return s.store.UpdateChannelCommandProgress(ctx, claims.InstanceID, id, leaseID, progress, s.now().UTC().Add(30*time.Second))
}

func (s *Service) CompleteCommand(ctx context.Context, claims RuntimeClaims, id, leaseID string, success bool, result map[string]any, errorCode string) error {
	if !claims.Scopes["channel.command.complete"] {
		return ErrCapabilityScope
	}
	if containsSensitiveField(result) {
		return fmt.Errorf("invalid_envelope")
	}
	if command, err := s.store.ChannelCommand(ctx, claims.InstanceID, id); err == nil {
		switch command.Kind {
		case "download_resource":
			if success {
				return fmt.Errorf("invalid_envelope")
			}
			return s.store.RetryChannelMediaCommand(ctx, claims.InstanceID, id, leaseID, errorCode, s.now().UTC())
		case store.FeishuGroupRefreshCommand:
			if success {
				return s.completeFeishuGroupRefresh(ctx, command, result, leaseID)
			}
		case "sync_chat_members":
			if success {
				if command.State != "leased" || command.LeaseID != leaseID || !command.LeaseUntil.After(s.now().UTC()) {
					return store.ErrChannelRevision
				}
				if err := s.applyChannelMemberSync(ctx, command, result); err != nil {
					return err
				}
			}
		}
	}
	return s.store.CompleteChannelCommand(ctx, claims.InstanceID, id, leaseID, success, result, errorCode, s.now().UTC())
}

func (s *Service) applyChannelMemberSync(ctx context.Context, command domain.ChannelPluginCommand, result map[string]any) error {
	conversationID := strings.TrimSpace(fmt.Sprint(command.Payload["conversation_id"]))
	conversation, err := s.store.ChannelConversation(ctx, conversationID)
	if err != nil || conversation.InstanceID != command.InstanceID {
		return fmt.Errorf("invalid_envelope")
	}
	rawMembers, ok := result["members"].([]any)
	if !ok {
		raw, marshalErr := json.Marshal(result["members"])
		if marshalErr != nil || json.Unmarshal(raw, &rawMembers) != nil {
			return fmt.Errorf("invalid_envelope")
		}
	}
	if len(rawMembers) > 1000 {
		return fmt.Errorf("invalid_envelope")
	}
	now := s.now().UTC()
	members := make([]store.ChannelMemberInput, 0, len(rawMembers))
	seen := map[string]bool{}
	for _, rawMember := range rawMembers {
		member, ok := rawMember.(map[string]any)
		if !ok {
			continue
		}
		externalID := strings.TrimSpace(fmt.Sprint(member["external_user_id"]))
		if externalID == "" || externalID == "<nil>" || seen[externalID] {
			continue
		}
		seen[externalID] = true
		isBot, _ := member["is_bot"].(bool)
		fallback := domain.ChannelFallbackMember
		if isBot {
			fallback = domain.ChannelFallbackBot
		}
		displayName := strings.TrimSpace(fmt.Sprint(member["display_name"]))
		if displayName == "<nil>" {
			displayName = ""
		}
		// A blank or placeholder name never replaces a resolved one.
		displayName = domain.ResolvedChannelDisplayName(displayName, command.InstanceID, externalID)
		identity, linkErr := s.store.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
			ID: domain.NewID("channel_identity"), InstanceID: command.InstanceID, ExternalUserID: externalID,
			Role: "participant", DisplayName: displayName,
			Status: "active", LinkedAt: now,
		}, safeChannelDisplayName("", fallback, command.InstanceID, externalID))
		if linkErr != nil {
			return linkErr
		}
		members = append(members, store.ChannelMemberInput{IdentityLinkID: identity.ID, IsBot: isBot})
	}
	if err := s.store.ReplaceProviderChannelMembers(ctx, conversation.ID, members, now); err != nil {
		return err
	}
	return s.store.EnsureCurrentChannelBot(ctx, conversation.ID, now)
}

func (s *Service) ClaimDeliveries(ctx context.Context, claims RuntimeClaims, limit int) ([]domain.ChannelDelivery, error) {
	if !claims.Scopes["channel.delivery.claim"] {
		return nil, ErrCapabilityScope
	}
	instance, provider, ok, err := s.deliveryProvider(ctx, claims)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ClaimChannelDeliveriesWithClock(ctx, claims.InstanceID, limit, s.now, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if !ok || len(items) == 0 {
		return items, nil
	}
	app := items[:0]
	for _, item := range items {
		sent, err := provider.TryClaimFallback(ctx, s, instance, item)
		if err != nil {
			return nil, err
		}
		if sent {
			continue
		}
		app = append(app, item)
	}
	return app, nil
}

func (s *Service) AckDelivery(ctx context.Context, claims RuntimeClaims, id, leaseID, providerMessageID, providerRequestID string, providerThreadID *string) error {
	if !claims.Scopes["channel.delivery.ack"] {
		return ErrCapabilityScope
	}
	return s.store.AckChannelDelivery(ctx, claims.InstanceID, id, leaseID, providerMessageID, providerRequestID, providerThreadID, s.now().UTC())
}

func (s *Service) NackDelivery(ctx context.Context, claims RuntimeClaims, id, leaseID, errorCode, certainty string, retryAfter time.Duration, permanent bool, providerRequestID string) error {
	if !claims.Scopes["channel.delivery.ack"] {
		return ErrCapabilityScope
	}
	if certainty != "confirmed_failure" && certainty != "unknown" {
		return fmt.Errorf("invalid_envelope")
	}
	instance, provider, ok, err := s.deliveryProvider(ctx, claims)
	if err != nil {
		return err
	}
	if ok {
		result, err := provider.HandleDeliveryNack(ctx, s, instance, id, leaseID, errorCode, certainty, providerRequestID)
		if err != nil || result.Handled {
			return err
		}
		if result.ForcePermanent {
			permanent = true
		}
	}
	return s.store.NackChannelDelivery(ctx, claims.InstanceID, id, leaseID, errorCode, certainty, retryAfter, permanent, providerRequestID, s.now().UTC())
}

func (s *Service) UpdateHealth(ctx context.Context, claims RuntimeClaims, status, errorCode string, metadata ...map[string]string) error {
	if !claims.Scopes["channel.health.write"] {
		return ErrCapabilityScope
	}
	switch status {
	case "ready", "degraded", "error":
	default:
		return fmt.Errorf("invalid_envelope")
	}
	if status == "ready" {
		s.processMu.Lock()
		delete(s.processRetry, claims.InstanceID)
		delete(s.processFailures, claims.InstanceID)
		s.processMu.Unlock()
	}
	// A reset can revoke the process while its health request is in flight.
	metadata = append(metadata, map[string]string{"capability_id": claims.CapabilityID})
	return s.store.UpdateChannelInstanceHealth(ctx, claims.InstanceID, status, errorCode, s.now().UTC(), metadata...)
}

func containsSensitiveField(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "-", "_"), " ", "_"))
			if strings.Contains(normalized, "secret") || strings.Contains(normalized, "token") || normalized == "authorization" || normalized == "device_code" || normalized == "app_secret" {
				return true
			}
			if containsSensitiveField(child) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if containsSensitiveField(child) {
				return true
			}
		}
	}
	return false
}

func normalizedInboundReplyContext(input *domain.ChannelReplyContext) (*domain.ChannelReplyContext, error) {
	if input == nil {
		return nil, nil
	}
	result := *input
	result.ParentMessageID = strings.TrimSpace(result.ParentMessageID)
	result.RootMessageID = strings.TrimSpace(result.RootMessageID)
	result.ThreadID = strings.TrimSpace(result.ThreadID)
	result.MessageType = strings.TrimSpace(result.MessageType)
	result.Sender.DisplayName = strings.TrimSpace(result.Sender.DisplayName)
	result.Content = strings.TrimSpace(result.Content)
	result.Status = strings.ToLower(strings.TrimSpace(result.Status))
	result.ErrorCode = strings.TrimSpace(result.ErrorCode)
	if result.Status != "available" && result.Status != "unavailable" {
		return nil, fmt.Errorf("invalid_envelope")
	}
	if len(result.ParentMessageID) > 256 || len(result.RootMessageID) > 256 || len(result.ThreadID) > 256 ||
		len(result.MessageType) > 64 || len(result.Sender.DisplayName) > 256 || len(result.Content) > 128*1024 ||
		len(result.Resources) > 16 || len(result.ErrorCode) > 80 {
		return nil, fmt.Errorf("invalid_envelope")
	}
	for _, character := range result.ErrorCode {
		if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '_' {
			return nil, fmt.Errorf("invalid_envelope")
		}
	}
	if result.Status == "available" && result.Content == "" {
		result.Content = "[" + result.MessageType + " message]"
	}
	if result.Status == "unavailable" {
		result.Content = ""
		if result.ErrorCode == "" {
			result.ErrorCode = "reply_context_unavailable"
		}
	}
	resources := make([]domain.ChannelReplyResource, 0, len(result.Resources))
	for _, resource := range result.Resources {
		resource.Type = strings.ToLower(strings.TrimSpace(resource.Type))
		resource.FileName = strings.TrimSpace(resource.FileName)
		if resource.Type == "" || len(resource.Type) > 32 || len(resource.FileName) > 256 {
			continue
		}
		resources = append(resources, resource)
	}
	result.Resources = resources
	return &result, nil
}

func (s *Service) ReceiveInbound(ctx context.Context, claims RuntimeClaims, envelope domain.ChannelInboundEnvelope) (domain.ChannelInboxReceipt, bool, error) {
	s.runtimeWorkspaceMu.RLock()
	defer s.runtimeWorkspaceMu.RUnlock()
	if !claims.Scopes["channel.inbound.write"] {
		return domain.ChannelInboxReceipt{}, false, ErrCapabilityScope
	}
	replyContext, err := normalizedInboundReplyContext(envelope.ReplyContext)
	if err != nil {
		return domain.ChannelInboxReceipt{}, false, err
	}
	envelope.ReplyContext = replyContext
	if envelope.SchemaVersion != 1 || envelope.InstanceID != claims.InstanceID || strings.TrimSpace(envelope.ExternalEventID) == "" || strings.TrimSpace(envelope.ExternalSenderID) == "" {
		return domain.ChannelInboxReceipt{}, false, fmt.Errorf("invalid_envelope")
	}
	if envelope.EventType != "message" && envelope.EventType != "card_action" && envelope.EventType != "menu_action" {
		return domain.ChannelInboxReceipt{}, false, fmt.Errorf("invalid_envelope")
	}
	if envelope.ChatType != "p2p" && envelope.ChatType != "group" {
		return domain.ChannelInboxReceipt{}, false, fmt.Errorf("invalid_envelope")
	}
	if (envelope.EventType != "menu_action" && strings.TrimSpace(envelope.ExternalChatID) == "") || len([]byte(envelope.Content)) > 256*1024 || containsSensitiveField(envelope.CardAction) || containsSensitiveField(envelope.MenuAction) {
		return domain.ChannelInboxReceipt{}, false, fmt.Errorf("invalid_envelope")
	}
	if envelope.EventType == "menu_action" && (envelope.ChatType != "p2p" || !validChannelMenuKey(stringField(envelope.MenuAction, "key"))) {
		return domain.ChannelInboxReceipt{}, false, fmt.Errorf("invalid_envelope")
	}
	if envelope.FeishuWake != nil && (envelope.ChatType != "group" || envelope.EventType != "message") {
		return domain.ChannelInboxReceipt{}, false, fmt.Errorf("invalid_envelope")
	}
	envelope.MentionedOwner = false // Derived only from current group and owner records.
	var ownerWakeID string
	feishuGroup := false
	var route domain.ChannelTaskRoute
	if envelope.ChatType == "group" && envelope.EventType == "message" {
		instance, err := s.store.ChannelInstance(ctx, claims.InstanceID)
		if err != nil {
			return domain.ChannelInboxReceipt{}, false, err
		}
		feishuGroup = instance.ProviderKey == "feishu"
		if !feishuGroup {
			envelope.FeishuWake = nil
		}
		if feishuGroup {
			if err := normalizeGroupMetadata(&envelope); err != nil {
				return domain.ChannelInboxReceipt{}, false, err
			}
			if envelope.ExternalSenderID == stringField(instance.Config, "runtime_bot_open_id") {
				return domain.ChannelInboxReceipt{}, false, store.ErrChannelGroupSelf
			}
			if envelope.MentionedBot {
				// The primary mention always takes precedence, including dual mentions.
				envelope.FeishuWake = nil
			} else if envelope.FeishuWake != nil {
				// Ignore any plugin-supplied version and pin this receipt to the current binding.
				wake := *envelope.FeishuWake
				envelope.FeishuWake = &wake
				matched, err := s.feishuWakeMatches(ctx, instance, envelope, true)
				if err != nil {
					return domain.ChannelInboxReceipt{}, false, err
				}
				if matched {
					envelope.MentionedBot = true
				} else {
					envelope.FeishuWake = nil
				}
			}
			if domain.FeishuFullGroupMessagesEnabled(instance.Config) {
				ownerWakeID, err = s.store.FeishuOwnerMention(ctx, envelope)
				if err != nil {
					return domain.ChannelInboxReceipt{}, false, err
				}
				envelope.MentionedOwner = ownerWakeID != ""
			}
			route, err = s.feishuGroupIngressRoute(ctx, instance, envelope)
			if err != nil {
				s.logFeishuGroupRejection(ctx, envelope, err)
				return domain.ChannelInboxReceipt{}, false, err
			}
			// Keep the receipt honest: an unresolved name stays empty so the
			// processing step cannot mistake a placeholder for a real name.
			envelope.SenderDisplayName = domain.ResolvedChannelDisplayName(envelope.SenderDisplayName, instance.ID, envelope.ExternalSenderID)
		}
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return domain.ChannelInboxReceipt{}, false, err
	}
	digest := sha256.Sum256(raw)
	normalized := map[string]any{}
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return domain.ChannelInboxReceipt{}, false, err
	}
	now := s.now().UTC()
	if envelope.MentionedOwner {
		normalized["owner_wake_id"] = ownerWakeID
	}
	if envelope.OccurredAt.IsZero() {
		envelope.OccurredAt = now
		normalized["occurred_at"] = envelope.OccurredAt
	}
	receipt := domain.ChannelInboxReceipt{
		ID: domain.NewID("channel_inbox"), InstanceID: claims.InstanceID, ExternalEventID: envelope.ExternalEventID,
		EventType: envelope.EventType, PayloadDigest: hex.EncodeToString(digest[:]), NormalizedPayload: normalized,
		State: "received", OccurredAt: envelope.OccurredAt, ReceivedAt: now,
	}
	var duplicate bool
	if route.ConversationID != "" {
		stored, existing, groupErr := s.store.ReceiveChannelGroupMessage(ctx, receipt, route, envelope)
		if envelope.GroupMention() && errors.Is(groupErr, store.ErrChannelGroupUnbound) {
			// The route may have been released since the ingress lookup.
			// An explicit mention can still enter the original inbox.
			receipt, duplicate, err = s.store.ReceiveFeishuHostMention(ctx, receipt, envelope.ExternalChatID, envelope.ExternalMessageID)
		} else {
			receipt, duplicate, err = stored, existing, groupErr
			s.logFeishuGroupRejection(ctx, envelope, err)
		}
	} else if feishuGroup && envelope.GroupMention() {
		receipt, duplicate, err = s.store.ReceiveFeishuHostMention(ctx, receipt, envelope.ExternalChatID, envelope.ExternalMessageID)
	} else {
		receipt, duplicate, err = s.store.ReceiveChannelInbox(ctx, receipt)
	}
	if err == nil && !duplicate && receipt.State == "received" {
		select {
		case s.wakeInbound <- struct{}{}:
		default:
		}
	}
	return receipt, duplicate, err
}

func (s *Service) processInboundBatch(ctx context.Context) error {
	if s.application == nil {
		return nil
	}
	items, err := s.store.ClaimChannelInbox(ctx, 20, s.now().UTC(), time.Minute)
	if err != nil {
		return err
	}
	for _, receipt := range items {
		if err := s.processInbound(ctx, receipt); err != nil {
			if errors.Is(err, app.ErrRoundClosePending) {
				// Keep the original processing lease. ClaimChannelInbox will
				// reclaim it on expiry. No message or attachment was bound.
				continue
			}
			s.logger.Warn("channel inbound receipt failed", "receipt_id", receipt.ID, "error", err)
			_ = s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "failed", receipt.ConversationID, "", safeOutcome(err), s.now().UTC())
		}
	}
	return nil
}

func safeOutcome(err error) string {
	if errors.Is(err, store.ErrChannelGroupUnbound) || errors.Is(err, store.ErrChannelGroupNotAllowed) {
		return err.Error()
	}
	value := err.Error()
	if strings.Contains(value, "owner") {
		return "owner_required"
	}
	if strings.Contains(value, "mention") {
		return "mention_required"
	}
	if strings.Contains(value, "runtime") {
		return "runtime_unavailable"
	}
	return "processing_failed"
}

func (s *Service) processInbound(ctx context.Context, receipt domain.ChannelInboxReceipt) error {
	s.runtimeWorkspaceMu.RLock()
	defer s.runtimeWorkspaceMu.RUnlock()
	raw, err := json.Marshal(receipt.NormalizedPayload)
	if err != nil {
		return err
	}
	var envelope domain.ChannelInboundEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	instance, err := s.store.ChannelInstance(ctx, receipt.InstanceID)
	if err != nil || (instance.Status != "ready" && instance.Status != "degraded") {
		return fmt.Errorf("channel runtime is not ready")
	}
	if envelope.EventType == "card_action" {
		return s.processCardAction(ctx, receipt, instance, envelope)
	}
	if envelope.EventType == "menu_action" {
		return s.processMenuAction(ctx, receipt, instance, envelope)
	}
	feishuGroup := instance.ProviderKey == "feishu" && envelope.ChatType == "group"
	var groupConversation domain.ChannelConversation
	var groupRoute domain.ChannelTaskRoute
	var groupReceipt store.ChannelGroupReceipt
	if feishuGroup {
		if envelope.MentionedOwner {
			id, err := s.store.FeishuOwnerMention(ctx, envelope)
			if err != nil {
				return err
			}
			if id == "" || id != receipt.NormalizedPayload["owner_wake_id"] {
				return store.ErrChannelGroupNotAllowed
			}
		}
		if envelope.FeishuWake != nil {
			matched, err := s.feishuWakeMatches(ctx, instance, envelope, false)
			if err != nil {
				return err
			}
			if !matched {
				return store.ErrChannelGroupNotAllowed
			}
		}
		allowed, allowErr := s.store.FeishuGroupMessageAllowed(ctx, instance, envelope.ExternalChatID, envelope.MentionedBot)
		if allowErr != nil {
			return allowErr
		}
		if !allowed {
			return store.ErrChannelGroupNotAllowed
		}
		if !envelope.GroupMention() && envelope.ThreadID == "" {
			return fmt.Errorf("group mention is required")
		}
		groupConversation, groupRoute, err = s.feishuGroupRoute(ctx, instance.ID, envelope.ExternalChatID, envelope.GroupMention())
		if err != nil && !errors.Is(err, store.ErrChannelGroupUnbound) {
			return err
		}
		groupReceipt, err = s.store.ChannelGroupReceipt(ctx, receipt.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !envelope.GroupMention() && groupReceipt.BatchID != "" {
			listened, err := s.store.ListenPendingFeishuTopic(ctx, receipt, groupReceipt, envelope, s.now().UTC())
			if err != nil || listened {
				return err
			}
		}
		if groupReceipt.BatchID != "" && (groupReceipt.ConversationID != groupConversation.ID ||
			groupReceipt.RouteID != groupRoute.ID || (groupRoute.ID != "" && groupReceipt.TargetTaskID != groupRoute.TargetTaskID)) {
			if !envelope.GroupMention() || groupReceipt.RouteID != "" {
				return store.ErrChannelGroupUnbound
			}
			// A host mention still reaches the current target if a Task was
			// bound while the receipt was waiting.
			groupReceipt = store.ChannelGroupReceipt{}
		}
		if !envelope.GroupMention() && groupReceipt.BatchID == "" {
			return store.ErrChannelGroupUnbound
		}
	}
	endpointKind := domain.ChannelEndpointGroupDigitalHuman
	role := "participant"
	var identity domain.ChannelIdentityLink
	if envelope.ChatType == "p2p" {
		envelope.SenderDisplayName = domain.ResolvedChannelDisplayName(envelope.SenderDisplayName, instance.ID, envelope.ExternalSenderID)
		endpointKind = domain.ChannelEndpointAssistantDM
		role = "owner"
		identity, err = s.store.ChannelOwnerIdentity(ctx, instance.ID)
		if err != nil || identity.ExternalUserID != envelope.ExternalSenderID || identity.OwnerID != instance.OwnerID {
			return fmt.Errorf("channel owner identity is required")
		}
		if identity.DisplayName == "" {
			identity.DisplayName = envelope.SenderDisplayName
			if identity.DisplayName == "" {
				if owner, ownerErr := s.store.OwnerByID(ctx, instance.OwnerID); ownerErr == nil {
					identity.DisplayName = owner.Username
				}
			}
		}
	} else {
		if !feishuGroup && !envelope.MentionedBot {
			return fmt.Errorf("group mention is required")
		}
		// Empty means "not resolved": the stored names win, and a placeholder is
		// only written for something that has never had a real name.
		envelope.ChatDisplayName = domain.ResolvedChannelDisplayName(envelope.ChatDisplayName, instance.ID, envelope.ExternalChatID)
		senderDisplayName := domain.ResolvedChannelDisplayName(envelope.SenderDisplayName, instance.ID, envelope.ExternalSenderID)
		senderFallback := domain.ChannelFallbackMember
		if envelope.SenderIsBot {
			senderFallback = domain.ChannelFallbackBot
		}
		identity, err = s.store.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
			ID: domain.NewID("channel_identity"), InstanceID: instance.ID, ExternalUserID: envelope.ExternalSenderID,
			Role: "participant", DisplayName: senderDisplayName, Status: "active", LinkedAt: s.now().UTC(),
		}, domain.ChannelFallbackDisplayName(senderFallback, instance.ID, envelope.ExternalSenderID))
		if err != nil {
			return err
		}
		if !envelope.SenderIsBot && identity.Role == "owner" && identity.OwnerID == instance.OwnerID {
			role = "owner"
		}
		envelope.SenderDisplayName = identity.DisplayName
	}
	endpoint, err := s.store.ChannelEndpoint(ctx, instance.ID, endpointKind)
	if err != nil || !endpoint.Enabled {
		return fmt.Errorf("channel endpoint is unavailable")
	}
	conversation := groupConversation
	if groupRoute.ID != "" {
		conversation, err = s.updateChannelConversationIdentity(ctx, conversation, instance, endpointKind, envelope)
	} else {
		scopeVersion := 1
		if endpointKind == domain.ChannelEndpointGroupDigitalHuman {
			scopeVersion = 2
		}
		scopeKey, err := s.scopeKey(instance.ID, endpointKind, identity.ID, envelope.ExternalChatID, envelope.ExternalSenderID)
		if err != nil {
			return err
		}
		conversation, err = s.ensureConversation(ctx, instance, endpoint, identity, envelope, scopeVersion, scopeKey)
	}
	if err != nil {
		return err
	}
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman {
		if err := s.store.UpsertChannelConversationMember(ctx, conversation.ID, identity.ID, envelope.SenderIsBot, envelope.OccurredAt); err != nil {
			s.logger.Warn("record channel member observation failed", "conversation_id", conversation.ID, "identity_link_id", identity.ID, "error", err)
		}
	}
	if endpointKind == domain.ChannelEndpointAssistantDM {
		released, err := s.releaseFinishedMixedPrivateChat(ctx, conversation.ID)
		if err != nil {
			return err
		}
		if released {
			// Cleanup may have moved the private chat's own Task.
			if conversation, err = s.store.ChannelConversation(ctx, conversation.ID); err != nil {
				return err
			}
		}
	}
	targetTaskID, routeMode := conversation.HostTaskID, "assistant"
	if groupRoute.ID != "" {
		targetTaskID, routeMode = groupRoute.TargetTaskID, "task_route"
	} else if route, routeErr := s.store.ActiveChannelTaskRoute(ctx, conversation.ID); routeErr == nil {
		targetTaskID, routeMode = route.TargetTaskID, "task_route"
	} else if endpointKind == domain.ChannelEndpointGroupDigitalHuman {
		routeMode = "group_qa"
	}
	needsDefaultHost := targetTaskID == ""
	// A group host follows the group's own read-only Workspace and is moved at
	// the start of its next Turn, so it is never replaced for a Workspace
	// difference here.
	if !needsDefaultHost && routeMode != "task_route" && endpointKind != domain.ChannelEndpointGroupDigitalHuman {
		// A business route can outlive a workspace switch. Recheck its
		// default host only when the conversation returns to default routing.
		if host, err := s.store.Task(ctx, targetTaskID); err == nil && host.ProjectID == instance.HostProjectID {
			needsDefaultHost = host.WorkspaceID != instance.ExecutionWorkspaceID()
		}
	}
	if needsDefaultHost && routeMode != "task_route" {
		hostEnvelope := envelope
		if endpointKind == domain.ChannelEndpointGroupDigitalHuman && hostEnvelope.ChatDisplayName == "" {
			// Reuse the name this group already has rather than a placeholder.
			hostEnvelope.ChatDisplayName = domain.ResolvedChannelDisplayName(conversation.DisplayName, instance.ID, envelope.ExternalChatID)
		}
		hostEnvelope = withChannelPlaceholderChatName(instance, endpointKind, hostEnvelope)
		host, err := s.createChannelHostTask(ctx, instance, endpoint, hostEnvelope)
		if err != nil {
			return err
		}
		if err := s.store.AdoptChannelConversationHost(ctx, conversation.ID, host.ID, s.now().UTC()); err != nil {
			s.discardUnusedChannelTask(ctx, host)
			return err
		}
		targetTaskID = host.ID
		conversation.HostTaskID = host.ID
	}
	if groupReceipt.BatchID != "" && ((groupReceipt.RouteID == "" && routeMode != "group_qa") ||
		(groupReceipt.TargetTaskID != "" && groupReceipt.TargetTaskID != targetTaskID)) {
		if !envelope.GroupMention() || groupReceipt.RouteID != "" {
			return store.ErrChannelGroupUnbound
		}
		groupReceipt = store.ChannelGroupReceipt{}
	}
	// A finished Task refuses further input, so the message would fail with
	// "task is completed" and the sender would see silence. Continue it in a
	// fresh Task instead of dropping the message.
	finished, finishedErr := s.finishedChannelTarget(ctx, targetTaskID)
	if finishedErr != nil {
		return finishedErr
	}
	if finished.ID != "" {
		if feishuGroup && !envelope.GroupMention() {
			return store.ErrChannelGroupUnbound
		}
		if groupReceipt.RouteID == "" {
			// The existing host continuation creates a Task binding.
			groupReceipt = store.ChannelGroupReceipt{}
		}
		continued, continueErr := s.continueFinishedChannelTask(ctx, instance, conversation, endpointKind, finished, receipt.ID, groupRoute)
		if continueErr != nil {
			return continueErr
		}
		targetTaskID, routeMode = continued.ID, "task_route"
	}
	if finished.ID == "" && endpointKind == domain.ChannelEndpointAssistantDM {
		// Newly continued Tasks already have their runtime settings. Refresh
		// existing private-chat system Tasks to the Owner-chosen defaults.
		if targetTask, taskErr := s.store.Task(ctx, targetTaskID); taskErr == nil && targetTask.ProjectID == instance.HostProjectID {
			s.ensurePrivateChatTaskRuntime(ctx, targetTaskID)
		}
	}
	mentions := make([]map[string]any, 0, len(envelope.Mentions))
	for _, mention := range envelope.Mentions {
		if strings.TrimSpace(mention.ExternalUserID) == "" {
			continue
		}
		fallback := domain.ChannelFallbackMember
		if mention.IsBot {
			fallback = domain.ChannelFallbackBot
		}
		mentionDisplayName := strings.TrimSpace(mention.DisplayName)
		if mention.ExternalUserID == stringField(instance.Config, "runtime_bot_open_id") {
			mentionDisplayName = domain.ChannelBotDisplayName(instance.Config, instance.Name)
		}
		mentionDisplayName = domain.ResolvedChannelDisplayName(mentionDisplayName, instance.ID, mention.ExternalUserID)
		linked, linkErr := s.store.UpsertObservedChannelParticipant(ctx, domain.ChannelIdentityLink{
			ID: domain.NewID("channel_identity"), InstanceID: instance.ID, ExternalUserID: mention.ExternalUserID,
			Role: "participant", DisplayName: mentionDisplayName, Status: "active", LinkedAt: s.now().UTC(),
		}, safeChannelDisplayName("", fallback, instance.ID, mention.ExternalUserID))
		if linkErr == nil {
			if err := s.store.UpsertChannelMention(ctx, conversation.ID, linked.ID, mention, envelope.OccurredAt, instance); err != nil {
				s.logger.Warn("record channel member observation failed", "conversation_id", conversation.ID, "identity_link_id", linked.ID, "error", err)
			}
			mentions = append(mentions, map[string]any{"identity_link_id": linked.ID, "display_name": linked.DisplayName, "is_bot": mention.IsBot})
		}
	}
	botDialogueTurns := 0
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman && envelope.SenderIsBot {
		if groupReceipt.BatchID != "" {
			botDialogueTurns, _ = s.store.ChannelTopicBotTurns(ctx, conversation.ID, envelope.ThreadID)
		} else {
			botDialogueTurns, _ = s.store.ChannelBotDialogueTurnCount(ctx, targetTaskID, conversation.ID)
		}
		botDialogueTurns++
	}
	routeContext := map[string]any{"mode": routeMode, "target_task_id": targetTaskID}
	if routeMode == "task_route" {
		// Pin the receipt to the binding it arrived under. A reply after the
		// group was unbound and bound again, or taken over, is refused.
		if route, routeErr := s.store.ActiveChannelTaskRoute(ctx, conversation.ID); routeErr == nil && route.TargetTaskID == targetTaskID {
			routeContext["route_id"] = route.ID
		}
	}
	provenance := map[string]any{
		"schema": "aha.channel-context/v1", "instance_id": instance.ID, "provider": instance.ProviderKey,
		"instance_name": instance.Name,
		"endpoint":      endpointKind, "conversation_id": conversation.ID, "chat_display_name": conversation.DisplayName,
		"actor":    map[string]any{"identity_link_id": identity.ID, "role": role, "is_owner": role == "owner", "display_name": identity.DisplayName, "is_bot": envelope.SenderIsBot},
		"mentions": mentions,
		"route":    routeContext, "inbound_receipt_id": receipt.ID,
	}
	if feishuGroup {
		provenance["chat_id"] = envelope.ExternalChatID
		provenance["thread_id"] = envelope.ThreadID
		provenance["root_id"] = envelope.RootID
		provenance["group_batch_id"] = groupReceipt.BatchID
		provenance["mentioned_owner"] = envelope.MentionedOwner
		provenance["mentioned_bot"] = envelope.MentionedBot
		provenance["actor"].(map[string]any)["sender_type"] = envelope.SenderType
	}
	if envelope.ReplyContext != nil {
		replyContext := *envelope.ReplyContext
		replyContext.Sender.DisplayName = safeChannelDisplayName(replyContext.Sender.DisplayName, domain.ChannelFallbackQuoted, instance.ID, replyContext.ParentMessageID)
		provenance["reply_context"] = replyContext
	}
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman && envelope.SenderIsBot {
		provenance["bot_dialogue"] = map[string]any{
			"active": true, "turn": botDialogueTurns,
		}
	}
	attachmentIDs, warning, pending, err := s.inboundAttachments(ctx, receipt, conversation, targetTaskID, envelope, instance.ProviderKey == "feishu")
	if errors.Is(err, errMediaRouteChanged) {
		if noticeErr := s.store.EnqueueChannelControlDelivery(ctx, instance.ID, conversation.ID, receipt.ID+":media-route-changed", "media_notice", map[string]any{"text": "接管目标已变化，本条消息及附件未转发，请在当前会话重新发送。", "reply_to_receipt_id": receipt.ID}, s.now().UTC()); noticeErr != nil {
			return noticeErr
		}
		return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "media_route_changed", s.now().UTC())
	}
	if err != nil {
		return err
	}
	if pending {
		return s.store.DeferChannelInbox(ctx, receipt.ID, receipt.LeaseID, conversation.ID, s.now().UTC().Add(2*time.Second))
	}
	if warning != "" {
		envelope.Content = strings.TrimSpace(envelope.Content + "\n[渠道附件提示] " + warning)
	}
	_, err = s.application.SubmitChannelMessageWithAttachments(ctx, receipt.ID, receipt.LeaseID, conversation.ID, targetTaskID, envelope.Content, provenance, attachmentIDs)
	return err
}

func validChannelMenuKey(key string) bool {
	switch key {
	case "aha.project.query", "aha.workspace.query", "aha.task.query", "aha.task.create":
		return true
	default:
		return false
	}
}

func (s *Service) processMenuAction(ctx context.Context, receipt domain.ChannelInboxReceipt, instance domain.ChannelInstance, envelope domain.ChannelInboundEnvelope) error {
	identity, err := s.store.ChannelOwnerIdentity(ctx, instance.ID)
	if err != nil || identity.ExternalUserID != envelope.ExternalSenderID || identity.OwnerID != instance.OwnerID {
		return fmt.Errorf("channel owner identity is required")
	}
	conversation, err := s.ensureOwnerMenuConversation(ctx, instance, identity, envelope)
	if err != nil {
		return err
	}
	key := stringField(envelope.MenuAction, "key")
	catalog, err := s.allowedChannelCatalog(ctx)
	if err != nil {
		return err
	}
	var payload map[string]any
	switch key {
	case "aha.project.query":
		payload = projectMenuPayload(catalog.projects)
	case "aha.workspace.query":
		payload = workspaceQueryFormPayload(catalog.projects)
	case "aha.task.query":
		payload = taskQueryFormPayload(catalog.projects)
		if actions := s.activeRouteMenuActions(ctx, conversation); len(actions) > 0 {
			payload["actions"] = actions
		}
	case "aha.task.create":
		payload = taskCreateProjectFormPayload(catalog.projects)
	default:
		return fmt.Errorf("unsupported menu action")
	}
	if err := s.store.EnqueueChannelControlDelivery(ctx, instance.ID, conversation.ID, receipt.ID+":menu", "menu_result", payload, s.now().UTC()); err != nil {
		return err
	}
	return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "menu_control", s.now().UTC())
}

func (s *Service) ensureOwnerMenuConversation(ctx context.Context, instance domain.ChannelInstance, identity domain.ChannelIdentityLink, envelope domain.ChannelInboundEnvelope) (domain.ChannelConversation, error) {
	conversation, err := s.store.OwnerChannelConversation(ctx, instance.ID)
	if err == nil && conversation.Status == "active" {
		return conversation, nil
	}
	endpoint, endpointErr := s.store.ChannelEndpoint(ctx, instance.ID, domain.ChannelEndpointAssistantDM)
	if endpointErr != nil || !endpoint.Enabled {
		return domain.ChannelConversation{}, fmt.Errorf("channel owner conversation is required")
	}
	menuEnvelope := envelope
	menuEnvelope.ExternalChatID = "open_id:" + envelope.ExternalSenderID
	scopeKey, scopeErr := s.scopeKey(instance.ID, endpoint.Kind, identity.ID, menuEnvelope.ExternalChatID, envelope.ExternalSenderID)
	if scopeErr != nil {
		return domain.ChannelConversation{}, scopeErr
	}
	return s.ensureConversation(ctx, instance, endpoint, identity, menuEnvelope, 1, scopeKey)
}

type channelCatalog struct {
	projects   []domain.Project
	workspaces []domain.Workspace
	tasks      []domain.Task
}

func (s *Service) allowedChannelCatalog(ctx context.Context) (channelCatalog, error) {
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return channelCatalog{}, err
	}
	workspaces, err := s.store.ListWorkspaces(ctx, "")
	if err != nil {
		return channelCatalog{}, err
	}
	tasks, err := s.store.ListTasks(ctx, "")
	if err != nil {
		return channelCatalog{}, err
	}
	result := channelCatalog{}
	for _, project := range projects {
		if !s.store.IsManagedChannelProject(ctx, project.ID) && project.ProjectType != "knowledge" {
			result.projects = append(result.projects, project)
		}
	}
	for _, workspace := range workspaces {
		if !workspace.ReadOnly && !s.store.IsManagedChannelWorkspace(ctx, workspace.ID) {
			result.workspaces = append(result.workspaces, workspace)
		}
	}
	for _, task := range tasks {
		if !task.ReadOnly && !s.store.IsManagedChannelTask(ctx, task.ID) {
			result.tasks = append(result.tasks, task)
		}
	}
	return result, nil
}

func projectOptions(projects []domain.Project) []map[string]any {
	options := make([]map[string]any, 0, len(projects))
	for index, project := range projects {
		if index >= 100 {
			break
		}
		options = append(options, map[string]any{"label": project.Name, "value": project.ID})
	}
	return options
}

func workspaceOptions(projects []domain.Project, workspaces []domain.Workspace) []map[string]any {
	projectNames := map[string]string{}
	for _, project := range projects {
		projectNames[project.ID] = project.Name
	}
	options := make([]map[string]any, 0, len(workspaces))
	for _, workspace := range workspaces {
		if len(options) >= 100 {
			break
		}
		options = append(options, map[string]any{"label": projectNames[workspace.ProjectID] + " / " + workspace.Name, "value": workspace.ID})
	}
	return options
}

func projectMenuPayload(projects []domain.Project) map[string]any {
	lines := []string{"AHA 直接查询，未调用 Agent。"}
	for index, project := range projects {
		if index >= 20 {
			lines = append(lines, "…仅展示前 20 个项目")
			break
		}
		lines = append(lines, fmt.Sprintf("**%d. %s**", index+1, menuSafeText(project.Name)))
	}
	if len(projects) == 0 {
		lines = append(lines, "当前 allowlist 内没有可用项目。")
	}
	return map[string]any{"kind": "menu_card", "title": "查询项目", "template": "blue", "markdown": strings.Join(lines, "\n")}
}

func workspaceQueryFormPayload(projects []domain.Project) map[string]any {
	return map[string]any{
		"kind": "menu_card", "title": "查询 Workspace", "template": "blue", "markdown": "请先选择项目。查询由 AHA 直接执行，不调用 Agent。",
		"fields": []map[string]any{{"type": "select", "name": "project_id", "label": "Project", "options": projectOptions(projects)}},
		"submit": map[string]any{"label": "查询", "value": map[string]any{"kind": "menu_control", "menu_action": "workspace.query"}},
	}
}

func taskQueryFormPayload(projects []domain.Project) map[string]any {
	statuses := []map[string]any{{"label": "全部", "value": "all"}, {"label": "进行中", "value": "active"}, {"label": "等待处理", "value": "waiting_user"}, {"label": "已完成", "value": "completed"}, {"label": "失败", "value": "failed"}, {"label": "阻塞", "value": "blocked"}}
	return map[string]any{
		"kind": "menu_card", "title": "查询 Task", "template": "blue", "markdown": "请选择筛选条件。查询由 AHA 直接执行，不调用 Agent。",
		"fields": []map[string]any{
			{"type": "select", "name": "project_id", "label": "Project", "options": projectOptions(projects)},
			{"type": "select", "name": "status", "label": "状态", "options": statuses},
			{"type": "text", "name": "keyword", "label": "关键词（可选）", "max_length": 100},
		},
		"submit": map[string]any{"label": "查询", "value": map[string]any{"kind": "menu_control", "menu_action": "task.query"}},
	}
}

func taskCreateProjectFormPayload(projects []domain.Project) map[string]any {
	return map[string]any{
		"kind": "menu_card", "title": "创建 Task · 选择 Project", "template": "blue", "markdown": "先选择 Project，下一步只会显示该 Project 下可用的 Workspace。",
		"fields": []map[string]any{{"type": "select", "name": "project_id", "label": "Project", "options": projectOptions(projects)}},
		"submit": map[string]any{"label": "下一步", "value": map[string]any{"kind": "menu_control", "menu_action": "task.create.workspaces"}},
	}
}

func taskCreateDetailsFormPayload(project domain.Project, workspaces []domain.Workspace) map[string]any {
	options := []map[string]any{}
	for _, workspace := range workspaces {
		if workspace.ProjectID == project.ID {
			options = append(options, map[string]any{"label": workspace.Name, "value": workspace.ID})
		}
	}
	if len(options) == 0 {
		return menuValidationErrorPayload("该 Project 当前没有可用 Workspace，请先在 AHA 中配置 Workspace。")
	}
	return map[string]any{
		"kind": "menu_card", "title": "创建 Task · " + project.Name, "template": "blue", "markdown": "请选择 Workspace 并填写任务内容。Runtime 默认继承渠道设置；提交后仍需一次确认。",
		"fields": []map[string]any{
			{"type": "select", "name": "workspace_id", "label": "Workspace", "options": options},
			{"type": "text", "name": "title", "label": "标题", "max_length": 200},
			{"type": "multiline", "name": "request", "label": "需求", "max_length": 1000},
		},
		"submit": map[string]any{"label": "生成预览", "value": map[string]any{"kind": "menu_control", "menu_action": "task.create.preview", "project_id": project.ID}},
	}
}

func menuSafeText(value string) string {
	value = strings.TrimSpace(value)
	if len([]rune(value)) > 120 {
		value = string([]rune(value)[:120]) + "…"
	}
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "`", "'", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;").Replace(value)
}

// channelAgentContext resolves the channel message a private-chat or group
// tool acts for, from that message's own source, never from whatever else the
// Turn received. An explicit receipt must be one delivered to this Turn.
// Without one, a Turn whose channel messages come from several conversations
// or topics is refused with the list of receipts: neither the starting
// conversation nor the latest private-chat message stands in for the message a
// call is about. When every channel message came from the private chat, the
// private-chat tools act for it (the latest one); a Turn without one has no
// private-chat tools, even when the Web shares it. Group tools likewise use
// the Turn's channel context only while it has a single source.
func (s *Service) channelAgentContext(ctx context.Context, claims agentapi.Claims, endpointRequired, receiptID string) (app.AgentCallContext, map[string]any, domain.ChannelIdentityLink, error) {
	call, err := s.application.AgentCallContext(ctx, claims, true)
	if err != nil {
		return app.AgentCallContext{}, nil, domain.ChannelIdentityLink{}, err
	}
	var channelContext map[string]any
	receiptID = strings.TrimSpace(receiptID)
	switch {
	case receiptID != "":
		channelContext, err = s.store.ChannelContextForReceipt(ctx, call.Task.ID, call.Turn.ID, receiptID)
	case endpointRequired == domain.ChannelEndpointAssistantDM:
		var receipts []store.TurnChannelReceipt
		receipts, err = s.store.TurnChannelReceipts(ctx, call.Task.ID, call.Turn.ID)
		if err == nil {
			if sourcesErr := store.TurnChannelSourcesError(receipts); sourcesErr != nil {
				return app.AgentCallContext{}, nil, domain.ChannelIdentityLink{}, sourcesErr
			}
		}
		for index := len(receipts) - 1; err == nil && index >= 0; index-- {
			if receipts[index].Endpoint == domain.ChannelEndpointAssistantDM {
				channelContext = receipts[index].Context
				break
			}
		}
		if err == nil && channelContext == nil {
			channelContext, err = s.store.ChannelContextForInboxBatch(ctx, call.Turn.InboxBatchID)
		}
	default:
		channelContext, err = s.application.TurnDefaultChannelContext(ctx, call)
		if _, ambiguous := store.IsChannelRouteError(err); ambiguous {
			return app.AgentCallContext{}, nil, domain.ChannelIdentityLink{}, err
		}
	}
	if err != nil || strings.TrimSpace(fmt.Sprint(channelContext["endpoint"])) != endpointRequired {
		return app.AgentCallContext{}, nil, domain.ChannelIdentityLink{}, app.ErrAgentCallForbidden
	}
	if err := s.channelContextStillBound(ctx, call.Task.ID, channelContext); err != nil {
		return app.AgentCallContext{}, nil, domain.ChannelIdentityLink{}, err
	}
	instanceID := strings.TrimSpace(fmt.Sprint(channelContext["instance_id"]))
	identity, err := s.store.ChannelOwnerIdentity(ctx, instanceID)
	if err != nil && endpointRequired == domain.ChannelEndpointAssistantDM {
		return app.AgentCallContext{}, nil, domain.ChannelIdentityLink{}, app.ErrAgentCallForbidden
	}
	if endpointRequired == domain.ChannelEndpointAssistantDM {
		actor, _ := channelContext["actor"].(map[string]any)
		if strings.TrimSpace(fmt.Sprint(actor["identity_link_id"])) != identity.ID || strings.TrimSpace(fmt.Sprint(actor["role"])) != "owner" {
			return app.AgentCallContext{}, nil, domain.ChannelIdentityLink{}, app.ErrAgentCallForbidden
		}
	}
	return call, channelContext, identity, nil
}

// channelContextStillBound keeps an operation of a Task-bound conversation
// with the message it came from: that message's binding must still be the
// conversation's active binding, to this Task. After an unbind, a rebind or a
// move to another Task (a private chat taken over by another Task, say), the
// old message no longer acts for anyone, so no confirmation card is created
// against the new binding. Hosted conversations keep their own rules.
func (s *Service) channelContextStillBound(ctx context.Context, taskID string, channelContext map[string]any) error {
	route, _ := channelContext["route"].(map[string]any)
	if stringField(route, "mode") != "task_route" {
		return nil
	}
	changed := &store.ChannelRouteError{
		Code:    store.ChannelRouteErrorRouteChanged,
		Message: store.ChannelReceiptBindingChangedMessage,
		Targets: []store.ChannelRouteTarget{{ConversationID: stringField(channelContext, "conversation_id"), ReceiptID: stringField(channelContext, "inbound_receipt_id")}},
	}
	active, err := s.store.ActiveChannelTaskRoute(ctx, stringField(channelContext, "conversation_id"))
	if errors.Is(err, sql.ErrNoRows) {
		return changed
	}
	if err != nil {
		return err
	}
	if active.TargetTaskID != taskID {
		return changed
	}
	onRoute, err := s.store.ChannelReceiptOnRoute(ctx, taskID, stringField(channelContext, "inbound_receipt_id"), active.ID)
	if err != nil {
		return err
	}
	if !onRoute {
		return changed
	}
	return nil
}

func (s *Service) AgentCatalog(ctx context.Context, claims agentapi.Claims, receiptID string) (map[string]any, error) {
	_, channelContext, _, err := s.channelAgentContext(ctx, claims, domain.ChannelEndpointAssistantDM, receiptID)
	if err != nil {
		return nil, err
	}
	catalog, err := s.allowedChannelCatalog(ctx)
	if err != nil {
		return nil, err
	}
	handoffs, _ := s.store.ChannelHandoffs(ctx, strings.TrimSpace(fmt.Sprint(channelContext["instance_id"])))
	return map[string]any{"projects": catalog.projects, "workspaces": catalog.workspaces, "tasks": catalog.tasks, "handoffs": handoffs}, nil
}

func (s *Service) CreateAgentHandoff(ctx context.Context, claims agentapi.Claims, summary, details, receiptID string) (domain.ChannelHandoff, error) {
	_, channelContext, _, err := s.channelAgentContext(ctx, claims, domain.ChannelEndpointGroupDigitalHuman, receiptID)
	if err != nil {
		return domain.ChannelHandoff{}, err
	}
	summary, details = strings.TrimSpace(summary), strings.TrimSpace(details)
	if summary == "" {
		return domain.ChannelHandoff{}, fmt.Errorf("handoff summary is required")
	}
	instanceID := strings.TrimSpace(fmt.Sprint(channelContext["instance_id"]))
	conversationID := strings.TrimSpace(fmt.Sprint(channelContext["conversation_id"]))
	receiptID = strings.TrimSpace(fmt.Sprint(channelContext["inbound_receipt_id"]))
	actor, _ := channelContext["actor"].(map[string]any)
	identityID := strings.TrimSpace(fmt.Sprint(actor["identity_link_id"]))
	if receiptID == "" || identityID == "" {
		return domain.ChannelHandoff{}, app.ErrAgentCallForbidden
	}
	ownerConversation, _ := s.store.OwnerChannelConversation(ctx, instanceID)
	now := s.now().UTC()
	return s.store.CreateChannelHandoff(ctx, domain.ChannelHandoff{
		ID: stableID("channel_handoff", instanceID, receiptID), InstanceID: instanceID, OriginConversationID: conversationID,
		OriginInboxID: receiptID, RequesterIdentityLinkID: identityID, OwnerConversationID: ownerConversation.ID,
		Summary: summary, Details: details, Source: map[string]any{"origin": "group_digital_human"}, State: "pending_owner", CreatedAt: now, UpdatedAt: now,
	})
}

func (s *Service) AgentChannelContext(ctx context.Context, claims agentapi.Claims) (map[string]any, error) {
	call, err := s.application.AgentCallContext(ctx, claims, true)
	if err != nil {
		return nil, err
	}
	value, err := s.store.ChannelContextForInboxBatch(ctx, call.Turn.InboxBatchID)
	if err != nil {
		return nil, app.ErrAgentCallForbidden
	}
	return value, nil
}

// AgentTaskChannelContacts returns one group's contacts. The group is the
// explicit conversation, else the group the Turn's channel input came from
// (when it all came from one group), else the Task's only group; several
// groups without a choice are refused.
func (s *Service) AgentTaskChannelContacts(ctx context.Context, claims agentapi.Claims, conversationID string) (domain.ChannelDestination, []domain.ChannelContact, error) {
	call, err := s.application.AgentCallContext(ctx, claims, true)
	if err != nil {
		return domain.ChannelDestination{}, nil, err
	}
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		// The Turn's group is a default only while all its channel messages
		// come from that one group and topic.
		if channelContext, contextErr := s.application.TurnDefaultChannelContext(ctx, call); contextErr == nil &&
			stringField(channelContext, "endpoint") == domain.ChannelEndpointGroupDigitalHuman {
			origin := stringField(channelContext, "conversation_id")
			if _, routeErr := s.store.ActiveChannelTaskRouteForTaskConversation(ctx, call.Task.ID, origin); routeErr == nil {
				conversationID = origin
			}
		}
	}
	return s.taskChannelContacts(ctx, call.Task.ID, conversationID)
}

// taskChannelContacts resolves one group route of the Task and returns its
// contacts. A ChannelRouteError lists the choices when the target is missing
// or invalid; other failures are reported as forbidden.
func (s *Service) taskChannelContacts(ctx context.Context, taskID, conversationID string) (domain.ChannelDestination, []domain.ChannelContact, error) {
	route, _, err := s.store.ResolveTaskChannelRoute(ctx, taskID, conversationID, true)
	if err != nil {
		if _, ok := store.IsChannelRouteError(err); ok {
			return domain.ChannelDestination{}, nil, err
		}
		return domain.ChannelDestination{}, nil, app.ErrAgentCallForbidden
	}
	conversation, err := s.store.ChannelConversation(ctx, route.ConversationID)
	if err != nil || conversation.Status != "active" {
		return domain.ChannelDestination{}, nil, app.ErrAgentCallForbidden
	}
	endpoint, err := s.store.ChannelEndpoint(ctx, route.InstanceID, domain.ChannelEndpointGroupDigitalHuman)
	if err != nil || endpoint.ID != conversation.EndpointID || !endpoint.Enabled {
		return domain.ChannelDestination{}, nil, app.ErrAgentCallForbidden
	}
	instance, err := s.store.ChannelInstance(ctx, route.InstanceID)
	if err != nil || (instance.Status != "ready" && instance.Status != "degraded") {
		return domain.ChannelDestination{}, nil, app.ErrAgentCallForbidden
	}
	contacts, err := s.store.TaskChannelContacts(ctx, taskID, route.InstanceID, route.ConversationID)
	if err != nil {
		return domain.ChannelDestination{}, nil, err
	}
	return domain.ChannelDestination{
		ConversationID: conversation.ID, InstanceID: instance.ID, InstanceName: instance.Name,
		EndpointKind: endpoint.Kind, DisplayName: conversation.DisplayName, Status: conversation.Status,
		RouteID: route.ID, RouteRevision: route.Revision, TargetTaskID: route.TargetTaskID, UpdatedAt: conversation.UpdatedAt,
	}, contacts, nil
}

func (s *Service) SendAgentTaskChannelMessage(ctx context.Context, claims agentapi.Claims, input AgentOutreachInput) (domain.ChannelDelivery, error) {
	call, err := s.application.AgentCallContext(ctx, claims, true)
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	destination, contacts, err := s.taskChannelContacts(ctx, call.Task.ID, input.ConversationID)
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	if strings.TrimSpace(input.Purpose) != "blocker" {
		return domain.ChannelDelivery{}, fmt.Errorf("purpose must be blocker")
	}
	return s.sendTaskChannelOutreach(ctx, call.Task.ID, call.Turn.ID, destination, contacts, input, "", s.now().UTC())
}

func (s *Service) AgentOwnerChannelOutreachAllowed(ctx context.Context, call app.AgentCallContext) bool {
	_, outreach := s.AgentChannelToolsAllowed(ctx, call, false)
	return outreach
}

// AgentChannelToolsAllowed evaluates both discovery gates with the already
// authenticated Turn. A Task with several groups still offers the tools; each
// call then has to name its group.
func (s *Service) AgentChannelToolsAllowed(ctx context.Context, call app.AgentCallContext, checkContacts bool) (contacts, outreach bool) {
	outreach = s.application.AgentOwnerChannelOutreachAllowed(ctx, call)
	if !checkContacts && !outreach {
		return false, false
	}
	available := false
	routes, err := s.store.ActiveChannelRouteTargetsForTask(ctx, call.Task.ID)
	if err == nil {
		for _, route := range routes {
			if route.EndpointKind != domain.ChannelEndpointGroupDigitalHuman {
				continue
			}
			if _, _, contactErr := s.taskChannelContacts(ctx, call.Task.ID, route.ConversationID); contactErr == nil {
				available = true
				break
			}
		}
	}
	return checkContacts && available, outreach && available
}

func (s *Service) SendOwnerRequestedChannelMessage(ctx context.Context, claims agentapi.Claims, input OwnerChannelOutreachInput) (domain.ChannelDelivery, error) {
	call, err := s.application.AgentCallContext(ctx, claims, true)
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	if !s.application.AgentOwnerChannelOutreachAllowed(ctx, call) {
		return domain.ChannelDelivery{}, app.ErrAgentCallForbidden
	}
	if strings.IndexFunc(input.RequestID, unicode.IsSpace) >= 0 {
		return domain.ChannelDelivery{}, fmt.Errorf("request_id must be a stable token up to 120 characters")
	}
	destination, contacts, err := s.taskChannelContacts(ctx, call.Task.ID, input.ConversationID)
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	return s.sendTaskChannelOutreach(ctx, call.Task.ID, call.Turn.ID, destination, contacts, AgentOutreachInput{
		RequestID: input.RequestID, Purpose: domain.ChannelOutreachOwnerRequest, Message: input.Message,
		MentionIdentityLinkIDs: input.MentionIdentityLinkIDs, AttachmentIDs: input.AttachmentIDs,
		ThreadAnchorReceiptID: input.ThreadAnchorReceiptID,
	}, "", s.now().UTC())
}

// SendPetTaskChannelMessage is the owner-approved path for the pet. It still
// requires a live Task channel route and a ready primary channel, but does not
// depend on an Agent API Turn token because the approval itself carries the
// owner's authority.
func (s *Service) SendPetTaskChannelMessage(ctx context.Context, send app.PetChannelSendRequest) (domain.ChannelDelivery, error) {
	if s.application == nil {
		return domain.ChannelDelivery{}, errors.New("channel runtime is unavailable")
	}
	task, err := s.store.Task(ctx, send.TaskID)
	if err != nil || task.ReadOnly {
		return domain.ChannelDelivery{}, errors.New("task is not eligible for channel outreach")
	}
	destination, contacts, err := s.taskChannelContacts(ctx, task.ID, send.ConversationID)
	if err != nil {
		return domain.ChannelDelivery{}, err
	}
	at := send.At
	if at.IsZero() {
		at = s.now().UTC()
	}
	if strings.TrimSpace(send.Purpose) != "blocker" {
		return domain.ChannelDelivery{}, fmt.Errorf("purpose must be blocker")
	}
	return s.sendTaskChannelOutreach(ctx, task.ID, send.TurnID, destination, contacts, AgentOutreachInput{
		RequestID: send.RequestID, Purpose: send.Purpose, Message: send.Message,
		MentionIdentityLinkIDs: send.MentionIDs, AttachmentIDs: send.AttachmentIDs,
	}, send.RouteID, at)
}

func (s *Service) sendTaskChannelOutreach(ctx context.Context, taskID, turnID string, destination domain.ChannelDestination, contacts []domain.ChannelContact, input AgentOutreachInput, expectedRouteID string, at time.Time) (domain.ChannelDelivery, error) {
	requestID := strings.TrimSpace(input.RequestID)
	purpose := strings.TrimSpace(input.Purpose)
	message := strings.TrimSpace(input.Message)
	tokenLength := len(requestID)
	if purpose == domain.ChannelOutreachOwnerRequest {
		tokenLength = utf8.RuneCountInString(requestID)
	}
	if requestID == "" || tokenLength > 120 || strings.ContainsAny(requestID, " \t\r\n/\\") {
		return domain.ChannelDelivery{}, fmt.Errorf("request_id must be a stable token up to 120 characters")
	}
	if message == "" || len([]rune(message)) > 1000 {
		return domain.ChannelDelivery{}, fmt.Errorf("message must contain 1 to 1000 characters")
	}
	// Mentions are optional: the Owner often asks for a message or attachment to
	// be posted to the group itself, with nobody to summon. Requiring a mention
	// made the Agent pick a random member just to pass validation, which pinged
	// an uninvolved person. When mentions are given they must still be real
	// contacts of the target group, not of another group of the same Task.
	available := map[string]bool{}
	for _, contact := range contacts {
		available[contact.IdentityLinkID] = true
	}
	identityIDs := make([]string, 0, len(input.MentionIdentityLinkIDs))
	seen := map[string]bool{}
	for _, identityID := range input.MentionIdentityLinkIDs {
		identityID = strings.TrimSpace(identityID)
		if identityID == "" || seen[identityID] || !available[identityID] {
			return domain.ChannelDelivery{}, fmt.Errorf("channel contact is not available in the target group")
		}
		seen[identityID] = true
		identityIDs = append(identityIDs, identityID)
	}
	if expectedRouteID == "" {
		expectedRouteID = destination.RouteID
	}
	delivery, conversationItemID, created, err := s.store.EnqueueTaskChannelOutreachTo(ctx, store.TaskChannelOutreachRequest{
		TaskID: taskID, TurnID: turnID, RequestID: requestID, Purpose: purpose, Message: message,
		ThreadAnchorReceiptID: input.ThreadAnchorReceiptID, ConversationID: destination.ConversationID,
		ExpectedRouteID: expectedRouteID, IdentityIDs: identityIDs, AttachmentIDs: input.AttachmentIDs, At: at,
	})
	if err == nil && created && s.application != nil {
		s.application.PublishAgentChannelOutreach(ctx, taskID, turnID, conversationItemID, len(identityIDs))
	}
	return delivery, err
}

// SendAgentChannelReply queues a reply from the HTTP API; input.RequestID is
// the caller's own token.
func (s *Service) SendAgentChannelReply(ctx context.Context, claims agentapi.Claims, input AgentChannelReplyInput) (domain.ChannelDelivery, error) {
	delivery, _, err := s.SendAgentChannelReplyOnce(ctx, claims, input, store.ChannelReplyFromHTTP)
	return delivery, err
}

// SendAgentChannelReplyOnce is SendAgentChannelReply for a reply that came in
// through origin, the endpoint the caller serves, and also reports whether
// the reply is new. A request ID that was already used from the same origin
// returns the earlier delivery (in whatever state it is now) and queues
// nothing.
func (s *Service) SendAgentChannelReplyOnce(ctx context.Context, claims agentapi.Claims, input AgentChannelReplyInput, origin store.ChannelReplyOrigin) (domain.ChannelDelivery, bool, error) {
	if s.application == nil {
		return domain.ChannelDelivery{}, false, app.ErrAgentCallForbidden
	}
	if _, err := s.application.AgentCallContext(ctx, claims, true); err != nil {
		return domain.ChannelDelivery{}, false, err
	}
	requestID := strings.TrimSpace(input.RequestID)
	receiptID := strings.TrimSpace(input.InboundReceiptID)
	message := strings.TrimSpace(input.Message)
	if requestID == "" || len(requestID) > 120 || strings.ContainsAny(requestID, " \t\r\n/\\") {
		return domain.ChannelDelivery{}, false, fmt.Errorf("request_id must be a stable token up to 120 characters")
	}
	if receiptID == "" {
		return domain.ChannelDelivery{}, false, fmt.Errorf("inbound_receipt_id is required")
	}
	if message == "" || len([]rune(message)) > 4000 {
		return domain.ChannelDelivery{}, false, fmt.Errorf("message must contain 1 to 4000 characters")
	}
	mentionIDs, err := s.replyMentionIDs(ctx, claims, receiptID, input.MentionIdentityLinkIDs)
	if err != nil {
		return domain.ChannelDelivery{}, false, err
	}
	// The store sends the trimmed text. It gets the text as received so it
	// can recognise an answer an older version hashed whitespace and all.
	delivery, conversationItemID, created, err := s.store.EnqueueAgentChannelReplyFrom(
		ctx, origin, claims.TaskID, claims.TurnID, requestID, receiptID, input.Message, mentionIDs, input.AttachmentIDs, s.now().UTC(),
	)
	if err != nil {
		reason := ""
		switch {
		case errors.Is(err, store.ErrChannelBotDialogueEnded), errors.Is(err, store.ErrChannelReplyEnded):
			reason = "reply_decision_end"
		}
		if reason != "" {
			s.application.SyncAgentChannelMessageStatuses(
				ctx, claims.TaskID, claims.TurnID, receiptID, "reply_rejected", reason, "",
			)
		}
		return delivery, false, err
	}
	if created {
		s.application.PublishAgentChannelReply(ctx, claims.TaskID, claims.TurnID, conversationItemID)
	}
	s.application.SyncAgentChannelMessageStatuses(
		ctx, claims.TaskID, claims.TurnID, receiptID, "replied", "", "",
	)
	return delivery, created, nil
}

// replyMentionIDs validates the extra people a reply wants to @. They must be
// contacts the Owner selected for the group the receipt came from, the same
// rule a blocker outreach message follows, so a reply cannot summon someone
// outreach could not, nor a contact of another group bound to the same Task.
func (s *Service) replyMentionIDs(ctx context.Context, claims agentapi.Claims, receiptID string, requested []string) ([]string, error) {
	if len(requested) == 0 {
		return nil, nil
	}
	channelContext, err := s.store.ChannelContextForReceipt(ctx, claims.TaskID, claims.TurnID, receiptID)
	if err != nil || stringField(channelContext, "endpoint") != domain.ChannelEndpointGroupDigitalHuman {
		return nil, fmt.Errorf("mentions are only available when replying in the Task's group channel")
	}
	_, contacts, err := s.taskChannelContacts(ctx, claims.TaskID, stringField(channelContext, "conversation_id"))
	if err != nil {
		return nil, fmt.Errorf("mentions are only available when replying in the Task's group channel")
	}
	available := map[string]bool{}
	for _, contact := range contacts {
		available[contact.IdentityLinkID] = true
	}
	identityIDs := make([]string, 0, len(requested))
	seen := map[string]bool{}
	for _, identityID := range requested {
		identityID = strings.TrimSpace(identityID)
		if identityID == "" || !available[identityID] {
			return nil, fmt.Errorf("channel contact is not available in the group this message came from")
		}
		if seen[identityID] {
			continue
		}
		seen[identityID] = true
		identityIDs = append(identityIDs, identityID)
	}
	return identityIDs, nil
}

func (s *Service) PreviewAgentAction(ctx context.Context, claims agentapi.Claims, input ActionPreviewInput) (domain.ChannelPendingAction, error) {
	_, channelContext, identity, err := s.channelAgentContext(ctx, claims, domain.ChannelEndpointAssistantDM, input.InboundReceiptID)
	if err != nil {
		return domain.ChannelPendingAction{}, err
	}
	instanceID := strings.TrimSpace(fmt.Sprint(channelContext["instance_id"]))
	conversationID := strings.TrimSpace(fmt.Sprint(channelContext["conversation_id"]))
	operation := strings.TrimSpace(input.Operation)
	precondition, preview := map[string]any{}, map[string]any{"operation": operation}
	targetType, targetID := "", strings.TrimSpace(input.TargetID)
	switch operation {
	case "takeover":
		task, err := s.store.Task(ctx, targetID)
		if err != nil || task.ReadOnly || s.store.IsManagedChannelTask(ctx, targetID) || !taskRouteEligible(task.Status) {
			return domain.ChannelPendingAction{}, fmt.Errorf("target task is not eligible for takeover")
		}
		targetType = "task"
		effect, releases, shared, occupant, effectErr := s.takeoverEffect(ctx, task.ID, conversationID)
		if effectErr != nil {
			return domain.ChannelPendingAction{}, effectErr
		}
		precondition = map[string]any{"task_id": task.ID, "status": task.Status, "updated_at": timeStringUTC(task.UpdatedAt), "release_route_ids": releases, "shared_route_ids": shared, "occupant_route_id": occupant}
		preview = map[string]any{"operation": operation, "task_id": task.ID, "task_code": task.Code, "title": task.Title, "effect": effect}
	case "exit":
		route, err := s.store.ActiveChannelTaskRoute(ctx, conversationID)
		if err != nil {
			return domain.ChannelPendingAction{}, fmt.Errorf("no active task route")
		}
		targetType, targetID = "task_route", route.TargetTaskID
		precondition = map[string]any{"route_id": route.ID, "route_revision": route.Revision, "task_id": route.TargetTaskID}
		preview = map[string]any{"operation": operation, "task_id": route.TargetTaskID, "effect": "仅解绑路由，不完成或中断 Task"}
	case "create_task":
		targetType = "task"
		projectID, workspaceID := stringField(input.Intent, "project_id"), stringField(input.Intent, "workspace_id")
		project, projectErr := s.store.Project(ctx, projectID)
		workspace, workspaceErr := s.store.Workspace(ctx, workspaceID)
		if projectErr != nil || workspaceErr != nil || workspace.ProjectID != project.ID || workspace.ReadOnly || s.store.IsManagedChannelProject(ctx, project.ID) {
			return domain.ChannelPendingAction{}, fmt.Errorf("task project or workspace is not eligible")
		}
		if stringField(input.Intent, "title") == "" || stringField(input.Intent, "request") == "" {
			return domain.ChannelPendingAction{}, fmt.Errorf("task title and request are required")
		}
		precondition = map[string]any{"project_id": project.ID, "project_updated_at": timeStringUTC(project.UpdatedAt), "workspace_id": workspace.ID, "workspace_updated_at": timeStringUTC(workspace.UpdatedAt)}
		preview = map[string]any{"operation": operation, "project": project.Name, "workspace": workspace.Name, "title": stringField(input.Intent, "title"), "request": stringField(input.Intent, "request")}
	case "status_change":
		task, err := s.store.Task(ctx, targetID)
		action := stringField(input.Intent, "action")
		if err != nil || task.ReadOnly || s.store.IsManagedChannelTask(ctx, task.ID) || (action != "complete" && action != "reopen" && action != "interrupt") {
			return domain.ChannelPendingAction{}, fmt.Errorf("task status change is not eligible")
		}
		targetType = "task"
		precondition = map[string]any{"task_id": task.ID, "status": task.Status, "updated_at": timeStringUTC(task.UpdatedAt), "action": action}
		preview = map[string]any{"operation": operation, "action": action, "task_id": task.ID, "task_code": task.Code, "title": task.Title, "current_status": task.Status}
	case "handoff_decision":
		handoff, err := s.store.ChannelHandoff(ctx, targetID)
		decision := stringField(input.Intent, "decision")
		if err != nil || handoff.InstanceID != instanceID || (handoff.State != "pending_owner" && handoff.State != "accepted_todo") || (decision != "accepted_todo" && decision != "accepted_task" && decision != "dismissed") {
			return domain.ChannelPendingAction{}, fmt.Errorf("handoff decision is not eligible")
		}
		targetType = "handoff"
		precondition = map[string]any{"handoff_id": handoff.ID, "state": handoff.State, "updated_at": timeStringUTC(handoff.UpdatedAt), "decision": decision}
		preview = map[string]any{"operation": operation, "decision": decision, "summary": handoff.Summary, "details": handoff.Details}
		if decision == "accepted_task" {
			if stringField(input.Intent, "title") == "" {
				input.Intent["title"] = handoff.Summary
			}
			if stringField(input.Intent, "request") == "" {
				input.Intent["request"] = handoff.Details
			}
			project, projectErr := s.store.Project(ctx, stringField(input.Intent, "project_id"))
			workspace, workspaceErr := s.store.Workspace(ctx, stringField(input.Intent, "workspace_id"))
			if projectErr != nil || workspaceErr != nil || workspace.ProjectID != project.ID || workspace.ReadOnly || s.store.IsManagedChannelProject(ctx, project.ID) || stringField(input.Intent, "request") == "" {
				return domain.ChannelPendingAction{}, fmt.Errorf("handoff task target is not eligible")
			}
			precondition["project_updated_at"], precondition["workspace_updated_at"] = timeStringUTC(project.UpdatedAt), timeStringUTC(workspace.UpdatedAt)
		}
	default:
		return domain.ChannelPendingAction{}, fmt.Errorf("unsupported channel action")
	}
	raw, _ := json.Marshal(precondition)
	digest := sha256.Sum256(raw)
	now := s.now().UTC()
	action := domain.ChannelPendingAction{
		ID: domain.NewID("channel_action"), InstanceID: instanceID, ConversationID: conversationID, ActorIdentityLinkID: identity.ID,
		Operation: operation, TargetType: targetType, TargetID: targetID, Intent: input.Intent, Preview: preview,
		Precondition: precondition, PreconditionHash: hex.EncodeToString(digest[:]), Status: "pending", ExpiresAt: now.Add(15 * time.Minute), CreatedAt: now, UpdatedAt: now,
	}
	// A private chat bound to this Task: the card is written only while the
	// chat is still bound to it on the binding the message came under, checked
	// in the transaction that writes the card. The check above can be passed
	// by a handoff that lands before this write.
	if route, _ := channelContext["route"].(map[string]any); stringField(route, "mode") == "task_route" {
		return s.store.CreateChannelPendingActionForTaskRoute(ctx, action, claims.TaskID, stringField(channelContext, "inbound_receipt_id"))
	}
	return s.store.CreateChannelPendingAction(ctx, action)
}

// takeoverEffect spells out what a channel-side takeover card changes. It
// lists the routes the card releases (the Task's previous private chat) and the
// ones that stay and share the Task's context, so the confirmation can only do
// what the card showed. It also returns the route holding the private chat now
// ("" when free); the confirmation is refused if that holder changed after the
// card was shown.
func (s *Service) takeoverEffect(ctx context.Context, taskID, conversationID string) (string, []string, []string, string, error) {
	occupant := ""
	if route, err := s.store.ActiveChannelTaskRoute(ctx, conversationID); err == nil {
		occupant = route.ID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil, "", err
	}
	effect, releases, shared, err := s.takeoverReleases(ctx, taskID, conversationID)
	return effect, releases, shared, occupant, err
}

// takeoverReleases describes what connecting the Owner private chat to a Task
// does to that Task's other bindings. Only a private chat already bound to it
// (from another instance) is released; groups stay bound and share the Task's
// working context with the private chat, so the card names them too.
func (s *Service) takeoverReleases(ctx context.Context, taskID, conversationID string) (string, []string, []string, error) {
	targets, err := s.store.ActiveChannelRouteTargetsForTask(ctx, taskID)
	if err != nil {
		return "", nil, nil, err
	}
	labels := store.ChannelRouteTargetLabels(targets)
	releaseLabels, releases, sharedLabels, shared := []string{}, []string{}, []string{}, []string{}
	for _, target := range targets {
		if target.ConversationID == conversationID {
			continue
		}
		if target.EndpointKind == domain.ChannelEndpointAssistantDM {
			releaseLabels = append(releaseLabels, labels[target.ConversationID])
			releases = append(releases, target.RouteID)
		} else {
			sharedLabels = append(sharedLabels, labels[target.ConversationID])
			shared = append(shared, target.RouteID)
		}
	}
	parts := []string{"把 Owner 私聊连接到此 Task；不迁移或改变 Task"}
	if len(releaseLabels) > 0 {
		parts = append(parts, fmt.Sprintf("一个 Task 只能绑定一个 Owner 私聊，会解除它现在的私聊（%s），群聊绑定不变", strings.Join(releaseLabels, "、")))
	}
	if len(sharedLabels) > 0 {
		parts = append(parts, fmt.Sprintf("此 Task 还绑定了 %d 个群聊（%s），会保持绑定。%s", len(sharedLabels), strings.Join(sharedLabels, "、"), store.ChannelSharedContextNotice))
	}
	return strings.Join(parts, "。"), releases, shared, nil
}

func stringField(values map[string]any, key string) string {
	if values == nil {
		return ""
	}
	value, ok := values[key]
	if !ok || value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

func (s *Service) processCardAction(ctx context.Context, receipt domain.ChannelInboxReceipt, instance domain.ChannelInstance, envelope domain.ChannelInboundEnvelope) error {
	if stringField(envelope.CardAction, "kind") == "menu_control" {
		return s.processMenuCardAction(ctx, receipt, instance, envelope)
	}
	actionID := stringField(envelope.CardAction, "action_id")
	decision := stringField(envelope.CardAction, "decision")
	providerMessageID := stringField(envelope.CardAction, "provider_message_id")
	if actionID == "" || providerMessageID == "" || (decision != "confirm" && decision != "cancel") {
		return fmt.Errorf("invalid card action")
	}
	identity, err := s.store.ChannelOwnerIdentity(ctx, instance.ID)
	if err != nil || identity.ExternalUserID != envelope.ExternalSenderID || identity.OwnerID != instance.OwnerID {
		return fmt.Errorf("channel owner identity is required")
	}
	action, err := s.store.ChannelPendingAction(ctx, actionID)
	if err != nil || action.InstanceID != instance.ID || action.ActorIdentityLinkID != identity.ID {
		return fmt.Errorf("pending action is not available")
	}
	conversation, err := s.store.ChannelConversation(ctx, action.ConversationID)
	if err != nil || (conversation.ExternalChatID != envelope.ExternalChatID && conversation.ExternalChatID != "open_id:"+envelope.ExternalSenderID) {
		return fmt.Errorf("pending action conversation mismatch")
	}
	action, execute, err := s.store.BeginChannelPendingAction(ctx, action.ID, instance.ID, conversation.ID, identity.ID, providerMessageID, s.now().UTC())
	if err != nil {
		return err
	}
	if !execute {
		return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "duplicate_action", s.now().UTC())
	}
	if action.Operation == "task_permission" {
		return s.resolveTaskPermissionCardAction(ctx, receipt, instance, identity, action, decision)
	}
	if decision == "cancel" {
		err = s.store.FinishChannelPendingAction(ctx, action.ID, action.TargetID, "cancelled", map[string]any{"cancelled": true}, s.now().UTC())
	} else {
		err = s.executePendingAction(ctx, action)
	}
	if err != nil {
		_ = s.store.FinishChannelPendingAction(ctx, action.ID, action.TargetID, "failed", map[string]any{"error_code": "precondition_or_execution_failed"}, s.now().UTC())
		return err
	}
	return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "action_processed", s.now().UTC())
}

func (s *Service) processMenuCardAction(ctx context.Context, receipt domain.ChannelInboxReceipt, instance domain.ChannelInstance, envelope domain.ChannelInboundEnvelope) error {
	identity, err := s.store.ChannelOwnerIdentity(ctx, instance.ID)
	if err != nil || identity.ExternalUserID != envelope.ExternalSenderID || identity.OwnerID != instance.OwnerID {
		return fmt.Errorf("channel owner identity is required")
	}
	conversation, err := s.store.OwnerChannelConversation(ctx, instance.ID)
	if err != nil || conversation.Status != "active" || (conversation.ExternalChatID != envelope.ExternalChatID && conversation.ExternalChatID != "open_id:"+envelope.ExternalSenderID) {
		return fmt.Errorf("menu conversation mismatch")
	}
	catalog, err := s.allowedChannelCatalog(ctx)
	if err != nil {
		return err
	}
	action := stringField(envelope.CardAction, "menu_action")
	values, _ := mapField(envelope.CardAction, "form_values")
	var payload map[string]any
	switch action {
	case "workspace.query":
		projectID := formString(values, "project_id")
		if !catalogHasProject(catalog, projectID) {
			return fmt.Errorf("menu project is not allowed")
		}
		lines := []string{"AHA 直接查询，未调用 Agent。"}
		count := 0
		for _, workspace := range catalog.workspaces {
			if workspace.ProjectID != projectID {
				continue
			}
			count++
			if count <= 20 {
				lines = append(lines, fmt.Sprintf("**%d. %s** · %s", count, menuSafeText(workspace.Name), menuSafeText(workspace.Health)))
			}
		}
		if count == 0 {
			lines = append(lines, "该项目下没有 allowlist 可用的 Workspace。")
		} else if count > 20 {
			lines = append(lines, "…仅展示前 20 个 Workspace")
		}
		payload = map[string]any{"kind": "menu_card", "title": "Workspace", "template": "blue", "markdown": strings.Join(lines, "\n")}
	case "task.query":
		projectID, status, keyword := formString(values, "project_id"), formString(values, "status"), strings.ToLower(formString(values, "keyword"))
		if !catalogHasProject(catalog, projectID) || !sliceSet([]string{"all", "active", "waiting_user", "completed", "failed", "blocked"})[status] {
			return fmt.Errorf("menu task filter is invalid")
		}
		lines := []string{"AHA 直接查询，未调用 Agent。"}
		count := 0
		actions := s.activeRouteMenuActions(ctx, conversation)
		for _, task := range catalog.tasks {
			if task.ProjectID != projectID || (status != "all" && string(task.Status) != status) {
				continue
			}
			haystack := strings.ToLower(task.Code + " " + task.Title + " " + task.CurrentGoal)
			if keyword != "" && !strings.Contains(haystack, keyword) {
				continue
			}
			count++
			if count <= 10 {
				lines = append(lines, fmt.Sprintf("**%s · %s**\n%s", menuSafeText(task.Code), menuSafeText(string(task.Status)), menuSafeText(task.Title)))
				if taskRouteEligible(task.Status) {
					actions = append(actions, map[string]any{"label": "接管 " + task.Code, "style": "default", "value": map[string]any{"kind": "menu_control", "menu_action": "task.takeover.preview", "task_id": task.ID}})
				}
			}
		}
		if count == 0 {
			lines = append(lines, "没有符合条件的 Task。")
		} else if count > 10 {
			lines = append(lines, "…仅展示前 10 个 Task")
		}
		payload = map[string]any{"kind": "menu_card", "title": "Task 查询结果", "template": "blue", "markdown": strings.Join(lines, "\n\n")}
		if len(actions) > 0 {
			payload["actions"] = actions
		}
	case "task.takeover.preview":
		taskID := stringField(envelope.CardAction, "task_id")
		var target domain.Task
		for _, task := range catalog.tasks {
			if task.ID == taskID {
				target = task
				break
			}
		}
		if target.ID == "" || !taskRouteEligible(target.Status) {
			return fmt.Errorf("menu takeover target is not eligible")
		}
		effect, releases, shared, occupant, effectErr := s.takeoverEffect(ctx, target.ID, conversation.ID)
		if effectErr != nil {
			return effectErr
		}
		precondition := map[string]any{"task_id": target.ID, "status": target.Status, "updated_at": timeStringUTC(target.UpdatedAt), "release_route_ids": releases, "shared_route_ids": shared, "occupant_route_id": occupant}
		preview := map[string]any{"operation": "takeover", "task_code": target.Code, "title": target.Title, "effect": effect}
		if err := s.createMenuPendingAction(ctx, instance, conversation, identity, "takeover", "task", target.ID, map[string]any{}, preview, precondition); err != nil {
			return err
		}
		return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "menu_takeover_preview", s.now().UTC())
	case "task.exit.preview":
		route, routeErr := s.store.ActiveChannelTaskRoute(ctx, conversation.ID)
		if routeErr != nil {
			return fmt.Errorf("no active task route")
		}
		precondition := map[string]any{"route_id": route.ID, "route_revision": route.Revision, "task_id": route.TargetTaskID}
		preview := map[string]any{"operation": "exit", "effect": "仅解绑当前 Task 路由，不完成或中断 Task"}
		if err := s.createMenuPendingAction(ctx, instance, conversation, identity, "exit", "task_route", route.TargetTaskID, map[string]any{}, preview, precondition); err != nil {
			return err
		}
		return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "menu_exit_preview", s.now().UTC())
	case "task.create.workspaces":
		projectID := formString(values, "project_id")
		if !catalogHasProject(catalog, projectID) {
			payload = menuValidationErrorPayload("Project 不在当前渠道可操作范围内，请重新选择。")
			break
		}
		var project domain.Project
		for _, candidate := range catalog.projects {
			if candidate.ID == projectID {
				project = candidate
				break
			}
		}
		payload = taskCreateDetailsFormPayload(project, catalog.workspaces)
	case "task.create.preview":
		projectID := formString(values, "project_id")
		if projectID == "" {
			projectID = stringField(envelope.CardAction, "project_id")
		}
		workspaceID := formString(values, "workspace_id")
		title, request := formString(values, "title"), formString(values, "request")
		project, workspace, ok := catalogTaskTarget(catalog, projectID, workspaceID)
		if !ok || title == "" || request == "" || len([]rune(title)) > 200 || len([]rune(request)) > 1000 {
			payload = menuValidationErrorPayload("Project、Workspace 或任务内容无效，请从“创建任务”菜单重新开始。")
			break
		}
		precondition := map[string]any{"project_id": project.ID, "project_updated_at": timeStringUTC(project.UpdatedAt), "workspace_id": workspace.ID, "workspace_updated_at": timeStringUTC(workspace.UpdatedAt)}
		intent := map[string]any{"project_id": project.ID, "workspace_id": workspace.ID, "title": title, "request": request}
		preview := map[string]any{"operation": "create_task", "project": project.Name, "workspace": workspace.Name, "title": title, "request": request, "runtime": "继承渠道配置"}
		if err := s.createMenuPendingAction(ctx, instance, conversation, identity, "create_task", "task", "", intent, preview, precondition); err != nil {
			return err
		}
		return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "menu_create_preview", s.now().UTC())
	default:
		return fmt.Errorf("unsupported menu card action")
	}
	if err := s.store.EnqueueChannelControlDelivery(ctx, instance.ID, conversation.ID, receipt.ID+":menu-card", "menu_result", payload, s.now().UTC()); err != nil {
		return err
	}
	return s.store.FinishChannelInbox(ctx, receipt.ID, receipt.LeaseID, "processed", conversation.ID, "", "menu_control", s.now().UTC())
}

func menuValidationErrorPayload(message string) map[string]any {
	return map[string]any{"kind": "menu_card", "title": "操作未提交", "template": "red", "markdown": menuSafeText(message)}
}

func (s *Service) activeRouteMenuActions(ctx context.Context, conversation domain.ChannelConversation) []map[string]any {
	route, err := s.store.ActiveChannelTaskRoute(ctx, conversation.ID)
	if err != nil {
		return nil
	}
	label := "退出当前 Task"
	if task, taskErr := s.store.Task(ctx, route.TargetTaskID); taskErr == nil && task.Code != "" {
		label = "退出 " + task.Code
	}
	return []map[string]any{{"label": label, "style": "danger", "value": map[string]any{"kind": "menu_control", "menu_action": "task.exit.preview"}}}
}

func (s *Service) createMenuPendingAction(ctx context.Context, instance domain.ChannelInstance, conversation domain.ChannelConversation, identity domain.ChannelIdentityLink, operation, targetType, targetID string, intent, preview, precondition map[string]any) error {
	raw, _ := json.Marshal(precondition)
	digest := sha256.Sum256(raw)
	now := s.now().UTC()
	_, err := s.store.CreateChannelPendingAction(ctx, domain.ChannelPendingAction{
		ID: domain.NewID("channel_action"), InstanceID: instance.ID, ConversationID: conversation.ID, ActorIdentityLinkID: identity.ID,
		Operation: operation, TargetType: targetType, TargetID: targetID, Intent: intent, Preview: preview, Precondition: precondition,
		PreconditionHash: hex.EncodeToString(digest[:]), Status: "pending", ExpiresAt: now.Add(15 * time.Minute), CreatedAt: now, UpdatedAt: now,
	})
	return err
}

func formString(values map[string]any, key string) string {
	value := values[key]
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case map[string]any:
		for _, child := range []string{"value", "text", "content"} {
			if result := stringField(typed, child); result != "" {
				return result
			}
		}
	case []any:
		if len(typed) > 0 {
			return strings.TrimSpace(fmt.Sprint(typed[0]))
		}
	}
	result := strings.TrimSpace(fmt.Sprint(value))
	if result == "<nil>" {
		return ""
	}
	return result
}

func catalogHasProject(catalog channelCatalog, projectID string) bool {
	for _, project := range catalog.projects {
		if project.ID == projectID {
			return true
		}
	}
	return false
}

func catalogTaskTarget(catalog channelCatalog, projectID, workspaceID string) (domain.Project, domain.Workspace, bool) {
	var project domain.Project
	for _, item := range catalog.projects {
		if item.ID == projectID {
			project = item
			break
		}
	}
	if project.ID == "" {
		return domain.Project{}, domain.Workspace{}, false
	}
	for _, workspace := range catalog.workspaces {
		if workspace.ID == workspaceID && workspace.ProjectID == project.ID {
			return project, workspace, true
		}
	}
	return domain.Project{}, domain.Workspace{}, false
}

func (s *Service) executePendingAction(ctx context.Context, action domain.ChannelPendingAction) error {
	switch action.Operation {
	case "takeover":
		task, err := s.store.Task(ctx, action.TargetID)
		if err != nil || task.ReadOnly || s.store.IsManagedChannelTask(ctx, task.ID) || !taskRouteEligible(task.Status) || string(task.Status) != stringField(action.Precondition, "status") || timeStringUTC(task.UpdatedAt) != stringField(action.Precondition, "updated_at") {
			return fmt.Errorf("takeover precondition changed")
		}
		return s.store.ActivateChannelTaskRoute(ctx, action, s.now().UTC())
	case "exit":
		route, err := s.store.ActiveChannelTaskRoute(ctx, action.ConversationID)
		if err != nil || route.ID != stringField(action.Precondition, "route_id") || route.Revision != intField(action.Precondition, "route_revision") {
			return fmt.Errorf("exit precondition changed")
		}
		if err := s.store.ExitChannelTaskRoute(ctx, action, s.now().UTC()); err != nil {
			return err
		}
		s.adoptLatestReusableChannelTask(ctx, action.ConversationID, action.TargetID)
		return nil
	case "create_task":
		return s.executeCreateTaskAction(ctx, action)
	case "status_change":
		task, err := s.store.Task(ctx, action.TargetID)
		if err != nil || timeStringUTC(task.UpdatedAt) != stringField(action.Precondition, "updated_at") || string(task.Status) != stringField(action.Precondition, "status") {
			return fmt.Errorf("task status precondition changed")
		}
		switch stringField(action.Intent, "action") {
		case "complete":
			err = s.application.CompleteTask(ctx, task.ID)
		case "reopen":
			err = s.application.ReopenTask(ctx, task.ID)
		case "interrupt":
			turn, turnErr := s.store.ActiveTurn(ctx, task.ID)
			if turnErr != nil {
				return turnErr
			}
			err = s.application.InterruptTurn(ctx, turn.ID)
		}
		if err != nil {
			return err
		}
		return s.store.FinishChannelPendingAction(ctx, action.ID, task.ID, "succeeded", map[string]any{"task_id": task.ID}, s.now().UTC())
	case "handoff_decision":
		handoff, err := s.store.ChannelHandoff(ctx, action.TargetID)
		if err != nil || handoff.State != stringField(action.Precondition, "state") || timeStringUTC(handoff.UpdatedAt) != stringField(action.Precondition, "updated_at") {
			return fmt.Errorf("handoff precondition changed")
		}
		decision := stringField(action.Intent, "decision")
		if decision == "accepted_task" {
			if err := s.executeCreateTaskAction(ctx, action); err != nil {
				return err
			}
			completed, err := s.store.ChannelPendingAction(ctx, action.ID)
			if err != nil {
				return err
			}
			return s.store.ResolveChannelHandoff(ctx, handoff.ID, action.ID, "task_created", decision, completed.TargetID, s.now().UTC())
		}
		if err := s.store.ResolveChannelHandoff(ctx, handoff.ID, action.ID, decision, decision, "", s.now().UTC()); err != nil {
			return err
		}
		return s.store.FinishChannelPendingAction(ctx, action.ID, action.TargetID, "succeeded", map[string]any{"handoff_id": handoff.ID, "decision": decision}, s.now().UTC())
	default:
		return fmt.Errorf("unsupported channel action")
	}
}

// releaseFinishedMixedPrivateChat ends the private chat's binding to a
// completed normal Task that also held a group when it finished, the way
// terminal cleanup does, before the message is routed. The Owner decided
// that once such a Task is completed, a new private chat message goes back
// to the private chat's own Task in assistant mode, the same Task it reaches
// after cleanup. Without this the message would continue the finished work
// when it happened to arrive before cleanup, and go back to the private chat
// Task when it arrived after. The groups are left to cleanup and continue on
// their own.
//
// It reports whether the private chat was bound to such a Task. If cleanup or
// an Owner rebinding changed the binding first, the release finds nothing to
// end and the message is routed by what is there now, so a newer binding is
// kept. A Task bound to the private chat alone, a cancelled Task, a managed
// Task and a Task that is not finished are left as they were.
func (s *Service) releaseFinishedMixedPrivateChat(ctx context.Context, conversationID string) (bool, error) {
	route, err := s.store.ActiveChannelTaskRoute(ctx, conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	task, err := s.store.Task(ctx, route.TargetTaskID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if task.Status != domain.TaskCompleted || s.store.IsManagedChannelTask(ctx, task.ID) {
		return false, nil
	}
	mixed, err := s.store.ChannelTaskHeldGroupWhenFinished(ctx, task.ID, task.CompletedAt)
	if err != nil || !mixed {
		return false, err
	}
	if s.beforeFinishedPrivateChatRelease != nil {
		s.beforeFinishedPrivateChatRelease()
	}
	switch err := s.store.ExitTerminalChannelTaskRoute(ctx, route.ID, task.ID, s.now().UTC()); {
	case err == nil:
		s.adoptLatestReusableChannelTask(ctx, conversationID, task.ID)
	case errors.Is(err, sql.ErrNoRows):
		// Cleanup released it, or the Owner bound the private chat again.
	default:
		return false, err
	}
	return true, nil
}

func taskRouteEligible(status domain.TaskStatus) bool {
	return status == domain.TaskPreparing || status == domain.TaskActive || status == domain.TaskWaitingUser || status == domain.TaskFailed
}

// finishedChannelTarget reports the bound Task when it can no longer accept a
// new message and a continuation Task is therefore needed. "failed" and
// "blocked" are excluded on purpose: those still take a retry message directly.
// A lookup failure is returned rather than read as "not finished", so a
// continuation is never skipped because the Task could not be read.
func (s *Service) finishedChannelTarget(ctx context.Context, taskID string) (domain.Task, error) {
	if strings.TrimSpace(taskID) == "" {
		return domain.Task{}, nil
	}
	task, err := s.store.Task(ctx, taskID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Task{}, nil
		}
		return domain.Task{}, err
	}
	if task.Status != domain.TaskCompleted && task.Status != domain.TaskCancelled {
		return domain.Task{}, nil
	}
	return task, nil
}

// continueFinishedChannelTask carries a conversation whose Task just finished
// into a new Task, so the next private or group message starts new work instead
// of being silently dropped. The new Task reuses the finished Task's project,
// workspace and a usable runtime and takes over the same channel route slot, so
// the triggering message is delivered to it instead of the frozen Task. It is
// idempotent: repeating a delivery for the same finished Task reuses the
// continuation it already created.
func (s *Service) continueFinishedChannelTask(ctx context.Context, instance domain.ChannelInstance, conversation domain.ChannelConversation, endpointKind string, finished domain.Task, receiptID string, previousGroupRoute domain.ChannelTaskRoute) (domain.Task, error) {
	// Deriving the ID from the finished Task and the inbound receipt keeps a
	// redelivery idempotent without ever reusing an older continuation that has
	// already finished (the conversation keeps pointing at its original host).
	continuationID := store.ChannelContinuationTaskID(finished.ID, receiptID)
	task, err := s.store.Task(ctx, continuationID)
	created := errors.Is(err, sql.ErrNoRows)
	if created {
		task, err = s.createChannelContinuation(ctx, instance, conversation.ID, endpointKind, finished, continuationID)
	}
	if err != nil {
		return domain.Task{}, err
	}
	if !created {
		route, routeErr := s.store.ActiveChannelTaskRoute(ctx, conversation.ID)
		if routeErr == nil && route.TargetTaskID == task.ID {
			return task, nil
		}
		if routeErr != nil && !errors.Is(routeErr, sql.ErrNoRows) {
			return domain.Task{}, routeErr
		}
	}
	// Feishu mentions can resume a terminal group route after cleanup released
	// it. The store moves pending mentions together with the new binding.
	if previousGroupRoute.ID != "" {
		err = s.store.ContinueChannelGroupTaskRoute(ctx, previousGroupRoute, task.ID, receiptID, s.now().UTC())
	} else {
		_, err = s.store.ActivateOwnerChannelTaskRoute(ctx, instance.ID, conversation.ID, task.ID, s.now().UTC())
	}
	if err != nil {
		if created && errors.Is(err, store.ErrChannelRevision) {
			s.discardUnusedChannelTask(ctx, task)
		}
		return domain.Task{}, err
	}
	return task, nil
}

func (s *Service) createChannelContinuation(ctx context.Context, instance domain.ChannelInstance, conversationID, endpointKind string, finished domain.Task, continuationID string) (domain.Task, error) {
	previous, snapshotErr := s.store.RuntimeSnapshot(ctx, finished.RuntimeConfigSnapshotID)
	if snapshotErr != nil && !errors.Is(snapshotErr, sql.ErrNoRows) {
		return domain.Task{}, fmt.Errorf("continuation runtime is unavailable")
	}
	if errors.Is(snapshotErr, sql.ErrNoRows) {
		// Keep the continuation safe when only the historical snapshot is gone.
		previous.PermissionsJSON = `{"approval":"never","filesystem":"read-only"}`
	}
	model, modelErr := s.store.Model(ctx, previous.ModelID)
	if modelErr != nil && !errors.Is(modelErr, sql.ErrNoRows) {
		return domain.Task{}, fmt.Errorf("continuation model is unavailable")
	}
	modelSource := firstNonEmpty(model.Source, domain.ModelSourceProvider)
	inheritedNative := model.Source == domain.ModelSourceClaudeNative || previous.EnvGroupID == domain.ClaudeNativeEnvGroupID
	workspaceID, isolation, worktreeDir := finished.WorkspaceID, finished.Isolation, finished.WorktreeDir
	targetBranch, taskBranch := finished.TargetBranch, finished.TaskBranch
	collaborationMode, maxAgents := finished.CollaborationMode, finished.MaxAgents
	groupContinuation := endpointKind == domain.ChannelEndpointGroupDigitalHuman && finished.ProjectID == instance.HostProjectID
	groupWorkspace := false
	if groupContinuation {
		// A group continuation answers the same group: it runs where the
		// group's access points now, not where the finished Task last ran,
		// and keeps the group host's read-only single-Agent limits.
		conversation, err := s.store.ChannelConversation(ctx, conversationID)
		if err != nil {
			return domain.Task{}, fmt.Errorf("continuation conversation: %w", err)
		}
		if workspaceID, groupWorkspace, err = s.groupExecutionWorkspace(ctx, instance, conversation.ExternalChatID); err != nil {
			return domain.Task{}, err
		}
		if groupWorkspace && modelSource == domain.ModelSourceAgyNative {
			workspaceID, groupWorkspace = instance.ExecutionWorkspaceID(), false
		}
		isolation, worktreeDir, targetBranch, taskBranch = "inplace", "", "", ""
		collaborationMode, maxAgents = "single", 1
	}
	var agyErr error
	if modelSource == domain.ModelSourceAgyNative {
		agyErr = s.checkChannelAgyModel(ctx, workspaceID, previous.WireModel)
	}
	var nativeAuth channelClaudeNativeAuthCache
	fallbackUsed := false
	if inheritedNative {
		modelSource = domain.ModelSourceClaudeNative
		s.cachedChannelClaudeNativeAvailable(ctx, workspaceID, &nativeAuth)
	}
	if errors.Is(modelErr, sql.ErrNoRows) || (inheritedNative && !nativeAuth.available) || agyErr != nil {
		fallback, fallbackErr := s.resolveChannelRuntimeForWorkspaceWithNativeAuth(ctx, instance, workspaceID, &nativeAuth)
		if fallbackErr != nil {
			if agyErr != nil {
				return domain.Task{}, fmt.Errorf("continuation runtime is unavailable: %v；回退失败：%w", agyErr, fallbackErr)
			}
			if inheritedNative && !nativeAuth.available {
				return domain.Task{}, fmt.Errorf("continuation runtime is unavailable: %v；回退失败：%w", channelClaudeNativeUnavailableError(nativeAuth.detail), fallbackErr)
			}
			return domain.Task{}, fmt.Errorf("continuation runtime is unavailable: %w", fallbackErr)
		}
		model = fallback.Model
		modelSource = fallback.ModelSource
		fallbackUsed = fallback.Fallback
		previous.Backend = fallback.Model.Backend
		previous.WireModel = fallback.WireModel
		previous.CodexAccountID = fallback.CodexAccountID
		previous.ClaudeAccountID = fallback.ClaudeAccountID
		previous.AgyAccountID = fallback.AgyAccountID
		previous.AccountMode = fallback.AccountMode
		previous.ReasoningEffort = fallback.ReasoningEffort
		previous.ProxyEnabled = fallback.ProxyEnabled
	}
	effort := previous.ReasoningEffort
	filesystem := filesystemOf(previous.PermissionsJSON)
	approval := approvalOf(previous.PermissionsJSON)
	if groupContinuation {
		filesystem, approval = "read-only", "never"
	}
	if groupWorkspace && modelSource == domain.ModelSourceAgyNative {
		// A fallback picked agy: it never runs in a business Workspace.
		workspaceID, groupWorkspace = instance.ExecutionWorkspaceID(), false
	}
	if endpointKind == domain.ChannelEndpointAssistantDM && finished.ProjectID == instance.HostProjectID && !inheritedNative {
		// Keep the private-chat default refresh for non-native predecessors.
		// Native continuations keep their permissions and use the chosen effort.
		effort = privateChatReasoningEffort
		filesystem = privateChatFilesystem
		approval = "never"
	}
	if modelSource == domain.ModelSourceAgyNative && filesystem == "read-only" && workspaceID == instance.ExecutionWorkspaceID() {
		if err := s.prepareAgyChannelHost(ctx, workspaceID); err != nil {
			return domain.Task{}, err
		}
	}
	task, err := s.application.CreateTask(ctx, app.CreateTaskInput{
		ID: continuationID, ProjectID: finished.ProjectID, WorkspaceID: workspaceID, ChannelGroupWorkspace: groupWorkspace,
		Title: finished.Title, Request: channelContinuationRequest(finished),
		Isolation: isolation, WorktreeDir: worktreeDir,
		TargetBranch: targetBranch, TaskBranch: taskBranch,
		Backend: previous.Backend, ModelSource: modelSource, ModelID: model.ID, WireModel: previous.WireModel,
		CodexAccountID: previous.CodexAccountID, ClaudeAccountID: previous.ClaudeAccountID,
		AgyAccountID: previous.AgyAccountID, AccountMode: previous.AccountMode, ReasoningEffort: effort,
		RuntimeFallback:     fallbackUsed,
		StreamIdleTimeoutMS: intPointer(previous.StreamIdleTimeoutMS), StreamMaxRetries: intPointer(previous.StreamMaxRetries),
		Filesystem: filesystem, Approval: approval,
		ProxyEnabled: previous.ProxyEnabled, CollaborationMode: collaborationMode,
		MaxAgents: maxAgents, KnowledgePolicy: finished.KnowledgePolicy,
		SkillIDs: finished.SkillIDs, AllowSystemProject: true,
	})
	if err != nil {
		return domain.Task{}, fmt.Errorf("continuation task: %w", err)
	}
	return task, nil
}

// channelContinuationRequest makes the continuation explain itself: the Agent
// sees why a new Task exists and that the previous, now read-only Task still
// holds the history it must not rewrite.
func channelContinuationRequest(finished domain.Task) string {
	code := firstNonEmpty(finished.Code, finished.ID)
	return fmt.Sprintf("这是 %s 的后续任务：上一个 Task（%s）已经完成，因此本会话继续在新建的任务中执行。\n沿用原目标：%s\n需要时只读参考 %s 的历史记录，其中的文件和提交可能已被清理。", code, code, firstNonEmpty(finished.CurrentGoal, finished.OriginalRequest), code)
}

func intPointer(value int) *int {
	return &value
}

// privateChatReasoningEffort and privateChatFilesystem are the Owner-chosen
// defaults for system-managed private-chat Tasks. Group conversations keep
// their own read-only/workspace settings.
const (
	privateChatReasoningEffort = "high"
	privateChatFilesystem      = "danger-full-access"
)

// ensurePrivateChatTaskRuntime upgrades an existing private-chat host or
// continuation Task to the current defaults. It is best effort: a failed
// runtime refresh must not drop the incoming message.
func (s *Service) ensurePrivateChatTaskRuntime(ctx context.Context, taskID string) {
	agent, err := s.store.TaskAgent(ctx, taskID, "main")
	if err != nil {
		return
	}
	snapshot, err := s.store.RuntimeSnapshot(ctx, agent.RuntimeConfigSnapshotID)
	if err != nil {
		return
	}
	filesystem, approval := parsePermissions(snapshot.PermissionsJSON)
	if snapshot.ReasoningEffort == privateChatReasoningEffort && filesystem == privateChatFilesystem && approval == "never" {
		return
	}
	if _, err := s.application.UpdateAgentConfig(ctx, taskID, "main", app.UpdateAgentConfigInput{
		ReasoningEffort: privateChatReasoningEffort, Filesystem: privateChatFilesystem, Approval: "never",
	}); err != nil {
		s.logger.Warn("apply private chat runtime defaults", "task", taskID, "error", err)
	}
}

func filesystemOf(permissionsJSON string) string {
	filesystem, _ := parsePermissions(permissionsJSON)
	return filesystem
}

func approvalOf(permissionsJSON string) string {
	_, approval := parsePermissions(permissionsJSON)
	return approval
}

// parsePermissions mirrors app.parsePermissionsJSON for the Runtime Snapshot
// this package reads back; the two stay separate because the channel service
// must not depend on the app package's unexported helpers.
func parsePermissions(value string) (filesystem, approval string) {
	filesystem, approval = "workspace-write", "never"
	var payload map[string]string
	if json.Unmarshal([]byte(value), &payload) == nil {
		if payload["filesystem"] != "" {
			filesystem = payload["filesystem"]
		}
		if payload["approval"] != "" {
			approval = payload["approval"]
		}
	}
	return filesystem, approval
}

func intField(values map[string]any, key string) int {
	value, _ := strconv.Atoi(strings.TrimSuffix(fmt.Sprint(values[key]), ".0"))
	return value
}

func (s *Service) executeCreateTaskAction(ctx context.Context, action domain.ChannelPendingAction) error {
	intent := action.Intent
	workspace, err := s.store.Workspace(ctx, stringField(intent, "workspace_id"))
	if err != nil || workspace.ReadOnly || workspace.ProjectID != stringField(intent, "project_id") {
		return fmt.Errorf("task workspace precondition changed")
	}
	instance, err := s.store.ChannelInstance(ctx, action.InstanceID)
	if err != nil {
		return fmt.Errorf("task workspace is outside channel allowlist")
	}
	if modelID := stringField(intent, "model_id"); modelID != "" {
		config := map[string]any{}
		for key, value := range instance.Config {
			config[key] = value
		}
		config["runtime_default"] = map[string]any{"model_id": modelID, "codex_account_id": stringField(intent, "codex_account_id")}
		instance.Config = config
	}
	// The Task runs in the Workspace chosen for it, which is not necessarily
	// the channel host, so native availability is checked there.
	runtimeChoice, err := s.resolveChannelRuntimeForWorkspace(ctx, instance, workspace.ID)
	if err != nil {
		return fmt.Errorf("task runtime is unavailable: %w", err)
	}
	taskID := store.ChannelCreateTaskID(action.ID)
	task, err := s.store.Task(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		task, err = s.application.CreateTask(ctx, app.CreateTaskInput{
			ID: taskID, ProjectID: workspace.ProjectID, WorkspaceID: workspace.ID, Title: stringField(intent, "title"), Request: stringField(intent, "request"),
			Isolation: "inplace", Backend: runtimeChoice.Model.Backend, ModelSource: runtimeChoice.ModelSource, ModelID: runtimeChoice.Model.ID, WireModel: runtimeChoice.WireModel,
			CodexAccountID: runtimeChoice.CodexAccountID, ClaudeAccountID: runtimeChoice.ClaudeAccountID,
			AgyAccountID: runtimeChoice.AgyAccountID, AccountMode: runtimeChoice.AccountMode,
			RuntimeFallback: runtimeChoice.Fallback,
			ProxyEnabled:    runtimeChoice.ProxyEnabled, ReasoningEffort: runtimeChoice.ReasoningEffort, Filesystem: "workspace-write", Approval: "never",
			CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "inherit",
		})
	}
	if err != nil {
		return err
	}
	if _, roundErr := s.store.LatestRound(ctx, task.ID); roundErr == nil {
		return s.store.FinishChannelPendingAction(ctx, action.ID, task.ID, "succeeded", map[string]any{"task_id": task.ID, "task_code": task.Code}, s.now().UTC())
	}
	if _, err := s.application.SubmitMessage(ctx, task.ID, task.OriginalRequest); err != nil {
		_ = s.store.FinishChannelPendingAction(ctx, action.ID, task.ID, "failed", map[string]any{"task_id": task.ID, "error_code": "task_start_failed"}, s.now().UTC())
		return err
	}
	return s.store.FinishChannelPendingAction(ctx, action.ID, task.ID, "succeeded", map[string]any{"task_id": task.ID, "task_code": task.Code}, s.now().UTC())
}

func (s *Service) scopeKey(instanceID, endpointKind, identityID, chatID, senderID string) (string, error) {
	if s.secrets == nil {
		return "", fmt.Errorf("secret store is unavailable")
	}
	const ref = "channel/runtime/scope_pepper"
	s.scopeKeyMu.Lock()
	defer s.scopeKeyMu.Unlock()
	pepper, ok := s.secrets.Get(ref)
	if !ok || pepper == "" {
		value := make([]byte, 32)
		if _, err := rand.Read(value); err != nil {
			return "", err
		}
		pepper = base64.RawURLEncoding.EncodeToString(value)
		if err := s.secrets.PutMany(map[string]string{ref: pepper}); err != nil {
			return "", err
		}
	}
	values := []string{instanceID, endpointKind}
	if endpointKind == domain.ChannelEndpointAssistantDM {
		values = append(values, identityID)
	} else {
		values = append(values, chatID)
	}
	hash := hmac.New(sha256.New, []byte(pepper))
	for _, value := range values {
		_, _ = fmt.Fprintf(hash, "%d:", len(value))
		_, _ = hash.Write([]byte(value))
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (s *Service) ensureConversation(ctx context.Context, instance domain.ChannelInstance, endpoint domain.ChannelEndpoint, identity domain.ChannelIdentityLink, envelope domain.ChannelInboundEnvelope, scopeVersion int, scopeKey string) (domain.ChannelConversation, error) {
	if endpoint.Kind == domain.ChannelEndpointGroupDigitalHuman {
		preferred, preferredErr := s.store.PreferredChannelGroupConversation(ctx, endpoint.ID, envelope.ExternalChatID)
		if preferredErr == nil {
			if _, routeErr := s.store.ActiveChannelTaskRoute(ctx, preferred.ID); routeErr == nil || preferred.ScopeKeyVersion >= scopeVersion {
				return s.updateChannelConversationIdentity(ctx, preferred, instance, endpoint.Kind, envelope)
			}
			if err := s.store.PromoteChannelConversationScope(ctx, preferred.ID, scopeVersion, scopeKey, envelope.ChatDisplayName, s.now().UTC()); err == nil {
				preferred.ScopeKeyVersion = scopeVersion
				preferred.ScopeKey = scopeKey
				if strings.TrimSpace(envelope.ChatDisplayName) != "" {
					preferred.DisplayName = envelope.ChatDisplayName
				}
				return s.updateChannelConversationIdentity(ctx, preferred, instance, endpoint.Kind, envelope)
			} else if current, lookupErr := s.store.ChannelConversationByScope(ctx, endpoint.ID, scopeVersion, scopeKey); lookupErr == nil {
				return s.updateChannelConversationIdentity(ctx, current, instance, endpoint.Kind, envelope)
			} else {
				return domain.ChannelConversation{}, err
			}
		} else if !errors.Is(preferredErr, sql.ErrNoRows) {
			return domain.ChannelConversation{}, preferredErr
		}
	}
	conversation, err := s.store.ChannelConversationByScope(ctx, endpoint.ID, scopeVersion, scopeKey)
	if err == nil {
		return s.updateChannelConversationIdentity(ctx, conversation, instance, endpoint.Kind, envelope)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.ChannelConversation{}, err
	}
	// Only a conversation that has never been seen may start with a placeholder
	// name; later events upgrade it but never downgrade a resolved one.
	envelope = withChannelPlaceholderChatName(instance, endpoint.Kind, envelope)
	task, err := s.createChannelHostTask(ctx, instance, endpoint, envelope)
	if err != nil {
		return domain.ChannelConversation{}, err
	}
	conversationID := domain.NewID("channel_conversation")
	now := s.now().UTC()
	conversation = domain.ChannelConversation{
		ID: conversationID, InstanceID: instance.ID, EndpointID: endpoint.ID, ScopeKeyVersion: scopeVersion, ScopeKey: scopeKey,
		ExternalChatID: envelope.ExternalChatID, ExternalSenderID: envelope.ExternalSenderID, HostTaskID: task.ID,
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	conversation.DisplayName = envelope.SenderDisplayName
	if endpoint.Kind == domain.ChannelEndpointGroupDigitalHuman {
		conversation.DisplayName = envelope.ChatDisplayName
	}
	if endpoint.Kind == domain.ChannelEndpointAssistantDM {
		conversation.OwnerIdentityLinkID = identity.ID
	}
	mode := "assistant"
	if endpoint.Kind == domain.ChannelEndpointGroupDigitalHuman {
		mode = "group_qa"
	}
	session := domain.ChannelSession{ID: domain.NewID("channel_session"), ConversationID: conversation.ID, Generation: 1, Mode: mode, Status: "active", StartedAt: now}
	if err := s.store.CreateChannelConversation(ctx, conversation, session); err != nil {
		s.discardUnusedChannelTask(ctx, task)
		if existing, lookupErr := s.store.ChannelConversationByScope(ctx, endpoint.ID, scopeVersion, scopeKey); lookupErr == nil {
			return existing, nil
		}
		return domain.ChannelConversation{}, err
	}
	if err := s.store.EnsureConversationHostSubscription(ctx, instance.ID, conversation.ID, task.ID, now); err != nil {
		return domain.ChannelConversation{}, err
	}
	if endpoint.Kind == domain.ChannelEndpointAssistantDM {
		if err := s.store.EnsureOwnerGlobalSubscription(ctx, instance.ID, conversation.ID, now); err != nil {
			return domain.ChannelConversation{}, err
		}
		if err := s.store.DeliverPendingChannelHandoffs(ctx, instance.ID, conversation.ID, now); err != nil {
			return domain.ChannelConversation{}, err
		}
	}
	return conversation, nil
}

func (s *Service) createChannelHostTask(ctx context.Context, instance domain.ChannelInstance, endpoint domain.ChannelEndpoint, envelope domain.ChannelInboundEnvelope) (domain.Task, error) {
	workspaceID, groupWorkspace := instance.ExecutionWorkspaceID(), false
	if endpoint.Kind == domain.ChannelEndpointGroupDigitalHuman {
		// A group that already picked its read-only business Workspace starts
		// there, including before its first message.
		var err error
		if workspaceID, groupWorkspace, err = s.groupExecutionWorkspace(ctx, instance, envelope.ExternalChatID); err != nil {
			return domain.Task{}, err
		}
	}
	runtimeChoice, err := s.resolveChannelRuntimeForWorkspace(ctx, instance, workspaceID)
	if err != nil {
		return domain.Task{}, err
	}
	if groupWorkspace && runtimeChoice.ModelSource == domain.ModelSourceAgyNative {
		// agy keeps its read-only baseline in the channel's own Workspace and
		// must not touch a business repository. The Task starts there and its
		// first Turn reports the conflict instead of reading the business code.
		workspaceID, groupWorkspace = instance.ExecutionWorkspaceID(), false
		if runtimeChoice, err = s.resolveChannelRuntimeForWorkspace(ctx, instance, workspaceID); err != nil {
			return domain.Task{}, err
		}
	}
	effort := runtimeChoice.ReasoningEffort
	filesystem := "read-only"
	if endpoint.Kind == domain.ChannelEndpointAssistantDM {
		effort = privateChatReasoningEffort
		filesystem = privateChatFilesystem
	}
	if runtimeChoice.ModelSource == domain.ModelSourceAgyNative && filesystem == "read-only" {
		if err := s.prepareAgyChannelHost(ctx, workspaceID); err != nil {
			return domain.Task{}, err
		}
	}
	task, err := s.application.CreateTask(ctx, app.CreateTaskInput{
		ProjectID: instance.HostProjectID, WorkspaceID: workspaceID, ChannelGroupWorkspace: groupWorkspace,
		Title:   s.channelConversationTitle(ctx, instance, endpoint.Kind, envelope),
		Request: "System-managed external channel conversation host.", Isolation: "inplace",
		Backend: runtimeChoice.Model.Backend, ModelSource: runtimeChoice.ModelSource, ModelID: runtimeChoice.Model.ID, WireModel: runtimeChoice.WireModel,
		CodexAccountID: runtimeChoice.CodexAccountID, ClaudeAccountID: runtimeChoice.ClaudeAccountID,
		AgyAccountID: runtimeChoice.AgyAccountID, AccountMode: runtimeChoice.AccountMode,
		RuntimeFallback: runtimeChoice.Fallback, ProxyEnabled: runtimeChoice.ProxyEnabled,
		ReasoningEffort: effort, Filesystem: filesystem, Approval: "never",
		CollaborationMode: "single", MaxAgents: 1, KnowledgePolicy: "enabled", AllowSystemProject: true,
	})
	if err != nil {
		return domain.Task{}, fmt.Errorf("channel runtime task: %w", err)
	}
	now := s.now().UTC()
	_ = s.store.UpdateTaskStatus(ctx, task.ID, task.Status, domain.TaskWaitingUser, timeStringUTC(now), "")
	return task, nil
}

func (s *Service) discardUnusedChannelTask(ctx context.Context, task domain.Task) {
	if err := s.store.DeleteTask(ctx, task.ID); err == nil {
		_ = s.store.DeleteRuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
	}
}

// withChannelPlaceholderChatName fills the deterministic placeholder for a
// group that has no resolved name. Use it only when creating something new.
func withChannelPlaceholderChatName(instance domain.ChannelInstance, endpointKind string, envelope domain.ChannelInboundEnvelope) domain.ChannelInboundEnvelope {
	if endpointKind == domain.ChannelEndpointGroupDigitalHuman && strings.TrimSpace(envelope.ChatDisplayName) == "" {
		envelope.ChatDisplayName = domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, envelope.ExternalChatID)
	}
	return envelope
}

func (s *Service) updateChannelConversationIdentity(ctx context.Context, conversation domain.ChannelConversation, instance domain.ChannelInstance, endpointKind string, envelope domain.ChannelInboundEnvelope) (domain.ChannelConversation, error) {
	group := endpointKind == domain.ChannelEndpointGroupDigitalHuman
	displayName := domain.ResolvedChannelDisplayName(envelope.SenderDisplayName, instance.ID, envelope.ExternalSenderID)
	if group {
		displayName = domain.ResolvedChannelDisplayName(envelope.ChatDisplayName, instance.ID, envelope.ExternalChatID)
		envelope.ChatDisplayName = displayName
	} else {
		envelope.SenderDisplayName = displayName
	}
	// A group without a resolved name keeps whatever title and name it has. A
	// private chat does the same once it has a real name: an empty or
	// placeholder sender name must not rewrite the host title back to a
	// fallback (the Owner's username).
	nameResolved := displayName != ""
	if !group && !nameResolved {
		known := strings.TrimSpace(conversation.DisplayName)
		nameResolved = known == "" || domain.IsChannelFallbackDisplayName(known, instance.ID, envelope.ExternalSenderID)
	}
	desiredTitle := s.channelConversationTitle(ctx, instance, endpointKind, envelope)
	if task, taskErr := s.store.Task(ctx, conversation.HostTaskID); taskErr == nil && nameResolved && desiredTitle != "" && task.Title != desiredTitle {
		_ = s.store.UpdateTaskTitle(ctx, task.ID, desiredTitle, timeStringUTC(s.now().UTC()))
	}
	if displayName == "" && group && strings.TrimSpace(conversation.DisplayName) == "" {
		// Nothing was ever recorded: a placeholder is allowed, a real name is not lost.
		displayName = domain.ChannelFallbackDisplayName(domain.ChannelFallbackChat, instance.ID, envelope.ExternalChatID)
	}
	if displayName != "" && conversation.DisplayName != displayName {
		_ = s.store.UpdateChannelConversationDisplayName(ctx, conversation.ID, displayName, s.now().UTC())
		conversation.DisplayName = displayName
	}
	return conversation, nil
}

type channelRuntimeChoice struct {
	Model           domain.Model
	ModelSource     string
	WireModel       string
	CodexAccountID  string
	ClaudeAccountID string
	AgyAccountID    string
	AccountMode     string
	// Fallback marks a preparation-stage fallback choice. The Task is created
	// with a fallback-marked snapshot so the next channel Round can return to
	// the configured primary without overriding an owner model choice.
	Fallback        bool
	ReasoningEffort string
	ProxyEnabled    bool
}

func (s *Service) resolveChannelRuntime(ctx context.Context, instance domain.ChannelInstance) (channelRuntimeChoice, error) {
	return s.resolveChannelRuntimeForWorkspace(ctx, instance, instance.ExecutionWorkspaceID())
}

// resolveChannelRuntimeForWorkspace resolves the runtime a channel Task will
// execute with in executionWorkspaceID.
//
// Claude Code native availability is a property of the machine that runs the
// Turn, so the login probe must target that Workspace, not the control plane's
// own environment. Callers that create a Task somewhere other than the channel
// host pass that Workspace explicitly.
func (s *Service) resolveChannelRuntimeForWorkspace(ctx context.Context, instance domain.ChannelInstance, executionWorkspaceID string) (channelRuntimeChoice, error) {
	return s.resolveChannelRuntimeForWorkspaceWithNativeAuth(ctx, instance, executionWorkspaceID, &channelClaudeNativeAuthCache{})
}

// The shared result keeps the continuation and its fallback on the same auth
// decision, even if the fallback considers several native candidates.
func (s *Service) resolveChannelRuntimeForWorkspaceWithNativeAuth(ctx context.Context, instance domain.ChannelInstance, executionWorkspaceID string, nativeAuth *channelClaudeNativeAuthCache) (channelRuntimeChoice, error) {
	runtimeConfig, _ := mapField(instance.Config, "runtime_default")
	if runtimeConfig == nil {
		runtimeConfig = map[string]any{}
	}
	configured := false
	for _, key := range []string{"model_source", "model_id", "wire_model", "codex_account_id", "agy_account_id"} {
		if strings.TrimSpace(stringField(runtimeConfig, key)) != "" {
			configured = true
			break
		}
	}
	// An explicit selection is resolved as written. If it is invalid the caller
	// gets an error instead of silently running on a Provider model or another
	// account.
	if configured {
		choice, choiceErr := func() (channelRuntimeChoice, error) {
			normalized, err := s.normalizeChannelPrimaryRuntimeConfig(ctx, executionWorkspaceID, runtimeConfig)
			if err != nil {
				return channelRuntimeChoice{}, fmt.Errorf("channel runtime: %w", err)
			}
			source := stringField(normalized, "model_source")
			modelID := stringField(normalized, "model_id")
			wireModel := stringField(normalized, "wire_model")
			accountID := stringField(normalized, "codex_account_id")
			agyAccountID := stringField(normalized, "agy_account_id")
			accountMode := ""
			if source == domain.ModelSourceAgyNative {
				accountMode = domain.AccountModeWorkspace
				if agyAccountID != "" {
					accountMode = domain.AccountModeManaged
				}
			}
			effort := firstNonEmpty(stringField(runtimeConfig, "reasoning_effort"), "")
			if model, modelErr := s.store.Model(ctx, modelID); modelErr == nil {
				if effort == "" {
					effort = model.DefaultEffort
				}
				// An explicit native choice is honored as written: never rewrite it to
				// another source. If the login is not usable the owner gets an error
				// that says where to fix it, instead of a Task that fails on Turn one.
				if source == domain.ModelSourceClaudeNative || model.DefaultEnvGroupID == domain.ClaudeNativeEnvGroupID {
					if available, detail := s.cachedChannelClaudeNativeAvailable(ctx, executionWorkspaceID, nativeAuth); !available {
						return channelRuntimeChoice{}, channelClaudeNativeUnavailableError(detail)
					}
				}
				return channelRuntimeChoice{
					Model: model, ModelSource: source, WireModel: firstNonEmpty(wireModel, model.WireModel),
					CodexAccountID: accountID, AgyAccountID: agyAccountID, AccountMode: accountMode, ReasoningEffort: effort,
					ProxyEnabled: boolField(runtimeConfig, "proxy_enabled"),
				}, nil
			}
			switch source {
			case domain.ModelSourceProvider:
				return channelRuntimeChoice{}, fmt.Errorf("channel runtime: provider 模型 %q 不存在或已删除", modelID)
			case domain.ModelSourceOfficial:
				account, err := s.store.CodexAccount(ctx, accountID)
				if err != nil {
					return channelRuntimeChoice{}, fmt.Errorf("channel runtime: Codex 官方账号不存在")
				}
				var option domain.CodexModelOption
				for _, candidate := range account.AvailableModels {
					if candidate.WireModel == wireModel {
						option = candidate
						break
					}
				}
				if option.WireModel == "" {
					return channelRuntimeChoice{}, fmt.Errorf("channel runtime: 所选模型不在该 Codex 账号的可用模型列表中")
				}
				if effort == "" {
					effort = option.DefaultEffort
				}
				contextWindow := option.MaxContextWindow
				if contextWindow == 0 {
					contextWindow = option.ContextWindow
				}
				model := domain.Model{
					ID: domain.OfficialCodexModelID(account.ID, wireModel), DisplayName: option.DisplayName,
					ProviderID: domain.OfficialCodexProviderID, Source: domain.ModelSourceOfficial,
					CodexAccountID: account.ID, Backend: "codex", WireModel: wireModel, WireAPI: "responses",
					ContextWindow: contextWindow, DefaultEffort: option.DefaultEffort,
					Capabilities: map[string]any{"reasoning_efforts": option.ReasoningEfforts},
				}
				if model.DisplayName == "" {
					model.DisplayName = wireModel
				}
				return channelRuntimeChoice{
					Model: model, ModelSource: domain.ModelSourceOfficial, WireModel: wireModel,
					CodexAccountID: account.ID, ReasoningEffort: effort,
					ProxyEnabled: boolFieldDefault(runtimeConfig, "proxy_enabled", account.ProxyEnabled),
				}, nil
			case domain.ModelSourceClaudeNative:
				if available, detail := s.cachedChannelClaudeNativeAvailable(ctx, executionWorkspaceID, nativeAuth); !available {
					return channelRuntimeChoice{}, channelClaudeNativeUnavailableError(detail)
				}
				model := domain.Model{
					ID: domain.ClaudeNativeModelID(wireModel), DisplayName: wireModel,
					ProviderID: domain.OfficialClaudeProviderID, Source: domain.ModelSourceClaudeNative,
					Backend: "claude", WireModel: wireModel, WireAPI: "anthropic_messages",
				}
				return channelRuntimeChoice{
					Model: model, ModelSource: domain.ModelSourceClaudeNative, WireModel: wireModel,
					ReasoningEffort: effort, ProxyEnabled: boolField(runtimeConfig, "proxy_enabled"),
				}, nil
			case domain.ModelSourceAgyNative:
				model := domain.Model{
					ID: modelID, DisplayName: "Antigravity CLI / " + wireModel,
					ProviderID: domain.AgyNativeProviderID, Source: domain.ModelSourceAgyNative,
					Backend: "agy", WireModel: wireModel, WireAPI: "acp", DefaultEnvGroupID: domain.AgyNativeEnvGroupID,
				}
				return channelRuntimeChoice{
					Model: model, ModelSource: domain.ModelSourceAgyNative, WireModel: wireModel,
					AgyAccountID: agyAccountID, AccountMode: accountMode,
					ReasoningEffort: effort, ProxyEnabled: boolField(runtimeConfig, "proxy_enabled"),
				}, nil
			}
			return channelRuntimeChoice{}, fmt.Errorf("channel runtime: model_source 必须是 provider、official、claude_native 或 agy_native")
		}()
		cooling := s.activeModelCooldowns(ctx)
		if choiceErr == nil {
			// A primary the shared cooldown table says is rate-limited or
			// failing auth would only produce a doomed first Turn. Start on
			// the first chain model that is not cooling down instead; when
			// every model is cooling the primary is used as configured.
			if _, isCooling := cooling[channelChoiceIdentity(choice)]; isCooling {
				if fallback, ok := s.resolveChannelFallbackRuntime(ctx, runtimeConfig, executionWorkspaceID, nativeAuth, cooling); ok {
					return fallback, nil
				}
			}
			return choice, nil
		}
		// A primary that cannot authenticate or is rate-limited retries once
		// through the configured chain. Structural errors keep their existing
		// explicit failure so a bad save is not silently masked.
		if channelSelectionFailoverEligible(choiceErr) {
			if fallback, ok := s.resolveChannelFallbackRuntime(ctx, runtimeConfig, executionWorkspaceID, nativeAuth, cooling); ok {
				return fallback, nil
			}
		}
		return channelRuntimeChoice{}, choiceErr
	}

	// Fallback reuses the runtime of the owner's own Tasks. The order is
	// explicit -- newest Task first, then id descending -- rather than whatever
	// order the store happened to return, so the same database always resolves
	// to the same runtime.
	tasks, _ := s.store.ListTasks(ctx, "")
	candidates := make([]domain.Task, 0, len(tasks))
	for _, task := range tasks {
		if task.ReadOnly || task.ProjectID == instance.HostProjectID || s.store.IsManagedChannelTask(ctx, task.ID) {
			continue
		}
		candidates = append(candidates, task)
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		a, b := candidates[left], candidates[right]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return a.ID > b.ID
	})
	for _, task := range candidates {
		snapshot, snapshotErr := s.store.RuntimeSnapshot(ctx, task.RuntimeConfigSnapshotID)
		if snapshotErr != nil {
			continue
		}
		model, modelErr := s.store.Model(ctx, snapshot.ModelID)
		accountID := snapshot.CodexAccountID
		if modelErr != nil || !s.channelRuntimeModelAvailable(ctx, executionWorkspaceID, model, accountID, snapshot.AgyAccountID, snapshot.WireModel) {
			continue
		}
		// A native snapshot is only usable when the machine that will run this
		// channel Task can actually authenticate. The catalog cannot answer that;
		// the login probe can, and an uncertain answer counts as unavailable. The
		// Env Group identifies a native snapshot even if the model row predates
		// the source column.
		if model.Source == domain.ModelSourceClaudeNative || snapshot.EnvGroupID == domain.ClaudeNativeEnvGroupID {
			if available, _ := s.cachedChannelClaudeNativeAvailable(ctx, executionWorkspaceID, nativeAuth); !available {
				continue
			}
		}
		accountMode := ""
		if snapshot.AgyAccountID != "" {
			accountMode = domain.AccountModeManaged
		}
		return channelRuntimeChoice{
			Model: model, ModelSource: domain.RuntimeModelSource(snapshot.EnvGroupID, accountID),
			WireModel: snapshot.WireModel, CodexAccountID: accountID,
			AgyAccountID: snapshot.AgyAccountID, AccountMode: accountMode,
			ReasoningEffort: firstNonEmpty(stringField(runtimeConfig, "reasoning_effort"), snapshot.ReasoningEffort), ProxyEnabled: boolFieldDefault(runtimeConfig, "proxy_enabled", snapshot.ProxyEnabled),
		}, nil
	}

	models, err := s.store.ListModels(ctx)
	if err != nil {
		return channelRuntimeChoice{}, channelRuntimeUnavailableError()
	}
	accounts, _ := s.store.ListCodexAccounts(ctx)
	for _, model := range models {
		// Native catalog rows are not fallback candidates, including legacy
		// provider rows that would still execute with the native Env Group.
		if model.DefaultEnvGroupID == domain.ClaudeNativeEnvGroupID ||
			(model.Source != "" && model.Source != domain.ModelSourceProvider && model.Source != domain.ModelSourceOfficial) {
			continue
		}
		if model.Source == domain.ModelSourceOfficial {
			for _, account := range accounts {
				if !account.CredentialConfigured || account.Status != "ready" {
					continue
				}
				if s.channelRuntimeModelAvailable(ctx, executionWorkspaceID, model, account.ID, "", model.WireModel) {
					return channelRuntimeChoice{
						Model: model, ModelSource: domain.ModelSourceOfficial, WireModel: model.WireModel,
						CodexAccountID: account.ID, ReasoningEffort: firstNonEmpty(stringField(runtimeConfig, "reasoning_effort"), model.DefaultEffort),
						ProxyEnabled: boolFieldDefault(runtimeConfig, "proxy_enabled", account.ProxyEnabled),
					}, nil
				}
			}
			continue
		}
		if s.channelRuntimeModelAvailable(ctx, executionWorkspaceID, model, "", "", model.WireModel) {
			return channelRuntimeChoice{
				Model: model, ModelSource: domain.ModelSourceProvider, WireModel: model.WireModel,
				ReasoningEffort: firstNonEmpty(stringField(runtimeConfig, "reasoning_effort"), model.DefaultEffort), ProxyEnabled: boolField(runtimeConfig, "proxy_enabled"),
			}, nil
		}
	}
	return channelRuntimeChoice{}, channelRuntimeUnavailableError()
}

type channelClaudeNativeAuthCache struct {
	checked   bool
	available bool
	detail    string
}

func (s *Service) cachedChannelClaudeNativeAvailable(ctx context.Context, workspaceID string, cache *channelClaudeNativeAuthCache) (bool, string) {
	if cache.checked {
		return cache.available, cache.detail
	}
	cache.available, cache.detail = s.channelClaudeNativeAvailable(ctx, workspaceID)
	cache.checked = true
	return cache.available, cache.detail
}

// channelClaudeNativeAvailable asks the injected probe whether the execution
// Workspace can authenticate a native Claude run. A missing probe or Workspace
// cannot answer the question, and an unanswerable question must not authorize a
// runtime that would fail on its first Turn -- the answer is then "no".
func (s *Service) channelClaudeNativeAvailable(ctx context.Context, workspaceID string) (bool, string) {
	workspaceID = strings.TrimSpace(workspaceID)
	if s == nil || s.claudeNativeAuth == nil || workspaceID == "" {
		return false, ""
	}
	return s.claudeNativeAuth(ctx, workspaceID)
}

func channelClaudeNativeUnavailableError(detail string) error {
	message := "channel runtime: 所选 claude_native 运行时当前不可用"
	if detail = strings.TrimSpace(detail); detail != "" {
		message += "（" + detail + "）"
	}
	return fmt.Errorf("%s。请在该渠道工作区登录 Claude Code（claude auth status --json）或改用其他运行时", message)
}

func channelRuntimeUnavailableError() error {
	return fmt.Errorf("没有可用的渠道运行时：请配置 runtime_default，或在该渠道工作区登录 Claude Code（claude auth status --json）")
}

func (s *Service) channelConversationTitle(ctx context.Context, instance domain.ChannelInstance, endpointKind string, envelope domain.ChannelInboundEnvelope) string {
	clean := func(value, fallback string) string {
		value = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, strings.TrimSpace(value))
		if value == "" {
			value = fallback
		}
		if len([]rune(value)) > 60 {
			value = string([]rune(value)[:60])
		}
		return value
	}
	if endpointKind == domain.ChannelEndpointAssistantDM {
		ownerName := envelope.SenderDisplayName
		if ownerName == "" {
			if owner, err := s.store.OwnerByID(ctx, instance.OwnerID); err == nil {
				ownerName = owner.Username
			}
		}
		return "飞书私聊 · " + clean(ownerName, domain.ChannelFallbackOwner)
	}
	return "飞书群聊 · " + clean(envelope.ChatDisplayName, "未命名群聊")
}

func mapField(values map[string]any, key string) (map[string]any, bool) {
	if values == nil {
		return nil, false
	}
	value, ok := values[key]
	if !ok || value == nil {
		return nil, false
	}
	typed, ok := value.(map[string]any)
	return typed, ok
}

func stringListField(values map[string]any, key string) ([]string, bool) {
	if values == nil {
		return nil, false
	}
	raw, present := values[key]
	if !present {
		return nil, false
	}
	result, seen := []string{}, map[string]bool{}
	switch typed := raw.(type) {
	case []any:
		for _, item := range typed {
			value := strings.TrimSpace(fmt.Sprint(item))
			if value != "" && value != "<nil>" && !seen[value] {
				seen[value] = true
				result = append(result, value)
			}
		}
	case []string:
		for _, item := range typed {
			value := strings.TrimSpace(item)
			if value != "" && !seen[value] {
				seen[value] = true
				result = append(result, value)
			}
		}
	}
	return result, true
}

func sliceSet(values []string) map[string]bool {
	result := map[string]bool{}
	for _, value := range values {
		result[value] = true
	}
	return result
}

func boolFieldDefault(values map[string]any, key string, fallback bool) bool {
	if values == nil {
		return fallback
	}
	value, ok := values[key].(bool)
	if !ok {
		return fallback
	}
	return value
}

func boolField(values map[string]any, key string) bool {
	return boolFieldDefault(values, key, false)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (s *Service) channelRuntimeModelAvailable(ctx context.Context, workspaceID string, model domain.Model, accountID, agyAccountID, wireModel string) bool {
	executionWorkspace, _ := s.store.Workspace(ctx, workspaceID)
	if workspacepkg.CheckBackendProbe(executionWorkspace, model.Backend) != nil {
		return false
	}
	if model.Source == domain.ModelSourceAgyNative {
		return model.Backend == "agy" && accountID == "" && model.WireModel == wireModel &&
			s.checkChannelAgyModel(ctx, workspaceID, wireModel) == nil &&
			s.validateChannelAgyAccount(ctx, agyAccountID) == nil
	}
	if model.Source == domain.ModelSourceClaudeNative {
		return strings.TrimSpace(wireModel) != "" && strings.EqualFold(model.WireModel, wireModel)
	}
	if model.Source == domain.ModelSourceOfficial {
		if accountID == "" {
			return false
		}
		account, err := s.store.CodexAccount(ctx, accountID)
		if err != nil || !account.CredentialConfigured || account.Status != "ready" {
			return false
		}
		for _, option := range account.AvailableModels {
			if option.WireModel == wireModel {
				return true
			}
		}
		return false
	}
	if model.Source != domain.ModelSourceProvider || model.DefaultEnvGroupID == "" {
		return false
	}
	env, err := s.store.EnvGroup(ctx, model.DefaultEnvGroupID)
	return err == nil && (model.ProviderID == "" || env.ProviderID == "" || model.ProviderID == env.ProviderID)
}

func timeStringUTC(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func (s *Service) OwnerDeadLetters(ctx context.Context, ownerID, instanceID, conversationID, cursor string, limit int) (store.DeadLetterPage, error) {
	return s.store.ChannelDeadLetters(ctx, ownerID, instanceID, conversationID, cursor, limit)
}

func (s *Service) SkipOwnerDeadLetters(ctx context.Context, ownerID, instanceID string, selection store.DeadLetterSelection) (store.DeadLetterSkipResult, error) {
	return s.store.SkipOwnerDeadLetters(ctx, ownerID, instanceID, selection, s.now().UTC())
}
