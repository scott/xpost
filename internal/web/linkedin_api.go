package web

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/scott/xpost/internal/liauth/little"
	"github.com/scott/xpost/internal/lilint"
	"github.com/scott/xpost/internal/store"
)

func (in apiDraftIn) linkedInOnly() bool {
	return strings.TrimSpace(in.Text) != "" || strings.TrimSpace(in.Visibility) != "" || in.Image != nil || in.Document != nil || in.Link != nil
}

func (s *Server) apiLint(w http.ResponseWriter, err error) bool {
	var le *store.LILintError
	if !errors.As(err, &le) {
		return false
	}
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": le.Error(), "lint": liFindings(le.Findings)})
	return true
}

func liFindings(fs []lilint.Finding) []apiFinding {
	out := []apiFinding{}
	for _, f := range fs {
		out = append(out, apiFinding{Rule: f.Rule, Level: f.Level, Where: f.Where, Message: f.Message, Excerpt: f.Excerpt})
	}
	return out
}

func (s *Server) apiCreateLinkedIn(w http.ResponseWriter, r *http.Request, tok *store.AgentToken, in apiDraftIn) {
	if in.InReplyTo != "" || in.Original != nil || in.ReplySettings != "" {
		s.apiLint(w, &store.LILintError{Findings: []lilint.Finding{{
			Rule: lilint.RuleStructure, Level: lilint.Block, Where: "post",
			Message: "A LinkedIn post cannot be a reply.",
		}}})
		return
	}
	if in.Site != "" || in.Slug != "" || in.Title != "" || in.Description != "" || in.Tags != nil || in.Markdown != "" || in.Cover != nil {
		jsonError(w, http.StatusBadRequest, `site, slug, title, description, tags, markdown and cover are for kind "blog"`)
		return
	}
	text := in.Text
	var media []store.MediaIn
	switch {
	case len(in.Parts) > 1:
		s.apiLint(w, &store.LILintError{Findings: []lilint.Finding{{
			Rule: lilint.RuleStructure, Level: lilint.Block, Where: "post",
			Message: "A LinkedIn post is a single post. LinkedIn has no threads.",
		}}})
		return
	case len(in.Parts) == 1:
		if text != "" && in.Parts[0].Text != "" && in.Parts[0].Text != text {
			jsonError(w, http.StatusBadRequest, `send the post body as "text" or as one part, not two different texts`)
			return
		}
		if text == "" {
			text = in.Parts[0].Text
		}
		for _, m := range in.Parts[0].Media {
			media = append(media, store.MediaIn{Ref: m.Ref, Alt: m.Alt, Title: m.Title})
		}
	}
	if in.Image != nil {
		if len(media) > 0 || in.Document != nil {
			s.apiLint(w, &store.LILintError{Findings: []lilint.Finding{{
				Rule: lilint.RuleStructure, Level: lilint.Block, Where: "media",
				Message: "A LinkedIn post can have one image or one PDF, not more.",
			}}})
			return
		}
		media = []store.MediaIn{{Ref: in.Image.Ref, Alt: in.Image.Alt}}
	}
	if in.Document != nil {
		if len(media) > 0 {
			s.apiLint(w, &store.LILintError{Findings: []lilint.Finding{{
				Rule: lilint.RuleStructure, Level: lilint.Block, Where: "media",
				Message: "A LinkedIn post can have one image or one PDF, not more.",
			}}})
			return
		}
		media = []store.MediaIn{{Ref: in.Document.Ref, Title: in.Document.Title}}
	}
	nd := store.NewLinkedIn{
		Account: in.Account, Text: text, Visibility: in.Visibility, Media: media,
		Note: in.Note, IdempotencyKey: in.IdempotencyKey, Promotes: in.Promotes, PromoOffset: in.PromoOffset,
		Loc: s.zone(r),
	}
	if in.Document != nil {
		nd.DocTitle = in.Document.Title
	} else if len(media) == 1 && media[0].Title != "" {
		nd.DocTitle = media[0].Title
	}
	if in.Link != nil {
		nd.ArticleURL = in.Link.URL
		nd.ArticleTitle = in.Link.Title
		nd.ArticleDesc = in.Link.Description
		if in.Link.ThumbRef != "" {
			nd.Thumb = &store.MediaIn{Ref: in.Link.ThumbRef}
		}
	}
	if in.ProposedAt != "" {
		at, err := time.Parse(time.RFC3339, in.ProposedAt)
		if err != nil {
			jsonError(w, http.StatusBadRequest, "proposed_at must be RFC 3339, e.g. 2026-11-02T16:00:00Z")
			return
		}
		nd.ProposedAt = at
	}
	d, created, err := s.st.CreateLinkedInDraft(r.Context(), tok, nd)
	if s.apiLint(w, err) {
		return
	}
	if err != nil {
		s.apiStoreError(w, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	writeJSON(w, status, s.draftOut(r, d))
}

func (s *Server) liDraftOut(r *http.Request, d *store.Draft, o *apiDraftOut) {
	o.Kind = store.KindLinkedIn
	o.Promotes, o.PromoOffset = d.Promotes, d.PromoOffset
	if d.Status == store.StatusRejected {
		o.RejectReason = d.RejectReason
	}
	if d.Status != store.StatusPending && d.Status != store.StatusRejected {
		t := rfc(d.ScheduledAt)
		o.ScheduledAt = &t
	}
	text := ""
	for _, p := range d.Parts {
		po := apiPartOut{Text: p.Text, Weighted: little.UTF16Len(p.Text), Media: []apiMedia{}}
		text = p.Text
		for _, m := range p.Media {
			item := apiMedia{Ref: m.Ref, Alt: m.Alt}
			if m.Mime == store.MimePDF && d.LI != nil {
				item.Title = d.LI.DocTitle
			}
			po.Media = append(po.Media, item)
		}
		o.Parts = append(o.Parts, po)
	}
	fs := s.st.DraftFindings(r.Context(), d, s.zone(r), false)
	var warns, blocks []lilint.Finding
	for _, f := range fs {
		if f.Level == lilint.Block {
			blocks = append(blocks, f)
		} else {
			warns = append(warns, f)
		}
	}
	o.Warnings = liFindings(warns)
	o.Lint = liFindings(append(blocks, warns...))
	li := &apiLIOut{Limit: little.MaxUnits}
	if d.LI != nil {
		li.Visibility = d.LI.Visibility
		li.DocTitle = d.LI.DocTitle
		if d.LI.ArticleURL != "" {
			art := &apiArticleOut{URL: d.LI.ArticleURL, Title: d.LI.ArticleTitle, Description: d.LI.ArticleDescription}
			if d.LI.Thumb != nil {
				art.ThumbRef = d.LI.Thumb.Ref
			}
			li.Article = art
		}
	}
	plain, esc := lilint.LengthText(text, s.st.BlogURLFor(r.Context(), d.Promotes, text))
	li.UTF16, li.UTF16Escaped = little.UTF16Len(plain), little.UTF16Len(esc)
	o.LinkedIn = li
	if d.Status == store.StatusPosted || d.Status == store.StatusFailed {
		if entries, err := s.st.PostLog(r.Context(), time.Unix(0, 0), "", 1000); err == nil {
			for i := len(entries) - 1; i >= 0; i-- {
				if e := entries[i]; e.DraftID == d.ID && e.Status == store.LogPosted {
					o.Posts = append(o.Posts, apiPost{Part: e.Part, PostID: e.PostID, URL: e.URL})
				}
			}
		}
	}
}
