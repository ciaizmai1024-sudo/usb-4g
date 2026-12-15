package atbroker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

// Hub publishes only reconciled generations. There is no cross-generation
// queue and clients may pin all steps of a dialog to its original generation.
type Hub struct {
	mu                sync.Mutex
	serving, ready    *session
	last              string
	changes           uint64
	state             string
	resync            bool
	sms               smsHistory
	mockSMSTimeout    time.Duration   // zero uses the normal job budget
	inboundProfile    string          // experimental; immutable once Serve begins
	inboundSync       bool            // experimental opt-in; schema preparation remains explicit
	inboundAutoFree   bool            // delete SM slot only after raw PDU is verified in SQLite
	allowHardwareSend bool            // explicit opt-in for durable hardware SMS outbox
	lastSMSError      string          // sanitized last outbox failure reason (no PII)
	Store             *smsstore.Store // set before Serve; nil retains the Phase 1C mock API
	capabilities      *CapabilityReport
	historyMu         sync.Mutex
	inboundRecoveryMu sync.Mutex
}

type Health struct {
	State             string         `json:"state"`
	Generation        string         `json:"generation,omitempty"`
	GenerationChanges uint64         `json:"generation_changes"`
	NetworkEvents     uint64         `json:"network_events"`
	SMSNotices        uint64         `json:"sms_notices"`
	SMSReads          uint64         `json:"sms_reads"`
	ResyncRequired    bool           `json:"resync_required"`
	LeasePresent      bool           `json:"lease_present"`
	CallEvents        uint64         `json:"call_events"`
	LastSMSError      string         `json:"last_sms_error,omitempty"`
	Registration      map[string]int `json:"registration,omitempty"`
}

func (h *Hub) Health() Health {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := Health{State: h.state, Generation: h.last, GenerationChanges: h.changes, ResyncRequired: h.resync, LastSMSError: h.lastSMSError}
	if out.State == "" {
		out.State = "disconnected"
	}
	if s := h.ready; s != nil {
		s.controller.mu.Lock()
		out.LeasePresent = s.controller.lease != nil
		s.controller.mu.Unlock()
	}
	if s := h.serving; s != nil {
		s.eventMu.Lock()
		out.NetworkEvents, out.SMSNotices, out.SMSReads = s.network, s.notices, s.reads
		out.ResyncRequired = out.ResyncRequired || s.eventLoss
		out.CallEvents = s.calls
		if len(s.registration) != 0 {
			out.Registration = make(map[string]int, len(s.registration))
			for k, v := range s.registration {
				out.Registration[k] = v
			}
		}
		s.eventMu.Unlock()
	}
	return out
}

func (h *Hub) ReadyGeneration() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready != nil && h.ready.engine.Available() && h.ready.ctx.Err() == nil {
		return h.ready.generation
	}
	return ""
}

func (h *Hub) session(generation string) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready != nil && (generation == "" || h.ready.generation == generation) {
		return h.ready
	}
	return nil
}

func (h *Hub) Handle(ctx context.Context, generation string, r Request) (json.RawMessage, error) {
	s := h.session(generation)
	if s == nil {
		if generation != "" {
			return nil, ErrOffline
		}
		switch r.Method {
		case "modem.status":
			return marshalResult(map[string]any{"connected": false, "ambiguous": true, "lease_present": false})
		case "call.incoming":
			return marshalResult(map[string]any{"state": "none"})
		}
		return nil, ErrOffline
	}
	if !s.mock && !s.hwCalls && r.Method != "modem.status" && r.Method != "call.incoming" && r.Method != "call.status" {
		return nil, errors.New("hardware mode is monitor-only")
	}
	if r.Method == "modem.status" || r.Method == "call.incoming" {
		return s.controller.Handle(ctx, s.owner, r)
	}
	if r.Method == "at.query" && strings.HasPrefix(r.Command, "AT*") && !s.hwCalls {
		return nil, errors.New("diagnostic queries disabled")
	}
	var result json.RawMessage
	priority := strings.HasPrefix(r.Method, "call.")
	err := s.queue.do(ctx, priority, func(ctx context.Context) error {
		var err error
		result, err = s.controller.Handle(ctx, s.owner, r)
		if err == nil {
			err = s.controller.CommitResponse(s.owner, r, result)
		}
		if err != nil && (r.Method == "call.dial" || r.Method == "call.answer" || r.Method == "call.hangup" || r.Method == "call.reject") && s.controller.available() != nil {
			err = errors.Join(atcore.ErrUncertain, err)
		}
		return err
	})
	return result, err
}

type session struct {
	ctx                     context.Context
	cancel                  context.CancelFunc
	generation              string
	mock                    bool
	hwCalls                 bool
	engine                  *atcore.Engine
	controller              *Controller
	owner                   PeerIdentity
	queue                   *scheduler
	history                 *smsHistory
	store                   *smsstore.Store
	inboundProfile          string
	inboundSync             bool
	inboundAutoFree         bool
	inboundEpoch            int64
	inboundReady            atomic.Bool
	smsTimeout              time.Duration
	eventMu                 sync.Mutex
	network, notices, reads uint64
	calls                   uint64
	registration            map[string]int
	eventLoss               bool
	pduHeader               string // used only by the controller's URC consumer
}

