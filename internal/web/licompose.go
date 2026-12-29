package web

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/scott/xpost/internal/liauth"
	"github.com/scott/xpost/internal/liauth/little"
	"github.com/scott/xpost/internal/lilint"
	"github.com/scott/xpost/internal/store"
)

type liCompose struct {
	From, Back, BackLabel                     string
	Nonce                                     string
	Kinds                                     []composeKindTab
	Acct, Text, Vis, When, WhenDate, WhenTime string
	Alt, Doc, LinkURL, LinkTitle, LinkDesc    string
	Attach                                    string
	Media                                     *store.MediaRef
	Accounts                                  []store.Account
	Conn                                      *store.LIConn
	Health, Name                              string
	Days                                      int
	Blocks, Warns                             []string
	UTF, Left                                 int
	CanSchedule                               bool
	Msg                                       string
	RwAgents                                  []*agentView
	RwAgent                                   int64
	RwNote                                    string
}

func (s *Server) liComposePage(w http.ResponseWriter, r *http.Request, u *store.User, acct string) {
	v := s.liComposeFrom(r, acct)
	if q := r.URL.Query(); q.Get("day") != "" && v.Acct != "" {
		loc := s.zone(r)
		if day, err := time.ParseInLocation("2006-01-02", q.Get("day"), loc); err == nil {
			cand := time.Date(day.Year(), day.Month(), day.Day(), 8, 30, 0, 0, loc)
			if cand.After(s.st.Now()) {
				v.When = cand.Format("Mon, Jan 2 · 3:04 PM")
				v.WhenDate = cand.Format("2006-01-02")
				v.WhenTime = cand.Format("15:04")
			}
		}
	}
	s.renderLI(w, r, u, v, "")
}

func (s *Server) liComposeFrom(r *http.Request, acct string) liCompose {
	ctx := r.Context()
	loc := s.zone(r)
	from := "queue"
	if r.URL.Query().Get("from") == "schedule" || r.PostFormValue("from") == "schedule" {
		from = "schedule"
	}
	backHref, backLabel := composeOrigin(from)
	nonce := r.PostFormValue("nonce")
	if len(nonce) != 32 {
		nonce = newNonce()
	}
	rwAgents := s.rewriteAgents(r)
	rwAgent, _ := strconv.ParseInt(r.PostFormValue("rw_agent"), 10, 64)
	if rwAgent == 0 && len(rwAgents) > 0 {
		rwAgent = rwAgents[0].ID
	}
	v := liCompose{
		From:      from,
		Back:      backHref,
		BackLabel: backLabel,
		Nonce:     nonce,
		Kinds:     s.composeKinds(r, store.KindLinkedIn, from, r.URL.Query().Get("day")),
		Vis:       "PUBLIC",
		Attach:    "none",
		UTF:       0,
		Left:      little.MaxUnits,
		RwAgents:  rwAgents,
		RwAgent:   rwAgent,
		RwNote:    r.PostFormValue("rw_note"),
	}
	liAccts, _ := s.st.LIAccounts(ctx)
	v.Accounts = liAccts
	chosen := ""
	for _, a := range liAccts {
		if a.Handle == acct {
			chosen = a.Handle
		}
	}
	if chosen == "" && len(liAccts) > 0 {
		chosen = liAccts[0].Handle
	}
	v.Acct = chosen
	if chosen != "" {
		if conn, err := s.st.LIConnection(ctx, chosen); err == nil {
			v.Conn = conn
			v.Name = conn.Name
			v.Health = liauth.Health(conn.Status, conn.ExpiresAt, s.st.Now())
			v.Days = liauth.DaysLeft(conn.ExpiresAt, s.st.Now())
		}
		when := s.st.NextLinkedInSlot(ctx, chosen, s.st.Now(), 0, loc)
		if when.IsZero() {
			when = s.st.Now().In(loc).Add(24 * time.Hour)
		}
		v.When = when.In(loc).Format("Mon, Jan 2 · 3:04 PM")
		v.WhenDate = when.In(loc).Format("2006-01-02")
		v.WhenTime = when.In(loc).Format("15:04")
		v.CanSchedule = true
	}
	return v
}

