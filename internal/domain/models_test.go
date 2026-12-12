package domain

import (
	"reflect"
	"testing"
)

func TestCodexServiceTiersFromCatalog(t *testing.T) {
	fast := []CodexServiceTier{{ID: CodexFastServiceTier, Name: "Fast"}}
	empty := []CodexServiceTier{}
	legacyFast := []string{"fast"}
	for _, tc := range []struct {
		name    string
		service *[]CodexServiceTier
		speed   *[]string
		want    []CodexServiceTier
	}{
		{name: "neither field", want: nil},
		{name: "only legacy fast", speed: &legacyFast, want: fast},
		// An explicit service_tiers wins even when empty: the model has no Fast.
		{name: "empty service_tiers beats legacy", service: &empty, speed: &legacyFast, want: empty},
		{name: "service_tiers with priority", service: &[]CodexServiceTier{{ID: " priority ", Name: "Fast"}, {ID: "priority"}, {ID: ""}}, want: fast},
		{name: "service_tiers without priority", service: &[]CodexServiceTier{{ID: "flex"}}, speed: &legacyFast, want: []CodexServiceTier{{ID: "flex"}}},
	} {
		got := CodexServiceTiersFromCatalog(tc.service, tc.speed)
		if !reflect.DeepEqual(got, tc.want) || (tc.want == nil) != (got == nil) {
			t.Errorf("%s: got %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

func TestCodexFastSupport(t *testing.T) {
	for _, tc := range []struct {
		tiers       []CodexServiceTier
		fast, known bool
	}{
		{nil, false, false},
		{[]CodexServiceTier{}, false, true},
		{[]CodexServiceTier{{ID: "flex"}}, false, true},
		{[]CodexServiceTier{{ID: CodexFastServiceTier}}, true, true},
	} {
		fast, known := CodexFastSupport(CodexModelOption{ServiceTiers: tc.tiers})
		if fast != tc.fast || known != tc.known {
			t.Errorf("tiers %#v: fast=%v known=%v, want %v %v", tc.tiers, fast, known, tc.fast, tc.known)
		}
	}
}
