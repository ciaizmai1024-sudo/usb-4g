package atbroker

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"example.com/usb4g/diago-gateway/internal/sms"
)

var inboundCPMS = regexp.MustCompile(`^\+CPMS:\s*"(SM|ME)",\s*([0-9]+),\s*([0-9]+),\s*"(SM|ME)",\s*([0-9]+),\s*([0-9]+),\s*"(SM|ME)",\s*([0-9]+),\s*([0-9]+)\s*$`)
var inboundCNMI = regexp.MustCompile(`^\+CNMI:\s*2,\s*1,\s*0,\s*0,\s*0\s*$`)

type inboundPreflight struct{ ReceiveUsed, ReceiveTotal int }

// parseInboundPreflight permits only the currently implemented SM/CMTI path.
// It cannot prove network delivery or guarantee capacity will remain free.
func parseInboundPreflight(mode, storage, notice string) (inboundPreflight, error) {
	var result inboundPreflight
	if strings.TrimSpace(mode) != "+CMGF: 0" || !inboundCNMI.MatchString(strings.TrimSpace(notice)) {
		return result, errors.New("unsupported inbound modem configuration")
	}
	m := inboundCPMS.FindStringSubmatch(strings.TrimSpace(storage))
	if m == nil || m[1] != "SM" || m[7] != "SM" {
		return result, errors.New("unsupported inbound storage configuration")
	}
	counts := make([]int, 0, 6)
	for _, i := range []int{2, 3, 5, 6, 8, 9} {
		n, err := strconv.Atoi(m[i])
		if err != nil || n < 0 || n > 65535 {
			return result, errors.New("invalid inbound storage capacity")
		}
		counts = append(counts, n)
	}
	for i := 0; i < 6; i += 2 {
		if counts[i+1] == 0 || counts[i] > counts[i+1] {
			return result, errors.New("invalid inbound storage capacity")
		}
	}
	result.ReceiveUsed, result.ReceiveTotal = counts[4], counts[5]
	return result, nil
}

// checkInboundPreflight is serialized through the sole broker and issues only
// fixed read-only queries; no modem setting is modified or selected.
func (s *session) checkInboundPreflight(ctx context.Context) (out inboundPreflight, err error) {
	err = s.queue.do(ctx, false, func(ctx context.Context) error {
		return s.withSMS(ctx, func(_ *sms.ATModem) error {
			lines := make([]string, 0, 3)
			for _, cmd := range []string{"AT+CMGF?", "AT+CPMS?", "AT+CNMI?"} {
				r, e := s.engine.Exchange(ctx, cmd)
				if e != nil {
					return e
				}
				if r.Final != "OK" || len(r.Lines) != 1 {
					return errors.New("inbound preflight query failed")
				}
				lines = append(lines, r.Lines[0])
			}
			var e error
			out, e = parseInboundPreflight(lines[0], lines[1], lines[2])
			return e
		})
	})
	return out, err
}
