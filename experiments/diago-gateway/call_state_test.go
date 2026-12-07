package gateway

import (
	"testing"
	"time"
)

func TestCallMachineSingleLineAndStale(t *testing.T) {
	c := NewCallMachine()
	now := time.Now()
	id, e := c.Begin(false, now, 30*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.Begin(true, now, 30*time.Second); e == nil {
		t.Fatal("accepted second call")
	}
	for _, s := range []CallPhase{CallOutgoingAlerting, CallActive, CallEnding, CallIdle} {
		if e = c.Transition(id, s); e != nil {
			t.Fatal(e)
		}
	}
	id2, e := c.Begin(true, now, 30*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	if c.Transition(id, CallAnswering) == nil {
		t.Fatal("stale token")
	}
	if c.Transition(id2, CallAnswering) != nil || c.Transition(id2, CallActive) != nil {
		t.Fatal("incoming flow")
	}
	if !c.Expired(now.Add(31 * time.Second)) {
		t.Fatal("timeout")
	}
}
func TestCallMachineUncertainLocksLine(t *testing.T) {
	c := NewCallMachine()
	now := time.Now()
	id, _ := c.Begin(true, now, 30*time.Second)
	if c.Transition(id, CallActive) == nil {
		t.Fatal("unconfirmed answer")
	}
	if c.Transition(id, CallUncertain) != nil {
		t.Fatal("uncertain")
	}
	if _, e := c.Begin(false, now, 30*time.Second); e == nil {
		t.Fatal("unsafe reuse")
	}
	if c.Transition(id, CallIdle) == nil {
		t.Fatal("uncertain line cleared without verified recovery")
	}
}
func TestCallMachineGenerationExhaustionFailsClosed(t *testing.T) {
	c := NewCallMachine()
	c.generation = ^uint64(0)
	if _, err := c.Begin(false, time.Now(), 30*time.Second); err == nil {
		t.Fatal("wrapped generation")
	}
	if _, err := c.Begin(false, time.Now(), 30*time.Second); err == nil {
		t.Fatal("exhaustion not latched")
	}
}
