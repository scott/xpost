package liauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NewState returns a random OAuth state value.
func NewState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Client talks to the LinkedIn endpoints in Config.
type Client struct {
	Cfg  *Config
	HTTP *http.Client
	Now  func() time.Time
}

// NewClient returns a client with a bounded timeout.
func NewClient(cfg *Config) *Client {
	if cfg == nil {
		cfg = &Config{}
	}
	t := cfg.Timeout
	if t == 0 {
		t = 30 * time.Second
	}
	return &Client{Cfg: cfg, HTTP: &http.Client{Timeout: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// AuthURL is where the owner's browser goes to approve the connection.
// Share on LinkedIn uses the authorization code flow with a client secret.
// PKCE is not used.
func (c *Client) AuthURL(state string) string {
	q := url.Values{
		"response_type": {"code"},
		"client_id":     {c.Cfg.ClientID},
		"redirect_uri":  {c.Cfg.RedirectURL},
		"scope":         {strings.Join(Scopes, " ")},
		"state":         {state},
	}
	sep := "?"
	if strings.Contains(c.Cfg.AuthorizeURL, "?") {
		sep = "&"
	}
	return c.Cfg.AuthorizeURL + sep + strings.ReplaceAll(q.Encode(), "+", "%20")
}

// Token is a token response. Never log or render it.
type Token struct {
	Access        string
	Refresh       string
	Expiry        time.Time
	RefreshExpiry time.Time // zero when the provider sent no refresh token
	Scope         string
}

// Error is an OAuth or HTTP error. It carries the status and the OAuth
// error code only: never a token, code or secret.
type Error struct {
	Op     string
	Status int
	Code   string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("linkedin %s: %s (HTTP %d)", e.Op, e.Code, e.Status)
	}
	return fmt.Sprintf("linkedin %s: HTTP %d", e.Op, e.Status)
}

// IsUnauthorized reports a 401 from a resource call.
func IsUnauthorized(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusUnauthorized
}

func (c *Client) postForm(ctx context.Context, op, endpoint string, form url.Values) ([]byte, error) {
	if !c.Cfg.Enabled() {
		return nil, ErrNotConfigured
	}
	form.Set("client_id", c.Cfg.ClientID)
	if c.Cfg.ClientSecret != "" {
		form.Set("client_secret", c.Cfg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("linkedin %s: %v", op, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("linkedin %s: request failed", op)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var oe struct {
			Error string `json:"error"`
		}
		json.Unmarshal(body, &oe)
		return nil, &Error{Op: op, Status: resp.StatusCode, Code: cleanCode(oe.Error)}
	}
	return body, nil
}

func cleanCode(s string) string {
	if len(s) > 40 {
		return ""
	}
	for _, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z') {
			return ""
		}
	}
	return s
}

func (c *Client) parseToken(op string, body []byte) (*Token, error) {
	var tr struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int64  `json:"expires_in"`
		RefreshExpiresIn int64  `json:"refresh_token_expires_in"`
		Scope            string `json:"scope"`
		TokenType        string `json:"token_type"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return nil, &Error{Op: op, Status: http.StatusOK, Code: "bad_token_response"}
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "bearer") {
		return nil, &Error{Op: op, Status: http.StatusOK, Code: "unsupported_token_type"}
	}
	exp := tr.ExpiresIn
	if exp <= 0 {
		exp = int64(TokenLifetime / time.Second)
	}
	now := c.now()
	out := &Token{
		Access:  tr.AccessToken,
		Refresh: tr.RefreshToken,
		Expiry:  now.Add(time.Duration(exp) * time.Second),
		Scope:   tr.Scope,
	}
	if tr.RefreshExpiresIn > 0 {
		out.RefreshExpiry = now.Add(time.Duration(tr.RefreshExpiresIn) * time.Second)
	}
	if out.Scope == "" {
		out.Scope = strings.Join(Scopes, " ")
	}
	return out, nil
}

// Exchange trades an authorization code for tokens.
func (c *Client) Exchange(ctx context.Context, code string) (*Token, error) {
	body, err := c.postForm(ctx, "token", c.Cfg.TokenURL, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {c.Cfg.RedirectURL},
	})
	if err != nil {
		return nil, err
	}
	return c.parseToken("token", body)
}

// Refresh trades a refresh token for a new access token. Self-serve Share
// on LinkedIn does not issue one; this exists for a later partner app.
func (c *Client) Refresh(ctx context.Context, refresh string) (*Token, error) {
	body, err := c.postForm(ctx, "refresh", c.Cfg.TokenURL, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
	})
	if err != nil {
		return nil, err
	}
	return c.parseToken("refresh", body)
}

// Profile is the OpenID userinfo document we keep.
type Profile struct {
	Sub     string
	Name    string
	Picture string
	URN     string // urn:li:person:{sub}
}

// UserInfo calls GET /v2/userinfo and builds the person URN from sub.
func (c *Client) UserInfo(ctx context.Context, access string) (*Profile, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.Cfg.UserInfoURL, nil)
	if err != nil {
		return nil, fmt.Errorf("linkedin userinfo: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("linkedin userinfo: request failed")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return nil, &Error{Op: "userinfo", Status: resp.StatusCode}
	}
	var out struct {
		Sub     string `json:"sub"`
		Name    string `json:"name"`
		Picture string `json:"picture"`
	}
	if json.Unmarshal(body, &out) != nil {
		return nil, &Error{Op: "userinfo", Status: resp.StatusCode, Code: "bad_userinfo"}
	}
	urn, err := PersonURN(out.Sub)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(out.Name)
	if name == "" {
		name = "LinkedIn member"
	}
	return &Profile{Sub: out.Sub, Name: name, Picture: strings.TrimSpace(out.Picture), URN: urn}, nil
}

// PersonURN is urn:li:person:{sub}. sub is the OIDC subject for this app.
func PersonURN(sub string) (string, error) {
	if sub == "" || len(sub) > 200 || strings.ContainsAny(sub, " \t\r\n/\\") {
		return "", &Error{Op: "userinfo", Status: http.StatusOK, Code: "bad_sub"}
	}
	return "urn:li:person:" + sub, nil
}
