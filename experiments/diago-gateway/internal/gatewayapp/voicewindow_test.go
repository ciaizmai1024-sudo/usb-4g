package gatewayapp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gateway "example.com/usb4g/diago-gateway"
	voice "example.com/usb4g/diago-gateway/internal/smspubvoice"
)

func TestVoiceWindowAnswerBudgetAndExpiry(t *testing.T) {
	r := &gatewayRuntime{cfg: &Config{}}
	if !r.takeIncomingAnswer() || r.windowOpen() {
		t.Fatal("non-window configurations must stay unaffected")
	}
	r.cfg.VoiceWindow.Enabled = true
	r.cfg.VoiceWindow.IncomingAnswers = 1
	r.cfg.VoiceWindow.NotAfter = time.Now().Add(time.Minute).Unix()
	if !r.windowOpen() || !r.takeIncomingAnswer() || r.takeIncomingAnswer() {
		t.Fatal("exactly one answer must be allowed")
	}
	r.cfg.VoiceWindow.NotAfter = time.Now().Add(-time.Second).Unix()
	r.voice.answers = 0
	if r.windowOpen() || r.takeIncomingAnswer() {
		t.Fatal("expired window answered a call")
	}
}

func TestBrokerClientPermitsVerifyIdleQueries(t *testing.T) {
	client := gateway.NewLocalBrokerClient(time.Second, func(_ context.Context, raw []byte) (json.RawMessage, error) {
		var req struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		addr := strings.TrimPrefix(req.Command, "AT*REGRW=r,")
		val := "0"
		if addr == "7E4064F8" {
			val = "1f40"
		}
		return json.Marshal(map[string]any{"final": "OK", "lines": []string{"*REGRW: " + addr + ", " + val}})
	})
	query := newBrokerATQuery(client, context.Background(), time.Second)
	if err := voice.VerifyIdle(query); err != nil {
		t.Fatalf("VerifyIdle rejected by BrokerClient: %v", err)
	}
}
