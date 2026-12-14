package atbroker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/sms"
)

var historySM = regexp.MustCompile(`^\+CPMS:\s*"SM",\s*\d+,\s*\d+,`)
var errHistoryStore = errors.New("history persistence failed")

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
	FailureReason   string `json:"failure_reason,omitempty"`
	ReportStatus    string `json:"report_status"`
	BackupStatus    string `json:"backup_status"`
	BackupPath      string `json:"backup_path,omitempty"`
	BackupSHA256    string `json:"backup_sha256,omitempty"`
}

type historyGroup struct {
	total              int
	seq                map[int]bool
	ambiguous, chinese bool
}

// ImportHistory holds one broker transaction for CMGL. Each complete response
// record is durably committed before decoding and before the next is handled.
// Disconnect or timeout never causes an automatic replay.
func (h *Hub) ImportHistory(ctx context.Context, profile string, allowRead bool) (HistoryImportResult, error) {
	return h.importHistory(ctx, profile, allowRead, "")
}

// expectedGeneration pins experimental reconciliation to its original owner.
func (h *Hub) importHistory(ctx context.Context, profile string, allowRead bool, expectedGeneration string) (result HistoryImportResult, retErr error) {
	if !allowRead {
		return result, errors.New("history reading requires explicit authorization")
	}
	if !h.historyMu.TryLock() {
		return result, ErrBusy
	}
	defer h.historyMu.Unlock()
	s := h.session(expectedGeneration)
	if s == nil || s.store == nil {
		return result, ErrOffline
	}
	job, err := s.store.BeginHistory(ctx, profile, "SM", s.generation)
	if err != nil {
		return result, err
	}
	result.Job = job
	result.BackupStatus = "backup_pending"
	complete := false
	defer func() {
		if !complete {
			result.FailureReason = "scan_incomplete"
			if errors.Is(retErr, errHistoryStore) {
				result.FailureReason = "persistence_failed"
			}
			persist, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if e := s.store.InterruptHistory(persist, job, s.generation); e != nil {
				result.FailureReason = "persistence_failed"
				retErr = errors.Join(retErr, errors.New("could not mark history job incomplete"))
			}
		}
	}()
	groups := map[string]*historyGroup{}
	seenSlots := map[int]bool{}
	var archivedSlots []sms.HistoryRecord
	pendingIndex, pendingStatus := -1, -1
	stream := func(line string) error {
		if i, status, ok := sms.ParseHistoryHeader(line); ok {
			if pendingIndex >= 0 {
				return errors.New("history record missing PDU")
			}
			if seenSlots[i] {
				return errors.New("duplicate history slot in scan")
			}
			seenSlots[i] = true
			pendingIndex, pendingStatus = i, status
			return nil
		}
		if pendingIndex < 0 || strings.HasPrefix(strings.ToUpper(line), "+CMGL:") {
			return errors.New("invalid history response framing")
		}
		record := sms.HistoryRecord{Index: pendingIndex, Status: pendingStatus, Raw: line}
		pendingIndex = -1
		// A transport failure can cancel the broker context while response lines
		// are queued. Preserve already-complete records using an independent bound.
		persist, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		exists, err := s.store.HasHistoryRecord(persist, profile, "SM", record.Index, record.Raw)
		if err != nil {
			return errors.Join(errHistoryStore, err)
		}
		if expectedGeneration != "" && s.inboundSync {
			err = s.store.RecordHistoryRawFenced(persist, job, s.generation, s.inboundEpoch, record)
		} else {
			err = s.store.RecordHistoryRaw(persist, job, s.generation, record)
		}
		if err != nil {
			return errors.Join(errHistoryStore, err)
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
		p, err := sms.ParsePDU(record.Raw)
		if err != nil {
			result.DecodeFailed++
			return nil
		}
		result.Decoded++
		switch p.Encoding {
		case sms.EncodingGSM7:
			result.GSM7++
		case sms.EncodingUCS2:
			result.UCS2++
		case sms.Encoding8Bit:
			result.Binary++
		}
		if p.Type != sms.PDUTypeDeliver {
			if expectedGeneration != "" && s.inboundSync {
				if err = s.store.InboundEpochMatches(persist, profile, s.inboundEpoch); err != nil {
					return errors.Join(errHistoryStore, err)
				}
			}
			if p.Type == sms.PDUTypeStatusReport {
				if err = s.store.ApplyReport(persist, s.generation, p); err != nil {
					return errors.Join(errHistoryStore, err)
				}
			}
			if err = s.store.MarkHistoryDecoded(persist, profile, "SM", record.Index, record.Raw); err != nil {
				return errors.Join(errHistoryStore, err)
			}
			archivedSlots = append(archivedSlots, record)
			return nil
		}
		result.Deliveries++
		chinese := strings.ContainsFunc(p.Text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
		if c := p.Concatenation; c != nil && c.Total > 1 {
			key := fmt.Sprintf("%q/%q/%t/%d/%d/%s/%d", p.Sender, p.SMSC, c.WideReference, c.Reference, c.Total, p.Encoding, p.Timestamp.UnixMilli())
			g := groups[key]
			if g == nil {
				g = &historyGroup{total: int(c.Total), seq: map[int]bool{}}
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
		if expectedGeneration != "" && s.inboundSync {
			if err = s.store.InboundEpochMatches(persist, profile, s.inboundEpoch); err != nil {
				return errors.Join(errHistoryStore, err)
			}
		}
		saved, err := s.store.SaveHistoryDelivery(persist, profile, record.Raw, fmt.Sprintf("SM:%d", record.Index))
		if err != nil {
			return errors.Join(errHistoryStore, err)
		}
		if saved {
			result.SavedMessages++
		}
		if err = s.store.MarkHistoryDecoded(persist, profile, "SM", record.Index, record.Raw); err != nil {
			return errors.Join(errHistoryStore, err)
		}
		archivedSlots = append(archivedSlots, record)
		return nil
	}
	scanBudget := 30 * time.Second
	if s.inboundAutoFree {
		scanBudget = 55 * time.Second
	}
	query, cancel := context.WithTimeout(ctx, scanBudget)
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
		if expectedGeneration != "" && s.inboundAutoFree && s.controller.busyForSMS() {
			return ErrBusy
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
		response, err := s.engine.Execute(ctx, atcore.Request{Command: "AT+CMGL=4", OnResponseLine: stream})
		if err != nil {
			return err
		}
		if response.Final != "OK" || pendingIndex >= 0 {
			return errors.New("history scan incomplete")
		}
		if s.inboundAutoFree {
			for _, rec := range archivedSlots {
				if err := s.deleteVerifiedStoredSlot(ctx, profile, rec.Index, rec.Raw); err != nil {
					return err
				}
			}
		}
		// Reconciliation must enqueue all URCs observed before this final
		// before a later scheduler barrier can consider the scan complete.
		if expectedGeneration != "" {
			if err := s.controller.waitURCs(ctx, response.URCSequence); err != nil {
				return err
			}
		}
		return nil
	})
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
	if err != nil {
		return result, err
	}
	if h.ReadyGeneration() != s.generation {
		return result, ErrOffline
	}
	if err = s.store.FinishHistory(ctx, job, s.generation); err != nil {
		return result, errors.Join(errHistoryStore, err)
	}
	complete = true
	return result, nil
}
