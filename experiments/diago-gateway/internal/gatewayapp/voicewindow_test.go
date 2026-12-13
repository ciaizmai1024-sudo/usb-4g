package gatewayapp

import (
	"testing"
	"time"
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
