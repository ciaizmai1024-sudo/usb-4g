package atbroker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

var historySM = regexp.MustCompile(`^\+CPMS:\s*"SM",\s*\d+,\s*\d+,`)

type HistoryImportResult struct {
	Records       int   `json:"records"`
	Decoded       int   `json:"decoded"`
	DecodeFailed  int   `json:"decode_failed"`
	Deliveries    int   `json:"deliveries"`
	SavedMessages int   `json:"saved_messages"`
	Job           int64 `json:"job"`
}

// ImportHistory reads SM only, with explicit authorization for the potential
// unread-to-read side effect of CMGL. It never selects a storage or SMS mode
// and never deletes. This internal method is not exposed to HTTP or the CLI.
// Callers must separately authorize a real-device invocation.
func (h *Hub) ImportHistory(ctx context.Context, profile string, allowRead bool) (HistoryImportResult, error) {
	var result HistoryImportResult
	if !allowRead {
		return result, errors.New("history reading requires explicit authorization")
	}
	s := h.session("")
	if s == nil || s.store == nil {
		return result, ErrOffline
	}
	job, err := s.store.BeginHistory(ctx, profile, "SM", s.generation)
	if err != nil {
		return result, err
	}
	result.Job = job
	var records []sms.HistoryRecord
	query, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = s.queue.do(query, false, func(ctx context.Context) error {
		select {
		case s.controller.gate <- struct{}{}:
			defer func() { <-s.controller.gate }()
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := s.controller.available(); err != nil {
			return err
		}
		mode, err := s.engine.Exchange(ctx, "AT+CMGF?")
		if err != nil {
			return err
		}
		if mode.Final != "OK" || len(mode.Lines) != 1 || strings.TrimSpace(mode.Lines[0]) != "+CMGF: 0" {
			return errors.New("history requires existing PDU mode")
		}
		storage, err := s.engine.Exchange(ctx, "AT+CPMS?")
		if err != nil {
			return err
		}
		if storage.Final != "OK" || len(storage.Lines) != 1 || !historySM.MatchString(strings.TrimSpace(storage.Lines[0])) {
			return errors.New("history requires current SM read storage")
		}
		response, err := s.engine.Exchange(ctx, "AT+CMGL=4")
		if err != nil {
			return err
		}
		if response.Final != "OK" {
			return errors.New("history scan failed")
		}
		records, err = sms.ParseHistoryRecords(response.Lines)
		return err
	})
	if err != nil {
		return result, err
	}
	for _, record := range records {
		if h.ReadyGeneration() != s.generation {
			return result, ErrOffline
		}
		if err = s.store.RecordHistory(ctx, job, s.generation, record); err != nil {
			return result, err
		}
		result.Records++
		if record.DecodeError || record.Parsed == nil {
			result.DecodeFailed++
			continue
		}
		result.Decoded++
		if record.Parsed.Type != sms.PDUTypeDeliver {
			continue
		}
		result.Deliveries++
		saved, saveErr := s.store.SaveHistoryDelivery(ctx, profile, record.Raw, fmt.Sprintf("SM:%d", record.Index))
		if saveErr != nil {
			return result, saveErr
		}
		if saved {
			result.SavedMessages++
		}
	}
	if h.ReadyGeneration() != s.generation {
		return result, ErrOffline
	}
	if err = s.store.FinishHistory(ctx, job, s.generation); err != nil {
		return result, err
	}
	return result, nil
}
