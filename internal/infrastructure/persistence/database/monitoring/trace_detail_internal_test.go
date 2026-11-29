package monitoringstore

import (
	"strings"
	"testing"

	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
)

func TestNotificationTraceDetailSectionIsBounded(t *testing.T) {
	section, err := notificationTraceDetailSection("state", "State", map[string]any{"value": strings.Repeat("x", monitoringcontract.TraceDetailMaxSectionBytes+1)})
	if err != nil {
		t.Fatal(err)
	}
	if !section.Truncated || section.OriginalBytes <= int64(len(section.Content)) {
		t.Fatalf("section was not bounded: %+v", section)
	}
	if err = section.Validate(); err != nil {
		t.Fatal(err)
	}
}
