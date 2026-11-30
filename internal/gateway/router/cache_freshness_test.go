package router

import (
	"net/http"
	"testing"
	"time"
)

func TestCacheFreshness(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		header         http.Header
		remaining, age time.Duration
	}{
		{"route cap", http.Header{}, 60, 0},
		{"shared age takes precedence", http.Header{"Cache-Control": {"max-age=300, s-maxage=20"}, "Age": {"5"}}, 15, 5},
		{"date bounds remaining age", http.Header{"Cache-Control": {"max-age=10"}, "Date": {now.Add(-5 * time.Second).Format(http.TimeFormat)}}, 5, 5},
		{"expires", http.Header{"Expires": {now.Add(10 * time.Second).Format(http.TimeFormat)}}, 10, 0},
		{"duplicate max age", http.Header{"Cache-Control": {"max-age=10", "max-age=10"}}, 0, 0},
		{"expired", http.Header{"Cache-Control": {"s-maxage=0"}}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remaining, age := cacheFreshness(tc.header, time.Minute, now, now)
			if remaining != tc.remaining*time.Second || age != tc.age*time.Second {
				t.Fatalf("remaining=%v age=%v", remaining, age)
			}
		})
	}
}

func TestCacheFreshnessIncludesOriginResponseDelay(t *testing.T) {
	received := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	header := http.Header{
		"Cache-Control": {"s-maxage=10"},
		"Age":           {"8"},
		"Date":          {received.Add(-time.Second).Format(http.TimeFormat)},
	}
	remaining, age := cacheFreshness(header, time.Minute, received.Add(-3*time.Second), received)
	if remaining != 0 || age != 11*time.Second {
		t.Fatalf("remaining=%v age=%v, want an expired response with age 11s", remaining, age)
	}
}
