package startup

import (
	"math"
	"testing"
	"time"
)

func TestStartupEligibilityUsesStrictThresholdWithoutOverflow(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 500, time.UTC)
	equal := now.Add(-300 * time.Second)
	older := equal.Add(-time.Nanosecond)
	newer := equal.Add(time.Nanosecond)
	for _, tt := range []struct {
		name      string
		observed  *time.Time
		threshold int64
		want      bool
	}{
		{"empty", nil, 300, true},
		{"equal", &equal, 300, false},
		{"older", &older, 300, true},
		{"newer", &newer, 300, false},
		{"very large threshold", &older, math.MaxInt64, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := startupEligible(now, tt.observed, tt.threshold); got != tt.want {
				t.Fatalf("eligibility = %v, want %v", got, tt.want)
			}
		})
	}
}
