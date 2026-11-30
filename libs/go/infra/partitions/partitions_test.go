package partitions

import (
	"testing"
	"time"
)

func TestRange(t *testing.T) {
	now := time.Date(2026, time.November, 25, 18, 0, 0, 0, time.FixedZone("CET", 3600))
	from, to := Default.Range(now)
	if want := time.Date(2023, time.January, 1, 0, 0, 0, 0, time.UTC); !from.Equal(want) {
		t.Errorf("from = %v, want %v", from, want)
	}
	if want := time.Date(2027, time.March, 1, 0, 0, 0, 0, time.UTC); !to.Equal(want) {
		t.Errorf("to = %v, want %v", to, want)
	}
	if !Default.Contains(now, from) || Default.Contains(now, to) || Default.Contains(now, from.Add(-time.Nanosecond)) {
		t.Error("Contains must be [from, to)")
	}
}

func TestFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	if w, err := FromEnv(env(nil)); err != nil || w != Default {
		t.Errorf("defaults = %v, %v", w, err)
	}
	if w, err := FromEnv(env(map[string]string{"HOT_DATA_WINDOW_YEARS": "5", "PARTITIONS_AHEAD_MONTHS": " 2 "})); err != nil || w != (Window{Years: 5, AheadMonths: 2}) {
		t.Errorf("custom = %v, %v", w, err)
	}
	if _, err := FromEnv(env(map[string]string{"HOT_DATA_WINDOW_YEARS": "0"})); err == nil {
		t.Error("zero years accepted")
	}
}
