package atbroker

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"example.com/usb4g/diago-gateway/internal/atcore"
)

func (c *Controller) incomingPreflight(ctx context.Context, peer PeerIdentity, eventID string) (CallRecord, error) {
	if err := validateOwner(peer); err != nil {
		return CallRecord{}, err
	}
	c.mu.Lock()
	validEvent := c.incoming.EventID == eventID && c.incoming.State == "ringing" && c.lease == nil && !c.failed && !c.closed
	c.mu.Unlock()
	if !validEvent {
		return CallRecord{}, errors.New("incoming event is no longer ringing")
	}
	calls, err := c.readCLCC(ctx)
	if err != nil {
		return CallRecord{}, err
	}
	if len(calls) != 1 || calls[0].Direction != 1 || calls[0].State != 4 || calls[0].Mode != 0 || calls[0].Multiparty != 0 {
		return CallRecord{}, errors.New("CLCC did not confirm one ringing incoming call")
	}
	c.mu.Lock()
	validEvent = c.incoming.EventID == eventID && c.incoming.State == "ringing" && c.lease == nil && !c.failed && !c.closed
	c.mu.Unlock()
	if !validEvent {
		return CallRecord{}, errors.New("incoming event changed during CLCC preflight")
	}
	return calls[0], nil
}

func (c *Controller) answerIncoming(ctx context.Context, peer PeerIdentity, eventID string) (json.RawMessage, error) {
	ringing, err := c.incomingPreflight(ctx, peer, eventID)
	if err != nil {
		return nil, err
	}
	command := "AT+ATA" // legacy IPC fixture
	if c.policy.verifyBeforeHangup {
		command = "ATA"
	}
	answer, err := c.execute(ctx, atcore.Request{Command: command, URCFinals: []string{"CONNECT", "NO CARRIER", "BUSY", "NO ANSWER"}})
	if err != nil || (answer.Final != "OK" && answer.Final != "CONNECT") {
		c.latchFailure()
		return nil, errors.New("incoming answer outcome is uncertain")
	}
	calls, err := c.readCLCC(ctx)
	if err != nil {
		c.latchFailure()
		return nil, err
	}
	if len(calls) != 1 || calls[0].Direction != 1 || calls[0].State != 0 || calls[0].Mode != 0 || calls[0].Multiparty != 0 || !sameCall(ringing, calls[0]) {
		c.latchFailure()
		return nil, errors.New("answered incoming call identity was not confirmed")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.incoming.EventID != eventID || c.incoming.State != "ringing" || c.lease != nil || c.failed || c.closed {
		c.failed = true
		return nil, errors.New("incoming event changed during answer")
	}
	lease, err := c.book.Grant(peer, calls[0])
	if err != nil {
		c.failed = true
		return nil, err
	}
	c.lease = &lease
	c.leaseEventID = eventID
	c.callDeadline = time.Now().Add(time.Duration(c.policy.MaxCallSeconds) * time.Second)
	c.watchdogExpired = false
	c.watchdogCleaned = false
	c.incoming.State = "answered"
	return marshalResult(map[string]any{
		"final": "OK", "calls": formatCalls(calls), "lease": lease.Token,
		"generation": c.generation,
	})
}

func (c *Controller) rejectIncoming(ctx context.Context, peer PeerIdentity, eventID string) (json.RawMessage, error) {
	if _, err := c.incomingPreflight(ctx, peer, eventID); err != nil {
		return nil, err
	}
	// Event binding is checked again immediately before the sole destructive
	// command. Any ambiguity after CHUP locks the controller until reconciliation.
	c.mu.Lock()
	validEvent := c.incoming.EventID == eventID && c.incoming.State == "ringing" && c.lease == nil && !c.failed && !c.closed
	c.mu.Unlock()
	if !validEvent {
		return nil, errors.New("incoming event changed before reject")
	}
	reject, err := c.execute(ctx, atcore.Request{Command: "AT+CHUP", AllowPostConnectOK: true})
	if err != nil || (reject.Final != "OK" && reject.Final != "NO CARRIER") {
		c.latchFailure()
		return nil, errors.New("incoming reject outcome is uncertain")
	}
	calls, err := c.readCLCC(ctx)
	if err != nil {
		c.latchFailure()
		return nil, err
	}
	if len(calls) != 0 {
		c.latchFailure()
		return nil, errors.New("incoming reject did not confirm an empty CLCC")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.incoming.EventID != eventID || (c.incoming.State != "ringing" && c.incoming.State != "ended") {
		c.failed = true
		return nil, errors.New("incoming event changed during reject confirmation")
	}
	if c.incoming.State == "ringing" {
		c.incoming.State = "ended"
		c.incoming.EndedAt = time.Now()
	}
	return marshalResult(map[string]any{"final": "OK", "calls": []string{}, "generation": c.generation})
}
