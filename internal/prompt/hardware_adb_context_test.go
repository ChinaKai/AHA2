package prompt

import (
	"strings"
	"testing"

	"github.com/ChinaKai/AHA2/internal/domain"
)

func TestHardwareContextShowsADBConnectionForms(t *testing.T) {
	t.Parallel()
	groups := hardwareContextGroups([]domain.HardwareGroup{
		{ID: "legacy", Mode: domain.HardwareModeNetwork, Access: domain.HardwareAccessReadWrite,
			Network: domain.HardwareNetworkConfig{Host: "192.0.2.10", Port: 41234, Protocol: domain.HardwareProtocolADB}},
		{ID: "tv", Mode: domain.HardwareModeNetwork, Access: domain.HardwareAccessReadWrite,
			Network: domain.HardwareNetworkConfig{Host: "192.0.2.11", Port: 5555, Protocol: domain.HardwareProtocolADB, ADBConnection: domain.HardwareADBConnectionTCP}},
		{ID: "board", Mode: domain.HardwareModeNetwork, Access: domain.HardwareAccessReadOnly,
			Network: domain.HardwareNetworkConfig{Protocol: domain.HardwareProtocolADB, ADBConnection: domain.HardwareADBConnectionUSB, ADBSerial: "SERIAL-A"}},
	})
	for _, name := range []string{"templates/context-hardware.md", "templates/zh-CN/context-hardware.md"} {
		content, err := templateFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := renderTemplate(name, string(content), templateData{HardwareGroups: groups})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, want := range []string{"192.0.2.10:41234", "192.0.2.11:5555", "SERIAL-A"} {
			if !strings.Contains(rendered, want) {
				t.Fatalf("%s missing %q:\n%s", name, want, rendered)
			}
		}
		// A USB group has no host:port; the template must not print an empty one.
		if strings.Contains(rendered, ":0") || strings.Contains(rendered, " :") {
			t.Fatalf("%s printed an empty network endpoint for USB:\n%s", name, rendered)
		}
	}
}

func TestHardwareContextShowsOptionalNotes(t *testing.T) {
	t.Parallel()
	groups := hardwareContextGroups([]domain.HardwareGroup{
		{ID: "board", Description: "Main board", Notes: "用途：调试\n限制：只读",
			CredentialRef: "vault:board-credential", PasswordConfigured: true},
		{ID: "spare", Description: "Spare board"},
	})
	for _, tc := range []struct {
		name, description, notes string
	}{
		{"templates/context-hardware.md", "- description: ", "- notes: "},
		{"templates/zh-CN/context-hardware.md", "- 描述：", "- 说明："},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content, err := templateFiles.ReadFile(tc.name)
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := renderTemplate(tc.name, string(content), templateData{HardwareGroups: groups})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(rendered, tc.description+"Main board\n"+tc.notes+"用途：调试\n限制：只读\n") ||
				!strings.Contains(rendered, tc.description+"Spare board\n") ||
				strings.Count(rendered, tc.notes) != 1 || strings.Contains(rendered, "vault:board-credential") {
				t.Fatalf("unexpected hardware context:\n%s", rendered)
			}
		})
	}
}
