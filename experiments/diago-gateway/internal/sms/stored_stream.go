package sms

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

var cmgrHeader = regexp.MustCompile(`^\+CMGR:\s*([0-4])(?:,|$)`)

// StreamStoredRaw reads exactly one record in the already selected PDU-mode
// store. The callback receives complete raw data before final OK, so it can
// durably preserve it even if the final is lost. Success still requires OK.
// The caller must serialize transactions and verify the active storage/mode.
// This function does not select a store, decode a PDU, or delete a message.
func (m *ATModem) StreamStoredRaw(ctx context.Context, index int, persist func(HistoryRecord) error) error {
	if ctx == nil || index < 0 || index > 65535 || persist == nil {
		return errors.New("invalid stored-message request")
	}
	state, status := 0, 0
	response, err := m.at.Execute(ctx, atcore.Request{Command: fmt.Sprintf("AT+CMGR=%d", index), OnResponseLine: func(line string) error {
		switch state {
		case 0:
			match := cmgrHeader.FindStringSubmatch(strings.TrimSpace(line))
			if match == nil {
				return errors.New("invalid stored-message header")
			}
			status, _ = strconv.Atoi(match[1])
			state = 1
			return nil
		case 1:
			if len(line) == 0 || len(line) > 1024 {
				return errors.New("invalid stored-message payload length")
			}
			if err := persist(HistoryRecord{Index: index, Status: status, Raw: line}); err != nil {
				return err
			}
			state = 2
			return nil
		default:
			return errors.New("unexpected stored-message response")
		}
	}})
	if err != nil {
		return err
	}
	if response.Final != "OK" || state != 2 {
		return errors.New("stored-message transaction incomplete")
	}
	return nil
}
