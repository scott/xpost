package poster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/scott/xpost/internal/liauth/little"
	"github.com/scott/xpost/internal/store"
)

// LIImage, LIDocument and LIArticle are the one attachment a personal
// LinkedIn post may carry. The dispatcher fills them from the draft.
// A blog promo never becomes an article: the live URL is substituted
// into the commentary, and the image or PDF stays attached.
type LIImage struct {
	MIME string
	Data []byte
	Alt  string
}

type LIDocument struct {
	Data  []byte
	Title string
}

type LIArticle struct {
	Source      string
	Title       string
	Description string
	Thumbnail   *LIImage
}

// LIRequest is one personal post. At most one of Image, Document, Article.
type LIRequest struct {
	Account    string
	Commentary string
	Visibility string
	Image      *LIImage
	Document   *LIDocument
	Article    *LIArticle
}

// LIPosted is a published personal post. CostMicros is always 0.
type LIPosted struct {
	PostID     string
	URL        string
	CostMicros int64
}

// LIPublisher sends one personal LinkedIn post. Failures are *Error.
type LIPublisher interface {
	Publish(ctx context.Context, in LIRequest) (LIPosted, error)
}

// LIDispatcher posts approved LinkedIn drafts. It never reads the X spend
// cap or the X cost rates: a LinkedIn post costs nothing.
type LIDispatcher struct {
	Store       *store.Store
	Poster      LIPublisher
	Loc         *time.Location
	Log         *log.Logger
	Lease       time.Duration
	MaxAttempts int
}

func (d *LIDispatcher) logf(format string, args ...any) {
	if d.Log != nil {
		d.Log.Printf(format, args...)
	}
}

func (d *LIDispatcher) lease() time.Duration {
	if d.Lease > 0 {
		return d.Lease
	}
	return DefaultLease
}

func (d *LIDispatcher) maxAttempts() int {
	if d.MaxAttempts > 0 {
		return d.MaxAttempts
	}
	return DefaultMaxAttempts
}

// Reconcile marks a LinkedIn post that died mid-call as unknown.
func (d *LIDispatcher) Reconcile(ctx context.Context) error {
	review, resumable, err := d.Store.ReconcileLinkedIn(ctx, d.Store.Now())
	if err == nil && review+resumable > 0 {
		d.logf("linkedin reconcile: %d draft(s) need review, %d will resume", review, resumable)
	}
	return err
}

// RunDue posts LinkedIn drafts that are due. It does not consult X spend.
func (d *LIDispatcher) RunDue(ctx context.Context, now time.Time) error {
	due, err := d.Store.DueLinkedIn(ctx, now)
	if err != nil {
		return err
	}
	for _, du := range due {
		if ctx.Err() != nil {
			break
		}
		if err := d.one(ctx, now, du); err != nil {
			return err
		}
	}
	return nil
}

func (d *LIDispatcher) one(ctx context.Context, now time.Time, du store.Due) error {
	dr, err := d.Store.Draft(ctx, du.ID)
	if err != nil {
		return nil
	}
	if du.Status == store.StatusPosting {
		parts, err := d.Store.InterruptedLinkedIn(ctx, dr.ID)
		if err != nil {
			return err
		}
		if len(parts) > 0 {
			d.logf("linkedin draft %d: interrupted mid-call; outcome unknown, needs review", dr.ID)
			return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusFailed, store.ReviewMessageLinkedIn())
		}
	}
	ok, err := d.Store.Claim(ctx, du, now.Add(d.lease()))
	if err != nil || !ok {
		return err
	}
	dr, err = d.Store.Draft(ctx, du.ID)
	if err != nil {
		return err
	}
	parts, ready, err := d.Store.PromoText(ctx, dr)
	if err != nil {
		return err
	}
	if !ready {
		return d.Store.Unclaim(ctx, dr.ID, "Waiting for the blog post to go live.")
	}
	if len(parts) != 1 {
		return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusFailed, "A LinkedIn post is a single post.")
	}
	text := parts[0].Text
	if little.TooLong(text) {
		return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusFailed, "The post is over 3,000 characters after the blog URL is substituted. Shorten it, then retry.")
	}
	req, err := d.request(ctx, dr, text)
	if err != nil {
		return d.fail(ctx, dr, err.Error())
	}
	key := Key(dr, 1)
	entry := store.LogEntry{DraftID: dr.ID, Account: dr.Account, Part: 1, Parts: 1, IdemKey: key, Preview: clip(text, 140), Images: attachCount(req)}
	if err := d.Store.BeginPart(ctx, entry); err != nil {
		return err
	}
	out, err := d.Poster.Publish(ctx, req)
	if err != nil {
		return d.failed(ctx, dr, key, err)
	}
	if err := d.Store.FinishPart(ctx, key, store.Outcome{Status: store.LogPosted, PostID: out.PostID, URL: out.URL, CostMicros: 0}); err != nil {
		return err
	}
	return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusPosted, "")
}

