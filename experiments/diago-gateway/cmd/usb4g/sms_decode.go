package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/sms"
)

type decodedSMSJSON struct {
	Type                   sms.PDUType      `json:"type"`
	FirstOctet             string           `json:"first_octet"`
	SMSC                   string           `json:"smsc,omitempty"`
	Sender                 string           `json:"sender,omitempty"`
	Recipient              string           `json:"recipient,omitempty"`
	MessageRef             *byte            `json:"message_reference,omitempty"`
	PID                    *byte            `json:"pid,omitempty"`
	DCS                    *byte            `json:"dcs,omitempty"`
	Encoding               sms.Encoding     `json:"encoding,omitempty"`
	Timestamp              string           `json:"timestamp,omitempty"`
	DischargeTime          string           `json:"discharge_time,omitempty"`
	Status                 *byte            `json:"status,omitempty"`
	StatusText             string           `json:"status_text,omitempty"`
	UDL                    *int             `json:"udl,omitempty"`
	UDHI                   bool             `json:"udhi,omitempty"`
	StatusReportIndication bool             `json:"status_report_indication,omitempty"`
	Text                   string           `json:"text,omitempty"`
	UserDataHex            string           `json:"user_data_hex,omitempty"`
	UDHHex                 string           `json:"udh_hex,omitempty"`
	UDH                    []udhElementJSON `json:"udh,omitempty"`
	Concatenation          *concatJSON      `json:"concatenation,omitempty"`
	Quirks                 []string         `json:"quirks,omitempty"`
}

type udhElementJSON struct {
	Identifier string `json:"identifier"`
	DataHex    string `json:"data_hex"`
}

type concatJSON struct {
	Reference     uint16 `json:"reference"`
	Total         uint16 `json:"total"`
	Sequence      uint16 `json:"sequence"`
	WideReference bool   `json:"wide_reference"`
}

func decodeSMSPDU(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("sms-decode", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	pduHex := flags.String("pdu", "", "incoming SMS PDU in hexadecimal")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*pduHex) == "" {
		return errors.New("usage: usb4g sms-decode -pdu HEX")
	}
	parsed, err := sms.ParsePDU(*pduHex)
	if err != nil {
		return err
	}
	result := decodedSMSJSON{
		Type: parsed.Type, FirstOctet: fmt.Sprintf("0x%02X", parsed.FirstOctet),
		SMSC: parsed.SMSC, Sender: parsed.Sender, Recipient: parsed.Recipient,
		Encoding: parsed.Encoding, StatusText: parsed.StatusText, Text: parsed.Text,
		Quirks: append([]string(nil), parsed.Quirks...),
	}
	if parsed.HasMessageRef {
		result.MessageRef = bytePointer(parsed.MessageRef)
	}
	if parsed.HasPID {
		result.PID = bytePointer(parsed.PID)
	}
	if parsed.HasDCS {
		result.DCS = bytePointer(parsed.DCS)
	}
	if parsed.HasStatus {
		result.Status = bytePointer(parsed.Status)
	}
	if parsed.HasUDL {
		result.UDL = intPointer(parsed.UDL)
	}
	if !parsed.Timestamp.IsZero() {
		result.Timestamp = parsed.Timestamp.Format(time.RFC3339)
	}
	if parsed.HasDischarge {
		result.DischargeTime = parsed.DischargeTime.Format(time.RFC3339)
	}
	if len(parsed.UserData) != 0 {
		result.UserDataHex = strings.ToUpper(hex.EncodeToString(parsed.UserData))
	}
	if len(parsed.UDHRaw) != 0 {
		result.UDHHex = strings.ToUpper(hex.EncodeToString(parsed.UDHRaw))
		result.UDH = make([]udhElementJSON, 0, len(parsed.UDH))
		for _, element := range parsed.UDH {
			result.UDH = append(result.UDH, udhElementJSON{
				Identifier: fmt.Sprintf("0x%02X", element.Identifier),
				DataHex:    strings.ToUpper(hex.EncodeToString(element.Data)),
			})
		}
	}
	if parsed.Concatenation != nil {
		result.Concatenation = &concatJSON{
			Reference: parsed.Concatenation.Reference, Total: parsed.Concatenation.Total,
			Sequence: parsed.Concatenation.Sequence, WideReference: parsed.Concatenation.WideReference,
		}
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}

func bytePointer(value byte) *byte { return &value }
func intPointer(value int) *int    { return &value }
