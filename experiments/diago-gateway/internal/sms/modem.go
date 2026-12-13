package sms

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

// SMSAT is the minimal serialized AT surface needed for SMS operations.
type SMSAT interface {
	Exchange(context.Context, string) (atcore.Response, error)
	Execute(context.Context, atcore.Request) (atcore.Response, error)
	Available() bool
}

// ATModem implements PDU-mode send and read-only stored-message listing. It
// never deletes messages and restores the caller's original CMGF mode.
type ATModem struct {
	at SMSAT
}

func NewATModem(at SMSAT) (*ATModem, error) {
	if at == nil {
		return nil, errors.New("SMS AT engine is required")
	}
	return &ATModem{at: at}, nil
}

type SendOptions struct {
	Number             string
	Text               string
	SMSC               string
	Encoding           Encoding
	RequestReport      bool
	ConcatRef          uint16
	CountryPrefix      string
	AllowCMGSWithoutOK bool
}

type SendResult struct {
	Number               string   `json:"number"`
	Encoding             Encoding `json:"encoding"`
	Parts                int      `json:"parts"`
	AcceptedParts        int      `json:"accepted_parts"`
	MessageReferences    []int    `json:"message_references,omitempty"`
	UnconfirmedReference *int     `json:"unconfirmed_reference,omitempty"`
	ModeRestoreWarning   string   `json:"mode_restore_warning,omitempty"`
}

type StoredMessage struct {
	Index  int
	Status int
	Parsed ReceivedPDU
}

type ListResult struct {
	Messages           []StoredMessage
	ModeRestoreWarning string
}

// Send builds SMS-SUBMIT PDUs and submits each segment exactly once. A caller
// must not blindly retry when an error occurs after AcceptedParts becomes
// nonzero because the last network outcome may be uncertain.
func (m *ATModem) Send(ctx context.Context, options SendOptions) (SendResult, error) {
	if ctx == nil {
		return SendResult{}, errors.New("context is required")
	}
	options.Number = strings.TrimSpace(options.Number)
	if options.Number == "" || options.Text == "" {
		return SendResult{}, errors.New("SMS number and text are required")
	}
	if options.CountryPrefix == "" {
		options.CountryPrefix = "86"
	}
	if options.SMSC == "" {
		response, queryErr := m.at.Exchange(ctx, "AT+CSCA?")
		if queryErr != nil {
			return SendResult{}, fmt.Errorf("query SMS service center: %w", queryErr)
		}
		if strings.EqualFold(response.Final, "OK") {
			if smsc, ok := parseSMSC(response.Lines); ok {
				options.SMSC = smsc
			}
		}
	}
	pdus, err := BuildSubmitPDUs(SubmitOptions{
		Number: options.Number, Text: options.Text, SMSC: options.SMSC,
		Encoding: options.Encoding, RequestReport: &options.RequestReport,
		ConcatRef: options.ConcatRef, CountryPrefix: options.CountryPrefix,
	})
	if err != nil {
		return SendResult{}, err
	}
	result := SendResult{Number: options.Number, Encoding: options.Encoding, Parts: len(pdus)}
	if result.Encoding == "" {
		result.Encoding = ChooseEncoding(options.Text)
	}
	operationErr, restoreErr := m.withPDUMode(ctx, func() error {
		for i, pdu := range pdus {
			if err := ctx.Err(); err != nil {
				return err
			}
			raw, decodeErr := hex.DecodeString(pdu)
			if decodeErr != nil {
				return decodeErr
			}
			if len(raw) < 2 || int(raw[0])+1 > len(raw) {
				return errors.New("built SMS-SUBMIT PDU has an invalid SMSC field")
			}
			tpduLength := len(raw) - (int(raw[0]) + 1)
			response, sendErr := m.at.Execute(ctx, atcore.Request{
				Command:            fmt.Sprintf("AT+CMGS=%d", tpduLength),
				ExpectPrompt:       true,
				PromptData:         []byte(pdu),
				SendCtrlZ:          true,
				AllowCMGSWithoutOK: options.AllowCMGSWithoutOK,
			})
			if sendErr != nil {
				if response.PromptSent {
					if ref, ok := parseMessageReference(response.Lines, "+CMGS:"); ok {
						result.UnconfirmedReference = &ref
					}
				}
				return fmt.Errorf("send SMS part %d/%d (do not replay an uncertain submission): %w", i+1, len(pdus), sendErr)
			}
			if !response.PromptSent {
				return fmt.Errorf("send SMS part %d/%d ended before the modem prompt; no PDU was submitted", i+1, len(pdus))
			}
			if !strings.EqualFold(response.Final, "OK") {
				return fmt.Errorf("send SMS part %d/%d failed with %q", i+1, len(pdus), response.Final)
			}
			reference, ok := parseMessageReference(response.Lines, "+CMGS:")
			if !ok || reference < 0 || reference > 255 {
				return errors.Join(atcore.ErrUncertain, errors.New("SMS final lacked a valid message reference"))
			}
			result.AcceptedParts++
			result.MessageReferences = append(result.MessageReferences, reference)
		}
		return nil
	})
	if restoreErr != nil {
		result.ModeRestoreWarning = restoreErr.Error()
	}
	if operationErr != nil {
		return result, errors.Join(operationErr, restoreErr)
	}
	return result, nil
}

