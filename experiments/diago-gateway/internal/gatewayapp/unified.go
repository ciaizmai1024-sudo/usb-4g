package gatewayapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	gateway "example.com/usb4g/diago-gateway"
	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/atbroker/fakemodem"
	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/config"
)

func (r *gatewayRuntime) localClient(generation string) *gateway.BrokerClient {
	return gateway.NewLocalBrokerClient(time.Duration(r.cfg.Broker.TimeoutMS)*time.Millisecond, func(ctx context.Context, data []byte) (json.RawMessage, error) {
		req, err := atbroker.Decode(data)
		if err != nil {
			return nil, err
		}
		result, err := r.hub.Handle(ctx, generation, req)
		if errors.Is(err, atcore.ErrUncertain) {
			return nil, errors.Join(gateway.ErrBrokerOutcomeUncertain, err)
		}
		return result, err
	})
}

// The line lock covers the entire SIP dialog and protects this replacement.
// Old dialogs retain their original client closure; even a delayed cleanup
// cannot acquire a new-generation lease or write to the new transport.
func (r *gatewayRuntime) prepareLocalCall(generation string) error {
	if r.hub == nil {
		return nil
	}
	if generation == "" || generation != r.hub.ReadyGeneration() {
		return atbroker.ErrOffline
	}
	if r.cell != nil && generation == r.brokerGeneration {
		return nil
	}
	cell := gateway.NewBrokerCell(r.localClient(generation))
	coord, err := gateway.NewOutboundCoordinator(r.cfg.Call.AuthorizedNumber, time.Duration(r.cfg.Call.MaxDurationSeconds)*time.Second, cell)
	if err != nil {
		return err
	}
	if r.cfg.VoiceService.Enabled {
		coord.AnswerTimeout = 45 * time.Second
	}
	r.cell, r.coord, r.brokerGeneration = cell, coord, generation
	return nil
}

func (r *gatewayRuntime) runUnified(ctx context.Context) error {
	policy := atbroker.DialPolicy{AuthorizedNumber: r.cfg.Call.AuthorizedNumber, AllowAnyNumber: r.cfg.OpenDestinations(),
		AllowIncomingActions: r.cfg.Mode == config.ModeMock, MaxCallSeconds: r.cfg.Call.MaxDurationSeconds}
	if r.cfg.Mode == config.ModeMock {
		return r.hub.Serve(ctx, fakemodem.New(fakemodem.Options{}), true, policy)
	}
	policy.AuthorizedNumber, policy.AllowAnyNumber = "", false
	if r.cfg.VoiceService.Enabled {
		policy.AuthorizedNumber = r.cfg.Call.AuthorizedNumber
		policy.AllowAnyNumber = r.cfg.OpenDestinations()
		policy.AllowIncomingActions = true
		policy.HardwareCalls = true
		if err := r.openVoiceFence(); err != nil {
			return err
		}
		defer r.closeVoiceFence()
	} else if w := r.cfg.VoiceWindow; w.Enabled {
		// Time-boxed hardware acceptance window: pinned number,
		// one dial per generation, refused after NotAfter.
		policy.AuthorizedNumber = r.cfg.Call.AuthorizedNumber
		policy.AllowIncomingActions = true
		policy.HardwareCalls = true
		policy.NotAfter = time.Unix(w.NotAfter, 0)
		if err := r.openVoiceFence(); err != nil {
			return err
		}
		defer r.closeVoiceFence()
	}
	return r.serveHardware(ctx, policy)
}

// One bounded probe per generation. A failed or uncertain query is never
// repeated in that generation; transport reconciliation owns recovery.
func (r *gatewayRuntime) runCapabilityProbe(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var attempted string
	var nextRefresh time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			generation := r.hub.ReadyGeneration()
			if generation == "" {
				continue
			}
			if generation != attempted {
				attempted = generation
				if _, err := r.hub.ProbeCapabilities(ctx); err != nil && ctx.Err() == nil {
					r.log.Warn("capability probe incomplete")
				}
				nextRefresh = time.Now().Add(time.Minute)
				continue
			}
			if time.Now().Before(nextRefresh) || r.hub.Capabilities() == nil {
				continue
			}
			nextRefresh = time.Now().Add(time.Minute)
			if _, err := r.hub.RefreshModemStatus(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("modem status refresh incomplete")
			}
		}
	}
}

func (r *gatewayRuntime) runOutbox(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			job, cancel := context.WithTimeout(ctx, 25*time.Second)
			err := r.hub.DispatchOutbox(job)
			cancel()
			if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, atbroker.ErrOffline) && !errors.Is(err, atbroker.ErrBusy) && !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				r.log.Warn("durable outbox paused")
				return
			}
		}
	}
}

func (r *gatewayRuntime) mockSMS(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	switch req.Method {
	case http.MethodPost:
		if req.Header.Get("Content-Type") != "application/json" || req.Header.Get("Origin") != "" {
			http.Error(w, "local mock JSON clients only", http.StatusUnsupportedMediaType)
			return
		}
		var body struct {
			Number string `json:"number"`
			Text   string `json:"text"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			http.Error(w, "invalid mock SMS request", http.StatusBadRequest)
			return
		}
		id, err := r.hub.EnqueueSMS(body.Number, body.Text)
		if err != nil {
			if errors.Is(err, atbroker.ErrBusy) || errors.Is(err, atbroker.ErrOffline) {
				http.Error(w, "mock SMS unavailable", http.StatusServiceUnavailable)
				return
			}
			http.Error(w, "invalid mock SMS request", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(atbroker.SMSStatus{ID: id, State: atbroker.SMSQueued})
	case http.MethodGet:
		id, _ := strconv.ParseUint(req.URL.Query().Get("id"), 10, 64)
		status, ok := r.hub.SMSStatus(id)
		if !ok {
			http.Error(w, "mock SMS not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(status)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
