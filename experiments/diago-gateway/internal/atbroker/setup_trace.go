package atbroker

import (
	"strings"
	"sync"
	"time"
)

// SetupStep contains only fixed labels and relative timing. Never expose a
// raw URC, destination, CLCC suffix, call tag or lease in this diagnostic.
type SetupStep struct {
	State string `json:"state"`
	First int64  `json:"first_ms"`
	Last  int64  `json:"last_ms"`
	Count int    `json:"count"`
}

type setupTrace struct {
	mu    sync.Mutex
	start time.Time
	steps []SetupStep
	ended bool
}

func (t *setupTrace) begin() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.start = time.Now()
	t.ended = false
	t.steps = []SetupStep{{State: "dial_start", Count: 1}}
}
func (t *setupTrace) add(label string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended || t.start.IsZero() {
		return
	}
	ms := time.Since(t.start).Milliseconds()
	if n := len(t.steps); n > 0 && t.steps[n-1].State == label {
		t.steps[n-1].Count++
		t.steps[n-1].Last = ms
		return
	}
	if len(t.steps) >= 32 {
		copy(t.steps[1:], t.steps[2:])
		t.steps = t.steps[:31]
	}
	t.steps = append(t.steps, SetupStep{State: label, First: ms, Last: ms, Count: 1})
	if label == "cleanup" || label == "dial_failed" || label == "active_confirmed" {
		t.ended = true
	}
}
func (t *setupTrace) urc(line string) {
	u := strings.ToUpper(strings.TrimSpace(line))
	switch u {
	case "NO CARRIER", "BUSY", "NO ANSWER", "NO DIALTONE", "CONNECT":
		t.add("urc_" + strings.ReplaceAll(strings.ToLower(u), " ", "_"))
	default:
		switch {
		case strings.HasPrefix(u, "+CEND:"):
			t.add("urc_cend")
		case strings.HasPrefix(u, "VOICE"):
			t.add("urc_voice")
		case strings.HasPrefix(u, "+CLCC:"):
			parts := strings.SplitN(strings.TrimSpace(strings.TrimPrefix(u, "+CLCC:")), ",", 4)
			if len(parts) == 4 {
				switch strings.TrimSpace(parts[2]) {
				case "0":
					t.add("urc_active")
					return
				case "2":
					t.add("urc_dialing")
					return
				case "3":
					t.add("urc_alerting")
					return
				case "6":
					t.add("urc_disconnected")
					return
				}
			}
			t.add("urc_other_clcc")
		}
	}
}
func (t *setupTrace) snapshot() []SetupStep {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]SetupStep(nil), t.steps...)
}

// OutgoingSetup is for the existing loopback status endpoint only.
func (h *Hub) OutgoingSetup() []SetupStep {
	s := h.session("")
	if s == nil {
		return nil
	}
	return s.controller.setup.snapshot()
}