// ListStored lists PDU-mode SMS records without deleting them. The modem may
// change only the read state according to its implementation; CMGD is never
// issued by this API.
func (m *ATModem) ListStored(ctx context.Context) (ListResult, error) {
	if ctx == nil {
		return ListResult{}, errors.New("context is required")
	}
	result := ListResult{}
	operationErr, restoreErr := m.withPDUMode(ctx, func() error {
		response, err := m.at.Exchange(ctx, "AT+CMGL=4")
		if err != nil {
			return fmt.Errorf("list stored SMS: %w", err)
		}
		if !strings.EqualFold(response.Final, "OK") {
			return fmt.Errorf("list stored SMS finished with %q", response.Final)
		}
		messages, err := parseStoredPDUList(response.Lines)
		if err != nil {
			return err
		}
		result.Messages = messages
		return nil
	})
	if restoreErr != nil {
		result.ModeRestoreWarning = restoreErr.Error()
	}
	if operationErr != nil {
		return result, errors.Join(operationErr, restoreErr)
	}
	return result, nil
}

// ReadStored fetches one message from the already selected store. It never
// deletes the record. A caller must hold the broker's SMS transaction gate.
func (m *ATModem) ReadStored(ctx context.Context, index int) (ReceivedPDU, error) {
	if index < 0 || index > 65535 {
		return ReceivedPDU{}, errors.New("invalid SMS index")
	}
	var pdu ReceivedPDU
	opErr, restoreErr := m.withPDUMode(ctx, func() error {
		r, err := m.at.Exchange(ctx, fmt.Sprintf("AT+CMGR=%d", index))
		if err != nil {
			return err
		}
		if r.Final != "OK" || len(r.Lines) != 2 || !strings.HasPrefix(r.Lines[0], "+CMGR:") {
			return errors.New("invalid CMGR response")
		}
		pdu, err = ParsePDU(r.Lines[1])
		return err
	})
	return pdu, errors.Join(opErr, restoreErr)
}

func (m *ATModem) withPDUMode(ctx context.Context, operation func() error) (operationErr, restoreErr error) {
	response, err := m.at.Exchange(ctx, "AT+CMGF?")
	if err != nil {
		return fmt.Errorf("query SMS message format: %w", err), nil
	}
	if !strings.EqualFold(response.Final, "OK") {
		return fmt.Errorf("query SMS message format finished with %q", response.Final), nil
	}
	mode, ok := parseCMGF(response.Lines)
	if !ok {
		return errors.New("modem returned no valid +CMGF mode; refusing to change SMS configuration"), nil
	}
	if mode == 0 {
		return operation(), nil
	}
	set, err := m.at.Exchange(ctx, "AT+CMGF=0")
	if err != nil {
		return fmt.Errorf("switch temporarily to PDU mode: %w", err), nil
	}
	if !strings.EqualFold(set.Final, "OK") {
		return fmt.Errorf("switch to PDU mode finished with %q", set.Final), nil
	}
	operationErr = operation()
	if !m.at.Available() {
		return operationErr, errors.New("AT engine is uncertain; original SMS format was not restored")
	}
	restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	restored, restoreErr := m.at.Exchange(restoreCtx, "AT+CMGF=1")
	if restoreErr != nil {
		return operationErr, fmt.Errorf("restore original SMS text mode: %w", restoreErr)
	}
	if !strings.EqualFold(restored.Final, "OK") {
		return operationErr, fmt.Errorf("restore original SMS text mode finished with %q", restored.Final)
	}
	return operationErr, nil
}

func parseSMSC(lines []string) (string, bool) {
	for _, line := range lines {
		if matches := smscLine.FindStringSubmatch(strings.TrimSpace(line)); matches != nil {
			return matches[1], true
		}
	}
	return "", false
}

func parseCMGF(lines []string) (int, bool) {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToUpper(line), "+CMGF:") {
			continue
		}
		mode, err := strconv.Atoi(strings.TrimSpace(line[len("+CMGF:"):]))
		if err == nil && (mode == 0 || mode == 1) {
			return mode, true
		}
	}
	return 0, false
}

var smscLine = regexp.MustCompile(`(?i)^\+CSCA:\s*"(\+?[0-9]+)"`)
var cmglHeader = regexp.MustCompile(`(?i)^\+CMGL:\s*(\d+)\s*,\s*(\d+)\b`)
var pduLine = regexp.MustCompile(`(?i)^[0-9a-f]{10,}$`)

func parseStoredPDUList(lines []string) ([]StoredMessage, error) {
	messages := make([]StoredMessage, 0)
	index, status := -1, -1
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if matches := cmglHeader.FindStringSubmatch(line); matches != nil {
			if index >= 0 {
				return nil, errors.New("CMGL returned a record without its PDU")
			}
			var err error
			index, err = strconv.Atoi(matches[1])
			if err != nil {
				return nil, errors.New("invalid CMGL message index")
			}
			status, err = strconv.Atoi(matches[2])
			if err != nil || status < 0 || status > 4 {
				return nil, errors.New("invalid CMGL message status")
			}
			continue
		}
		if !pduLine.MatchString(line) || index < 0 {
			continue
		}
		parsed, err := ParsePDU(line)
		if err != nil {
			return nil, fmt.Errorf("decode CMGL index %d: %w", index, err)
		}
		messages = append(messages, StoredMessage{Index: index, Status: status, Parsed: parsed})
		index, status = -1, -1
	}
	if index >= 0 {
		return nil, errors.New("CMGL ended before a record PDU")
	}
	return messages, nil
}

func parseMessageReference(lines []string, prefix string) (int, bool) {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToUpper(line), strings.ToUpper(prefix)) {
			value, err := strconv.Atoi(strings.TrimSpace(line[len(prefix):]))
			if err == nil && value >= 0 && value <= 255 {
				return value, true
			}
		}
	}
	return 0, false
}
