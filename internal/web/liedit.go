package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/scott/xpost/internal/liauth"
	"github.com/scott/xpost/internal/liauth/little"
	"github.com/scott/xpost/internal/lilint"
	"github.com/scott/xpost/internal/store"
)

// liEditState holds the LinkedIn edit form fields across no-JS round trips.
type liEditState struct {
	Text         string
	Vis          string
	Media        *store.MediaRef
	DocTitle     string
	ArticleURL   string
	ArticleTitle string
	ArticleDesc  string
	Thumb        *store.MediaRef
}

func liEditFromDraft(d *store.Draft) liEditState {
	st := liEditState{Vis: "PUBLIC"}
	if len(d.Parts) > 0 {
		st.Text = d.Parts[0].Text
		if len(d.Parts[0].Media) > 0 {
			m := d.Parts[0].Media[0]
			st.Media = &m
		}
	}
	if d.LI != nil {
		if d.LI.Visibility == "CONNECTIONS" {
			st.Vis = "CONNECTIONS"
		}
		st.DocTitle = d.LI.DocTitle
		st.ArticleURL = d.LI.ArticleURL
		st.ArticleTitle = d.LI.ArticleTitle
		st.ArticleDesc = d.LI.ArticleDescription
		if d.LI.Thumb != nil {
			th := *d.LI.Thumb
			st.Thumb = &th
		}
	}
	return st
}

func (s *Server) liEditFromForm(ctx context.Context, r *http.Request) liEditState {
	vis := r.PostFormValue("visibility")
	if vis != "CONNECTIONS" {
		vis = "PUBLIC"
	}
	st := liEditState{
		Text:         strings.ReplaceAll(r.PostFormValue("text"), "\r\n", "\n"),
		Vis:          vis,
		DocTitle:     r.PostFormValue("doc_title"),
		ArticleURL:   strings.TrimSpace(r.PostFormValue("article_url")),
		ArticleTitle: r.PostFormValue("article_title"),
		ArticleDesc:  r.PostFormValue("article_description"),
	}
	if mid, _ := strconv.ParseInt(r.PostFormValue("media_id"), 10, 64); mid > 0 {
		ref := r.PostFormValue("media_ref")
		mime, _, _ := s.st.Media(ctx, ref)
		alt := r.PostFormValue("alt")
		if mime == store.MimePDF {
			alt = ""
		}
		st.Media = &store.MediaRef{ID: mid, Ref: ref, Mime: mime, Alt: alt}
	}
	if tid, _ := strconv.ParseInt(r.PostFormValue("thumb_id"), 10, 64); tid > 0 {
		ref := r.PostFormValue("thumb_ref")
		mime, _, _ := s.st.Media(ctx, ref)
		st.Thumb = &store.MediaRef{ID: tid, Ref: ref, Mime: mime}
	}
	return st
}

