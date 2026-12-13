package atbroker

import "testing"

func TestInboundPreflightConservativeConfigAndCapacity(t *testing.T) {
	const mode = "+CMGF: 0"
	const storage = `+CPMS: "SM",50,50,"ME",1,20,"SM",50,50`
	const notice = "+CNMI: 2,1,0,0,0"
	p, err := parseInboundPreflight(mode, storage, notice)
	if err != nil || p.ReceiveUsed != 50 || p.ReceiveTotal != 50 {
		t.Fatal(p, err)
	}
	for _, v := range []struct{ m, s, n string }{
		{"+CMGF: 1", storage, notice},
		{mode, `+CPMS: "ME",1,50,"SM",1,50,"SM",1,50`, notice},
		{mode, `+CPMS: "SM",1,50,"SM",1,50,"ME",1,50`, notice},
		{mode, `+CPMS: "SM",51,50,"SM",1,50,"SM",1,50`, notice},
		{mode, `+CPMS: "SM",1,50,"SM",1,50,"SM",1,0`, notice},
		{mode, storage, "+CNMI: 2,2,0,0,0"},
		{mode, storage, "+CNMI: 2,1,0,1,0"},
		{mode, storage, "+CNMI: 2,1,0,2,0"},
		{mode, storage, "+CNMI: 2,1,0,0,0,1"},
	} {
		if _, err := parseInboundPreflight(v.m, v.s, v.n); err == nil {
			t.Fatal("unsupported configuration accepted")
		}
	}
}