func (s *Server) liComposeSubmit(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx := r.Context()
	loc := s.zone(r)
	acct := r.PostFormValue("account")
	v := s.liComposeFrom(r, acct)
	v.Text = strings.ReplaceAll(r.PostFormValue("text"), "\r\n", "\n")
	v.Vis = r.PostFormValue("visibility")
	if v.Vis != "CONNECTIONS" {
		v.Vis = "PUBLIC"
	}
	v.Alt = r.PostFormValue("alt")
	v.Doc = r.PostFormValue("doc_title")
	v.LinkURL = strings.TrimSpace(r.PostFormValue("article_url"))
	v.LinkTitle = r.PostFormValue("article_title")
	v.LinkDesc = r.PostFormValue("article_description")
	v.Attach = r.PostFormValue("attach")
	if v.Attach != "image" && v.Attach != "pdf" && v.Attach != "link" {
		v.Attach = "none"
	}
	if mid, _ := strconv.ParseInt(r.PostFormValue("media_id"), 10, 64); mid > 0 {
		ref := r.PostFormValue("media_ref")
		mime, _, _ := s.st.Media(ctx, ref)
		v.Media = &store.MediaRef{ID: mid, Ref: ref, Mime: mime, Alt: v.Alt}
	}
	if d := r.PostFormValue("date"); d != "" {
		v.WhenDate = d
	}
	if t := r.PostFormValue("time"); t != "" {
		v.WhenTime = t
	}
	when, err := time.ParseInLocation("2006-01-02 15:04", v.WhenDate+" "+v.WhenTime, loc)
	if err != nil {
		when = s.st.Now().In(loc).Add(24 * time.Hour)
	}
	v.When = when.Format("Mon, Jan 2 · 3:04 PM")
	if v.Attach == "image" || v.Attach == "pdf" {
		files, uerr := s.readUpload(r, "file")
		if uerr != nil {
			s.internalError(w, uerr)
			return
		}
		if len(files) > 0 {
			ref, mid, aerr := s.st.AddMedia(ctx, nil, files[0])
			if aerr != nil {
				v.Msg = aerr.Error()
				s.renderLI(w, r, u, v, v.Msg)
				return
			}
			mime, _, _ := s.st.Media(ctx, ref)
			v.Media = &store.MediaRef{ID: mid, Ref: ref, Mime: mime, Alt: v.Alt}
		}
	} else {
		v.Media = nil
	}
	op := r.PostFormValue("op")
	if op == "rmmedia" {
		v.Media = nil
		v.Attach = "none"
		s.renderLI(w, r, u, v, "")
		return
	}
	var media []store.MediaIn
	if v.Media != nil && (v.Attach == "image" || v.Attach == "pdf") {
		alt := v.Alt
		title := ""
		if v.Attach == "pdf" {
			alt = ""
			title = v.Doc
		}
		media = []store.MediaIn{{ID: v.Media.ID, Ref: v.Media.Ref, Alt: alt, Title: title}}
	}
	in := store.NewLinkedIn{
		Account: v.Acct, Text: v.Text, Visibility: v.Vis, ProposedAt: when, Loc: loc,
		Media: media, DocTitle: v.Doc, OwnerKey: v.Nonce,
	}
	if v.Attach == "link" && v.LinkURL != "" {
		in.ArticleURL, in.ArticleTitle, in.ArticleDesc = v.LinkURL, v.LinkTitle, v.LinkDesc
	}
	if v.Acct != "" {
		d := &store.Draft{
			Account: v.Acct, Network: store.NetworkLinkedIn, ScheduledAt: when,
			Parts: []store.Part{{Text: v.Text}},
			LI:    &store.LinkedInPost{DocTitle: v.Doc, ArticleURL: in.ArticleURL, ArticleTitle: in.ArticleTitle, ArticleDescription: in.ArticleDesc},
		}
		if v.Media != nil && (v.Attach == "image" || v.Attach == "pdf") {
			mime := v.Media.Mime
			if mime == "" {
				mime = "image/png"
				if v.Attach == "pdf" {
					mime = store.MimePDF
				}
			}
			d.Parts[0].Media = []store.MediaRef{{Mime: mime, Alt: v.Alt}}
		}
		for _, f := range s.st.DraftFindings(ctx, d, loc, false) {
			if f.Level == lilint.Block {
				v.Blocks = append(v.Blocks, f.Message)
			} else {
				v.Warns = append(v.Warns, f.Message)
			}
		}
	}
	v.UTF = little.UTF16Len(v.Text)
	v.Left = little.MaxUnits - v.UTF
	if v.Left < 0 {
		v.Left = 0
	}
	v.CanSchedule = v.Acct != "" && len(v.Blocks) == 0
	if op == "check" || op == "" {
		s.renderLI(w, r, u, v, v.Msg)
		return
	}
	if v.Acct == "" {
		s.renderLI(w, r, u, v, "Add a LinkedIn account in Settings > Accounts first.")
		return
	}
	approve := op == "schedule"
	expand := op == "expand"
	if approve && !v.CanSchedule {
		s.renderLI(w, r, u, v, "Fix the blocking issues to schedule. Save to queue keeps the draft.")
		return
	}
	d, _, cerr := s.st.CreateOwnerLinkedIn(ctx, u, in, approve)
	if cerr != nil {
		if le, ok := cerr.(*store.LILintError); ok {
			v.Blocks = nil
			for _, f := range le.Findings {
				if f.Level == lilint.Block {
					v.Blocks = append(v.Blocks, f.Message)
				}
			}
			v.CanSchedule = false
			s.renderLI(w, r, u, v, le.Error())
			return
		}
		v.Msg = cerr.Error()
		s.renderLI(w, r, u, v, v.Msg)
		return
	}
	if expand {
		s.sendExpandRewrite(w, r, u, d, v.RwAgent, v.RwNote, "/queue?kind=linkedin")
		return
	}
	if approve {
		http.Redirect(w, r, "/queue?kind=linkedin&status=approved&done=approved#d"+strconv.FormatInt(d.ID, 10), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/queue?kind=linkedin&done=drafted#d"+strconv.FormatInt(d.ID, 10), http.StatusSeeOther)
}

func (s *Server) renderLI(w http.ResponseWriter, r *http.Request, u *store.User, v liCompose, msg string) {
	if msg != "" {
		v.Msg = msg
	}
	p := s.newPage(r, u)
	p.Nav, p.Title, p.Back = v.From, "New post", v.Back
	p.Data = v
	status := http.StatusOK
	if len(v.Blocks) > 0 && r.Method == http.MethodPost && r.PostFormValue("op") == "schedule" {
		status = http.StatusUnprocessableEntity
	}
	s.render(w, status, "licompose", "app", p)
}