func (s *Server) showLIEdit(w http.ResponseWriter, r *http.Request, u *store.User, d *store.Draft, st liEditState, at time.Time, status int, msg string, stale bool) {
	seq := s.liveSeqNow(r)
	ctx := r.Context()
	loc := s.zone(r)
	editable := d.Status == store.StatusPending || d.Status == store.StatusApproved

	working := &store.Draft{
		ID:          d.ID,
		Account:     d.Account,
		Network:     store.NetworkLinkedIn,
		Status:      d.Status,
		ScheduledAt: at,
		Promotes:    d.Promotes,
		Parts:       []store.Part{{Text: st.Text}},
		LI: &store.LinkedInPost{
			Visibility:         st.Vis,
			DocTitle:           st.DocTitle,
			ArticleURL:         st.ArticleURL,
			ArticleTitle:       st.ArticleTitle,
			ArticleDescription: st.ArticleDesc,
		},
	}
	if st.Media != nil {
		working.Parts[0].Media = []store.MediaRef{*st.Media}
	}
	if st.Thumb != nil {
		working.LI.ThumbID = st.Thumb.ID
		working.LI.Thumb = st.Thumb
	}

	var blocks, warns []string
	var nextSlot, nextDate, nextClock string
	for _, f := range s.st.DraftFindings(ctx, working, loc, editable) {
		if f.Level == lilint.Block {
			blocks = append(blocks, f.Message)
			continue
		}
		warns = append(warns, f.Message)
		if f.Rule == lilint.RuleSpacing && nextSlot == "" {
			if mv := s.st.NextLinkedInSlot(ctx, d.Account, s.st.Now(), d.ID, loc); !mv.IsZero() {
				ml := mv.In(loc)
				nextSlot = ml.Format("Mon, Jan 2 · 3:04 PM")
				nextDate, nextClock = ml.Format("2006-01-02"), ml.Format("15:04")
			}
		}
	}

	utf := little.UTF16Len(st.Text)
	over := 0
	left := little.MaxUnits - utf
	if left < 0 {
		over = -left
		left = 0
	}
	ring := min(100, utf*100/little.MaxUnits)

	var conn *store.LIConn
	var connName, health string
	var days int
	if c, err := s.st.LIConnection(ctx, d.Account); err == nil {
		conn = c
		connName = c.Name
		health = liauth.Health(c.Status, c.ExpiresAt, s.st.Now())
		days = liauth.DaysLeft(c.ExpiresAt, s.st.Now())
	}

	events, _ := s.st.Events(ctx, d.ID)
	type evView struct{ Who, What, At string }
	var evs []evView
	for _, e := range events {
		who := e.Actor
		if a, ok := strings.CutPrefix(who, "agent:"); ok {
			who = a
		}
		what := strings.ToUpper(e.Kind[:1]) + e.Kind[1:]
		if e.Detail != "" && e.Kind == "rejected" {
			what += ": " + e.Detail
		}
		evs = append(evs, evView{Who: who, What: what, At: e.At.In(loc).Format("Jan 2, 3:04 PM")})
	}

	isPDF := st.Media != nil && st.Media.Mime == store.MimePDF
	isImage := st.Media != nil && !isPDF
	hasArticle := st.ArticleURL != "" || st.ArticleTitle != "" || st.ArticleDesc != "" || st.Thumb != nil

	accts := s.accountMap(r)
	rwAgents := s.editRewriteAgents(r, d)
	p := s.newPage(r, u)
	p.Nav, p.Title, p.Back = "queue", "Edit draft", "/queue"
	p.Error = msg
	p.Data = map[string]any{
		"D": d, "Acct": accts[d.Account], "Text": st.Text, "Vis": st.Vis,
		"Media": st.Media, "IsPDF": isPDF, "IsImage": isImage, "DocTitle": st.DocTitle,
		"ArticleURL": st.ArticleURL, "ArticleTitle": st.ArticleTitle, "ArticleDesc": st.ArticleDesc,
		"Thumb": st.Thumb, "HasArticle": hasArticle,
		"UTF": utf, "Left": left, "Over": over, "Ring": ring, "Limit": little.MaxUnits,
		"Blocks": blocks, "Warns": warns,
		"When": s.when(at, loc), "Orig": s.when(d.ScheduledAt, loc), "ZoneName": loc.String(),
		"NextSlot": nextSlot, "NextDate": nextDate, "NextClock": nextClock,
		"Conn": conn, "ConnName": connName, "Health": health, "Days": days,
		"Events": evs, "Editable": editable, "Approved": d.Status == store.StatusApproved,
		"Deletable": d.Status != store.StatusPosting && d.Status != store.StatusPosted,
		"V":         d.Version,
		"RwAgents":  rwAgents, "RwNote": r.PostFormValue("rw_note"),
	}
	if v := formVersion(r); r.Method == http.MethodPost && v > 0 && !stale {
		p.Data.(map[string]any)["V"] = v
	}
	setLive(r, p, status, "draft", seq)
	p.LiveDraft, p.LiveV = d.ID, d.Version
	s.render(w, status, "liedit", "app", p)
}

