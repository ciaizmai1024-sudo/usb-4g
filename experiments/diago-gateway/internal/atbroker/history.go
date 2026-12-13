package atbroker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"example.com/usb4g/diago-gateway/internal/sms"
)

var historySM = regexp.MustCompile(`^\+CPMS:\s*"SM",\s*\d+,\s*\d+,`)

type HistoryImportResult struct {
	Records         int    `json:"records"`
	Decoded         int    `json:"decoded"`
	DecodeFailed    int    `json:"decode_failed"`
	Deliveries      int    `json:"deliveries"`
	SavedMessages   int    `json:"saved_messages"`
	Job             int64  `json:"job"`
	NewRecords      int    `json:"new_records"`
	Duplicates      int    `json:"duplicates"`
	GSM7            int    `json:"gsm7_records"`
	UCS2            int    `json:"ucs2_records"`
	Binary          int    `json:"binary_records"`
	ChineseMessages int    `json:"chinese_messages"`
	LongTotal       int    `json:"long_total"`
	LongComplete    int    `json:"long_complete"`
	LongIncomplete  int    `json:"long_incomplete"`
	Unread          int    `json:"original_unread"`
	Read            int    `json:"original_read"`
	ImportStatus    string `json:"import_status"`
	ReportStatus    string `json:"report_status"`
	BackupStatus    string `json:"backup_status"`
	BackupPath      string `json:"backup_path,omitempty"`
	BackupSHA256    string `json:"backup_sha256,omitempty"`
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
	if !h.historyMu.TryLock() {
		return result, ErrBusy
	}
	defer h.historyMu.Unlock()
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
	type group struct {
		total     int
		seq       map[int]bool
		ambiguous bool
		chinese   bool
	}
	groups := map[string]*group{}
	result.BackupStatus = "backup_pending"
	for _, record := range records {
		if h.ReadyGeneration() != s.generation {
			return result, ErrOffline
		}
		exists, e := s.store.HasHistoryRecord(ctx, profile, "SM", record.Index, record.Raw)
		if e != nil {
			return result, e
		}
		if err = s.store.RecordHistory(ctx, job, s.generation, record); err != nil {
			return result, err
		}
		result.Records++
		if exists {
			result.Duplicates++
		} else {
			result.NewRecords++
		}
		if record.Status == 0 {
			result.Unread++
		} else if record.Status == 1 {
			result.Read++
		}
		if record.DecodeError || record.Parsed == nil {
			result.DecodeFailed++
			continue
		}
		result.Decoded++
		switch record.Parsed.Encoding {
		case sms.EncodingGSM7:
			result.GSM7++
		case sms.EncodingUCS2:
			result.UCS2++
		case sms.Encoding8Bit:
			result.Binary++
		}
		if record.Parsed.Type != sms.PDUTypeDeliver {
			continue
		}
		result.Deliveries++
		p := record.Parsed
		chinese := strings.ContainsFunc(p.Text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
		if c := p.Concatenation; c != nil && c.Total > 1 {
			key := fmt.Sprintf("%q/%q/%t/%d/%d/%s/%d", p.Sender, p.SMSC, c.WideReference, c.Reference, c.Total, p.Encoding, p.Timestamp.UnixMilli())
			g := groups[key]
			if g == nil {
				g = &group{total: int(c.Total), seq: map[int]bool{}}
				groups[key] = g
			}
			seq := int(c.Sequence)
			if seq < 1 || seq > g.total || g.seq[seq] {
				g.ambiguous = true
			}
			g.seq[seq] = true
			g.chinese = g.chinese || chinese
		} else if chinese {
			result.ChineseMessages++
		}
		saved, saveErr := s.store.SaveHistoryDelivery(ctx, profile, record.Raw, fmt.Sprintf("SM:%d", record.Index))
		if saveErr != nil {
			return result, saveErr
		}
		if saved {
			result.SavedMessages++
		}
	}
	for _, g := range groups {
		result.LongTotal++
		if !g.ambiguous && len(g.seq) == g.total {
			result.LongComplete++
			if g.chinese {
				result.ChineseMessages++
			}
		} else {
			result.LongIncomplete++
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
