package channel

import (
	"slices"
	"testing"

	"github.com/ChinaKai/AHA2/internal/store"
)

func TestNormalizeHandoffSelection(t *testing.T) {
	for _, item := range []struct {
		name           string
		convs, routes  []string
		wantConvs      []string
		wantRoutes     []string
		wantKey        []string
		invalid        bool
		wantNilRoutes  bool
		wantDefaultSel bool
	}{
		{name: "default", wantDefaultSel: true, wantNilRoutes: true},
		{name: "default with empty lists", convs: []string{}, routes: []string{}, wantDefaultSel: true, wantNilRoutes: true},
		{name: "default with route ids", routes: []string{"r1"}, invalid: true},
		{name: "groups without routes", convs: []string{" b", "a ", "b"}, wantConvs: []string{"b", "a"}, wantNilRoutes: true, wantKey: []string{"a\x00", "b\x00"}},
		{name: "blank group item", convs: []string{"a", "  "}, invalid: true},
		{name: "empty group item", convs: []string{"", "a"}, invalid: true},
		{name: "only blank items", convs: []string{"  "}, invalid: true},
		{name: "pairs", convs: []string{" b ", "a"}, routes: []string{"rb", " ra"}, wantConvs: []string{"b", "a"}, wantRoutes: []string{"rb", "ra"}, wantKey: []string{"a\x00ra", "b\x00rb"}},
		{name: "same pair twice", convs: []string{"a", " a"}, routes: []string{"ra", "ra "}, wantConvs: []string{"a"}, wantRoutes: []string{"ra"}, wantKey: []string{"a\x00ra"}},
		{name: "one group two routes", convs: []string{"a", " a"}, routes: []string{"ra", "rx"}, invalid: true},
		{name: "blank route", convs: []string{"a"}, routes: []string{" "}, invalid: true},
		{name: "route list of another length", convs: []string{"a", "b"}, routes: []string{"ra"}, invalid: true},
		{name: "empty route list with groups", convs: []string{"a"}, routes: []string{}, invalid: true},
		{name: "route paired with a blank group", convs: []string{"", "a"}, routes: []string{"rx", "ra"}, invalid: true},
	} {
		t.Run(item.name, func(t *testing.T) {
			got, err := NormalizeHandoffSelection(item.convs, item.routes)
			if item.invalid {
				if routeErr, ok := store.IsChannelRouteError(err); !ok || routeErr.Code != store.ChannelRouteErrorTargetInvalid {
					t.Fatalf("got %#v err=%v, want channel_target_invalid", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Default() != item.wantDefaultSel || (got.RouteIDs == nil) != item.wantNilRoutes {
				t.Fatalf("got %#v", got)
			}
			if !item.wantDefaultSel && (!slices.Equal(got.ConversationIDs, item.wantConvs) || !slices.Equal(got.RouteIDs, item.wantRoutes) || !slices.Equal(got.Key(), item.wantKey)) {
				t.Fatalf("got %#v key %q", got, got.Key())
			}
			if item.wantDefaultSel && got.Key() != nil {
				t.Fatalf("default key %q", got.Key())
			}
		})
	}
}
