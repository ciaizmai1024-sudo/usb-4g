package gatewayapp

import (
	"errors"
	"sync"

	"github.com/emiago/diago/media"
)

var rtpPolicy struct {
	sync.Once
	min, max int
}

// Diago v0.42.2 selects ports from process-wide globals. Set them before the
// first listener and never mutate them while dialogs can be active.
func configureRTPPorts(min, max int) error {
	rtpPolicy.Do(func() { rtpPolicy.min, rtpPolicy.max = min, max; media.RTPPortStart, media.RTPPortEnd = min, max })
	if min != rtpPolicy.min || max != rtpPolicy.max {
		return errors.New("changing the RTP allocation range requires restarting the process")
	}
	return nil
}
