package channel

import (
	"context"
	"fmt"
	"strings"

	"github.com/ChinaKai/AHA2/internal/domain"
)

// DeliveryFallbackResult reports how a provider adapter handled a delivery NACK.
type DeliveryFallbackResult struct {
	// Handled reports that the adapter already finalized the delivery lease on
	// its own fallback path, so the generic NACK update must not run.
	Handled bool
	// ForcePermanent marks an unhandled NACK as terminal (dead_letter) when the
	// provider recognizes an explicit quota refusal that must not retry on the
	// primary transport.
	ForcePermanent bool
}

// DeliveryProvider encapsulates one channel provider's outbound fallback and
// quota-exhaustion rules. Generic delivery control (ClaimDeliveries /
// NackDelivery) dispatches strictly by instance.ProviderKey rather than
// inspecting vendor error codes or fallback flags inline.
type DeliveryProvider interface {
	ProviderKey() string
	TryClaimFallback(ctx context.Context, s *Service, instance domain.ChannelInstance, item domain.ChannelDelivery) (bool, error)
	HandleDeliveryNack(ctx context.Context, s *Service, instance domain.ChannelInstance, id, leaseID, errorCode, certainty, providerRequestID string) (DeliveryFallbackResult, error)
}

// DefaultDeliveryProviders returns the built-in delivery provider adapters
// wired by New when Config.DeliveryProviders is nil.
func DefaultDeliveryProviders() []DeliveryProvider {
	return []DeliveryProvider{feishuDeliveryProvider{}}
}

func indexDeliveryProviders(providers []DeliveryProvider) map[string]DeliveryProvider {
	if providers == nil {
		providers = DefaultDeliveryProviders()
	}
	indexed := make(map[string]DeliveryProvider, len(providers))
	for _, provider := range providers {
		if provider == nil {
			continue
		}
		key := strings.TrimSpace(provider.ProviderKey())
		if key == "" {
			continue
		}
		indexed[key] = provider
	}
	return indexed
}

func (s *Service) deliveryProvider(ctx context.Context, claims RuntimeClaims) (domain.ChannelInstance, DeliveryProvider, bool, error) {
	if len(s.deliveryProviders) == 0 || s.store == nil {
		return domain.ChannelInstance{}, nil, false, nil
	}
	if pluginID := strings.TrimSpace(claims.PluginID); pluginID != "" {
		plugin, err := s.store.ChannelPlugin(ctx, pluginID)
		if err != nil {
			return domain.ChannelInstance{}, nil, false, fmt.Errorf("resolve channel provider: %w", err)
		}
		providerKey := strings.TrimSpace(plugin.ProviderKey)
		if providerKey == "" {
			return domain.ChannelInstance{}, nil, false, fmt.Errorf("resolve channel provider: empty provider key")
		}
		provider, ok := s.deliveryProviders[providerKey]
		return domain.ChannelInstance{ID: claims.InstanceID, PluginID: plugin.ID, ProviderKey: providerKey}, provider, ok, nil
	}
	instance, err := s.store.ChannelInstance(ctx, claims.InstanceID)
	if err != nil {
		return domain.ChannelInstance{}, nil, false, fmt.Errorf("resolve channel instance: %w", err)
	}
	providerKey := strings.TrimSpace(instance.ProviderKey)
	if providerKey == "" {
		// store.ChannelInstance swallows plugin-table read errors and leaves
		// ProviderKey empty. Query ChannelPlugin directly so lookup failures
		// surface instead of being mistaken for a valid adapter-less provider.
		plugin, pluginErr := s.store.ChannelPlugin(ctx, instance.PluginID)
		if pluginErr != nil {
			return domain.ChannelInstance{}, nil, false, fmt.Errorf("resolve channel provider: %w", pluginErr)
		}
		providerKey = strings.TrimSpace(plugin.ProviderKey)
		if providerKey == "" {
			return domain.ChannelInstance{}, nil, false, fmt.Errorf("resolve channel provider: empty provider key")
		}
		instance.ProviderKey = providerKey
	}
	provider, ok := s.deliveryProviders[providerKey]
	return instance, provider, ok, nil
}
