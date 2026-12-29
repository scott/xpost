package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/scott/xpost/internal/lilint"
)

// KindLinkedIn is the API and queue kind. The row stays kind 'x' with
// network 'linkedin', the same way a reply stays kind 'x'.
const KindLinkedIn = "linkedin"

// DefaultLIClock is the morning time used when a LinkedIn draft names no time.
const DefaultLIClock = "08:30"

// LinkedInPost is the LinkedIn half of a draft. The body is Parts[0].
type LinkedInPost struct {
	Visibility         string
	DocTitle           string
	ArticleURL         string
	ArticleTitle       string
	ArticleDescription string
	ThumbID            int64
	Thumb              *MediaRef
}

// IsLinkedIn reports whether the draft posts to LinkedIn.
func (d *Draft) IsLinkedIn() bool { return d != nil && d.Network == NetworkLinkedIn }

// NewLinkedIn is an agent's or the owner's LinkedIn proposal.
type NewLinkedIn struct {
	Account        string
	Text           string
	Visibility     string
	Media          []MediaIn // at most one image or one PDF
	DocTitle       string
	ArticleURL     string
	ArticleTitle   string
	ArticleDesc    string
	Thumb          *MediaIn
	ProposedAt     time.Time // zero: the next clear morning slot
	Note           string
	IdempotencyKey string
	OwnerKey       string // set for the owner composer; IdempotencyKey is the agent's
	Promotes       int64
	PromoOffset    *int
	Loc            *time.Location
}

// LILintError is a blocking LinkedIn lint. The API returns it as HTTP 422.
type LILintError struct{ Findings []lilint.Finding }

func (e *LILintError) Error() string {
	n := 0
	for _, f := range e.Findings {
		if f.Level == lilint.Block {
			n++
		}
	}
	if n == 1 {
		for _, f := range e.Findings {
			if f.Level == lilint.Block {
				return f.Message
			}
		}
	}
	if n == 0 {
		return "LinkedIn lint failed."
	}
	return fmt.Sprintf("%d blocking issues. Fix them to schedule.", n)
}

// CreateLinkedInDraft stores an agent's proposal. Blocking lint is a
// *LILintError. An idempotency key already used by this token returns the
// existing draft and created=false.
func (s *Store) CreateLinkedInDraft(ctx context.Context, tok *AgentToken, in NewLinkedIn) (*Draft, bool, error) {
	if tok == nil || !tok.Has(ScopeDraftsWrite) {
		return nil, false, ErrNotFound
	}
	in.IdempotencyKey = strings.TrimSpace(in.IdempotencyKey)
	if len(in.IdempotencyKey) > 200 {
		return nil, false, badInput("idempotency_key is too long")
	}
	if in.IdempotencyKey != "" {
		var id int64
		err := s.DB.QueryRowContext(ctx, `SELECT id FROM drafts WHERE token_id = ? AND idempotency_key = ?`, tok.ID, in.IdempotencyKey).Scan(&id)
		if err == nil {
			d, err := s.Draft(ctx, id)
			return d, false, err
		}
	}
	return s.insertLinkedIn(ctx, in, tok.ID, tok.Name, in.IdempotencyKey, false)
}

// CreateOwnerLinkedIn stores a post the owner wrote. approve schedules it
// (pending lint, token and a future time). Without approve it is saved
// pending even when lint blocks, so the text is not lost.
func (s *Store) CreateOwnerLinkedIn(ctx context.Context, u *User, in NewLinkedIn, approve bool) (*Draft, bool, error) {
	if u == nil {
		return nil, false, ErrNotFound
	}
	in.OwnerKey = strings.TrimSpace(in.OwnerKey)
	if in.OwnerKey != "" {
		if d := s.OwnerDraftByKey(ctx, in.OwnerKey); d != nil {
			return d, false, nil
		}
	}
	return s.insertLinkedIn(ctx, in, 0, OwnerSource, in.OwnerKey, approve)
}

