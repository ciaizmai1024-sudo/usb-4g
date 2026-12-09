package atbroker

import (
	"os"
	"regexp"
	"testing"
)

func testPeer() PeerIdentity {
	pid := int32(os.Getpid())
	start, err := ProcessStartToken(pid)
	if err != nil {
		start = "test-process"
	}
	return PeerIdentity{PID: pid, UID: 1000, GID: 1000, StartToken: start}
}

func testCall() CallRecord {
	return CallRecord{Index: 1, Direction: 0, State: 0, Mode: 0, Multiparty: 0, Tag: CallTag([]byte(`"opaque-address"`))}
}

func TestLeaseBookBindsOwnerGenerationAndCLCCIdentity(t *testing.T) {
	book, err := NewLeaseBook("generation-1")
	if err != nil {
		t.Fatal(err)
	}
	owner, record := testPeer(), testCall()
	lease, err := book.Grant(owner, record)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(lease.Token) || lease.Generation != "generation-1" || lease.Record != record {
		t.Fatalf("invalid lease: %+v", lease)
	}
	if _, err := book.Grant(owner, record); err == nil {
		t.Fatal("second lease granted")
	}
	for name, tc := range map[string]struct {
		owner      PeerIdentity
		generation string
		token      string
	}{
		"wrong pid":        {PeerIdentity{PID: owner.PID + 1, UID: owner.UID, GID: owner.GID, StartToken: owner.StartToken}, "generation-1", lease.Token},
		"reused pid":       {PeerIdentity{PID: owner.PID, UID: owner.UID, GID: owner.GID, StartToken: "new-process"}, "generation-1", lease.Token},
		"wrong uid":        {PeerIdentity{PID: owner.PID, UID: owner.UID + 1, GID: owner.GID, StartToken: owner.StartToken}, "generation-1", lease.Token},
		"wrong generation": {owner, "generation-2", lease.Token},
		"wrong token":      {owner, "generation-1", "000000000000000000000000"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := book.MarkRemoteEnd(tc.owner, tc.generation, tc.token); err == nil {
				t.Fatal("mismatched lease accepted")
			}
		})
	}
	present, remoteEnded, pending, broken := book.Snapshot()
	if !present || remoteEnded || pending || broken {
		t.Fatalf("mismatch altered lease state: %t %t %t %t", present, remoteEnded, pending, broken)
	}
}

func TestLeaseBookRemoteEndRequiresEmptyCLCCForRelease(t *testing.T) {
	book, _ := NewLeaseBook("g1")
	owner, record := testPeer(), testCall()
	lease, err := book.Grant(owner, record)
	if err != nil {
		t.Fatal(err)
	}
	if err := book.MarkRemoteEnd(owner, "g1", lease.Token); err != nil {
		t.Fatal(err)
	}
	command, err := book.HangupPlan(owner, "g1", lease.Token)
	if err != nil || command != "AT+CLCC" {
		t.Fatalf("remote-end cleanup command = %q, %v", command, err)
	}
	if command, err := book.HangupPlan(owner, "g1", lease.Token); err != nil || command != "AT+CLCC" {
		t.Fatalf("repeated hangup plan = %q, %v; expected read-only CLCC", command, err)
	}
	active := record
	active.State = 2 // allowed transition, same CLCC identity, not idle yet
	if released, err := book.ConfirmIdle(owner, "g1", lease.Token, []CallRecord{active}); err != nil || released {
		t.Fatalf("still-active CLCC = released %v, err %v", released, err)
	}
	if released, err := book.ConfirmIdle(owner, "g1", lease.Token, nil); err != nil || !released {
		t.Fatalf("empty CLCC release = %v, %v", released, err)
	}
	present, _, _, _ := book.Snapshot()
	if present {
		t.Fatal("lease remained after confirmed idle")
	}
}

func TestLeaseBookSendsCHUPOnlyBeforeRemoteEndAndLocksForeignCall(t *testing.T) {
	book, _ := NewLeaseBook("g1")
	owner, record := testPeer(), testCall()
	lease, err := book.Grant(owner, record)
	if err != nil {
		t.Fatal(err)
	}
	command, err := book.HangupPlan(owner, "g1", lease.Token)
	if err != nil || command != "AT+CHUP" {
		t.Fatalf("local hangup command = %q, %v", command, err)
	}
	foreign := record
	foreign.Index = 2
	if released, err := book.ConfirmIdle(owner, "g1", lease.Token, []CallRecord{foreign}); err == nil || released {
		t.Fatalf("foreign call state = released %v, err %v", released, err)
	}
	present, _, _, broken := book.Snapshot()
	if !present || !broken {
		t.Fatalf("foreign call did not lock held lease: present=%v broken=%v", present, broken)
	}
	if _, err := book.HangupPlan(owner, "g1", lease.Token); err == nil {
		t.Fatal("locked lease was reused")
	}
}

func TestCallTagDoesNotRetainRawAddress(t *testing.T) {
	raw := []byte(`"private-number"`)
	tag := CallTag(raw)
	if len(tag) != 16 || tag == string(raw) {
		t.Fatalf("invalid opaque tag %q", tag)
	}
}
