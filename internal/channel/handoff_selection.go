package channel

import (
	"slices"
	"strings"

	"github.com/ChinaKai/AHA2/internal/store"
)

// HandoffSelection is a create's group choice read by the one set of rules
// that the request check, a guide operation's key, the check before the
// Task exists, the handoff after it and a replay all use, so none of them
// trims or drops an item the others read differently.
type HandoffSelection struct {
	// ConversationIDs are the picked groups, trimmed, in the order first
	// named, each once. None means the default choice (the source's only
	// group).
	ConversationIDs []string
	// RouteIDs pairs each picked group with the route the owner picked,
	// trimmed; nil when the client sent no route list (older clients).
	RouteIDs []string
}

// errHandoffSelection refuses group and route lists that do not pair up.
var errHandoffSelection = &store.ChannelRouteError{Code: store.ChannelRouteErrorTargetInvalid, Message: "所选渠道与绑定不对应，请重新选择要转移的渠道"}

// NormalizeHandoffSelection reads a create's group and route lists. It looks
// only at the request, never at the source:
//   - no group list (absent or empty) is the default choice, and may come
//     with no route list or an empty one, never with route IDs;
//   - a group list may not hold a blank item: it is a list of picks, not the
//     default choice, and a blank pick names no group;
//   - IDs are trimmed, and a group named again is the same pick;
//   - with a route list, it pairs one to one with the group list: same
//     length, no blank route, and one route per group (the same pair named
//     twice is one pick).
//
// Lists that break these rules are refused with channel_target_invalid.
func NormalizeHandoffSelection(conversationIDs, routeIDs []string) (HandoffSelection, error) {
	if len(conversationIDs) == 0 {
		if len(routeIDs) > 0 {
			return HandoffSelection{}, errHandoffSelection
		}
		return HandoffSelection{}, nil
	}
	if routeIDs != nil && len(routeIDs) != len(conversationIDs) {
		return HandoffSelection{}, errHandoffSelection
	}
	out := HandoffSelection{ConversationIDs: []string{}}
	if routeIDs != nil {
		out.RouteIDs = []string{}
	}
	picked := map[string]string{}
	for index, raw := range conversationIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return HandoffSelection{}, errHandoffSelection
		}
		route := ""
		if routeIDs != nil {
			if route = strings.TrimSpace(routeIDs[index]); route == "" {
				return HandoffSelection{}, errHandoffSelection
			}
		}
		if earlier, seen := picked[id]; seen {
			if earlier != route {
				return HandoffSelection{}, errHandoffSelection
			}
			continue
		}
		picked[id] = route
		out.ConversationIDs = append(out.ConversationIDs, id)
		if routeIDs != nil {
			out.RouteIDs = append(out.RouteIDs, route)
		}
	}
	return out, nil
}

// Default reports whether the selection is the default choice.
func (h HandoffSelection) Default() bool { return len(h.ConversationIDs) == 0 }

// Key is the selection as group and route pairs in a stable order: the same
// pairs in another order are the same choice, another group or another route
// for a group is not, and a group picked without a route list pairs with "".
// It is nil for the default choice.
func (h HandoffSelection) Key() []string {
	if h.Default() {
		return nil
	}
	pairs := make([]string, 0, len(h.ConversationIDs))
	for index, id := range h.ConversationIDs {
		route := ""
		if h.RouteIDs != nil {
			route = h.RouteIDs[index]
		}
		pairs = append(pairs, id+"\x00"+route)
	}
	slices.Sort(pairs)
	return pairs
}
