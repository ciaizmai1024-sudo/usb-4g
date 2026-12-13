package atbroker

import "testing"

func TestInboundStatusDefaultsDisabled(t *testing.T) {
	h := new(Hub)
	if got := h.InboundReceiveStatus(); got != "disabled" {
		t.Fatal(got)
	}
	h.inboundSync = true
	if got := h.InboundReceiveStatus(); got != "offline" {
		t.Fatal(got)
	}
}
