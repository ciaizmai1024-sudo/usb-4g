package atbroker

import (
	"context"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/sms"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

const (
	SMSQueued    = "queued"
	SMSSending   = "sending"
	SMSSubmitted = "submitted"
	SMSDelivered = "delivered"
	SMSFailed    = "failed"
	SMSUnknown   = "unknown"
)

type SMSStatus struct {
	ID            uint64 `json:"id"`
	State         string `json:"state"`
	Parts         int    `json:"parts"`
	AcceptedParts int    `json:"accepted_parts"`
	ReferenceSeen bool   `json:"unconfirmed_reference_seen,omitempty"`
}

type smsRecord struct {
	view               SMSStatus
	generation, number string
	started            time.Time
	refs               []int
	unconfirmed        *int
	delivered          map[int]bool
}

type smsHistory struct {
	mu   sync.Mutex
	next uint64
	jobs map[uint64]*smsRecord
}

// DispatchOutbox claims at most one durable task, inside the current
// generation's scheduler. A failed persistence write never causes replay.
func (h *Hub) DispatchOutbox(ctx context.Context) error {
	h.mu.Lock()
	allowHW := h.allowHardwareSend
	h.mu.Unlock()
	s := h.session("")
	if s == nil || !(s.mock || allowHW) || s.store == nil {
		return ErrOffline
	}
	if s.controller != nil && s.controller.busyForSMS() {
		return ErrBusy
	}
	return s.queue.do(ctx, false, func(ctx context.Context) error {
		if s.controller != nil && s.controller.busyForSMS() {
			return ErrBusy
		}
		task, err := s.store.ClaimNext(ctx, s.generation)
		if err != nil {
			return err
		}
		var result sms.SendResult
		err = s.withSMS(ctx, func(modem *sms.ATModem) error {
			var e error
			result, e = modem.Send(ctx, sms.SendOptions{
				Number:             task.Peer,
				Text:               task.Body,
				RequestReport:      s.mock,
				ConcatRef:          uint16(task.ID),
				AllowCMGSWithoutOK: !s.mock,
			})
			return e
		})
		out := smsstore.Outcome{State: SMSFailed, Parts: result.Parts, Accepted: result.AcceptedParts, References: result.MessageReferences, Provisional: result.UnconfirmedReference}
		if err == nil && result.Parts > 0 && result.Parts == result.AcceptedParts {
			out.State = SMSSubmitted
			h.mu.Lock()
			h.lastSMSError = ""
			h.mu.Unlock()
		} else {
			if errors.Is(err, atcore.ErrUncertain) || result.AcceptedParts > 0 {
				out.State = SMSUnknown
			}
			if err != nil {
				h.mu.Lock()
				h.lastSMSError = sanitizeSMSErr(err)
				h.mu.Unlock()
			}
		}
		persist, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if err = s.store.Finish(persist, s.generation, task.ID, out); err != nil {
			s.requireResync()
			return errors.New("failed to persist durable SMS outcome; work paused")
		}
		return nil
	})
}

var piiDigits = regexp.MustCompile(`[0-9A-Fa-f]{6,}`)

func sanitizeSMSErr(err error) string {
	if err == nil {
		return ""
	}
	msg := piiDigits.ReplaceAllString(err.Error(), "[REDACTED]")
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

func (h *Hub) SMSStatus(id uint64) (SMSStatus, bool) {
	h.sms.mu.Lock()
	defer h.sms.mu.Unlock()
	r, ok := h.sms.jobs[id]
	if !ok {
		return SMSStatus{}, false
	}
	return r.view, true
}

// EnqueueSMS is mock-only in this release. The job is scoped to the currently
// published generation, has its own deadline, and is never requeued.
func (h *Hub) EnqueueSMS(number, text string) (uint64, error) {
	s := h.session("")
	if s == nil {
		return 0, ErrOffline
	}
	if !s.mock {
		return 0, errors.New("SMS sending is disabled on real hardware")
	}
	if !dialNumberPattern.MatchString(number) || len(text) == 0 || len(text) > 512 {
		return 0, errors.New("invalid mock SMS destination or content length")
	}
	h.sms.mu.Lock()
	defer h.sms.mu.Unlock()
	if len(h.sms.jobs) >= 64 {
		return 0, ErrBusy
	}
	if h.sms.jobs == nil {
		h.sms.jobs = make(map[uint64]*smsRecord)
	}
	h.sms.next++
	id := h.sms.next
	rec := &smsRecord{view: SMSStatus{ID: id, State: SMSQueued}, generation: s.generation, number: number, delivered: make(map[int]bool)}
	h.sms.jobs[id] = rec
	_, err := s.queue.enqueue(s.ctx, false, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, s.smsTimeout)
		defer cancel()
		h.sms.mu.Lock()
		rec.view.State, rec.started = SMSSending, time.Now()
		h.sms.mu.Unlock()
		var result sms.SendResult
		err := s.withSMS(ctx, func(modem *sms.ATModem) error {
			var err error
			result, err = modem.Send(ctx, sms.SendOptions{Number: number, Text: text, RequestReport: true, ConcatRef: uint16(id)})
			return err
		})
		h.sms.mu.Lock()
		defer h.sms.mu.Unlock()
		rec.view.Parts, rec.view.AcceptedParts = result.Parts, result.AcceptedParts
		rec.refs = result.MessageReferences
		rec.unconfirmed = result.UnconfirmedReference
		rec.view.ReferenceSeen = rec.unconfirmed != nil
		switch {
		case err == nil && result.Parts > 0 && result.AcceptedParts == result.Parts:
			rec.view.State = SMSSubmitted
		case errors.Is(err, atcore.ErrUncertain) || result.AcceptedParts > 0:
			rec.view.State = SMSUnknown
		default:
			rec.view.State = SMSFailed
		}
		return err
	})
	if err != nil {
		delete(h.sms.jobs, id)
		return 0, err
	}
	return id, nil
}