// Serve owns t (also on error) and blocks until shutdown or generation loss.
// It never redials or resubmits. New transports start with an AT/CLCC check;
// foreign/non-idle calls are observed, never hung up to make the line ready.
func (h *Hub) Serve(parent context.Context, t atcore.Transport, mock bool, policy DialPolicy) (result error) {
	h.mu.Lock()
	if h.serving != nil {
		h.mu.Unlock()
		return errors.Join(ErrBusy, t.Close())
	}
	var entropy [12]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		h.mu.Unlock()
		return errors.Join(err, t.Close())
	}
	ctx, cancel := context.WithCancel(parent)
	s := &session{ctx: ctx, cancel: cancel, generation: hex.EncodeToString(entropy[:]), mock: mock, history: &h.sms, smsTimeout: h.mockSMSTimeout, store: h.Store, inboundProfile: h.inboundProfile, inboundSync: h.inboundSync, inboundAutoFree: h.inboundAutoFree}
	if s.smsTimeout == 0 {
		s.smsTimeout = 20 * time.Second
	}
	h.serving, h.state = s, "reconciling"
	h.mu.Unlock()
	var inboundRecoveryDone chan struct{}
	defer func() {
		cancel()
		h.mu.Lock()
		h.ready = nil
		h.capabilities = nil
		h.state = "disconnected"
		h.mu.Unlock()
		if inboundRecoveryDone != nil {
			<-inboundRecoveryDone
		}
		if s.queue != nil {
			<-s.queue.done
		}
		if s.inboundSync && s.inboundEpoch != 0 {
			persist, stop := context.WithTimeout(context.Background(), 4*time.Second)
			_, gapErr := s.store.MarkInboundGap(persist, s.inboundProfile)
			stop()
			if gapErr != nil {
				result = errors.Join(result, errors.New("could not persist inbound synchronization gap"))
			}
		}
		if s.controller != nil {
			result = errors.Join(result, s.controller.Close())
		} else if s.engine != nil {
			result = errors.Join(result, s.engine.Close())
		} else {
			result = errors.Join(result, t.Close())
		}
		h.sms.abandon(s.generation)
		h.mu.Lock()
		h.serving = nil
		s.eventMu.Lock()
		h.resync = h.resync || s.eventLoss || (result != nil && parent.Err() == nil)
		s.eventMu.Unlock()
		h.mu.Unlock()
	}()
	var err error
	if s.inboundSync {
		if s.store == nil || s.inboundProfile == "" {
			return errors.New("inbound synchronization requires a store and profile")
		}
		s.inboundEpoch, err = s.store.MarkInboundGap(ctx, s.inboundProfile)
		if err != nil {
			return errors.New("could not persist inbound synchronization gap")
		}
	}
	// CMGL can return two response lines for each of 50 stored records.
	s.engine, err = atcore.New(t, atcore.Config{MaxResponseLines: 256, MaxResponseBytes: 128 * 1024})
	if err != nil {
		return err
	}
	startToken, err := processStartToken(int32(os.Getpid()))
	if mock && errors.Is(err, ErrPeerCredentialsUnsupported) {
		startToken, err = "in-process", nil
	}
	if err != nil {
		return err
	}
	s.owner = PeerIdentity{PID: int32(os.Getpid()), UID: uint32(os.Getuid()), StartToken: startToken}
	policy.verifyBeforeHangup = true
	s.hwCalls = !mock && policy.HardwareCalls
	policy.AllowIncomingActions = (mock || s.hwCalls) && policy.AllowIncomingActions
	s.controller, err = newController(s.engine, s.generation, policy, s.routeURC)
	if err != nil {
		return err
	}
	// There is no producer for URC-triggered AT work until the reconciliation
	// phase has finished. The controller already records call indications.
	probe, stop := context.WithTimeout(ctx, 3*time.Second)
	r, err := s.engine.Exchange(probe, "AT")
	stop()
	if err != nil {
		return err
	}
	if r.Final != "OK" {
		return errors.New("AT synchronization failed")
	}
	for {
		check, stop := context.WithTimeout(ctx, 3*time.Second)
		calls, err := s.controller.readCLCC(check)
		stop()
		if err != nil {
			return err
		}
		if len(calls) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.engine.Done():
			return s.engine.Failure()
		case <-time.After(time.Second):
		}
	}
	s.eventMu.Lock()
	s.queue = newScheduler(ctx)
	s.eventMu.Unlock()
	if s.inboundSync {
		probe, stop := context.WithTimeout(ctx, 5*time.Second)
		_, err = s.checkInboundPreflight(probe)
		stop()
		if err != nil {
			return errors.New("inbound receive preflight failed")
		}
		s.inboundReady.Store(true)
	}
	if s.mock && s.store != nil {
		scan, stop := context.WithTimeout(ctx, 5*time.Second)
		err := s.queue.do(scan, false, s.scanStoredMock)
		stop()
		if err != nil {
			return err
		}
	}
	h.mu.Lock()
	h.state = "connected"
	if h.last != "" {
		h.state = "reconnected"
		h.changes++
	}
	h.last, h.ready, h.resync = s.generation, s, false
	h.mu.Unlock()
	if s.inboundSync && s.inboundAutoFree {
		inboundRecoveryDone = make(chan struct{})
		go func() {
			defer close(inboundRecoveryDone)
			h.retryStoredInbound(ctx, s.generation)
		}()
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), s.engine.Failure())
		case <-s.engine.Done():
			return s.engine.Failure()
		case <-ticker.C:
			if err := s.controller.available(); err != nil {
				return fmt.Errorf("generation requires reconciliation: %w", err)
			}
		}
	}
}
