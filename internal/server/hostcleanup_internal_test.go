package server

import "testing"

// qits-4262: minAge is read as java.time.Duration.parse reads it, since the runner parses it so.
func TestParseISODurationReadsWhatJavaReads(t *testing.T) {
	for text, want := range map[string]float64{
		"PT2H": 7200, "P1D": 86400, "PT90M": 5400, "PT0.5S": 0.5, "pt1h30m": 5400,
		"P1DT1H": 90000, "PT-30M": -1800, "-PT1H": -3600, "PT1,5S": 1.5, "PT0S": 0,
	} {
		got, ok := parseISODuration(text)
		if !ok || got != want*1e9 {
			t.Errorf("parseISODuration(%q) = %v, %v; want %v s", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "P", "PT", "P1Y", "P1W", "P1M", "2h", "PT1.S2", "P1DT", "1H", "PT1H "} {
		if _, ok := parseISODuration(text); ok {
			t.Errorf("parseISODuration(%q) accepted, want refused", text)
		}
	}
}
