// Command usb4g is the unified Go application entry point. The legacy
// cmd/gateway and cmd/modemscan commands remain as compatibility wrappers.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"

	"example.com/usb4g/diago-gateway/internal/gatewayapp"
	"example.com/usb4g/diago-gateway/internal/modemdevice"
	"example.com/usb4g/diago-gateway/internal/sms"
)

// releaseVersion is set by the release builder; source builds keep Go metadata.
var releaseVersion string

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "usb4g:", err)
		os.Exit(1)
	}
}

func buildSMSPDU(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("sms-pdu", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	number := flags.String("number", "", "recipient number")
	text := flags.String("text", "", "SMS body (UTF-8)")
	smsc := flags.String("smsc", "", "optional SMSC number")
	encoding := flags.String("encoding", "", "gsm7, ucs2 or 8bit; default chooses GSM7/UCS2")
	country := flags.String("country-prefix", "86", "default country prefix for national numbers")
	report := flags.Bool("request-report", true, "request a delivery report")
	mr := flags.Uint("mr", 0, "TP message reference (0..255)")
	reference := flags.Uint("ref", 1, "concatenation reference (0..65535)")
	validity := flags.Int("vp-seconds", -1, "relative validity period in seconds; omit for no TP-VP")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *number == "" {
		return errors.New("usage: usb4g sms-pdu -number NUMBER -text TEXT [options]")
	}
	textProvided := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "text" {
			textProvided = true
		}
	})
	if !textProvided || *mr > 255 || *reference > 65535 || *validity < -1 {
		return errors.New("invalid SMS-PDU options")
	}
	var vp *int
	if *validity >= 0 {
		vp = validity
	}
	pdus, err := sms.BuildSubmitPDUs(sms.SubmitOptions{
		Number: *number, Text: *text, SMSC: *smsc, Encoding: sms.Encoding(*encoding),
		MessageRef: byte(*mr), RequestReport: report, ValiditySecs: vp,
		ConcatRef: uint16(*reference), CountryPrefix: *country,
	})
	if err != nil {
		return err
	}
	selected := sms.Encoding(*encoding)
	if selected == "" {
		selected = sms.ChooseEncoding(*text)
	}
	return json.NewEncoder(output).Encode(struct {
		Encoding sms.Encoding `json:"encoding"`
		Segments []string     `json:"segments"`
	}{Encoding: selected, Segments: pdus})
}

func run(args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: usb4g <gateway|data|sms|scan|sms-pdu|sms-decode|version|help> [options]")
	}
	switch args[0] {
	case "gateway":
		return gatewayapp.RunCLI(args[1:])
	case "data":
		return runDataCLI(args[1:], output)
	case "sms":
		return runSMSHardware(args[1:], output)
	case "sms-pdu":
		return buildSMSPDU(args[1:], output)
	case "sms-decode":
		return decodeSMSPDU(args[1:], output)
	case "scan":
		if len(args) != 1 {
			return errors.New("usage: usb4g scan")
		}
		devices, err := modemdevice.Scan("/sys")
		if err != nil {
			return fmt.Errorf("USB sysfs scan failed: %w", err)
		}
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(devices); err != nil {
			return fmt.Errorf("write inventory: %w", err)
		}
		return nil
	case "version":
		if releaseVersion != "" {
			_, err := fmt.Fprintf(output, "usb4g %s\n", releaseVersion)
			return err
		}
		info, ok := debug.ReadBuildInfo()
		if !ok {
			_, err := fmt.Fprintln(output, "usb4g (unknown build)")
			return err
		}
		_, err := fmt.Fprintf(output, "usb4g %s\n", info.Main.Version)
		return err
	case "help", "-h", "--help":
		_, err := fmt.Fprintln(output, "usage: usb4g <gateway|data|sms|scan|sms-pdu|sms-decode|version|help> [options]\n\n  gateway     run the SIP-to-cellular gateway\n  data        connect/status/disconnect a supported modem data session\n  sms         send one SMS or list stored messages (AT port required)\n  scan        read-only USB modem inventory\n  sms-pdu     build an offline SMS-SUBMIT PDU (does not send)\n  sms-decode  decode an SMS-DELIVER or STATUS-REPORT PDU offline\n  version     show Go build version")
		return err
	default:
		return fmt.Errorf("unknown subcommand %q (try 'usb4g help')", args[0])
	}
}
