package atbroker

import (
	"context"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

const callWatchdogPoll = 250 * time.Millisecond

func (c *Controller) watchCalls() {
	defer close(c.watchDone)
	ticker := time.NewTicker(callWatchdogPoll)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			c.watchdogStep()
		}
	}
}

// watchdogStep reconciles expired calls and leases whose kernel-bound owner
// process disappeared. Owner-death cleanup releases only after same-generation
// CLCC is empty. A deadline cleanup for a live owner preserves the lease until
// the owner receives call_ended and completes the normal idle acknowledgement.
func (c *Controller) watchdogStep() {
	c.mu.Lock()
	lease := c.lease
	deadline := c.callDeadline
	closed, failed, alreadyCleaned := c.closed, c.failed, c.watchdogCleaned
	c.mu.Unlock()
	if lease == nil || closed || failed {
		return
	}
	ownerAlive := peerProcessAlive(lease.Owner)
	expired := !deadline.IsZero() && !time.Now().Before(deadline)
	if ownerAlive && (!expired || alreadyCleaned) {
		return
	}
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
	case <-c.ctx.Done():
		return
	}
	c.mu.Lock()
	current := c.lease
	if current == nil || current.Token != lease.Token || c.closed || c.failed {
		c.mu.Unlock()
		return
	}
	deadline = c.callDeadline
	alreadyCleaned = c.watchdogCleaned
	c.mu.Unlock()
	ownerAlive = peerProcessAlive(current.Owner)
	expired = !deadline.IsZero() && !time.Now().Before(deadline)
	if ownerAlive && (!expired || alreadyCleaned) {
		return
	}

	command, err := c.book.HangupPlan(current.Owner, c.generation, current.Token)
	if err != nil {
		c.latchFailure()
		return
	}
	cleanupCtx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	if command == "AT+CHUP" {
		response, err := c.execute(cleanupCtx, atcore.Request{Command: command, AllowPostConnectOK: true})
		if err != nil || (response.Final != "OK" && response.Final != "NO CARRIER") {
			c.latchFailure()
			return
		}
	}
	calls, err := c.readCLCC(cleanupCtx)
	if err != nil {
		c.latchFailure()
		return
	}
	if len(calls) != 0 {
		if len(calls) != 1 || c.book.VerifyCall(current.Owner, c.generation, current.Token, calls[0]) != nil {
			c.latchFailure()
			return
		}
		c.latchFailure()
		return
	}

	if ownerAlive {
		c.mu.Lock()
		if c.lease != nil && c.lease.Token == current.Token {
			c.watchdogExpired = true
			c.watchdogCleaned = true
			if c.lease.Record.Direction == 1 && c.leaseEventID != "" && c.incoming.EventID == c.leaseEventID && c.incoming.State == "answered" {
				c.incoming.State = "ended"
				c.incoming.EndedAt = time.Now()
			}
		}
		c.mu.Unlock()
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lease == nil || c.lease.Token != current.Token {
		return
	}
	released, err := c.book.ConfirmIdle(current.Owner, c.generation, current.Token, nil)
	if err != nil || !released {
		c.failed = true
		return
	}
	if current.Record.Direction == 1 && c.leaseEventID != "" && c.incoming.EventID == c.leaseEventID {
		c.incoming.State = "ended"
		c.incoming.EndedAt = time.Now()
	} else {
		c.incoming = incomingSnapshot{State: "none"}
	}
	c.lease = nil
	c.leaseEventID = ""
	c.callDeadline = time.Time{}
	c.watchdogExpired = false
	c.watchdogCleaned = false
}
