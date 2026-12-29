package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/scott/xpost/internal/blogtext"
	"github.com/scott/xpost/internal/store"
)

// Blog composer (/compose?kind=blog): lets the owner write a new blog post
// (or rough notes to expand with a rewrite agent), save it as a draft,
// send it to an agent to expand/rewrite, or schedule it directly when the
// blog is tested and lint passes.

type blogComposeState struct {
	From        string
	Nonce       string
	BlogID      int64
	Title       string
	Description string
	Slug        string
	Tags        string
	Markdown    string
	Cover       *store.MediaRef
	CoverAlt    string
	Date        string
	Clock       string
	Preview     bool
	RwAgent     int64
	RwNote      string
}

type blogOpt struct {
	*store.Blog
	On bool
}

type blogComposeView struct {
	St        *blogComposeState
	Kinds     []composeKindTab
	Back      string
	BackLabel string
	Blogs     []blogOpt
	Blog      *store.Blog
	BV        *blogView
	When      whenView
	Body      any // template.HTML when Preview is true
	UTCNote   string
	ZoneName  string
	CanSched  bool
	SchedWhy  string
	RwAgents  []*agentView
	RwAgent   int64
	RwNote    string
}

func (s *Server) blogComposePage(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx := r.Context()
	q := r.URL.Query()
	loc := s.zone(r)
	blogs, _ := s.st.Blogs(ctx)
	st := &blogComposeState{From: "queue", Nonce: newNonce()}
	if q.Get("from") == "schedule" {
		st.From = "schedule"
	}
	if len(blogs) > 0 {
		b := blogs[0]
		if id, err := strconv.ParseInt(q.Get("blog"), 10, 64); err == nil {
			for _, x := range blogs {
				if x.ID == id {
					b = x
				}
			}
		}
		st.BlogID = b.ID
		at := store.DefaultPublishAt(s.st.Now(), b.PublishClock, b.Location(loc))
		if day, err := time.ParseInLocation("2006-01-02", q.Get("day"), loc); err == nil {
			if t, err := time.Parse("15:04", b.PublishClock); err == nil {
				cand := time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, b.Location(loc))
				if cand.After(s.st.Now()) {
					at = cand
				}
			}
		}
		when := s.when(at, loc)
		st.Date, st.Clock = when.Date, when.Clock
	}
	s.showBlogCompose(w, r, u, st, http.StatusOK, "")
}

func (s *Server) blogComposeFromForm(r *http.Request) *blogComposeState {
	ctx := r.Context()
	line := strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace
	st := &blogComposeState{
		From:        "queue",
		Nonce:       r.PostFormValue("nonce"),
		Title:       line(r.PostFormValue("title")),
		Description: line(r.PostFormValue("description")),
		Slug:        strings.TrimPrefix(strings.TrimSpace(r.PostFormValue("slug")), "/"),
		Tags:        r.PostFormValue("tags"),
		Markdown:    strings.ReplaceAll(r.PostFormValue("markdown"), "\r\n", "\n"),
		CoverAlt:    r.PostFormValue("cover_alt"),
		Date:        r.PostFormValue("date"),
		Clock:       r.PostFormValue("time"),
		RwNote:      r.PostFormValue("rw_note"),
	}
	if r.PostFormValue("from") == "schedule" {
		st.From = "schedule"
	}
	if len(st.Nonce) != 32 {
		st.Nonce = newNonce()
	}
	st.BlogID, _ = strconv.ParseInt(r.PostFormValue("blog_id"), 10, 64)
	st.RwAgent, _ = strconv.ParseInt(r.PostFormValue("rw_agent"), 10, 64)
	if cid, _ := strconv.ParseInt(r.PostFormValue("cover_id"), 10, 64); cid > 0 {
		ref := r.PostFormValue("cover_ref")
		mime, _, _ := s.st.Media(ctx, ref)
		st.Cover = &store.MediaRef{ID: cid, Ref: ref, Mime: mime, Alt: st.CoverAlt}
	}
	return st
}

