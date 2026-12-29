package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/scott/xpost/internal/liauth"
	"github.com/scott/xpost/internal/store"
)

// Personal LinkedIn account routes. Registered only when
// XPOST_LINKEDIN_ENABLED=1. Slice 1 connects and shows expiry. It does not
// compose, queue or post.
func (s *Server) liRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /settings/accounts/li", s.requireOwner(s.liAccountAdd))
	mux.HandleFunc("POST /settings/accounts/li/{slug}/connect", s.requireOwner(s.liConnect))
	mux.HandleFunc("GET "+liauth.CallbackPath, s.requireOwner(s.liCallback))
	mux.HandleFunc("POST /settings/accounts/li/{slug}/disconnect", s.requireOwner(s.liDisconnect))
	mux.HandleFunc("POST /settings/accounts/li/{slug}/terms", s.requireOwner(s.liTerms))
}

// LIBanner is the global warning for a connection inside 14 days, or one
// that can no longer be used.
type LIBanner struct {
	Level  string // "14", "7", "1" or "expired"
	Text   string
	Action string
	Href   string
}

// LINav is one personal LinkedIn account in the sidebar.
type LINav struct {
	Initials string
	Label    string
	Status   string
}

func (s *Server) linkedinChrome(ctx context.Context) (*LIBanner, []LINav) {
	accts, err := s.st.LIAccounts(ctx)
	if err != nil || len(accts) == 0 {
		return nil, nil
	}
	conns, _ := s.st.LIConnections(ctx)
	now := s.st.Now()
	var nav []LINav
	var worst, name string
	var days int
	var expAt time.Time
	for _, a := range accts {
		c := conns[a.Handle]
		status := ""
		label := a.Handle
		if c != nil {
			status = liauth.Health(c.Status, c.ExpiresAt, now)
			if c.Name != "" {
				label = c.Name
			}
			level := liauth.BannerLevel(c.Status, c.ExpiresAt, now)
			if liauth.WorseBanner(level, worst) {
				worst, name, days, expAt = level, a.Handle, liauth.DaysLeft(c.ExpiresAt, now), c.ExpiresAt
			}
		}
		nav = append(nav, LINav{Initials: a.Initials, Label: label, Status: status})
	}
	var b *LIBanner
	if worst != "" {
		b = liBanner(name, worst, days, expAt)
	}
	if acct, _, exp, ok := s.st.AnyDraftAfterExpiry(ctx, now); ok {
		level := "14"
		if !exp.After(now) {
			level = "expired"
		}
		if b == nil || liauth.WorseBanner(level, b.Level) || b.Level == "" {
			when := exp.In(time.UTC)
			b = liBanner(acct, level, liauth.DaysLeft(exp, now), when)
		}
	}
	return b, nav
}

func liBanner(who, level string, days int, when time.Time) *LIBanner {
	action := "Renew"
	if level == "expired" {
		action = "Reconnect"
	}
	date := when.Format("Jan 2")
	text := "LinkedIn token for " + who + " expires in " + strconv.Itoa(days) + " days (" + date + "). Renew so scheduled posts are not blocked."
	if days == 1 {
		text = "LinkedIn token for " + who + " expires in 1 day (" + date + "). Renew so scheduled posts are not blocked."
	}
	if level == "expired" {
		text = "LinkedIn token for " + who + " expired on " + date + ". Scheduled LinkedIn drafts are held until you reconnect. X posts are not affected."
	}
	return &LIBanner{Level: level, Text: text, Action: action, Href: "/settings/accounts"}
}

type liRow struct {
	A       store.Account
	Slug    string
	Conn    *store.LIConn
	Health  string
	Days    int
	Meter   int
	Since   string
	Name    string
	Picture string
	Terms   []string
	Version string
	Stale   string
	After   int
	Spacing string
}

