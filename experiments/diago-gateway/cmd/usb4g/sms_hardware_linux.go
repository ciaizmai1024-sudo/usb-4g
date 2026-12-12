//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
	"example.com/usb4g/diago-gateway/internal/serialport"
	"example.com/usb4g/diago-gateway/internal/sms"
)

func runSMSHardware(args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: usb4g sms <send|list> -device PATH [options]")
	}
	action := args[0]
	if action != "send" && action != "list" {
		return fmt.Errorf("unknown SMS action %q (expected send or list)", action)
	}
	flags := flag.NewFlagSet("sms "+action, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	device := ""
	flags.StringVar(&device, "device", "", "modem AT control device")
	flags.StringVar(&device, "port", "", "legacy alias for -device")
	baud := flags.Int("baud", 115200, "AT serial baud rate")
	timeout := flags.Duration("timeout", 45*time.Second, "bounded SMS operation timeout")
	number := flags.String("number", "", "recipient number for send")
	text := flags.String("text", "", "SMS text to send")
	report := flags.Bool("request-report", false, "request an SMS delivery status report")
	countryPrefix := flags.String("country-prefix", "86", "country prefix for national numbers")
	sender := flags.String("sender", "", "only display stored messages/status reports for this sender/recipient")
	all := flags.Bool("all", false, "display all stored SMS records; may reveal existing message contents")
	limit := flags.Int("limit", 20, "maximum matching records to display (1..100)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(device) == "" || *timeout <= 0 {
		return errors.New("usage: usb4g sms <send|list> -device PATH [options]")
	}
	filter := ""
	if action == "send" {
		if strings.TrimSpace(*number) == "" || *text == "" {
			return errors.New("sms send requires -number and -text")
		}
	} else {
		if (*sender == "" && !*all) || *limit < 1 || *limit > 100 {
			return errors.New("sms list requires -sender NUMBER or explicit -all; -limit must be 1..100")
		}
		if strings.TrimSpace(*sender) != "" {
			digits, _, normalizeErr := sms.NormalizeNumber(*sender, *countryPrefix)
			if normalizeErr != nil {
				return fmt.Errorf("invalid sender filter: %w", normalizeErr)
			}
			filter = "+" + digits
		}
	}

	port, err := serialport.Open(device, serialport.Options{BaudRate: *baud})
	if err != nil {
		return fmt.Errorf("open modem AT device: %w", err)
	}
	engine, err := atcore.New(port, atcore.Config{
		MaxLineBytes: 4096, MaxResponseLines: 4096, MaxResponseBytes: 256 * 1024, MaxURCs: 256,
	})
	if err != nil {
		_ = port.Close()
		return fmt.Errorf("start AT engine: %w", err)
	}
	defer engine.Close()
	modem, err := sms.NewATModem(engine)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	switch action {
	case "send":
		result, sendErr := modem.Send(ctx, sms.SendOptions{
			Number: *number, Text: *text, RequestReport: *report, CountryPrefix: *countryPrefix,
		})
		if err := encoder.Encode(struct {
			Action string         `json:"action"`
			Result sms.SendResult `json:"result"`
		}{Action: action, Result: result}); err != nil {
			return err
		}
		return sendErr
	case "list":
		result, listErr := modem.ListStored(ctx)
		if listErr != nil {
			return listErr
		}
		type record struct {
			Index         int         `json:"index"`
			StorageStatus int         `json:"storage_status"`
			Type          sms.PDUType `json:"type"`
			Sender        string      `json:"sender,omitempty"`
			Recipient     string      `json:"recipient,omitempty"`
			Text          string      `json:"text,omitempty"`
			Timestamp     string      `json:"timestamp,omitempty"`
			TPStatus      *byte       `json:"tp_status,omitempty"`
			StatusText    string      `json:"status_text,omitempty"`
		}
		records := make([]record, 0)
		for _, message := range result.Messages {
			parsed := message.Parsed
			identity := parsed.Sender
			if parsed.Type == sms.PDUTypeStatusReport {
				identity = parsed.Recipient
			}
			if filter != "" && !smsAddressMatches(identity, filter, *countryPrefix) {
				continue
			}
			entry := record{Index: message.Index, StorageStatus: message.Status,
				Type: parsed.Type, Sender: parsed.Sender, Recipient: parsed.Recipient,
				Text: parsed.Text, StatusText: parsed.StatusText}
			if !parsed.Timestamp.IsZero() {
				entry.Timestamp = parsed.Timestamp.Format(time.RFC3339)
			}
			if parsed.HasStatus {
				status := parsed.Status
				entry.TPStatus = &status
			}
			records = append(records, entry)
			if len(records) >= *limit {
				break
			}
		}
		return encoder.Encode(struct {
			Action             string   `json:"action"`
			Count              int      `json:"count"`
			Messages           []record `json:"messages"`
			ModeRestoreWarning string   `json:"mode_restore_warning,omitempty"`
		}{Action: action, Count: len(records), Messages: records, ModeRestoreWarning: result.ModeRestoreWarning})
	}
	return nil
}

func smsAddressMatches(address, canonical, countryPrefix string) bool {
	digits, _, err := sms.NormalizeNumber(address, countryPrefix)
	if err == nil {
		return "+"+digits == canonical
	}
	return strings.TrimSpace(address) == canonical
}