func (s *Server) liEditSubmit(w http.ResponseWriter, r *http.Request, u *store.User, d *store.Draft) {
	ctx := r.Context()
	if d.Status != store.StatusPending && d.Status != store.StatusApproved {
		s.showLIEdit(w, r, u, d, liEditFromDraft(d), d.ScheduledAt, http.StatusConflict, "This draft can't be edited in its current state.", false)
		return
	}
	loc := s.zone(r)
	st := s.liEditFromForm(ctx, r)
	op := r.PostFormValue("op")

	date, clock := r.PostFormValue("date"), r.PostFormValue("time")
	if op == "useslot" {
		if nd, nt := r.PostFormValue("next_date"), r.PostFormValue("next_time"); nd != "" && nt != "" {
			date, clock = nd, nt
		}
	}
	at, perr := parseWhen(date, clock, loc)
	if perr != nil {
		at = d.ScheduledAt
	}

	msg := ""
	// Handle new attachment upload (image or PDF).
	if files, uerr := s.readUpload(r, "file"); uerr != nil {
		s.internalError(w, uerr)
		return
	} else if len(files) > 0 {
		if st.Media != nil {
			msg = "Remove the current attachment before uploading another."
		} else {
			ref, mid, aerr := s.st.AddMedia(ctx, nil, files[0])
			if aerr != nil {
				code, m := reviewError(aerr)
				if code == 0 {
					s.internalError(w, aerr)
					return
				}
				msg = m
			} else {
				mime, _, _ := s.st.Media(ctx, ref)
				alt := r.PostFormValue("alt")
				if mime == store.MimePDF {
					alt = ""
				}
				st.Media = &store.MediaRef{ID: mid, Ref: ref, Mime: mime, Alt: alt}
			}
		}
	}

	// Handle new link-card thumbnail upload.
	if files, uerr := s.readUpload(r, "thumb_file"); uerr != nil {
		s.internalError(w, uerr)
		return
	} else if len(files) > 0 {
		ref, tid, aerr := s.st.AddMedia(ctx, nil, files[0])
		if aerr != nil {
			code, m := reviewError(aerr)
			if code == 0 {
				s.internalError(w, aerr)
				return
			}
			msg = m
		} else {
			mime, _, _ := s.st.Media(ctx, ref)
			st.Thumb = &store.MediaRef{ID: tid, Ref: ref, Mime: mime}
		}
	}

	switch op {
	case "rmmedia":
		if st.Media != nil && st.Media.Mime == store.MimePDF {
			st.DocTitle = ""
		}
		st.Media = nil
	case "rmthumb":
		st.Thumb = nil
	case "rmarticle":
		st.ArticleURL, st.ArticleTitle, st.ArticleDesc = "", "", ""
		st.Thumb = nil
	case "save", "approve", "expand":
		if msg != "" {
			s.showLIEdit(w, r, u, d, st, at, http.StatusBadRequest, msg, false)
			return
		}
		if perr != nil {
			s.showLIEdit(w, r, u, d, st, at, http.StatusBadRequest, "Pick a date and a time.", false)
			return
		}
		part := store.PartIn{Text: st.Text}
		if st.Media != nil {
			part.Media = []store.MediaIn{{ID: st.Media.ID, Alt: st.Media.Alt}}
		}
		e := store.Edit{
			Parts:        []store.PartIn{part},
			When:         at,
			Visibility:   st.Vis,
			DocTitle:     st.DocTitle,
			ArticleURL:   st.ArticleURL,
			ArticleTitle: st.ArticleTitle,
			ArticleDesc:  st.ArticleDesc,
			ClearArticle: st.ArticleURL == "" && st.ArticleTitle == "" && st.ArticleDesc == "",
		}
		if st.Thumb != nil {
			e.ThumbID = st.Thumb.ID
		} else {
			e.ClearThumb = true
		}
		var next int64
		if op == "approve" {
			next = s.nextPending(ctx, back(r), d.ID)
		}
		err := s.st.Save(ctx, u, d.ID, formVersion(r), e, op == "approve")
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				s.notFound(w, r)
				return
			}
			code, m := reviewError(err)
			if code == 0 {
				s.internalError(w, err)
				return
			}
			stale := false
			if fresh, e2 := s.st.Draft(ctx, d.ID); e2 == nil && errors.Is(err, store.ErrStale) {
				d, st, at, stale = fresh, liEditFromDraft(fresh), fresh.ScheduledAt, true
				m = "This draft changed since you opened it. This is the current version; make your edit again."
			}
			s.showLIEdit(w, r, u, d, st, at, code, m, stale)
			return
		}
		if op == "expand" {
			fresh, err := s.st.Draft(ctx, d.ID)
			if err != nil {
				s.internalError(w, err)
				return
			}
			agentID, _ := strconv.ParseInt(r.PostFormValue("rw_agent"), 10, 64)
			s.sendExpandRewrite(w, r, u, fresh, agentID, r.PostFormValue("rw_note"), "/queue?kind=linkedin")
			return
		}
		flash := "saved"
		switch {
		case op == "approve":
			if fresh, e := s.st.Draft(ctx, d.ID); e == nil {
				http.Redirect(w, r, s.approvedLanding(ctx, r, fresh, next), http.StatusSeeOther)
				return
			}
			flash = "approved"
		case d.Status == store.StatusApproved:
			flash = "pending"
		}
		http.Redirect(w, r, withFlash("/queue", flash), http.StatusSeeOther)
		return
	}
	s.showLIEdit(w, r, u, d, st, at, http.StatusOK, msg, false)
}
