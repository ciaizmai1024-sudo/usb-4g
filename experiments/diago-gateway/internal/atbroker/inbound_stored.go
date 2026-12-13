package atbroker

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

// Experimental only: this is not enabled by production configuration. The
// recovery scan, direct delivery and report handling are not yet integrated.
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
			if pdu.Type != sms.PDUTypeDeliver {
				return errors.New("stored inbound PDU type is not supported")
			}
			persist, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if _, err = s.store.SaveHistoryDelivery(persist, s.inboundProfile, record.Raw, fmt.Sprintf("SM:%d", index)); err != nil {
				return err
			}
			if err = s.store.MarkHistoryDecoded(persist, s.inboundProfile, "SM", index, record.Raw); err != nil {
				return err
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
