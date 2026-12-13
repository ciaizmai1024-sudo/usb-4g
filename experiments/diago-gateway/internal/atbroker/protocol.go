// Package atbroker is the Go PTY-only broker migration scaffold. It defines a
// strict IPC request contract; it is not the production modem broker and must
// not replace atbroker.py until all ownership, lease, cleanup, and parity tests
// pass.
package atbroker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strings"
)

const MaxRequestBytes = 64 * 1024

var (
	eventIDPattern    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	dialNumberPattern = regexp.MustCompile(`^\+?[0-9]{3,15}$`)
	leasePattern      = regexp.MustCompile(`^[0-9a-f]{24}$`)
	readOnlyATPattern = regexp.MustCompile(`^AT\+(?:CGMR|CSQ|COPS\?|CREG\?|CEREG\?|CGATT\?|CGDCONT\?)$`)
)

// Request is the normalized subset of the Python broker's line-delimited IPC
// schema used by BrokerClient. Presence requirements are checked by Decode.
type Request struct {
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Number  string          `json:"number,omitempty"`
	Command string          `json:"command,omitempty"`
	Lease   string          `json:"lease,omitempty"`
	EventID string          `json:"event_id,omitempty"`
}

// Decode validates one complete JSON request line. It rejects unknown fields,
// non-integer numeric IDs, method-inappropriate fields, and oversized frames.
func Decode(line []byte) (Request, error) {
	if len(line) == 0 || len(line) > MaxRequestBytes {
		return Request{}, errors.New("invalid broker request size")
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return Request{}, errors.New("invalid broker request JSON")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return Request{}, errors.New("broker request must contain one JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil || fields == nil {
		return Request{}, errors.New("broker request must be a JSON object")
	}
	if err := validateID(request.ID); err != nil {
		return Request{}, err
	}
	if request.Method == "" {
		return Request{}, errors.New("broker method is required")
	}
	for _, key := range []string{"number", "command", "lease", "event_id"} {
		if raw, ok := fields[key]; ok && (len(raw) == 0 || raw[0] != '"') {
			return Request{}, fmt.Errorf("broker field %s must be a string", key)
		}
	}
	switch request.Method {
	case "modem.status", "call.incoming":
		if !only(fields, "id", "method") {
			return Request{}, errors.New("unexpected fields for read-only broker method")
		}
	case "at.query":
		if !only(fields, "id", "method", "command") || !queryAllowed(request.Command) {
			return Request{}, errors.New("invalid AT query request")
		}
	case "call.dial":
		if !only(fields, "id", "method", "number") || !dialNumberPattern.MatchString(request.Number) {
			return Request{}, errors.New("invalid dial request")
		}
	case "call.status":
		if !onlyOptional(fields, []string{"id", "method"}, "lease") || (request.Lease != "" && !leasePattern.MatchString(request.Lease)) {
			return Request{}, errors.New("invalid call status request")
		}
	case "call.hangup":
		if !only(fields, "id", "method", "lease") || !leasePattern.MatchString(request.Lease) {
			return Request{}, errors.New("invalid hangup request")
		}
	case "call.answer", "call.reject":
		if !only(fields, "id", "method", "event_id") || !eventIDPattern.MatchString(request.EventID) {
			return Request{}, errors.New("invalid incoming-call action request")
		}
	default:
		return Request{}, errors.New("unsupported broker method")
	}
	return request, nil
}

func queryAllowed(command string) bool {
	if len(command) > 64 {
		return false
	}
	if readOnlyATPattern.MatchString(strings.ToUpper(command)) {
		return true
	}
	const prefix = "AT*REGRW=r,"
	if !strings.HasPrefix(command, prefix) || len(command) != len(prefix)+8 {
		return false
	}
	address := strings.ToUpper(command[len(prefix):])
	for _, allowed := range []string{"802B06A8", "802EE5B4", "802EE5B8", "802EE5BC", "802B06AC", "802B06B0", "8030F2B8", "8030EA0C", "8030F2D4", "802B0EFC", "802B0F04", "802B111C", "802B1124", "7E40645C", "7E4064A8", "7E4064AC", "7E4064F8"} {
		if address == allowed {
			return true
		}
	}
	return false
}

func validateID(raw json.RawMessage) error {
	if len(raw) == 0 {
		return errors.New("broker request ID is required")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if len(text) == 0 || len(text) > 64 {
			return errors.New("invalid broker request ID")
		}
		return nil
	}
	var number json.Number
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&number); err != nil || len(number.String()) > 64 {
		return errors.New("broker request ID must be a string or integer")
	}
	if _, ok := new(big.Int).SetString(number.String(), 10); !ok {
		return errors.New("broker request ID must be an integer")
	}
	return nil
}

func only(fields map[string]json.RawMessage, keys ...string) bool {
	if len(fields) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := fields[key]; !ok {
			return false
		}
	}
	return true
}

func onlyOptional(fields map[string]json.RawMessage, required []string, optional ...string) bool {
	allowed := make(map[string]struct{}, len(required)+len(optional))
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return false
		}
		allowed[key] = struct{}{}
	}
	for _, key := range optional {
		allowed[key] = struct{}{}
	}
	for key := range fields {
		if _, ok := allowed[key]; !ok {
			return false
		}
	}
	return true
}