func (s *Server) liRows(r *http.Request) []liRow {
	if !s.cfg.LinkedInEnabled {
		return nil
	}
	ctx := r.Context()
	accts, _ := s.st.LIAccounts(ctx)
	conns, _ := s.st.LIConnections(ctx)
	now := s.st.Now()
	loc := s.zone(r)
	var rows []liRow
	for _, a := range accts {
		row := liRow{A: a, Slug: strings.TrimPrefix(a.Handle, "li:"), Name: a.Handle, Spacing: "12h", Version: liauth.DefaultVersion}
		row.Terms = s.st.BannedTerms(ctx, a.Handle)
		if s.li != nil && s.li.Cfg.Version != "" {
			row.Version = s.li.Cfg.Version
			row.Stale = liauth.VersionWarning(row.Version, now)
		}
		if c := conns[a.Handle]; c != nil {
			row.Conn = c
			row.Health = liauth.Health(c.Status, c.ExpiresAt, now)
			row.Days = liauth.DaysLeft(c.ExpiresAt, now)
			row.Since = c.ConnectedAt.In(loc).Format("Jan 2, 3:04 PM")
			row.Name = c.Name
			row.Picture = c.PictureURL
			row.After = s.st.DraftsAfterExpiry(ctx, a.Handle, c.ExpiresAt)
			left := c.ExpiresAt.Sub(now)
			if left < 0 {
				left = 0
			}
			row.Meter = int(float64(left) / float64(60*24*time.Hour) * 100)
			if row.Meter > 100 {
				row.Meter = 100
			}
			if row.Meter < 0 {
				row.Meter = 0
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func (s *Server) liConfigured() bool {
	return s.li != nil && s.li.Cfg.Enabled()
}

func (s *Server) liCallbackURL() string {
	if s.li != nil && s.li.Cfg.RedirectURL != "" {
		return s.li.Cfg.RedirectURL
	}
	return strings.TrimRight(s.cfg.BaseURL, "/") + liauth.CallbackPath
}

func (s *Server) liAccountAdd(w http.ResponseWriter, r *http.Request, u *store.User) {
	a, err := s.st.AddLinkedInAccount(r.Context(), r.PostFormValue("handle"))
	switch {
	case errors.Is(err, store.ErrBadLISlug), errors.Is(err, store.ErrLIAccountExists):
		s.showAccounts(w, r, u, http.StatusBadRequest, err.Error(), "")
		return
	case err != nil:
		s.internalError(w, err)
		return
	}
	s.log.Printf("linkedin account %s added", a.Handle)
	http.Redirect(w, r, accountsDone("li-added"), http.StatusSeeOther)
}

func (s *Server) liTerms(w http.ResponseWriter, r *http.Request, u *store.User) {
	h, ok := s.liSlug(w, r)
	if !ok {
		return
	}
	if err := s.st.SetBannedTerms(r.Context(), h, r.PostFormValue("terms")); err != nil {
		var ie *store.InputError
		if errors.As(err, &ie) {
			s.showAccounts(w, r, u, http.StatusBadRequest, ie.Msg, "")
			return
		}
		s.internalError(w, err)
		return
	}
	http.Redirect(w, r, accountsDone("li-terms"), http.StatusSeeOther)
}

func (s *Server) liSlug(w http.ResponseWriter, r *http.Request) (string, bool) {
	slug := strings.ToLower(r.PathValue("slug"))
	handle := "li:" + slug
	accts, _ := s.st.LIAccounts(r.Context())
	for _, a := range accts {
		if a.Handle == handle {
			return handle, true
		}
	}
	s.notFound(w, r)
	return "", false
}

func (s *Server) liConnect(w http.ResponseWriter, r *http.Request, u *store.User) {
	h, ok := s.liSlug(w, r)
	if !ok {
		return
	}
	if !s.liConfigured() {
		s.showAccounts(w, r, u, http.StatusServiceUnavailable, "Connecting is off: this server has no LinkedIn client id configured.", "")
		return
	}
	state, err := liauth.NewState()
	if err != nil {
		s.internalError(w, errors.New("linkedin connect: no randomness"))
		return
	}
	if err := s.st.SaveLIAuthState(r.Context(), state, sessionToken(r), h); err != nil {
		s.internalError(w, errors.New("linkedin connect: could not save state"))
		return
	}
	http.Redirect(w, r, s.li.AuthURL(state), http.StatusSeeOther)
}

func (s *Server) liCallback(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx := r.Context()
	q := r.URL.Query()
	fail := func(status int, msg string) { s.showAccounts(w, r, u, status, msg, "") }
	if !s.liConfigured() {
		fail(http.StatusServiceUnavailable, "Connecting is off: this server has no LinkedIn client id configured.")
		return
	}
	account, err := s.st.TakeLIAuthState(ctx, q.Get("state"), sessionToken(r))
	if err != nil {
		s.fail(r, "", "bad_li_oauth_state")
		fail(http.StatusBadRequest, store.ErrOAuthState.Error())
		return
	}
	if e := q.Get("error"); e != "" {
		msg := "LinkedIn did not authorize the connection."
		if e == "access_denied" {
			msg = "You cancelled at LinkedIn, so nothing was connected."
		}
		fail(http.StatusBadRequest, msg)
		return
	}
	code := q.Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "LinkedIn sent no authorization code. Press Connect again.")
		return
	}
	tok, err := s.li.Exchange(ctx, code)
	if err != nil {
		s.log.Printf("linkedin connect %s: %v", account, err)
		fail(http.StatusBadGateway, "LinkedIn refused the connection ("+liErrCode(err)+"). Press Connect again.")
		return
	}
	me, err := s.li.UserInfo(ctx, tok.Access)
	if err != nil {
		s.log.Printf("linkedin connect %s: %v", account, err)
		fail(http.StatusBadGateway, "LinkedIn issued a token but userinfo failed ("+liErrCode(err)+"). Nothing was saved. Press Connect again.")
		return
	}
	if err := s.st.SaveLIConnection(ctx, account, store.LIConn{
		PersonURN: me.URN, Name: me.Name, PictureURL: me.Picture, Scope: tok.Scope, ExpiresAt: tok.Expiry,
	}, store.LITokens{
		Access: tok.Access, Refresh: tok.Refresh, Expiry: tok.Expiry, RefreshExpiry: tok.RefreshExpiry, Scope: tok.Scope,
	}); err != nil {
		s.internalError(w, errors.New("linkedin connect: could not store tokens"))
		return
	}
	s.log.Printf("linkedin account %s connected (person %s)", account, me.URN)
	http.Redirect(w, r, accountsDone("li-connected"), http.StatusSeeOther)
}

func (s *Server) liDisconnect(w http.ResponseWriter, r *http.Request, u *store.User) {
	h, ok := s.liSlug(w, r)
	if !ok {
		return
	}
	if err := s.st.DeleteLIConnection(r.Context(), h); err != nil {
		s.internalError(w, errors.New("linkedin disconnect: could not delete tokens"))
		return
	}
	s.log.Printf("linkedin account %s disconnected", h)
	http.Redirect(w, r, accountsDone("li-disconnected"), http.StatusSeeOther)
}

func liErrCode(err error) string {
	var e *liauth.Error
	if errors.As(err, &e) {
		if e.Code != "" {
			return e.Code
		}
		return "HTTP " + itoaInt(e.Status)
	}
	return "network error"
}
