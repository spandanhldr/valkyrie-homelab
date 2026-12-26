package vm

import (
	"errors"
	"fmt"
	"testing"

	"valkyrie.local/system-agent/internal/lan"
)

// A VM on the LAN whose start fails only because Wi-Fi has no address yet waits for it.
func TestNoLANIsRecognised(t *testing.T) {
	for _, err := range []error{lan.ErrNoLAN, fmt.Errorf("network: %w", lan.ErrNoLAN), errors.New("routed: No active LAN IPv4 address")} {
		if !noLAN(err) {
			t.Error(err)
		}
	}
	for _, err := range []error{nil, errors.New("Not enough memory")} {
		if noLAN(err) {
			t.Error(err)
		}
	}
}
