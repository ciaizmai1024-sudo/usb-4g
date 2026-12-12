// Command sipdial is a development softphone used from the Pi itself.
//
// It exists for two reasons: a real cellular call can be placed without a
// physical LAN phone, and the audio coming back from the gateway can be
// recorded for offline analysis (the gateway itself never records audio).
// It is not part of the gateway and never touches the modem.
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"

	gateway "example.com/usb4g/diago-gateway"
)

func main() {
	bind := flag.String("bind", "127.0.0.1", "local SIP/RTP host to advertise")
	addr := flag.String("addr", "127.0.0.1:5060", "gateway SIP address")
	user := flag.String("user", "iphone", "digest username")
	passwordFile := flag.String("password-file", "", "digest password file, mode 0600")
	to := flag.String("to", "", "called user (no default: dialing is never implicit)")
	seconds := flag.Int("seconds", 20, "how long to stay off-hook after the call is answered")
	wait := flag.Int("wait-seconds", 120, "how long to wait for the gateway to answer, including its retries")
	record := flag.String("record", "", "write the received encoded audio here")
	tone := flag.Int("tone", 0, "send a sine tone at this frequency in Hz (0 sends PCMU silence)")
	wavPath := flag.String("wav", "", "send an 8 kHz mono signed 16-bit PCM WAV once, then silence (excludes -tone)")
	flag.Parse()

	if *to == "" || *passwordFile == "" {
		log.Fatal("-to and -password-file are required")
	}
	if *wavPath != "" && *tone != 0 {
		log.Fatal("-wav and -tone are mutually exclusive")
	}
	var wav *io.SectionReader
	if *wavPath != "" {
		initial, err := os.Stat(*wavPath)
		if err != nil || !initial.Mode().IsRegular() {
			log.Fatal("WAV input must be a readable regular file")
		}
		f, err := os.Open(*wavPath)
		if err != nil {
			log.Fatalf("open WAV: %v", err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			log.Fatal("WAV input must be a regular file")
		}
		wav, err = openVoiceWAV(f)
		if err != nil {
			log.Fatalf("invalid WAV input: %v", err)
		}
	}

	host, portText, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatalf("addr: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		log.Fatal("addr port must be numeric")
	}
	password, err := readSecret(*passwordFile)
	if err != nil {
		log.Fatalf("password file: %v", err)
	}

	var out *os.File
	if *record != "" {
		out, err = os.OpenFile(*record, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			log.Fatalf("record: %v", err)
		}
		defer out.Close()
	}

	ua, err := sipgo.NewUA()
	if err != nil {
		log.Fatal(err)
	}
	defer ua.Close()

	dg := diago.NewDiago(ua,
		diago.WithTransport(diago.Transport{Transport: "udp", BindHost: *bind}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))

	// The gateway may re-dial an unanswered number several times before it
	// answers this SIP dialog, so the wait is configured separately.
	if *wait < *seconds {
		*wait = *seconds
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*wait+45)*time.Second)
	defer cancel()

	start := time.Now()
	d, med, err := dg.Invite(ctx, sip.Uri{User: *to, Host: host, Port: port},
		diago.InviteOptions{Username: *user, Password: password})
	if err != nil {
		log.Fatalf("invite: %v", err)
	}
	defer d.Close()
	defer med.Close()
	log.Printf("answered after=%s", time.Since(start).Round(10*time.Millisecond))

	reader, err := med.AudioReader()
	if err != nil {
		log.Fatalf("reader: %v", err)
	}
	writer, err := med.AudioWriter()
	if err != nil {
		log.Fatalf("writer: %v", err)
	}

	received := make(chan int64, 1)
	go func() {
		var total int64
		buf := make([]byte, media.RTPBufSize)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				total += int64(n)
				if out != nil {
					_, _ = out.Write(buf[:n])
				}
			}
			if err != nil {
				received <- total
				return
			}
		}
	}()

	// PCMU silence (0xff is a PCMU zero sample). Sent at wall clock pace so the
	// gateway sees a realistic pacing instead of a burst.
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	silence := bytes160(0xff)
	// A tone makes the round trip measurable: the recording written by this
	// client must contain the same frequency when the media path works.
	phase := 0.0
	toneFrame := func() ([]byte, error) {
		pcm := make([]byte, 320)
		for i := 0; i < 160; i++ {
			phase += 2 * math.Pi * float64(*tone) / 8000
			if phase > 2*math.Pi {
				phase -= 2 * math.Pi
			}
			s := int16(9000 * math.Sin(phase))
			binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
		}
		out := make([]byte, 160)
		if e := gateway.EncodePCMU(out, pcm); e != nil {
			return nil, e
		}
		return out, nil
	}
	var wavPCM [wavFrameBytes]byte
	var wavPayload [160]byte
	var wavErr error
	sent := 0
	deadline := time.After(time.Duration(*seconds) * time.Second)
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-deadline:
			break loop
		case <-ticker.C:
			payload := silence
			if wav != nil {
				if wavErr = nextVoiceFrame(wav, &wavPCM); wavErr == nil {
					wavErr = gateway.EncodePCMU(wavPayload[:], wavPCM[:])
				}
				if wavErr != nil {
					break loop
				}
				payload = wavPayload[:]
			} else if *tone > 0 {
				payload, err = toneFrame()
				if err != nil {
					log.Printf("tone: %v", err)
					break loop
				}
			}
			if _, err = writer.Write(payload); err != nil {
				log.Printf("write: %v", err)
				break loop
			}
			sent++
		}
	}

	if err = d.Hangup(ctx); err != nil {
		log.Printf("bye: %v", err)
	}
	var got int64
	select {
	case got = <-received:
	case <-time.After(2 * time.Second):
		log.Print("no reader summary")
	}
	log.Printf("sent_pkts=%d received_bytes=%d record=%q elapsed=%s", sent, got, *record, time.Since(start).Round(time.Millisecond))
	if wavErr != nil {
		log.Fatalf("send WAV: %v", wavErr)
	}
	if got == 0 {
		log.Fatal(errors.New("no audio came back from the gateway"))
	}
}

// readSecret refuses a world readable secret file, matching the gateway rule.
func readSecret(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s must not be accessible by group or others", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	value := string(raw)
	for len(value) > 0 && (value[len(value)-1] == '\n' || value[len(value)-1] == '\r') {
		value = value[:len(value)-1]
	}
	if value == "" {
		return "", errors.New("secret file is empty")
	}
	return value, nil
}

func bytes160(v byte) []byte {
	b := make([]byte, 160)
	for i := range b {
		b[i] = v
	}
	return b
}
