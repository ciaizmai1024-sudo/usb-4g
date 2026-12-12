//go:build linux

package gatewayapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker"
	"github.com/emiago/diago"
	"github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

func TestUnifiedGatewayDigestInviteRTPAndSMS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := udp.LocalAddr().(*net.UDPAddr).Port
	_ = udp.Close()
	httpProbe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := httpProbe.Addr().String()
	_ = httpProbe.Close()
	const password = "mock-loopback-test-secret"
	secret := filepath.Join(t.TempDir(), "password")
	if err = os.WriteFile(secret, []byte(password+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	data := fmt.Sprintf(`{"mode":"mock","status_listen":%q,"sip":{"bind_host":"127.0.0.1","port":%d,"realm":"mock-test","user":"alice","password_file":%q,"lan_cidrs":["127.0.0.0/8"]},"call":{"authorized_number":"10001","max_duration_seconds":15}}`, listen, port, secret)
	if err = os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runContext(ctx, options{unified: true, configPath: path}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("unified runtime did not shut down")
		}
	})
	clientHTTP := &http.Client{Timeout: time.Second}
	t.Cleanup(clientHTTP.CloseIdleConnections)
	getStatus := func() (out struct {
		ModemReady bool            `json:"modem_ready"`
		RTPIn      uint64          `json:"rtp_in"`
		RTPOut     uint64          `json:"rtp_out"`
		Broker     atbroker.Health `json:"broker"`
	}) {
		r, err := clientHTTP.Get("http://" + listen + "/status")
		if err == nil {
			defer r.Body.Close()
			_ = json.NewDecoder(r.Body).Decode(&out)
		}
		return
	}
	for !getStatus().ModemReady {
		select {
		case <-ctx.Done():
			t.Fatal("mock modem not ready")
		case <-time.After(5 * time.Millisecond):
		}
	}
	ua, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	client := diago.NewDiago(ua, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}), diago.WithMediaConfig(diago.MediaConfig{Codecs: []media.Codec{media.CodecAudioUlaw}}))
	target := sip.Uri{User: "10001", Host: "127.0.0.1", Port: port}
	if _, _, err = client.Invite(ctx, target, diago.InviteOptions{}); err == nil {
		t.Fatal("anonymous INVITE accepted")
	}
	dialog, med, err := client.Invite(ctx, target, diago.InviteOptions{Username: "alice", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	defer dialog.Close()
	defer med.Close()
	r, err := med.AudioReader()
	if err != nil {
		t.Fatal(err)
	}
	w, err := med.AudioWriter()
	if err != nil {
		t.Fatal(err)
	}
	frame := bytes.Repeat([]byte{0xff}, 160)
	for range 6 {
		if n, e := w.Write(frame); e != nil || n != len(frame) {
			t.Fatalf("RTP send %d: %v", n, e)
		}
	}
	gotRTP := make(chan error, 1)
	go func() { _, err := r.Read(make([]byte, media.RTPBufSize)); gotRTP <- err }()
	select {
	case err := <-gotRTP:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("no PCMU RTP received")
	}
	secondUA, err := sipgo.NewUA()
	if err != nil {
		t.Fatal(err)
	}
	defer secondUA.Close()
	second := diago.NewDiago(secondUA, diago.WithTransport(diago.Transport{Transport: "udp", BindHost: "127.0.0.1"}))
	var rejection *sipgo.ErrDialogResponse
	if _, _, err = second.Invite(ctx, target, diago.InviteOptions{Username: "alice", Password: password}); !errors.As(err, &rejection) || rejection.Res.StatusCode != 486 {
		t.Fatalf("second SIP client did not receive Busy Here: %v", err)
	}
	// During the confirmed SIP call, submit to the same in-process Broker.
	res, err := clientHTTP.Post("http://"+listen+"/mock/sms", "application/json", bytes.NewBufferString(`{"number":"10002","text":"并发测试"}`))
	if err != nil {
		t.Fatal(err)
	}
	var status atbroker.SMSStatus
	err = json.NewDecoder(res.Body).Decode(&status)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted || err != nil || status.ID == 0 {
		t.Fatalf("mock SMS HTTP %d: %v", res.StatusCode, err)
	}
	for status.State != atbroker.SMSSubmitted {
		res, err = clientHTTP.Get(fmt.Sprintf("http://%s/mock/sms?id=%d", listen, status.ID))
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewDecoder(res.Body).Decode(&status)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("mock SMS never submitted: %+v", status)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err = dialog.Hangup(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		st := getStatus()
		if st.ModemReady && !st.Broker.LeasePresent && st.RTPIn > 0 && st.RTPOut > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("gateway did not record bidirectional RTP after BYE")
		case <-time.After(5 * time.Millisecond):
		}
	}
}
