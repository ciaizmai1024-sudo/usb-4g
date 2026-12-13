package atbroker

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

// capabilityQueries is deliberately fixed in code, not supplied by an API
// client or a configuration file. None of these commands changes modem state.
var capabilityQueries = []string{
	"AT+CGMI", "AT+CGMM", "AT+CGMR", "AT+COPS?", "AT+CPIN?", "AT+CSQ", "AT+CESQ", "AT+CREG?", "AT+CGREG?", "AT+CEREG?",
	"AT+CMGF=?", "AT+CMGF?", "AT+CPMS=?", "AT+CPMS?", "AT+CNMI=?", "AT+CNMI?", "AT+CSCS=?", "AT+CSCS?",
}

// CapabilityResult contains only bounded structured response lines. Raw modem
// errors are not exposed: they can contain identifiers or untrusted text.
type CapabilityResult struct {
	Command string   `json:"command"`
	Outcome string   `json:"outcome"`
	Lines   []string `json:"lines,omitempty"`
}
type CapabilityReport struct {
	Generation string             `json:"generation"`
	Updated    time.Time          `json:"updated"`
	Results    []CapabilityResult `json:"results"`
}

// Capabilities returns only a current-generation snapshot, never data from a disconnected device.
func (h *Hub) Capabilities() *CapabilityReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready == nil || h.capabilities == nil || h.ready.generation != h.capabilities.Generation || !h.ready.engine.Available() || h.ready.ctx.Err() != nil {
		return nil
	}
	copyReport := *h.capabilities
	copyReport.Results = append([]CapabilityResult(nil), h.capabilities.Results...)
	for i := range copyReport.Results {
		copyReport.Results[i].Lines = append([]string(nil), copyReport.Results[i].Lines...)
	}
	return &copyReport
}

var capabilityLine = regexp.MustCompile(`^\+[A-Z]+:\s*[A-Za-z0-9()," ?._+-]{1,160}$`)
var identityLine = regexp.MustCompile(`^[A-Za-z0-9 ._+/-]{1,80}$`)
var longDigits = regexp.MustCompile(`[0-9]{10,}`)

var dynamicQueries = []string{"AT+CPIN?", "AT+CSQ", "AT+CEREG?", "AT+CPMS?"}

// ProbeCapabilities serializes each read-only query through the generation's
// normal-priority scheduler and transaction gate. It never retries a timed-out
// command: an uncertain AT boundary invalidates the generation. Results are
// only returned if the original generation is still ready at completion.
func (h *Hub) ProbeCapabilities(ctx context.Context) (CapabilityReport, error) {
	return h.probeCapabilities(ctx, capabilityQueries, false)
}

// RefreshModemStatus runs the bounded dynamic subset; it never repeats static
// capability tests or alters the modem's SMS configuration.
func (h *Hub) RefreshModemStatus(ctx context.Context) (CapabilityReport, error) {
	return h.probeCapabilities(ctx, dynamicQueries, true)
}

func (h *Hub) probeCapabilities(ctx context.Context, queries []string, merge bool) (CapabilityReport, error) {
	s := h.session("")
	if s == nil {
		return CapabilityReport{}, ErrOffline
	}
	report := CapabilityReport{Generation: s.generation, Results: make([]CapabilityResult, 0, len(queries))}
	for _, command := range queries {
		if h.ReadyGeneration() != s.generation {
			return CapabilityReport{}, ErrOffline
		}
		waitCtx, cancelWait := context.WithTimeout(ctx, 20*time.Second)
		result := CapabilityResult{Command: command}
		err := s.queue.do(waitCtx, false, func(qctx context.Context) error {
			select {
			case s.controller.gate <- struct{}{}:
				defer func() { <-s.controller.gate }()
			case <-qctx.Done():
				return qctx.Err()
			}
			if err := s.controller.available(); err != nil {
				return err
			}
			wireCtx, cancelWire := context.WithTimeout(qctx, 3*time.Second)
			defer cancelWire()
			response, err := s.engine.Exchange(wireCtx, command)
			if err != nil {
				return err
			}
			switch {
			case response.Final == "OK":
				result.Outcome = "ok"
				for _, line := range response.Lines {
					line = strings.TrimSpace(line)
					identity := command == "AT+CGMI" || command == "AT+CGMM" || command == "AT+CGMR"
					if longDigits.MatchString(line) || (!identity && !capabilityLine.MatchString(line)) || (identity && !identityLine.MatchString(line)) {
						result.Outcome = "malformed"
						result.Lines = nil
						return nil
					}
					result.Lines = append(result.Lines, line)
				}
			case response.Final == "ERROR":
				result.Outcome = "error"
			case strings.HasPrefix(response.Final, "+CME ERROR"):
				result.Outcome = "cme_error"
			case strings.HasPrefix(response.Final, "+CMS ERROR"):
				result.Outcome = "cms_error"
			default:
				result.Outcome = "unavailable"
			}
			return nil
		})
		cancelWait()
		if err != nil {
			return CapabilityReport{}, errors.Join(ErrOffline, err)
		}
		report.Results = append(report.Results, result)
	}
	if h.ReadyGeneration() != s.generation {
		return CapabilityReport{}, ErrOffline
	}
	report.Updated = time.Now().UTC()
	h.mu.Lock()
	if h.ready != s || !s.engine.Available() || s.ctx.Err() != nil {
		h.mu.Unlock()
		return CapabilityReport{}, ErrOffline
	}
	stored := report
	if merge {
		if h.capabilities == nil || h.capabilities.Generation != s.generation {
			h.mu.Unlock()
			return CapabilityReport{}, ErrOffline
		}
		stored.Results = append([]CapabilityResult(nil), h.capabilities.Results...)
		for _, updated := range report.Results {
			for i := range stored.Results {
				if stored.Results[i].Command == updated.Command {
					stored.Results[i] = updated
					break
				}
			}
		}
	} else {
		stored.Results = append([]CapabilityResult(nil), report.Results...)
	}
	for i := range stored.Results {
		stored.Results[i].Lines = append([]string(nil), stored.Results[i].Lines...)
	}
	h.capabilities = &stored
	h.mu.Unlock()
	return report, nil
}
