// Package liauth connects a personal LinkedIn profile and publishes posts.
//
// This file is the only one that names LinkedIn's hosts, as defaults for
// the OAuth, OpenID userinfo and versioned REST endpoints. Tests and local
// demos point every endpoint at cmd/xpost-fakelinkedin.
package liauth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// CallbackPath is where LinkedIn sends the owner back. Register
// <base URL>/auth/linkedin/callback on the LinkedIn app.
const CallbackPath = "/auth/linkedin/callback"

// Scopes requested on every connect. email is not requested.
var Scopes = []string{"openid", "profile", "w_member_social"}

// Default endpoints. Override with the XPOST_LI_*_URL settings.
const (
	DefaultAuthorizeURL = "https://www.linkedin.com/oauth/v2/authorization"
	DefaultTokenURL     = "https://www.linkedin.com/oauth/v2/accessToken"
	DefaultUserInfoURL  = "https://api.linkedin.com/v2/userinfo"
	DefaultAPIURL       = "https://api.linkedin.com"
	DefaultWebURL       = "https://www.linkedin.com"
	// DefaultVersion is the pinned Linkedin-Version YYYYMM (October 2026).
	DefaultVersion = "202610"
	// RestliProtocol is sent on every /rest/ call.
	RestliProtocol = "2.0.0"
	// TokenLifetime is the self-serve access token life when the provider
	// omits expires_in. Share on LinkedIn issues 60-day tokens.
	TokenLifetime = 60 * 24 * time.Hour
	// ExpiringWithin: a token this close to expiry is "expiring".
	ExpiringWithin = 14 * 24 * time.Hour
	// VersionStaleMonths: warn once the pinned YYYYMM is this old.
	VersionStaleMonths = 10
)

// Config keys (environment variables).
const (
	EnvClientID         = "XPOST_LI_CLIENT_ID"
	EnvClientSecret     = "XPOST_LI_CLIENT_SECRET"
	EnvClientSecretFile = "XPOST_LI_CLIENT_SECRET_FILE"
	EnvAuthorizeURL     = "XPOST_LI_AUTHORIZE_URL"
	EnvTokenURL         = "XPOST_LI_TOKEN_URL"
	EnvUserInfoURL      = "XPOST_LI_USERINFO_URL"
	EnvAPIURL           = "XPOST_LI_API_URL"
	EnvVersion          = "XPOST_LI_VERSION"
)

// Enabled reports whether the feature flag is on. Unset and "0" are off.
// Anything else is an error so a typo never silently enables LinkedIn.
func Enabled(v string) (bool, error) {
	switch strings.TrimSpace(v) {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	}
	return false, fmt.Errorf("XPOST_LINKEDIN_ENABLED must be 1 or 0")
}

// Live reports whether approved LinkedIn drafts may be sent
// (XPOST_LINKEDIN_LIVE). Unset and "0" leave them queued. Anything else
// is an error, the same rule as XPOST_BLOG_LIVE.
func Live(v string) (bool, error) {
	switch strings.TrimSpace(v) {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	}
	return false, fmt.Errorf("XPOST_LINKEDIN_LIVE must be 1 or 0")
}

// Config is the OAuth and REST client configuration. ClientSecret is a
// secret: never log or render it.
type Config struct {
	ClientID     string
	ClientSecret string
	AuthorizeURL string
	TokenURL     string
	UserInfoURL  string
	APIURL       string // versioned REST origin, no trailing slash
	WebURL       string // public site, for feed links
	Version      string // Linkedin-Version YYYYMM
	RedirectURL  string
	Timeout      time.Duration
}

// Enabled reports whether Connect can work (a client id is configured).
func (c *Config) Enabled() bool { return c != nil && c.ClientID != "" }

