package sms

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHistoryRecordsRetainDecodeFailuresWithoutJSONLeak(t *testing.T) {
	const pdu = "00400A9121436587090008421020304050230E05000330020163A565366D4B8BD5"
	records, err := ParseHistoryRecords([]string{"+CMGL: 7,0,,28", pdu, "+CMGL: 8,1,,6", "FFFFFFFFFFFF"})
	if err != nil || len(records) != 2 || records[0].Parsed == nil || records[1].Raw != "FFFFFFFFFFFF" || !records[1].DecodeError {
		t.Fatal("records not retained", err)
	}
	data, err := json.Marshal(records)
	if err != nil || strings.Contains(string(data), pdu) || strings.Contains(string(data), "FFFFFFFFFFFF") {
		t.Fatal("PDU exposed")
	}
}

func TestHistoryRejectsTruncationAndIndexAmbiguity(t *testing.T) {
	for _, input := range [][]string{{"+CMGL: 7,0,,28"}, {"+CMGL: 7,0,,28", "FFFFFFFFFFFF", "+CMGL: 7,1,,28", "FFFFFFFFFFFF"}, {"+CMGL: 7,0,,28", "garbage"}} {
		if _, err := ParseHistoryRecords(input); err == nil {
			t.Fatal("invalid response accepted")
		}
	}
}
