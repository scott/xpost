package liauth

import (
	"testing"
	"time"
)

func TestHealthAndBanner(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		stored string
		exp    time.Time
		health string
		level  string
		days   int
	}{
		{"fresh", StatusConnected, now.Add(40 * 24 * time.Hour), StatusConnected, "", 40},
		{"fourteen", StatusConnected, now.Add(14 * 24 * time.Hour), StatusExpiring, "14", 14},
		{"ten", StatusConnected, now.Add(10*24*time.Hour + time.Hour), StatusExpiring, "14", 11},
		{"seven", StatusConnected, now.Add(7 * 24 * time.Hour), StatusExpiring, "7", 7},
		{"one", StatusConnected, now.Add(20 * time.Hour), StatusExpiring, "1", 1},
		{"expired", StatusConnected, now.Add(-time.Minute), StatusReconnect, "expired", 0},
		{"stored", StatusReconnect, now.Add(40 * 24 * time.Hour), StatusReconnect, "expired", 40},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if g := Health(tc.stored, tc.exp, now); g != tc.health {
				t.Fatalf("health %s", g)
			}
			if g := BannerLevel(tc.stored, tc.exp, now); g != tc.level {
				t.Fatalf("banner %s", g)
			}
			if g := DaysLeft(tc.exp, now); g != tc.days {
				t.Fatalf("days %d", g)
			}
		})
	}
	if !WorseBanner("expired", "1") || !WorseBanner("1", "7") || !WorseBanner("7", "14") || WorseBanner("14", "7") {
		t.Fatal("banner rank")
	}
	if BannerText("Alex Rivera", "14", 10) != "LinkedIn access for Alex Rivera expires in 10 days. Renew it in Settings." {
		t.Fatal(BannerText("Alex Rivera", "14", 10))
	}
	if BannerText("Alex Rivera", "expired", 0) == "" || BannerText("Alex Rivera", "1", 1) == "" {
		t.Fatal("empty banner")
	}
}

func TestVersionAge(t *testing.T) {
	now := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	if months, ok := VersionAge("202610", now); !ok || months != 1 {
		t.Fatalf("202610: %d %v", months, ok)
	}
	if VersionStale("202610", now) {
		t.Fatal("202610 should not be stale in November 2026")
	}
	if months, ok := VersionAge("202601", now); !ok || months != 10 || !VersionStale("202601", now) {
		t.Fatalf("202601: %d %v", months, ok)
	}
	if months, ok := VersionAge("202602", now); !ok || months != 9 || VersionStale("202602", now) {
		t.Fatalf("202602: %d %v", months, ok)
	}
	if w := VersionWarning("202601", now); w == "" {
		t.Fatal("expected a warning")
	}
	if VersionWarning("202610", now) != "" {
		t.Fatal("young version warned")
	}
	if _, ok := VersionAge("nope", now); ok {
		t.Fatal("bad version")
	}
}