func (m *smsHistory) abandon(generation string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.jobs {
		if r.generation != generation {
			continue
		}
		switch r.view.State {
		case SMSQueued:
			r.view.State = SMSFailed
		case SMSSending:
			r.view.State = SMSUnknown
		}
	}
}

func (s *session) withSMS(ctx context.Context, f func(*sms.ATModem) error) error {
	// Same transaction gate as call operations and the lease watchdog.
	select {
	case s.controller.gate <- struct{}{}:
		defer func() { <-s.controller.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.controller.available(); err != nil {
		return err
	}
	// Call progress results belong to the URC stream during SMS, not the
	// SMS final boundary (enforced by atcore).
	modem, err := sms.NewATModem(s.engine)
	if err != nil {
		return err
	}
	return f(modem)
}

func (s *session) scanStoredMock(ctx context.Context) error {
	return s.withSMS(ctx, func(modem *sms.ATModem) error {
		rows, err := modem.ListStored(ctx)
		if err != nil {
			return err
		}
		if rows.ModeRestoreWarning != "" {
			return errors.New("mock SMS scan did not restore the modem mode")
		}
		for _, row := range rows.Messages {
			s.received(row.Parsed)
			if err := s.ctx.Err(); err != nil {
				return err
			}
		}
		return nil
	})
}

var storedNotice = regexp.MustCompile(`^\+(?:CMTI|CDSI):\s*"SM",\s*([0-9]{1,5})$`)

func (s *session) routeURC(line string) {
	u := strings.ToUpper(line)
	switch {
	case u == "RING", u == "NO CARRIER", u == "BUSY", u == "NO ANSWER", strings.HasPrefix(u, "+CRING:"), strings.HasPrefix(u, "+CLIP:"), strings.HasPrefix(u, "+CLCC:"):
		// An unsolicited CLCC is a hint, never a lease-ownership proof.
		s.eventMu.Lock()
		s.calls++
		s.eventMu.Unlock()
	case strings.HasPrefix(u, "+CREG:"), strings.HasPrefix(u, "+CGREG:"), strings.HasPrefix(u, "+CEREG:"):
		kind, value, _ := strings.Cut(u, ":")
		code, _, _ := strings.Cut(value, ",")
		state, err := strconv.Atoi(strings.TrimSpace(code))
		s.eventMu.Lock()
		s.network++
		if err == nil && state >= 0 && state <= 10 {
			if s.registration == nil {
				s.registration = make(map[string]int, 3)
			}
			s.registration[kind[1:]] = state
		}
		s.eventMu.Unlock()
	case strings.HasPrefix(u, "+CMTI:"), strings.HasPrefix(u, "+CDSI:"):
		s.eventMu.Lock()
		s.notices++
		s.eventMu.Unlock()
		if !s.mock {
			if s.inboundProfile != "" {
				if s.inboundSync && !s.inboundReady.Load() {
					s.requireResync()
				} else {
					s.routeInboundStored(u)
				}
			}
			return
		}
		m := storedNotice.FindStringSubmatch(u)
		if m == nil {
			s.requireResync()
			return
		}
		index, _ := strconv.Atoi(m[1])
		s.eventJob(func(ctx context.Context) error {
			return s.withSMS(ctx, func(modem *sms.ATModem) error {
				pdu, err := modem.ReadStored(ctx, index)
				if err != nil {
					s.requireResync()
					return err
				}
				s.received(pdu)
				return nil
			})
		})
	case strings.HasPrefix(u, "+CMT:"), strings.HasPrefix(u, "+CDS:"):
		s.eventMu.Lock()
		s.notices++
		s.eventMu.Unlock()
		if !s.mock && s.inboundProfile != "" {
			// No durable direct-PDU path yet. Fence immediately, even if the
			// continuation never arrives or is malformed.
			s.requireResync()
			return
		}
		s.pduHeader = strings.SplitN(u, ":", 2)[0]
		inline := strings.TrimSpace(strings.SplitN(line, ":", 2)[1])
		if looksLikePDU(inline) {
			s.routeURC(inline)
		}
	case s.pduHeader != "" && looksLikePDU(line):
		s.pduHeader = ""
		if !s.mock {
			if s.inboundProfile != "" {
				s.requireResync() // direct delivery is not yet durably handled
			}
			return
		}
		s.eventJob(func(context.Context) error {
			pdu, err := sms.ParsePDU(line)
			if err != nil {
				s.requireResync()
				return err
			}
			s.received(pdu)
			return nil
		})
	}
}

func looksLikePDU(line string) bool {
	if len(line) < 8 || len(line) > 1024 {
		return false
	}
	_, err := hex.DecodeString(line)
	return err == nil
}

func (s *session) requireResync() {
	s.eventMu.Lock()
	s.eventLoss = true
	s.eventMu.Unlock()
	s.cancel() // fail closed rather than dropping a notice and continuing
}

func (s *session) eventJob(f func(context.Context) error) {
	s.eventMu.Lock()
	queue := s.queue
	s.eventMu.Unlock()
	if queue == nil {
		s.requireResync()
		return
	}
	if _, err := queue.enqueue(s.ctx, false, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return f(ctx)
	}); err != nil {
		s.requireResync()
	}
}

func (s *session) received(pdu sms.ReceivedPDU) {
	if s.store != nil {
		ctx, cancel := context.WithTimeout(s.ctx, 4*time.Second)
		var err error
		switch pdu.Type {
		case sms.PDUTypeDeliver:
			_, err = s.store.SaveDelivery(ctx, "mock-profile", pdu.Raw)
		case sms.PDUTypeStatusReport:
			err = s.store.ApplyReport(ctx, s.generation, pdu)
		}
		cancel()
		if err != nil {
			s.requireResync()
			return
		}
	}
	s.eventMu.Lock()
	s.reads++
	s.eventMu.Unlock()
	if pdu.Type != sms.PDUTypeStatusReport || !pdu.HasMessageRef || !pdu.HasStatus || pdu.Status != 0 || pdu.Timestamp.IsZero() {
		return
	}
	s.history.mu.Lock()
	defer s.history.mu.Unlock()
	var match *smsRecord
	for _, r := range s.history.jobs {
		if r.generation != s.generation || r.view.State != SMSSubmitted || r.number != pdu.Recipient ||
			pdu.Timestamp.Before(r.started.Add(-time.Minute)) || pdu.Timestamp.After(time.Now().Add(time.Minute)) || time.Since(r.started) > 30*time.Minute {
			continue
		}
		for _, ref := range r.refs {
			if ref != int(pdu.MessageRef) {
				continue
			}
			if match != nil {
				return
			} // ambiguous reference wrap/collision
			match = r
		}
	}
	if match != nil {
		match.delivered[int(pdu.MessageRef)] = true
		if len(match.delivered) == len(match.refs) {
			match.view.State = SMSDelivered
		}
	}
}