func (s *Server) blogComposeSubmit(w http.ResponseWriter, r *http.Request, u *store.User) {
	ctx := r.Context()
	loc := s.zone(r)
	st := s.blogComposeFromForm(r)
	blogs, _ := s.st.Blogs(ctx)
	var chosen *store.Blog
	for _, b := range blogs {
		if b.ID == st.BlogID {
			chosen = b
		}
	}
	if chosen == nil && len(blogs) > 0 {
		chosen = blogs[0]
		st.BlogID = chosen.ID
	}
	msg := ""
	// Cover upload first, so it survives check/preview/draft/expand.
	if files, err := s.readUpload(r, "cover_file"); err != nil {
		s.internalError(w, err)
		return
	} else if len(files) > 0 {
		ref, mid, err := s.st.AddMedia(ctx, nil, files[0])
		if err != nil {
			code, m := reviewError(err)
			if code == 0 {
				s.internalError(w, err)
				return
			}
			msg = m
		} else if err := s.st.RejectPDFThumb(ctx, mid); err != nil {
			code, m := reviewError(err)
			if code == 0 {
				s.internalError(w, err)
				return
			}
			msg = m
		} else {
			mime, _, _ := s.st.Media(ctx, ref)
			st.Cover = &store.MediaRef{ID: mid, Ref: ref, Mime: mime, Alt: st.CoverAlt}
		}
	}

	op := r.PostFormValue("op")
	switch op {
	case "rmcover":
		st.Cover = nil
		st.CoverAlt = ""
		s.showBlogCompose(w, r, u, st, http.StatusOK, msg)
		return
	case "preview", "write":
		st.Preview = op == "preview"
		s.showBlogCompose(w, r, u, st, http.StatusOK, msg)
		return
	case "check", "":
		s.showBlogCompose(w, r, u, st, http.StatusOK, msg)
		return
	case "draft", "schedule", "expand":
		if msg != "" {
			s.showBlogCompose(w, r, u, st, http.StatusBadRequest, msg)
			return
		}
		if chosen == nil {
			s.showBlogCompose(w, r, u, st, http.StatusBadRequest, "Add a blog in Settings > Blogs first.")
			return
		}
		when, werr := parseWhen(st.Date, st.Clock, loc)
		if werr != nil {
			if op == "schedule" {
				s.showBlogCompose(w, r, u, st, http.StatusBadRequest, "Pick a date and a time.")
				return
			}
			when = store.DefaultPublishAt(s.st.Now(), chosen.PublishClock, chosen.Location(loc))
		}
		ob := store.OwnerBlogDraft{
			BlogID:      chosen.ID,
			Slug:        st.Slug,
			Title:       st.Title,
			Description: st.Description,
			Tags:        splitTags(st.Tags),
			Markdown:    st.Markdown,
			When:        when,
			Key:         st.Nonce,
		}
		if st.Cover != nil {
			ob.Cover = &store.MediaIn{ID: st.Cover.ID, Alt: st.CoverAlt}
		}
		approve := op == "schedule"
		d, _, err := s.st.CreateOwnerBlogDraft(ctx, u, ob, approve, loc)
		if err != nil {
			var le *store.LintError
			if errors.As(err, &le) {
				s.showBlogCompose(w, r, u, st, http.StatusUnprocessableEntity, le.Error())
				return
			}
			code, m := reviewError(err)
			if code == 0 {
				s.internalError(w, err)
				return
			}
			s.showBlogCompose(w, r, u, st, code, m)
			return
		}
		if op == "expand" {
			s.sendExpandRewrite(w, r, u, d, st.RwAgent, st.RwNote, "/queue?kind=blog")
			return
		}
		if approve {
			http.Redirect(w, r, "/queue?kind=blog&status=approved&done=approved#d"+strconv.FormatInt(d.ID, 10), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/queue?kind=blog&done=drafted#d"+strconv.FormatInt(d.ID, 10), http.StatusSeeOther)
		return
	}
	s.showBlogCompose(w, r, u, st, http.StatusOK, msg)
}

func (s *Server) showBlogCompose(w http.ResponseWriter, r *http.Request, u *store.User, st *blogComposeState, status int, msg string) {
	ctx := r.Context()
	loc := s.zone(r)
	blogs, _ := s.st.Blogs(ctx)
	backHref, backLabel := composeOrigin(st.From)
	rwAgents := s.rewriteAgents(r)
	rwAgent := st.RwAgent
	if rwAgent == 0 && len(rwAgents) > 0 {
		rwAgent = rwAgents[0].ID
	}
	v := &blogComposeView{
		St:        st,
		Kinds:     s.composeKinds(r, store.KindBlog, st.From, r.URL.Query().Get("day")),
		Back:      backHref,
		BackLabel: backLabel,
		ZoneName:  loc.String(),
		RwAgents:  rwAgents,
		RwAgent:   rwAgent,
		RwNote:    st.RwNote,
	}
	var chosen *store.Blog
	for _, b := range blogs {
		on := b.ID == st.BlogID
		if on {
			chosen = b
		}
		v.Blogs = append(v.Blogs, blogOpt{Blog: b, On: on})
	}
	if chosen == nil && len(blogs) > 0 {
		chosen = blogs[0]
		st.BlogID = chosen.ID
		v.Blogs[0].On = true
	}
	v.Blog = chosen
	if chosen != nil {
		when, werr := parseWhen(st.Date, st.Clock, loc)
		if werr != nil {
			when = store.DefaultPublishAt(s.st.Now(), chosen.PublishClock, chosen.Location(loc))
			wv := s.when(when, loc)
			st.Date, st.Clock = wv.Date, wv.Clock
		}
		v.When = s.when(when, loc)
		if chosen.Method == store.MethodAPI {
			at := when.In(loc)
			v.UTCNote = loc.String() + " (" + at.Format("MST") + "). " + chosen.Name + " date: " + when.UTC().Format("2006-01-02") + " (UTC day)."
			if at.Format("2006-01-02") != when.UTC().Format("2006-01-02") {
				v.UTCNote += " That is the next UTC day."
			}
		}
		post := &store.BlogPost{
			BlogID:      chosen.ID,
			Slug:        st.Slug,
			Title:       st.Title,
			Description: st.Description,
			Tags:        splitTags(st.Tags),
			Markdown:    st.Markdown,
			Cover:       st.Cover,
		}
		if post.Cover != nil {
			c := *post.Cover
			c.Alt = st.CoverAlt
			post.Cover = &c
		}
		fakeDraft := &store.Draft{
			Kind:        store.KindBlog,
			Network:     store.NetworkBlog,
			Account:     chosen.Account,
			Status:      store.StatusPending,
			ScheduledAt: when,
			Post:        post,
		}
		v.BV = s.blogView(r, fakeDraft, loc)
		v.Body = blogtext.Render(st.Markdown)
		switch {
		case !chosen.Ready():
			v.SchedWhy = chosen.Name + " cannot publish until its last test passes. Save as draft instead."
		case v.BV.NErr > 0:
			v.SchedWhy = v.BV.Off
		case chosen.CoverAltRequired && (post.Cover == nil || strings.TrimSpace(post.Cover.Alt) == ""):
			v.SchedWhy = chosen.Name + " needs a cover with alt text."
		default:
			v.CanSched = true
		}
	}
	p := s.newPage(r, u)
	p.Nav, p.Title, p.Back = st.From, "New post", backHref
	p.Error = msg
	p.Data = v
	s.render(w, status, "blogcompose", "app", p)
}