// FromEnv reads the config keys. A missing client id is not an error:
// the feature can be on with Connect disabled until the id is set.
func FromEnv(getenv func(string) string, baseURL string) (*Config, error) {
	c := &Config{
		ClientID:     strings.TrimSpace(getenv(EnvClientID)),
		ClientSecret: strings.TrimSpace(getenv(EnvClientSecret)),
		AuthorizeURL: or(getenv(EnvAuthorizeURL), DefaultAuthorizeURL),
		TokenURL:     or(getenv(EnvTokenURL), DefaultTokenURL),
		UserInfoURL:  or(getenv(EnvUserInfoURL), DefaultUserInfoURL),
		APIURL:       strings.TrimRight(or(getenv(EnvAPIURL), DefaultAPIURL), "/"),
		WebURL:       strings.TrimRight(DefaultWebURL, "/"),
		Version:      or(getenv(EnvVersion), DefaultVersion),
		RedirectURL:  strings.TrimRight(baseURL, "/") + CallbackPath,
	}
	if f := strings.TrimSpace(getenv(EnvClientSecretFile)); f != "" {
		if c.ClientSecret != "" {
			return nil, fmt.Errorf("set %s or %s, not both", EnvClientSecret, EnvClientSecretFile)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvClientSecretFile, err)
		}
		c.ClientSecret = strings.TrimSpace(string(b))
	}
	if c.ClientSecret != "" && c.ClientID == "" {
		return nil, fmt.Errorf("%s is set but %s is not", EnvClientSecret, EnvClientID)
	}
	if _, ok := VersionAge(c.Version, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)); !ok {
		return nil, fmt.Errorf("%s must be YYYYMM, got %q", EnvVersion, c.Version)
	}
	return c, c.Validate()
}

func or(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}

// Validate checks every URL is https, or http on a loopback host (a local
// fake provider).
func (c *Config) Validate() error {
	if c == nil {
		return nil
	}
	for name, raw := range map[string]string{
		"authorize": c.AuthorizeURL, "token": c.TokenURL, "userinfo": c.UserInfoURL,
		"api": c.APIURL, "web": c.WebURL, "callback": c.RedirectURL,
	} {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.Scheme == "" {
			return fmt.Errorf("linkedin: %s URL %q is not absolute", name, raw)
		}
		if u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname())) {
			return fmt.Errorf("linkedin: %s URL must be https (http only on localhost)", name)
		}
	}
	return nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// FeedURL is the public link for a post URN (x-restli-id).
func (c *Config) FeedURL(urn string) string {
	web := DefaultWebURL
	if c != nil && c.WebURL != "" {
		web = c.WebURL
	}
	return strings.TrimRight(web, "/") + "/feed/update/" + urn + "/"
}

// VersionAge parses a YYYYMM version and returns how many whole months old
// it is at now (0 in its own month). ok is false when version is not YYYYMM.
func VersionAge(version string, now time.Time) (months int, ok bool) {
	if len(version) != 6 {
		return 0, false
	}
	y, err1 := strconv.Atoi(version[:4])
	m, err2 := strconv.Atoi(version[4:])
	if err1 != nil || err2 != nil || y < 2000 || m < 1 || m > 12 {
		return 0, false
	}
	now = now.UTC()
	months = (now.Year()-y)*12 + int(now.Month()) - m
	return months, true
}

// VersionStale reports whether the pinned YYYYMM is at least
// VersionStaleMonths old.
func VersionStale(version string, now time.Time) bool {
	months, ok := VersionAge(version, now)
	return ok && months >= VersionStaleMonths
}

// VersionWarning is the Settings hint when the pinned version is stale.
// Empty when it is still young or not a YYYYMM value.
func VersionWarning(version string, now time.Time) string {
	if !VersionStale(version, now) {
		return ""
	}
	months, _ := VersionAge(version, now)
	return fmt.Sprintf("LinkedIn API version %s is %d months old. Set %s to a newer YYYYMM before this one sunsets.", version, months, EnvVersion)
}

// ErrNotConfigured is returned when no client id is set.
var ErrNotConfigured = errors.New("LinkedIn connection is not configured on this server")