func (s *Store) insertLinkedIn(ctx context.Context, in NewLinkedIn, tokenID int64, source, key string, approve bool) (*Draft, bool, error) {
	in.Account = strings.TrimPrefix(strings.TrimSpace(in.Account), "@")
	net, err := s.AccountNetwork(ctx, in.Account)
	if err != nil || net != NetworkLinkedIn {
		return nil, false, badInput("account must be a LinkedIn account (li:name)")
	}
	in.Text = strings.ReplaceAll(in.Text, "\r\n", "\n")
	if strings.TrimSpace(in.Text) == "" {
		return nil, false, badInput("a LinkedIn post needs text")
	}
	vis := strings.ToUpper(strings.TrimSpace(in.Visibility))
	if vis == "" {
		vis = "PUBLIC"
	}
	if vis != "PUBLIC" && vis != "CONNECTIONS" {
		return nil, false, badInput("visibility must be PUBLIC or CONNECTIONS")
	}
	in.Visibility = vis
	note, err := cleanNote(in.Note, MaxNoteLen)
	if err != nil {
		return nil, false, badInput("note: " + err.Error())
	}
	if in.Promotes != 0 {
		nd := NewDraft{Account: in.Account, Parts: []PartIn{{Text: in.Text}}, ProposedAt: in.ProposedAt, Promotes: in.Promotes, PromoOffset: in.PromoOffset}
		var at time.Time
		if tokenID == 0 {
			at, err = s.ownerPromoTime(ctx, &nd)
		} else {
			at, err = s.promoTime(ctx, &AgentToken{ID: tokenID}, &nd)
		}
		if err != nil {
			return nil, false, err
		}
		in.ProposedAt = at
		in.PromoOffset = nd.PromoOffset
	} else if strings.Contains(in.Text, BlogURLToken) {
		return nil, false, badInput(BlogURLToken + " needs promotes: the id of the blog post this promotes")
	}
	loc := in.Loc
	if loc == nil {
		loc = time.UTC
	}
	if in.ProposedAt.IsZero() {
		in.ProposedAt = s.NextLinkedInSlot(ctx, in.Account, s.Now(), 0, loc)
		if in.ProposedAt.IsZero() {
			return nil, false, badInput("no clear LinkedIn slot in the next two months")
		}
	}
	if !in.ProposedAt.After(s.Now()) {
		return nil, false, badInput("proposed_at must be in the future")
	}
	blocks, _, err := s.LintLinkedIn(ctx, in, 0)
	if err != nil {
		return nil, false, err
	}
	if approve && lilint.Blocks(blocks) {
		return nil, false, &LILintError{Findings: blocks}
	}
	if !approve && tokenID != 0 && lilint.Blocks(blocks) {
		// Agents cannot file a draft that cannot be scheduled.
		return nil, false, &LILintError{Findings: blocks}
	}
	if approve {
		if err := s.liTokenBlocks(ctx, in.Account, in.ProposedAt); err != nil {
			return nil, false, err
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	media, thumb, docTitle, err := s.resolveLIMedia(ctx, tx, tokenID, in)
	if err != nil {
		return nil, false, err
	}
	// Re-check structure now that MIME is known. The earlier pass used the
	// caller's MIME when it was filled; this pass uses the stored MIME.
	in.DocTitle = docTitle
	blocks, _, err = s.lintResolved(ctx, tx, in, media, thumb)
	if err != nil {
		return nil, false, err
	}
	if (approve || tokenID != 0) && lilint.Blocks(blocks) {
		return nil, false, &LILintError{Findings: blocks}
	}
	now := s.now()
	when := in.ProposedAt.Unix()
	status, appr := StatusPending, any(nil)
	if approve {
		status, appr = StatusApproved, now
	}
	var promotes, offset any
	if in.Promotes != 0 {
		promotes = in.Promotes
		if in.PromoOffset != nil {
			offset = *in.PromoOffset
		}
	}
	var tok any
	if tokenID != 0 {
		tok = tokenID
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO drafts(account, network, status, proposed_at, scheduled_at, note, token_id, source, idempotency_key, created_at, updated_at, promotes, promo_offset, approved_at)
		VALUES (?, 'linkedin', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Account, status, when, when, note, tok, source, key, now, now, promotes, offset, appr)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") && key != "" {
			tx.Rollback()
			var id int64
			q := `SELECT id FROM drafts WHERE idempotency_key = ?`
			args := []any{key}
			if tokenID != 0 {
				q = `SELECT id FROM drafts WHERE token_id = ? AND idempotency_key = ?`
				args = []any{tokenID, key}
			}
			if s.DB.QueryRowContext(ctx, q, args...).Scan(&id) == nil {
				d, err := s.Draft(ctx, id)
				return d, false, err
			}
		}
		return nil, false, err
	}
	id, _ := res.LastInsertId()
	parts := []PartIn{{Text: in.Text}}
	if media != nil {
		parts[0].Media = []MediaIn{*media}
	}
	if err := writeParts(ctx, tx, id, parts); err != nil {
		return nil, false, err
	}
	var thumbID any
	if thumb != nil {
		thumbID = thumb.ID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO li_posts(draft_id, visibility, doc_title, article_url, article_title, article_description, thumb_media_id)
		VALUES (?,?,?,?,?,?,?)`, id, in.Visibility, docTitle, strings.TrimSpace(in.ArticleURL), strings.TrimSpace(in.ArticleTitle), strings.TrimSpace(in.ArticleDesc), thumbID); err != nil {
		return nil, false, err
	}
	kind := "proposed"
	actor := "agent:" + source
	if tokenID == 0 {
		actor = ownerActor
		kind = "written"
		if approve {
			kind = "written and approved"
		}
	}
	if err := event(ctx, tx, id, now, actor, kind, ""); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	d, err := s.Draft(ctx, id)
	return d, true, err
}

// ownerPromoTime is promoTime without the "your token" check.
func (s *Store) ownerPromoTime(ctx context.Context, nd *NewDraft) (time.Time, error) {
	var kind, status string
	var at int64
	err := s.DB.QueryRowContext(ctx, `SELECT kind, status, scheduled_at FROM drafts WHERE id = ?`, nd.Promotes).Scan(&kind, &status, &at)
	if err != nil || kind != KindBlog {
		return time.Time{}, badInput(fmt.Sprintf("promotes: no blog post %d", nd.Promotes))
	}
	if status == StatusRejected {
		return time.Time{}, badInput(fmt.Sprintf("promotes: blog post %d was rejected", nd.Promotes))
	}
	fixed := !nd.ProposedAt.IsZero()
	if fixed && nd.PromoOffset != nil {
		return time.Time{}, badInput("send proposed_at (a fixed time) or promo_offset_minutes, not both")
	}
	if fixed {
		return nd.ProposedAt, nil
	}
	if status == StatusPosted {
		return time.Time{}, badInput("promotes: that blog post is already published; send proposed_at")
	}
	off := int(DefaultPromoOffset / time.Minute)
	if nd.PromoOffset != nil {
		off = *nd.PromoOffset
	}
	if off < 0 || time.Duration(off)*time.Minute > MaxPromoOffset {
		return time.Time{}, badInput(fmt.Sprintf("promo_offset_minutes: 0 to %d", int(MaxPromoOffset/time.Minute)))
	}
	nd.PromoOffset = &off
	return time.Unix(at, 0).Add(time.Duration(off) * time.Minute), nil
}

func (s *Store) resolveLIMedia(ctx context.Context, tx *sql.Tx, tokenID int64, in NewLinkedIn) (media, thumb *MediaIn, docTitle string, err error) {
	if len(in.Media) > 1 {
		return nil, nil, "", &LILintError{Findings: []lilint.Finding{{Rule: lilint.RuleStructure, Level: lilint.Block, Where: "media", Message: "A LinkedIn post can have one image or one PDF, not more."}}}
	}
	if len(in.Media) == 1 {
		m := in.Media[0]
		if err := s.bindMedia(ctx, tx, tokenID, &m); err != nil {
			return nil, nil, "", err
		}
		media = &m
	}
	docTitle = strings.TrimSpace(in.DocTitle)
	if media != nil && docTitle == "" {
		docTitle = strings.TrimSpace(media.Title)
	}
	if in.Thumb != nil && (in.Thumb.Ref != "" || in.Thumb.ID != 0) {
		th := *in.Thumb
		if err := s.bindMedia(ctx, tx, tokenID, &th); err != nil {
			return nil, nil, "", badInput("thumbnail: " + err.Error())
		}
		thumb = &th
	}
	return media, thumb, docTitle, nil
}

func (s *Store) bindMedia(ctx context.Context, tx *sql.Tx, tokenID int64, m *MediaIn) error {
	if m.ID != 0 && m.Ref == "" {
		var ref string
		q := `SELECT ref FROM media WHERE id = ? AND token_id IS NULL`
		args := []any{m.ID}
		if tokenID != 0 {
			q = `SELECT ref FROM media WHERE id = ? AND token_id = ?`
			args = []any{m.ID, tokenID}
		}
		if err := tx.QueryRowContext(ctx, q, args...).Scan(&ref); err != nil {
			// Owner edits may keep an agent-uploaded image already on the draft.
			if tokenID == 0 {
				if err := tx.QueryRowContext(ctx, `SELECT ref FROM media WHERE id = ?`, m.ID).Scan(&ref); err != nil {
					return badInput("unknown media")
				}
			} else {
				return badInput("unknown media_ref")
			}
		}
		m.Ref = ref
		return nil
	}
	q := `SELECT id FROM media WHERE ref = ? AND token_id IS NULL`
	args := []any{m.Ref}
	if tokenID != 0 {
		q = `SELECT id FROM media WHERE ref = ? AND token_id = ?`
		args = []any{m.Ref, tokenID}
	}
	if err := tx.QueryRowContext(ctx, q, args...).Scan(&m.ID); err != nil {
		return badInput("unknown media_ref")
	}
	return nil
}

func (s *Store) lintResolved(ctx context.Context, tx *sql.Tx, in NewLinkedIn, media, thumb *MediaIn) ([]lilint.Finding, []lilint.Finding, error) {
	lin := lilint.Input{Text: in.Text, DocTitle: in.DocTitle, ArticleURL: strings.TrimSpace(in.ArticleURL), ArticleTitle: in.ArticleTitle, ArticleDescription: in.ArticleDesc, Parts: 1, Banned: s.bannedTerms(ctx, in.Account), URL: s.BlogURLFor(ctx, in.Promotes, in.Text)}
	if media != nil {
		lin.Media = 1
		lin.Alt = media.Alt
		if err := tx.QueryRowContext(ctx, `SELECT mime FROM media WHERE id = ?`, media.ID).Scan(&lin.MediaMIME); err != nil {
			return nil, nil, badInput("unknown media")
		}
		if lin.MediaMIME == MimePDF {
			lin.DocTitle = in.DocTitle
		}
	}
	if thumb != nil {
		lin.HasThumb = true
		if err := tx.QueryRowContext(ctx, `SELECT mime FROM media WHERE id = ?`, thumb.ID).Scan(&lin.ThumbMIME); err != nil {
			return nil, nil, badInput("unknown thumbnail")
		}
	}
	b, w := splitFindings(lilint.Check(lin))
	return b, w, nil
}

// LintLinkedIn runs blocking and warning rules for a proposal that is not
// stored yet. MIME is looked up when a ref or id is set. Spacing is included.
func (s *Store) LintLinkedIn(ctx context.Context, in NewLinkedIn, exclude int64) (blocks, warns []lilint.Finding, err error) {
	lin := lilint.Input{
		Text: in.Text, DocTitle: strings.TrimSpace(in.DocTitle),
		ArticleURL: strings.TrimSpace(in.ArticleURL), ArticleTitle: in.ArticleTitle, ArticleDescription: in.ArticleDesc,
		Parts: 1, Banned: s.bannedTerms(ctx, in.Account), URL: s.BlogURLFor(ctx, in.Promotes, in.Text),
	}
	if len(in.Media) > 1 {
		lin.Media = len(in.Media)
	} else if len(in.Media) == 1 {
		lin.Media = 1
		lin.Alt = in.Media[0].Alt
		if in.DocTitle == "" {
			lin.DocTitle = strings.TrimSpace(in.Media[0].Title)
		}
		mime, err := s.mediaMIME(ctx, in.Media[0])
		if err != nil {
			return nil, nil, err
		}
		lin.MediaMIME = mime
	}
	if in.Thumb != nil && (in.Thumb.Ref != "" || in.Thumb.ID != 0) {
		lin.HasThumb = true
		mime, err := s.mediaMIME(ctx, *in.Thumb)
		if err != nil {
			return nil, nil, err
		}
		lin.ThumbMIME = mime
	}
	fs := lilint.Check(lin)
	if !in.ProposedAt.IsZero() {
		if sp := s.spacingFinding(ctx, in.Account, in.ProposedAt, exclude, in.Loc); sp != nil {
			fs = append(fs, *sp)
		}
	}
	blocks, warns = splitFindings(fs)
	return blocks, warns, nil
}

func splitFindings(fs []lilint.Finding) (blocks, warns []lilint.Finding) {
	for _, f := range fs {
		if f.Level == lilint.Block {
			blocks = append(blocks, f)
		} else {
			warns = append(warns, f)
		}
	}
	if blocks == nil {
		blocks = []lilint.Finding{}
	}
	if warns == nil {
		warns = []lilint.Finding{}
	}
	return blocks, warns
}

func (s *Store) mediaMIME(ctx context.Context, m MediaIn) (string, error) {
	var mime string
	var err error
	switch {
	case m.ID != 0:
		err = s.DB.QueryRowContext(ctx, `SELECT mime FROM media WHERE id = ?`, m.ID).Scan(&mime)
	case m.Ref != "":
		err = s.DB.QueryRowContext(ctx, `SELECT mime FROM media WHERE ref = ?`, m.Ref).Scan(&mime)
	default:
		return "", badInput("unknown media_ref")
	}
	if err != nil {
		return "", badInput("unknown media_ref")
	}
	return mime, nil
}

// blogURLFor is the URL that will replace {{blog_url}}, or "" when it is
// not known yet (the length check then uses a conservative stand-in).
func (s *Store) BlogURLFor(ctx context.Context, blogID int64, text string) string {
	if blogID == 0 || !strings.Contains(text, BlogURLToken) {
		return ""
	}
	var published, site, slug string
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(bp.published_url, ''), COALESCE(b.site_url, ''), COALESCE(bp.slug, '')
		FROM drafts d JOIN blog_posts bp ON bp.draft_id = d.id LEFT JOIN blogs b ON b.id = bp.blog_id
		WHERE d.id = ?`, blogID).Scan(&published, &site, &slug)
	if err != nil {
		return ""
	}
	if published != "" {
		return published
	}
	site = strings.TrimRight(site, "/")
	if site == "" || slug == "" {
		return ""
	}
	return site + "/" + strings.TrimLeft(slug, "/")
}

// BannedTerms is the account list merged with the server env list.
func (s *Store) BannedTerms(ctx context.Context, account string) []string {
	return s.bannedTerms(ctx, account)
}

func (s *Store) bannedTerms(ctx context.Context, account string) []string {
	var raw string
	s.DB.QueryRowContext(ctx, `SELECT banned_terms FROM accounts WHERE handle = ?`, account).Scan(&raw)
	return lilint.MergeTerms(lilint.SplitTerms(raw), s.BannedEnv)
}

// SetBannedTerms replaces the account's stored list. Terms are matched
// whole-word, case-insensitive. The env list is not stored here.
func (s *Store) SetBannedTerms(ctx context.Context, account, raw string) error {
	if !s.linkedInAccount(ctx, account) {
		return ErrNotFound
	}
	terms := lilint.SplitTerms(raw)
	for _, t := range terms {
		if len([]rune(t)) > 80 {
			return badInput("each banned term must be 80 characters or fewer")
		}
	}
	if len(terms) > 40 {
		return badInput("keep the banned-term list to 40 entries")
	}
	_, err := s.DB.ExecContext(ctx, `UPDATE accounts SET banned_terms = ? WHERE handle = ? AND network = ?`, strings.Join(terms, "\n"), account, NetworkLinkedIn)
	return err
}

// BannedTermsRaw is the stored list, one term per line.
func (s *Store) BannedTermsRaw(ctx context.Context, account string) string {
	var raw string
	s.DB.QueryRowContext(ctx, `SELECT banned_terms FROM accounts WHERE handle = ?`, account).Scan(&raw)
	return raw
}

func (s *Store) loadLinkedIn(ctx context.Context, d *Draft) error {
	if !d.IsLinkedIn() {
		return nil
	}
	var p LinkedInPost
	var thumb sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT visibility, doc_title, article_url, article_title, article_description, thumb_media_id FROM li_posts WHERE draft_id = ?`, d.ID).
		Scan(&p.Visibility, &p.DocTitle, &p.ArticleURL, &p.ArticleTitle, &p.ArticleDescription, &thumb)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	if thumb.Valid {
		p.ThumbID = thumb.Int64
		var ref, mime string
		if s.DB.QueryRowContext(ctx, `SELECT ref, mime FROM media WHERE id = ?`, p.ThumbID).Scan(&ref, &mime) == nil {
			p.Thumb = &MediaRef{ID: p.ThumbID, Ref: ref, Mime: mime}
		}
	}
	d.LI = &p
	return nil
}

// DraftFindings is the lint for a stored LinkedIn draft, including spacing
// and, when gate is set, the token block used by Approve and Schedule.
func (s *Store) DraftFindings(ctx context.Context, d *Draft, loc *time.Location, gate bool) []lilint.Finding {
	if d == nil || !d.IsLinkedIn() {
		return nil
	}
	in := lilint.Input{Text: "", Parts: len(d.Parts), Banned: s.bannedTerms(ctx, d.Account), URL: s.BlogURLFor(ctx, d.Promotes, "")}
	if len(d.Parts) > 0 {
		in.Text = d.Parts[0].Text
		in.URL = s.BlogURLFor(ctx, d.Promotes, in.Text)
		if len(d.Parts[0].Media) > 0 {
			in.Media = len(d.Parts[0].Media)
			in.Alt = d.Parts[0].Media[0].Alt
			in.MediaMIME = d.Parts[0].Media[0].Mime
		}
	}
	if d.LI != nil {
		in.DocTitle = d.LI.DocTitle
		in.ArticleURL = d.LI.ArticleURL
		in.ArticleTitle = d.LI.ArticleTitle
		in.ArticleDescription = d.LI.ArticleDescription
		if d.LI.Thumb != nil {
			in.HasThumb = true
			in.ThumbMIME = d.LI.Thumb.Mime
		} else if d.LI.ThumbID != 0 {
			in.HasThumb = true
		}
	}
	if d.Reply != nil {
		in.HasReply = true
	}
	fs := lilint.Check(in)
	if sp := s.spacingFinding(ctx, d.Account, d.ScheduledAt, d.ID, loc); sp != nil {
		fs = append(fs, *sp)
	}
	if gate {
		if err := s.liTokenBlocks(ctx, d.Account, d.ScheduledAt); err != nil {
			fs = append(fs, lilint.Token(err.Error()))
		}
	}
	return fs
}

func (s *Store) liTokenBlocks(ctx context.Context, account string, when time.Time) error {
	c, err := s.LIConnection(ctx, account)
	if err != nil {
		return &ConflictError{Msg: "Connect this LinkedIn account in Settings before scheduling."}
	}
	now := s.Now()
	if c.Status == LIReconnect || !c.ExpiresAt.After(now) {
		return &ConflictError{Msg: "The LinkedIn token needs a reconnect. Renew it in Settings. Scheduled drafts stay queued."}
	}
	if when.After(c.ExpiresAt) {
		return &ConflictError{Msg: "The LinkedIn token expires before this post's time. Renew it in Settings, or reschedule to a time before it expires."}
	}
	return nil
}

// LINeighbor is another non-rejected LinkedIn post on the same account that
// shares a local day or sits inside the account's minimum gap.
type LINeighbor struct {
	ID      int64
	At      time.Time
	Status  string
	SameDay bool
}

func (s *Store) liGap(ctx context.Context, account string) time.Duration {
	var m int
	if err := s.DB.QueryRowContext(ctx, `SELECT min_spacing_minutes FROM accounts WHERE handle = ?`, account).Scan(&m); err != nil || m < 0 {
		m = LinkedInSpacingMinutes
	}
	return time.Duration(m) * time.Minute
}

func (s *Store) clockOf(ctx context.Context, account string, loc *time.Location) (int, int) {
	var raw string
	s.DB.QueryRowContext(ctx, `SELECT default_clock FROM accounts WHERE handle = ?`, account).Scan(&raw)
	if raw == "" {
		raw = DefaultLIClock
	}
	t, err := time.ParseInLocation("15:04", raw, loc)
	if err != nil {
		t, _ = time.ParseInLocation("15:04", DefaultLIClock, loc)
	}
	return t.Hour(), t.Minute()
}

// LINeighbors lists spacing collisions for when, excluding one draft.
func (s *Store) LINeighbors(ctx context.Context, account string, when time.Time, exclude int64, loc *time.Location) []LINeighbor {
	if loc == nil {
		loc = time.UTC
	}
	gap := s.liGap(ctx, account)
	rows, err := s.DB.QueryContext(ctx, `SELECT id, scheduled_at, status FROM drafts
		WHERE account = ? AND network = 'linkedin' AND id != ? AND status != 'rejected' ORDER BY scheduled_at`, account, exclude)
	if err != nil {
		return nil
	}
	defer rows.Close()
	day := when.In(loc).Format("2006-01-02")
	var out []LINeighbor
	for rows.Next() {
		var n LINeighbor
		var at int64
		if rows.Scan(&n.ID, &at, &n.Status) != nil {
			continue
		}
		n.At = time.Unix(at, 0)
		same := n.At.In(loc).Format("2006-01-02") == day
		delta := n.At.Sub(when)
		if delta < 0 {
			delta = -delta
		}
		if same || delta < gap {
			n.SameDay = same
			out = append(out, n)
		}
	}
	return out
}

func (s *Store) spacingFinding(ctx context.Context, account string, when time.Time, exclude int64, loc *time.Location) *lilint.Finding {
	ns := s.LINeighbors(ctx, account, when, exclude, loc)
	if len(ns) == 0 {
		return nil
	}
	n := ns[0]
	best := when.Sub(n.At)
	if best < 0 {
		best = -best
	}
	for _, o := range ns[1:] {
		d := when.Sub(o.At)
		if d < 0 {
			d = -d
		}
		if d < best {
			n, best = o, d
		}
	}
	if loc == nil {
		loc = time.UTC
	}
	hours := int(best.Hours())
	mins := int(best.Minutes()) % 60
	gap := fmt.Sprintf("%dh %dm", hours, mins)
	if hours == 0 {
		gap = fmt.Sprintf("%dm", mins)
	}
	msg := fmt.Sprintf("Same-day / <12h gap. %d posts on %s, %s gap; target max 1/day and 12h spacing. The other is the %s post (%s). Not blocking: Approve still works.",
		len(ns)+1, when.In(loc).Format("Mon, Jan 2"), gap, n.At.In(loc).Format("3:04 PM"), n.Status)
	f := lilint.Spacing(msg, n.At.In(loc).Format("Mon 3:04 PM"))
	return &f
}

// NextLinkedInSlot is the next default-clock time on a local day with no
// other LinkedIn post for the account, at least the account gap away from
// every other LinkedIn post, and after from.
func (s *Store) NextLinkedInSlot(ctx context.Context, account string, from time.Time, exclude int64, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	h, m := s.clockOf(ctx, account, loc)
	start := from.In(loc)
	day := time.Date(start.Year(), start.Month(), start.Day(), h, m, 0, 0, loc)
	if !day.After(from) {
		day = day.AddDate(0, 0, 1)
	}
	for i := 0; i < 62; i++ {
		slot := day.AddDate(0, 0, i)
		if len(s.LINeighbors(ctx, account, slot, exclude, loc)) == 0 {
			return slot
		}
	}
	return time.Time{}
}

// LinkedInBetween lists non-rejected LinkedIn drafts in [from, to).
// It returns nothing while the feature flag on the store is off.
func (s *Store) LinkedInBetween(ctx context.Context, from, to time.Time) ([]*Draft, error) {
	if !s.LinkedIn {
		return nil, nil
	}
	return s.draftsByQuery(ctx, `SELECT id FROM drafts WHERE network = 'linkedin' AND status != 'rejected' AND scheduled_at >= ? AND scheduled_at < ? ORDER BY scheduled_at, id`, from.Unix(), to.Unix())
}

// DueLinkedIn lists approved LinkedIn drafts that are due and whose
// connection can still be used, plus posting rows whose lease lapsed.
// A promo is due only once its blog is live. An expired or reconnect
// connection is left approved so the owner can renew it.
func (s *Store) DueLinkedIn(ctx context.Context, now time.Time) ([]Due, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT d.id, d.version, d.status, d.account, d.lease_until, d.scheduled_at FROM drafts d
		JOIN accounts a ON a.handle = d.account
		WHERE d.kind = 'x' AND d.network = 'linkedin' AND a.paused = 0 AND (
			(d.status = 'approved' AND d.scheduled_at <= ?
				AND (d.promotes IS NULL OR EXISTS (SELECT 1 FROM drafts b JOIN blog_posts bp ON bp.draft_id = b.id
					WHERE b.id = d.promotes AND b.status = 'posted' AND COALESCE(bp.published_url, '') != ''))
				AND EXISTS (SELECT 1 FROM li_connections c WHERE c.account = d.account AND c.status != 'reconnect' AND c.expires_at > ?))
			OR (d.status = 'posting' AND d.lease_until <= ?))
		ORDER BY d.scheduled_at, d.id`, now.Unix(), now.UTC().Format(time.RFC3339), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Due
	for rows.Next() {
		var d Due
		var at int64
		if err := rows.Scan(&d.ID, &d.Version, &d.Status, &d.Account, &d.Lease, &at); err != nil {
			return nil, err
		}
		d.Schedule = time.Unix(at, 0)
		out = append(out, d)
	}
	return out, rows.Err()
}

// FinishLinkedIn marks a posting LinkedIn draft posted or failed.
func (s *Store) FinishLinkedIn(ctx context.Context, id int64, status, errText string) error {
	return s.finishNetwork(ctx, id, NetworkLinkedIn, status, errText)
}

// HoldLinkedIn returns a posting draft to approved when the connection
// cannot be used. Nothing was published. The draft is not failed.
func (s *Store) HoldLinkedIn(ctx context.Context, id int64, why string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.now()
	res, err := tx.ExecContext(ctx, `UPDATE drafts SET status = 'approved', lease_until = 0, error = ?, updated_at = ?
		WHERE id = ? AND status = 'posting' AND network = 'linkedin'
		AND NOT EXISTS (SELECT 1 FROM post_log WHERE draft_id = drafts.id AND example = 0 AND status IN ('posted','unknown','posting'))`, why, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	if err := event(ctx, tx, id, now, "scheduler", "held", why); err != nil {
		return err
	}
	return tx.Commit()
}

// linkedInShare accepts urn:li:share:DIGITS or a feed URL that contains it.
func linkedInShare(postID, rawURL string) (urn, feed string, ok bool) {
	postID = strings.TrimSpace(postID)
	rawURL = strings.TrimSpace(rawURL)
	if u := shareIn(rawURL); u != "" {
		postID = u
	}
	if !strings.HasPrefix(postID, "urn:li:share:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(postID, "urn:li:share:")
	if rest == "" || strings.Trim(rest, "0123456789") != "" {
		return "", "", false
	}
	feed = strings.TrimSpace(rawURL)
	if feed == "" || !strings.Contains(feed, postID) {
		// The caller (the Log page) supplies the public feed link. A bare
		// URN is still a valid id; the page fills the link before storing.
		feed = "/feed/update/" + postID + "/"
	}
	return postID, feed, true
}

func shareIn(raw string) string {
	const key = "urn:li:share:"
	i := strings.Index(raw, key)
	if i < 0 {
		return ""
	}
	rest := raw[i+len(key):]
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j == 0 {
		return ""
	}
	return key + rest[:j]
}

// ReviewMessageLinkedIn tells the owner to look at LinkedIn before retrying.
func ReviewMessageLinkedIn() string {
	return "Needs review: the post may or may not be on LinkedIn. Open your LinkedIn feed and confirm, then mark it posted or not posted on the Log page. It will not be retried automatically."
}

// InterruptedLinkedIn turns in-flight post rows into unknown. An upload
// that died mid-call is not a post, so the caller retries that separately.
func (s *Store) InterruptedLinkedIn(ctx context.Context, id int64) ([]int, error) {
	rows, err := s.logRows(ctx, `SELECT `+logCols+` FROM post_log WHERE draft_id = ? AND status = 'posting' ORDER BY part`, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	var parts []int
	for _, e := range rows {
		if _, err := s.DB.ExecContext(ctx, `UPDATE post_log SET status = 'unknown', error = ? WHERE id = ? AND status = 'posting'`,
			"Interrupted during the call to LinkedIn: it may or may not have posted.", e.ID); err != nil {
			return nil, err
		}
		parts = append(parts, e.Part)
	}
	return parts, nil
}

// ReconcileLinkedIn is the startup sweep for network linkedin. An in-flight
// post becomes unknown and is not retried. A draft that stopped before the
// post call is resumable.
func (s *Store) ReconcileLinkedIn(ctx context.Context, now time.Time) (review, resumable int, err error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM drafts WHERE kind = 'x' AND network = 'linkedin' AND status = 'posting' AND lease_until <= ?`, now.Unix())
	if err != nil {
		return 0, 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		parts, err := s.InterruptedLinkedIn(ctx, id)
		if err != nil {
			return review, resumable, err
		}
		if len(parts) == 0 {
			resumable++
			continue
		}
		if err := s.FinishLinkedIn(ctx, id, StatusFailed, ReviewMessageLinkedIn()); err != nil && err != ErrConflict {
			return review, resumable, err
		}
		review++
	}
	return review, resumable, nil
}

// DraftsAfterExpiry counts pending or approved LinkedIn drafts on account
// scheduled after the connection expires.
func (s *Store) DraftsAfterExpiry(ctx context.Context, account string, expires time.Time) int {
	var n int
	s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM drafts WHERE account = ? AND network = 'linkedin' AND status IN ('pending','approved') AND scheduled_at > ?`, account, expires.Unix()).Scan(&n)
	return n
}

// checkLIApprovable is the approve gate for a LinkedIn draft: a future
// time, no blocking lint, and a token that outlasts the scheduled time.
// Spacing stays a warning, so it does not refuse here.
func (s *Store) checkLIApprovable(ctx context.Context, q querier, id int64, account string, when time.Time) error {
	if !when.After(s.Now()) {
		return &ConflictError{Msg: "That time has passed. Reschedule it first."}
	}
	in, err := s.liInputFrom(ctx, q, id, account)
	if err != nil {
		return err
	}
	if fs := lilint.Check(in); lilint.Blocks(fs) {
		return &LILintError{Findings: fs}
	}
	return s.liTokenBlocks(ctx, account, when)
}

func (s *Store) liInputFrom(ctx context.Context, q querier, id int64, account string) (lilint.Input, error) {
	var in lilint.Input
	rows, err := q.QueryContext(ctx, `SELECT position, text FROM draft_parts WHERE draft_id = ? ORDER BY position`, id)
	if err != nil {
		return in, err
	}
	var texts []string
	for rows.Next() {
		var pos int
		var text string
		if rows.Scan(&pos, &text) == nil {
			texts = append(texts, text)
		}
	}
	rows.Close()
	in.Parts = len(texts)
	if len(texts) > 0 {
		in.Text = texts[0]
	}
	var reply int
	q.QueryRowContext(ctx, `SELECT COUNT(*) FROM draft_replies WHERE draft_id = ?`, id).Scan(&reply)
	in.HasReply = reply > 0
	mrows, err := q.QueryContext(ctx, `SELECT m.mime, pm.alt FROM draft_parts p JOIN part_media pm ON pm.part_id = p.id JOIN media m ON m.id = pm.media_id WHERE p.draft_id = ? ORDER BY p.position, pm.position`, id)
	if err != nil {
		return in, err
	}
	for mrows.Next() {
		var mime, alt string
		if mrows.Scan(&mime, &alt) == nil {
			in.Media++
			if in.Media == 1 {
				in.MediaMIME, in.Alt = mime, alt
			}
		}
	}
	mrows.Close()
	var promotes int64
	q.QueryRowContext(ctx, `SELECT COALESCE(promotes, 0) FROM drafts WHERE id = ?`, id).Scan(&promotes)
	in.URL = s.BlogURLFor(ctx, promotes, in.Text)
	in.Banned = s.bannedTerms(ctx, account)
	var thumb sql.NullInt64
	err = q.QueryRowContext(ctx, `SELECT doc_title, article_url, article_title, article_description, thumb_media_id FROM li_posts WHERE draft_id = ?`, id).
		Scan(&in.DocTitle, &in.ArticleURL, &in.ArticleTitle, &in.ArticleDescription, &thumb)
	if err != nil && err != sql.ErrNoRows {
		return in, err
	}
	if thumb.Valid {
		in.HasThumb = true
		q.QueryRowContext(ctx, `SELECT mime FROM media WHERE id = ?`, thumb.Int64).Scan(&in.ThumbMIME)
	}
	return in, nil
}

// saveLinkedIn replaces the single part and the LinkedIn metadata, then
// finishes the edit. Blocking lint and the token gate run only when the
// owner is scheduling, so Save to queue keeps a draft that still needs work.
func (s *Store) saveLinkedIn(ctx context.Context, tx *sql.Tx, id int64, r *draftRow, e Edit, approve bool) error {
	if len(e.Parts) != 1 {
		return &LILintError{Findings: []lilint.Finding{{Rule: lilint.RuleStructure, Level: lilint.Block, Where: "post", Message: "A LinkedIn post is a single post. LinkedIn has no threads."}}}
	}
	e.Parts[0].Text = strings.ReplaceAll(e.Parts[0].Text, "\r\n", "\n")
	if strings.TrimSpace(e.Parts[0].Text) == "" {
		return badInput("a LinkedIn post needs text")
	}
	if HasBlogURL(e.Parts) && promoCountOf(ctx, tx, id) == 0 {
		return badInput(BlogURLToken + " works only in a promo post")
	}
	if err := s.rewriteBlock(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rewrite_requests SET dismissed = 1 WHERE draft_id = ?`, id); err != nil {
		return err
	}
	if len(e.Parts[0].Media) > 1 {
		return &LILintError{Findings: []lilint.Finding{{Rule: lilint.RuleStructure, Level: lilint.Block, Where: "media", Message: "A LinkedIn post can have one image or one PDF, not more."}}}
	}
	for _, m := range e.Parts[0].Media {
		var n int
		tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM media WHERE id = ?`, m.ID).Scan(&n)
		if n != 1 {
			return badInput("unknown image")
		}
	}
	vis := strings.ToUpper(strings.TrimSpace(e.Visibility))
	if vis == "" {
		tx.QueryRowContext(ctx, `SELECT visibility FROM li_posts WHERE draft_id = ?`, id).Scan(&vis)
	}
	if vis != "PUBLIC" && vis != "CONNECTIONS" {
		return badInput("visibility must be PUBLIC or CONNECTIONS")
	}
	if err := writeParts(ctx, tx, id, e.Parts); err != nil {
		return err
	}
	doc := strings.TrimSpace(e.DocTitle)
	aurl, atitle, adesc := strings.TrimSpace(e.ArticleURL), strings.TrimSpace(e.ArticleTitle), strings.TrimSpace(e.ArticleDesc)
	if e.ClearArticle {
		aurl, atitle, adesc = "", "", ""
	}
	var thumb any
	if e.ClearThumb {
		thumb = nil
	} else if e.ThumbID != 0 {
		var n int
		tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM media WHERE id = ?`, e.ThumbID).Scan(&n)
		if n != 1 {
			return badInput("unknown thumbnail")
		}
		thumb = e.ThumbID
	} else {
		var cur sql.NullInt64
		tx.QueryRowContext(ctx, `SELECT thumb_media_id FROM li_posts WHERE draft_id = ?`, id).Scan(&cur)
		if cur.Valid {
			thumb = cur.Int64
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO li_posts(draft_id, visibility, doc_title, article_url, article_title, article_description, thumb_media_id)
		VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(draft_id) DO UPDATE SET visibility = excluded.visibility, doc_title = excluded.doc_title,
			article_url = excluded.article_url, article_title = excluded.article_title,
			article_description = excluded.article_description, thumb_media_id = excluded.thumb_media_id`,
		id, vis, doc, aurl, atitle, adesc, thumb); err != nil {
		return err
	}
	return s.finishChange(ctx, tx, id, r, e.When, approve, "edited")
}

// ReviseLinkedIn answers an open rewrite with new commentary. docTitle and
// alt, when set, replace those fields. Attached media stays. Blocking lint
// refuses the revision.
func (s *Store) ReviseLinkedIn(ctx context.Context, tok *AgentToken, id, reqID int64, texts []string, docTitle, alt *string) (*Draft, string, error) {
	if tok == nil || !tok.Has(ScopeDraftsRevise) {
		return nil, "", ErrNotFound
	}
	d, err := s.Draft(ctx, id)
	if err != nil || !s.canRevise(ctx, tok, d, reqID) || !d.IsLinkedIn() {
		return nil, "", ErrNotFound
	}
	if len(texts) != 1 {
		return nil, "", &LILintError{Findings: []lilint.Finding{{Rule: lilint.RuleStructure, Level: lilint.Block, Where: "post", Message: "A LinkedIn post is a single post. LinkedIn has no threads."}}}
	}
	text := strings.ReplaceAll(texts[0], "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return nil, "", badInput("a LinkedIn post needs text")
	}
	title := ""
	if d.LI != nil {
		title = d.LI.DocTitle
	}
	if docTitle != nil {
		title = strings.TrimSpace(*docTitle)
	}
	altText := ""
	if len(d.Parts) > 0 && len(d.Parts[0].Media) > 0 {
		altText = d.Parts[0].Media[0].Alt
	}
	if alt != nil {
		altText = *alt
	}
	same := len(d.Parts) == 1 && d.Parts[0].Text == text && (d.LI == nil || d.LI.DocTitle == title)
	if len(d.Parts) == 1 && len(d.Parts[0].Media) > 0 && d.Parts[0].Media[0].Alt != altText {
		same = false
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	req, err := s.replyTo(ctx, tx, tok, d, reqID)
	if err != nil {
		return nil, "", err
	}
	nowU := s.Now().Unix()
	if same {
		if err := answer(ctx, tx, tok, id, req, nowU, false); err != nil {
			return nil, "", err
		}
		if err := tx.Commit(); err != nil {
			return nil, "", err
		}
		d, err = s.Draft(ctx, id)
		return d, RewriteUnchanged, err
	}
	parts := []PartIn{{Text: text}}
	if len(d.Parts) > 0 {
		for _, m := range d.Parts[0].Media {
			parts[0].Media = append(parts[0].Media, MediaIn{ID: m.ID, Alt: altText})
		}
	}
	in := lilint.Input{Text: text, DocTitle: title, Parts: 1, Banned: s.bannedTerms(ctx, d.Account), URL: s.BlogURLFor(ctx, d.Promotes, text)}
	if d.LI != nil {
		in.ArticleURL, in.ArticleTitle, in.ArticleDescription = d.LI.ArticleURL, d.LI.ArticleTitle, d.LI.ArticleDescription
		if d.LI.Thumb != nil {
			in.HasThumb = true
			in.ThumbMIME = d.LI.Thumb.Mime
		}
	}
	if len(parts[0].Media) > 0 {
		in.Media = 1
		in.Alt = altText
		in.MediaMIME = d.Parts[0].Media[0].Mime
	}
	if fs := lilint.Check(in); lilint.Blocks(fs) {
		return nil, "", &LILintError{Findings: fs}
	}
	prev := make([]RevisionPart, len(d.Parts))
	for i, p := range d.Parts {
		prev[i] = RevisionPart{Text: p.Text, Images: len(p.Media)}
	}
	pj, _ := json.Marshal(prev)
	author, authoredAt := s.replyAuthor(ctx, tx, tok, d)
	var curV int
	tx.QueryRowContext(ctx, `SELECT version FROM drafts WHERE id = ?`, id).Scan(&curV)
	if _, err := tx.ExecContext(ctx, `INSERT INTO draft_revisions(draft_id, request_id, version, parts_json, author, authored_at, created_at) VALUES (?,?,?,?,?,?,?)`,
		id, req.ID, curV, string(pj), author, authoredAt, nowU); err != nil {
		return nil, "", err
	}
	if err := writeParts(ctx, tx, id, parts); err != nil {
		return nil, "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE li_posts SET doc_title = ? WHERE draft_id = ?`, title, id); err != nil {
		return nil, "", err
	}
	if err := answer(ctx, tx, tok, id, req, nowU, true); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	d, err = s.Draft(ctx, id)
	return d, RewriteRevised, err
}

// AnyDraftAfterExpiry reports whether any pending or approved LinkedIn draft
// is scheduled after its account token expires. It drives the global banner
// even when more than 14 days remain.
func (s *Store) AnyDraftAfterExpiry(ctx context.Context, now time.Time) (account, name string, expires time.Time, ok bool) {
	rows, err := s.DB.QueryContext(ctx, `SELECT c.account, c.name, c.expires_at FROM li_connections c
		WHERE EXISTS (SELECT 1 FROM drafts d WHERE d.account = c.account AND d.network = 'linkedin' AND d.status IN ('pending','approved') AND d.scheduled_at > strftime('%s', c.expires_at))`)
	if err != nil {
		return "", "", time.Time{}, false
	}
	defer rows.Close()
	var best time.Time
	for rows.Next() {
		var a, n, exp string
		if rows.Scan(&a, &n, &exp) != nil {
			continue
		}
		t, err := parseLITime(exp)
		if err != nil {
			continue
		}
		if !ok || t.Before(best) {
			account, name, expires, best, ok = a, n, t, t, true
		}
	}
	_ = now
	return account, name, expires, ok
}
