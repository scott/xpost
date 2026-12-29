package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/scott/xpost/internal/liauth"
	"github.com/scott/xpost/internal/liauth/little"
	"github.com/scott/xpost/internal/lilint"
	"github.com/scott/xpost/internal/store"
)

type liCompose struct {
	Acct, Text, Vis, When, WhenDate, WhenTime string
	Alt, Doc, LinkURL, LinkTitle, LinkDesc    string
	Attach                                    string
	Accounts                                  []store.Account
	Conn                                      *store.LIConn
	Health, Name                              string
	Days                                      int
	Blocks, Warns                             []string
	UTF, Left                                 int
	CanSchedule                               bool
	Msg                                       string
}

func (s *Server) liComposePage(w http.ResponseWriter, r *http.Request, u *store.User, acct string) {
	s.renderLI(w, r, u, s.liComposeFrom(r, acct), "")
}

func (s *Server) liComposeFrom(r *http.Request, acct string) liCompose {
	ctx := r.Context()
	loc := s.zone(r)
	v := liCompose{Acct: acct, Vis: "PUBLIC", Attach: "none", UTF: 0, Left: little.MaxUnits}
	v.Accounts, _ = s.st.Accounts(ctx)
	if li, err := s.st.LIAccounts(ctx); err == nil {
		v.Accounts = append(v.Accounts, li...)
	}
	if conn, err := s.st.LIConnection(ctx, acct); err == nil {
		v.Conn = conn
		v.Name = conn.Name
		v.Health = liauth.Health(conn.Status, conn.ExpiresAt, s.st.Now())
		v.Days = liauth.DaysLeft(conn.ExpiresAt, s.st.Now())
	}
	when := s.st.NextLinkedInSlot(ctx, acct, s.st.Now(), 0, loc)
	if when.IsZero() {
		when = s.st.Now().In(loc).Add(24 * time.Hour)
	}
	v.When = when.In(loc).Format("Mon, Jan 2 · 3:04 PM")
	v.WhenDate = when.In(loc).Format("2006-01-02")
	v.WhenTime = when.In(loc).Format("15:04")
	v.CanSchedule = true
	return v
}

func (s *Server) liComposeSubmit(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx := r.Context()
	loc := s.zone(r)
	acct := r.PostFormValue("account")
	v := s.liComposeFrom(r, acct)
	v.Text = r.PostFormValue("text")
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
	var media []store.MediaIn
	if v.Attach == "image" || v.Attach == "pdf" {
		files, uerr := s.readUpload(r, "file")
		if uerr != nil {
			s.internalError(w, uerr)
			return
		}
		if len(files) > 0 {
			ref, _, aerr := s.st.AddMedia(ctx, nil, files[0])
			if aerr != nil {
				v.Msg = aerr.Error()
				s.renderLI(w, r, u, v, v.Msg)
				return
			}
			alt := v.Alt
			title := ""
			if v.Attach == "pdf" {
				alt = ""
				title = v.Doc
			}
			media = []store.MediaIn{{Ref: ref, Alt: alt, Title: title}}
		}
	}
	in := store.NewLinkedIn{
		Account: acct, Text: v.Text, Visibility: v.Vis, ProposedAt: when, Loc: loc,
		Media: media, DocTitle: v.Doc,
	}
	if v.Attach == "link" && v.LinkURL != "" {
		in.ArticleURL, in.ArticleTitle, in.ArticleDesc = v.LinkURL, v.LinkTitle, v.LinkDesc
	}
	d := &store.Draft{
		Account: acct, Network: store.NetworkLinkedIn, ScheduledAt: when,
		Parts: []store.Part{{Text: v.Text}},
		LI:    &store.LinkedInPost{DocTitle: v.Doc, ArticleURL: in.ArticleURL, ArticleTitle: in.ArticleTitle, ArticleDescription: in.ArticleDesc},
	}
	if len(media) > 0 {
		mime := "image/png"
		if v.Attach == "pdf" {
			mime = "application/pdf"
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
	v.UTF = little.UTF16Len(v.Text)
	v.Left = little.MaxUnits - v.UTF
	if v.Left < 0 {
		v.Left = 0
	}
	v.CanSchedule = len(v.Blocks) == 0
	op := r.PostFormValue("op")
	if op == "check" || op == "" {
		s.renderLI(w, r, u, v, v.Msg)
		return
	}
	approve := op == "schedule"
	if approve && !v.CanSchedule {
		s.renderLI(w, r, u, v, "Fix the blocking issues to schedule. Save to queue keeps the draft.")
		return
	}
	_, _, cerr := s.st.CreateOwnerLinkedIn(ctx, u, in, approve)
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
	http.Redirect(w, r, "/queue", http.StatusSeeOther)
}

func (s *Server) renderLI(w http.ResponseWriter, r *http.Request, u *store.User, v liCompose, msg string) {
	if msg != "" {
		v.Msg = msg
	}
	p := s.newPage(r, u)
	p.Nav, p.Title = "compose", "New post"
	p.Data = v
	status := http.StatusOK
	if len(v.Blocks) > 0 && r.Method == http.MethodPost && r.PostFormValue("op") == "schedule" {
		status = http.StatusUnprocessableEntity
	}
	s.render(w, status, "licompose", "app", p)
}