func (d *LIDispatcher) request(ctx context.Context, dr *store.Draft, text string) (LIRequest, error) {
	req := LIRequest{Account: dr.Account, Commentary: text, Visibility: "PUBLIC"}
	if dr.LI != nil && dr.LI.Visibility != "" {
		req.Visibility = dr.LI.Visibility
	}
	if len(dr.Parts) > 0 && len(dr.Parts[0].Media) == 1 {
		m := dr.Parts[0].Media[0]
		_, blob, err := d.Store.Media(ctx, m.Ref)
		if err != nil {
			return req, err
		}
		if m.Mime == store.MimePDF {
			title := ""
			if dr.LI != nil {
				title = dr.LI.DocTitle
			}
			req.Document = &LIDocument{Data: blob, Title: title}
		} else {
			req.Image = &LIImage{MIME: m.Mime, Data: blob, Alt: m.Alt}
		}
	}
	if dr.LI != nil && strings.TrimSpace(dr.LI.ArticleURL) != "" {
		if req.Image != nil || req.Document != nil {
			return req, errors.New("a link card cannot be combined with an image or a PDF")
		}
		art := &LIArticle{Source: dr.LI.ArticleURL, Title: dr.LI.ArticleTitle, Description: dr.LI.ArticleDescription}
		if dr.LI.Thumb != nil {
			_, blob, err := d.Store.Media(ctx, dr.LI.Thumb.Ref)
			if err != nil {
				return req, err
			}
			art.Thumbnail = &LIImage{MIME: dr.LI.Thumb.Mime, Data: blob}
		}
		req.Article = art
	}
	return req, nil
}

func (d *LIDispatcher) failed(ctx context.Context, dr *store.Draft, key string, err error) error {
	var pe *Error
	if !errors.As(err, &pe) {
		pe = &Error{Kind: Ambiguous, Msg: "the post may or may not be on LinkedIn"}
	}
	if pe.Status == 401 || strings.Contains(strings.ToLower(pe.Msg), "reconnect") || strings.Contains(strings.ToLower(pe.Msg), "access token") {
		if ferr := d.Store.FinishPart(ctx, key, store.Outcome{Status: store.LogFailed, Error: "Not posted. The LinkedIn token needs a reconnect."}); ferr != nil {
			return ferr
		}
		return d.Store.HoldLinkedIn(ctx, dr.ID, "The LinkedIn token needs a reconnect. Renew it in Settings. This draft stays approved.")
	}
	switch pe.Kind {
	case Ambiguous:
		if ferr := d.Store.FinishPart(ctx, key, store.Outcome{Status: store.LogUnknown, Error: pe.Error()}); ferr != nil {
			return ferr
		}
		d.logf("linkedin draft %d: outcome unknown: %s", dr.ID, pe.Msg)
		return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusFailed, store.ReviewMessageLinkedIn())
	case RateLimited, NotSent:
		return d.retry(ctx, dr, key, pe)
	default:
		if ferr := d.Store.FinishPart(ctx, key, store.Outcome{Status: store.LogFailed, Error: pe.Error()}); ferr != nil {
			return ferr
		}
		return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusFailed, pe.Error())
	}
}

func (d *LIDispatcher) retry(ctx context.Context, dr *store.Draft, key string, pe *Error) error {
	now := d.Store.Now()
	attempt := dr.Attempts + 1
	retryAt := pe.RetryAt
	if pe.Kind != RateLimited || retryAt.IsZero() || !retryAt.After(now) {
		retryAt = now.Add(Backoff(attempt))
	}
	if retryAt.After(now.Add(MaxRateLimitWait)) {
		retryAt = now.Add(MaxRateLimitWait)
	}
	if attempt >= d.maxAttempts() {
		if err := d.Store.FinishPart(ctx, key, store.Outcome{Status: store.LogFailed, Error: pe.Error()}); err != nil {
			return err
		}
		return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusFailed, fmt.Sprintf("Gave up after %d attempts: %s", attempt, pe.Msg))
	}
	if err := d.Store.FinishPart(ctx, key, store.Outcome{Status: store.LogRetry, Error: pe.Error(), RetryAt: retryAt}); err != nil {
		return err
	}
	return d.Store.Defer(ctx, dr.ID, retryAt, fmt.Sprintf("%s. Attempt %d of %d; retrying automatically.", pe.Msg, attempt, d.maxAttempts()))
}

func (d *LIDispatcher) fail(ctx context.Context, dr *store.Draft, msg string) error {
	return d.Store.FinishLinkedIn(ctx, dr.ID, store.StatusFailed, msg)
}

func attachCount(r LIRequest) int {
	if r.Image != nil || r.Document != nil {
		return 1
	}
	return 0
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// StartLinkedIn runs the LinkedIn dispatcher until ctx is cancelled.
// The caller starts it only when LinkedIn is enabled and live.
func StartLinkedIn(ctx context.Context, st *store.Store, pub LIPublisher, loc *time.Location, logw io.Writer) <-chan struct{} {
	d := &LIDispatcher{Store: st, Poster: pub, Loc: loc, Log: log.New(logw, "xpost linkedin: ", log.LstdFlags)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := d.Reconcile(ctx); err != nil {
			d.logf("startup reconcile: %v", err)
		}
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			if err := d.RunDue(ctx, d.Store.Now()); err != nil {
				d.logf("dispatch: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return done
}
