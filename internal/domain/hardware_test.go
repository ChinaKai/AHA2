package domain

import "testing"

func TestHardwareResourceIsNotesOnlyUpdate(t *testing.T) {
	t.Parallel()
	previous := HardwareResource{
		Description: "Board", Notes: "Original notes", Mode: HardwareModeNetwork,
		Serial:   HardwareSerialConfig{Device: "COM1", Baudrate: 115200},
		Network:  HardwareNetworkConfig{Host: "192.0.2.1", Port: 5555, Protocol: HardwareProtocolADB},
		Username: "operator", Access: HardwareAccessReadWrite, CredentialRef: "test/ref",
		PasswordConfigured: true, ADBPairedAt: "2026-01-01T00:00:00Z",
	}
	for _, tc := range []struct {
		name   string
		change func(*HardwareResource)
		want   bool
	}{
		{"notes only", func(r *HardwareResource) { r.Notes = "" }, true},
		{"notes unchanged", func(r *HardwareResource) { r.Notes = previous.Notes }, false},
		{"description", func(r *HardwareResource) { r.Description = "Renamed" }, false},
		{"mode", func(r *HardwareResource) { r.Mode = HardwareModeSerial }, false},
		{"serial", func(r *HardwareResource) { r.Serial.Baudrate = 9600 }, false},
		{"network", func(r *HardwareResource) { r.Network.Port = 5556 }, false},
		{"username", func(r *HardwareResource) { r.Username = "other" }, false},
		{"access", func(r *HardwareResource) { r.Access = HardwareAccessReadOnly }, false},
		{"credential ref", func(r *HardwareResource) { r.CredentialRef = "test/other-ref" }, false},
		{"password configured", func(r *HardwareResource) { r.PasswordConfigured = false }, false},
		{"ADB paired at", func(r *HardwareResource) { r.ADBPairedAt = "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated := previous
			updated.Notes = "New notes"
			tc.change(&updated)
			if got := updated.IsNotesOnlyUpdate(previous); got != tc.want {
				t.Errorf("IsNotesOnlyUpdate() = %t, want %t", got, tc.want)
			}
		})
	}
}
