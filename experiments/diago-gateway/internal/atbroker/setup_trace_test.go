package atbroker

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSetupTraceRedactedBoundedAndFrozen(t *testing.T) {
	var trace setupTrace
	trace.urc("BUSY")
	if len(trace.snapshot()) != 0 {
		t.Fatal("trace started without dial")
	}
	trace.begin()
	for range 60 {
		trace.urc(`+CLCC: 1,0,3,0,0,"synthetic-private",129`)
		trace.urc("+CEND: synthetic-private")
	}
	trace.urc("NO CARRIER")
	trace.urc("NO CARRIER")
	trace.add("cleanup")
	trace.urc("BUSY")
	steps := trace.snapshot()
	data, _ := json.Marshal(steps)
	if len(steps) != 32 || steps[0].State != "dial_start" || steps[30].Count != 2 || steps[31].State != "cleanup" || strings.Contains(string(data), "private") {
		t.Fatal("unexpected setup trace")
	}
	trace.begin()
	if len(trace.snapshot()) != 1 {
		t.Fatal("old call mixed into new dial")
	}
}
