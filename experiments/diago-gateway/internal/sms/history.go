package sms

import (
	"errors"
	"strconv"
	"strings"
)

// HistoryRecord is an untrusted stored record. Raw is intentionally excluded
// from JSON to prevent accidental disclosure through status APIs or logs.
type HistoryRecord struct {
	Index       int          `json:"index"`
	Status      int          `json:"status"`
	Raw         string       `json:"-"`
	Parsed      *ReceivedPDU `json:"-"`
	DecodeError bool         `json:"decode_error"`
}

// ParseHistoryHeader parses a CMGL header without consuming or decoding PDU data.
func ParseHistoryHeader(line string) (index, status int, ok bool) {
	m := cmglHeader.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return 0, 0, false
	}
	i, e1 := strconv.Atoi(m[1])
	s, e2 := strconv.Atoi(m[2])
	if e1 != nil || e2 != nil || i < 0 || i > 65535 || s < 0 || s > 4 {
		return 0, 0, false
	}
	return i, s, true
}

// ParseHistoryRecords parses a completed PDU-mode CMGL response without
// discarding syntactically valid but undecodable records. It performs no AT
// I/O and cannot establish whether the modem's list was complete. The caller
// must reject a non-OK or interrupted transaction before using its result.
func ParseHistoryRecords(lines []string) ([]HistoryRecord, error) {
	const maxRecords = 4096
	records := make([]HistoryRecord, 0)
	index, status := -1, -1
	seen := make(map[int]bool)
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if match := cmglHeader.FindStringSubmatch(line); match != nil {
			if index >= 0 {
				return nil, errors.New("history record missing PDU")
			}
			var err error
			index, err = strconv.Atoi(match[1])
			if err != nil || index < 0 || index > 65535 {
				return nil, errors.New("invalid history index")
			}
			status, err = strconv.Atoi(match[2])
			if err != nil || status < 0 || status > 4 {
				return nil, errors.New("invalid history status")
			}
			if seen[index] {
				return nil, errors.New("duplicate history index")
			}
			seen[index] = true
			if len(records) >= maxRecords {
				return nil, errors.New("history response exceeds limit")
			}
			continue
		}
		if index < 0 {
			continue
		}
		if !pduLine.MatchString(line) || len(line) > 1024 || len(line)%2 != 0 {
			return nil, errors.New("invalid PDU record framing")
		}
		record := HistoryRecord{Index: index, Status: status, Raw: strings.ToUpper(line)}
		if decoded, err := ParsePDU(record.Raw); err == nil {
			record.Parsed = &decoded
		} else {
			record.DecodeError = true
		}
		records = append(records, record)
		index, status = -1, -1
	}
	if index >= 0 {
		return nil, errors.New("history record missing PDU")
	}
	return records, nil
}
