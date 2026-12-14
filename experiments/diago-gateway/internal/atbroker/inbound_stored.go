package atbroker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

// routeInboundStored handles a SIM-stored delivery or status report.
func (s *session) routeInboundStored(notice string) {
	match := storedNotice.FindStringSubmatch(notice)
	if match == nil || s.store == nil {
		s.requireResync()
		return
	}
	index, err := strconv.Atoi(match[1])
	if err != nil {
		s.requireResync()
		return
	}
	s.eventJob(func(ctx context.Context) error {
		err := s.withSMS(ctx, func(modem *sms.ATModem) error {
			mode, err := s.engine.Exchange(ctx, "AT+CMGF?")
			if err != nil {
				return err
			}
			if mode.Final != "OK" || len(mode.Lines) != 1 || strings.TrimSpace(mode.Lines[0]) != "+CMGF: 0" {
				return errors.New("inbound requires existing PDU mode")
			}
			storage, err := s.engine.Exchange(ctx, "AT+CPMS?")
			if err != nil {
				return err
			}
			if storage.Final != "OK" || len(storage.Lines) != 1 || !historySM.MatchString(strings.TrimSpace(storage.Lines[0])) {
				return errors.New("inbound requires SM read storage")
			}
			var record sms.HistoryRecord
			err = modem.StreamStoredRaw(ctx, index, func(r sms.HistoryRecord) error {
				persist, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				if err := s.store.RecordInboundRaw(persist, s.inboundProfile, "SM", r); err != nil {
					return err
				}
				record = r
				return nil
			})
			if err != nil {
				return err
			}
			pdu, err := sms.ParsePDU(record.Raw)
			if err != nil {
				return errors.New("stored inbound PDU cannot be decoded")
			}
			persist, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			switch pdu.Type {
			case sms.PDUTypeDeliver:
				if _, err = s.store.SaveLiveHistoryDelivery(persist, s.inboundProfile, record.Raw, fmt.Sprintf("SM:%d", index)); err != nil {
					return err
				}
			case sms.PDUTypeStatusReport:
				if err = s.store.ApplyReport(persist, s.generation, pdu); err != nil {
					return errors.New("stored SMS report could not be persisted")
				}
			default:
				return errors.New("stored inbound PDU type is not supported")
			}
			if err = s.store.MarkHistoryDecoded(persist, s.inboundProfile, "SM", index, record.Raw); err != nil {
				return err
			}
			if s.inboundAutoFree {
				if err = s.deleteVerifiedStoredSlot(ctx, s.inboundProfile, index, record.Raw); err != nil {
					slog.Warn("archived SIM slot release failed; requesting SMS reconciliation")
					return err
				}
			}
			s.eventMu.Lock()
			s.reads++
			s.eventMu.Unlock()
			return nil
		})
		if err != nil {
			s.requireResync()
		}
		return err
	})
}

// deleteVerifiedStoredSlot deletes one single SM index only after verifying
// that the exact raw PDU observed at that index is persisted in SQLite.
func (s *session) deleteVerifiedStoredSlot(ctx context.Context, profile string, index int, raw string) error {
	if s.store == nil || profile == "" || index < 0 || index > 65535 || raw == "" {
		return errors.New("refusing unverified SIM slot deletion")
	}
	verifyCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	ok, err := s.store.HasHistoryRecord(verifyCtx, profile, "SM", index, raw)
	cancel()
	if err != nil || !ok {
		return errors.New("SIM slot raw record not verified in database")
	}
	delCtx, delCancel := context.WithTimeout(ctx, 5*time.Second)
	defer delCancel()
	resp, err := s.engine.Exchange(delCtx, fmt.Sprintf("AT+CMGD=%d", index))
	if err != nil {
		return err
	}
	if resp.Final != "OK" {
		return errors.New("SIM slot delete did not return OK")
	}
	return nil
}
