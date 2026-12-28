package liauth

import (
	"fmt"
	"time"
)

// Connection health. "expiring" is derived when 14 days or less remain.
// "reconnect" is stored after a 401, and also derived once the token has expired.
const (
	StatusConnected = "connected"
	StatusExpiring  = "expiring"
	StatusReconnect = "reconnect"
)

// Health is the status to show. A stored reconnect sticks. Otherwise an
// expiry in the past is reconnect, and 14 days or less is expiring.
func Health(stored string, expires, now time.Time) string {
	if stored == StatusReconnect {
		return StatusReconnect
	}
	if !expires.After(now) {
		return StatusReconnect
	}
	if expires.Sub(now) <= ExpiringWithin {
		return StatusExpiring
	}
	return StatusConnected
}

// DaysLeft is the whole days remaining, rounded up, so 1 hour left is 1 day.
// Zero means expired.
func DaysLeft(expires, now time.Time) int {
	if !expires.After(now) {
		return 0
	}
	d := expires.Sub(now)
	days := int(d / (24 * time.Hour))
	if d%(24*time.Hour) != 0 {
		days++
	}
	if days < 1 {
		return 1
	}
	return days
}

// BannerLevel is which global warning to show: "", "14", "7", "1", "expired".
// A stored reconnect is "expired" even when the clock has not run out, because
// the token can no longer be used.
func BannerLevel(stored string, expires, now time.Time) string {
	if stored == StatusReconnect || !expires.After(now) {
		return "expired"
	}
	left := expires.Sub(now)
	switch {
	case left <= 24*time.Hour:
		return "1"
	case left <= 7*24*time.Hour:
		return "7"
	case left <= ExpiringWithin:
		return "14"
	default:
		return ""
	}
}

// BannerText is the global warning. name is the member's name, or the account handle.
func BannerText(name, level string, days int) string {
	if name == "" {
		name = "a LinkedIn account"
	}
	switch level {
	case "expired":
		return "LinkedIn access for " + name + " has expired. Renew the connection in Settings."
	case "1":
		return "LinkedIn access for " + name + " expires in 1 day. Renew it in Settings."
	case "7", "14":
		if days == 1 {
			return "LinkedIn access for " + name + " expires in 1 day. Renew it in Settings."
		}
		return fmt.Sprintf("LinkedIn access for %s expires in %d days. Renew it in Settings.", name, days)
	default:
		return ""
	}
}

// WorseBanner reports whether level a is more urgent than b.
func WorseBanner(a, b string) bool {
	rank := map[string]int{"": 0, "14": 1, "7": 2, "1": 3, "expired": 4}
	return rank[a] > rank[b]
}
