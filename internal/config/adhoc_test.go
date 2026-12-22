package config

import (
	"testing"
	"time"
)

func TestAdhocReportGrace(t *testing.T) {
	if got := FromEnv().Targets.AdhocReportGrace; got != 10*time.Minute {
		t.Errorf("default = %s, want 10m", got)
	}
	t.Setenv("QITS_SYSTEM_LEASES_ADHOC_REPORT_GRACE", "90s")
	if got := FromEnv().Targets.AdhocReportGrace; got != 90*time.Second {
		t.Errorf("set = %s, want 90s", got)
	}
}
