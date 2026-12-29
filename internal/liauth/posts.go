package liauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/scott/xpost/internal/liauth/little"
	"github.com/scott/xpost/internal/poster"
	"github.com/scott/xpost/internal/store"
)

// LIPoster publishes to a personal LinkedIn profile through the versioned
// Posts, Images and Documents APIs. cmd/xpost does not start it in slice 1.
// It never logs a token, post text or file bytes.
type LIPoster struct {
	Store  *store.Store
	Client *Client
}

// Image is one uploaded picture.
type Image struct {
	MIME string
	Data []byte
	Alt  string
}

// Document is one PDF carousel.
type Document struct {
	Data  []byte
	Title string
}

// Article is an explicit link card. It is never the default. Thumbnail is
// optional and must be an image, not a PDF.
type Article struct {
	Source      string
	Title       string
	Description string
	Thumbnail   *Image
}

// PublishInput is one personal post. At most one of Image, Document or Article.
type PublishInput struct {
	Account    string
	Commentary string // raw approved text; escaped at send time
	Visibility string // PUBLIC (default) or CONNECTIONS
	Image      *Image
	Document   *Document
	Article    *Article
}

// Posted is the provider's reply. CostMicros is always 0.
type Posted struct {
	PostID     string
	URL        string
	CostMicros int64
}

// Ready reports whether account is a LinkedIn account with a usable token.
// Expiring tokens are still usable. Expired tokens and a stored reconnect are not.
func (p *LIPoster) Ready(ctx context.Context, account string) error {
	if _, err := p.ready(ctx, account); err != nil {
		return err
	}
	return nil
}

func (p *LIPoster) ready(ctx context.Context, account string) (*store.LIConn, error) {
	net, err := p.Store.AccountNetwork(ctx, account)
	if err != nil || net != store.NetworkLinkedIn {
		return nil, ErrNotLinkedIn
	}
	c, err := p.Store.LIConnection(ctx, account)
	if err != nil {
		return nil, ErrNotConnected
	}
	if Health(c.Status, c.ExpiresAt, p.Store.Now()) == StatusReconnect {
		return nil, ErrReconnect
	}
	return c, nil
}

// ErrNotLinkedIn means the account is not a personal LinkedIn account.
var ErrNotLinkedIn = errors.New("not a LinkedIn account")

// ErrNotConnected means the account has no LinkedIn connection.
var ErrNotConnected = errors.New("this account is not connected to LinkedIn")

// ErrReconnect means the owner must connect again.
var ErrReconnect = errors.New("this LinkedIn account needs to be reconnected")

// Post implements poster.Poster for a plain text post.
func (p *LIPoster) Post(ctx context.Context, r poster.Request) (poster.Result, error) {
	out, err := p.Publish(ctx, PublishInput{Account: r.Account, Commentary: r.Text})
	if err != nil {
		return poster.Result{}, err
	}
	return poster.Result{PostID: out.PostID, URL: out.URL}, nil
}

// Publish sends one post. cost is always 0.
func (p *LIPoster) Publish(ctx context.Context, in PublishInput) (Posted, error) {
	n := 0
	if in.Image != nil {
		n++
	}
	if in.Document != nil {
		n++
	}
	if in.Article != nil {
		n++
	}
	if n > 1 {
		return Posted{}, &poster.Error{Kind: poster.Refused, Msg: "a LinkedIn post can have one image, one PDF, or one link card"}
	}
	if little.TooLong(in.Commentary) {
		return Posted{}, &poster.Error{Kind: poster.Refused, Msg: "the post is over 3,000 characters"}
	}
	vis := in.Visibility
	if vis == "" {
		vis = "PUBLIC"
	}
	if vis != "PUBLIC" && vis != "CONNECTIONS" {
		return Posted{}, &poster.Error{Kind: poster.Refused, Msg: "visibility must be PUBLIC or CONNECTIONS"}
	}
	conn, err := p.ready(ctx, in.Account)
	if err != nil {
		return Posted{}, &poster.Error{Kind: poster.NotSent, Msg: err.Error()}
	}
	access, gen, err := p.access(ctx, in.Account, conn)
	if err != nil {
		return Posted{}, classify(err)
	}
	var content any
	switch {
	case in.Image != nil:
		urn, uerr := p.uploadImage(ctx, in.Account, &gen, &access, conn.PersonURN, in.Image)
		if uerr != nil {
			return Posted{}, uerr
		}
		content = map[string]any{"media": map[string]any{"id": urn, "altText": in.Image.Alt}}
	case in.Document != nil:
		if strings.TrimSpace(in.Document.Title) == "" {
			return Posted{}, &poster.Error{Kind: poster.Refused, Msg: "a PDF post needs a document title"}
		}
		urn, uerr := p.uploadDocument(ctx, in.Account, &gen, &access, conn.PersonURN, in.Document)
		if uerr != nil {
			return Posted{}, uerr
		}
		content = map[string]any{"media": map[string]any{"id": urn, "title": in.Document.Title}}
	case in.Article != nil:
		art := map[string]any{"source": in.Article.Source, "title": in.Article.Title}
		if in.Article.Description != "" {
			art["description"] = in.Article.Description
		}
		if in.Article.Thumbnail != nil {
			urn, uerr := p.uploadImage(ctx, in.Account, &gen, &access, conn.PersonURN, in.Article.Thumbnail)
			if uerr != nil {
				return Posted{}, uerr
			}
			art["thumbnail"] = urn
		}
		content = map[string]any{"article": art}
	}
	body := map[string]any{
		"author":     conn.PersonURN,
		"commentary": little.Escape(in.Commentary),
		"visibility": vis,
		"distribution": map[string]any{
			"feedDistribution":               "MAIN_FEED",
			"targetEntities":                 []any{},
			"thirdPartyDistributionChannels": []any{},
		},
		"lifecycleState":            "PUBLISHED",
		"isReshareDisabledByAuthor": false,
	}
	if content != nil {
		body["content"] = content
	}
	urn, err := p.createPost(ctx, in.Account, gen, access, body)
	if err != nil {
		return Posted{}, err
	}
	return Posted{PostID: urn, URL: p.Client.Cfg.FeedURL(urn), CostMicros: 0}, nil
}

func (p *LIPoster) access(ctx context.Context, account string, c *store.LIConn) (string, int64, error) {
	t, err := p.Store.LITokensFor(ctx, account)
	if err != nil {
		return "", 0, err
	}
	if p.Store.Now().Before(t.Expiry) {
		return t.Access, c.Generation, nil
	}
	if t.Refresh == "" {
		p.Store.MarkLIReconnect(ctx, account, c.Generation, "access token expired")
		return "", 0, ErrReconnect
	}
	nt, err := p.Client.Refresh(ctx, t.Refresh)
	if err != nil {
		p.Store.MarkLIReconnect(ctx, account, c.Generation, "refresh refused")
		return "", 0, ErrReconnect
	}
	ok, err := p.Store.UpdateLITokens(ctx, account, c.Generation, store.LITokens{
		Access: nt.Access, Refresh: nt.Refresh, Expiry: nt.Expiry, RefreshExpiry: nt.RefreshExpiry, Scope: nt.Scope,
	})
	if err != nil || !ok {
		return "", 0, ErrReconnect
	}
	return nt.Access, c.Generation + 1, nil
}

func (p *LIPoster) uploadImage(ctx context.Context, account string, gen *int64, access *string, owner string, img *Image) (string, error) {
	if len(img.Alt) > 4086 {
		return "", &poster.Error{Kind: poster.Refused, Msg: "alt text is over 4,086 characters"}
	}
	switch img.MIME {
	case "image/jpeg", "image/png", "image/gif":
	default:
		return "", &poster.Error{Kind: poster.Refused, Msg: "LinkedIn images must be JPEG, PNG or GIF"}
	}
	urn, uploadURL, err := p.initUpload(ctx, account, gen, access, "/rest/images", "image", owner)
	if err != nil {
		return "", err
	}
	if err := p.putBinary(ctx, account, gen, access, uploadURL, img.MIME, img.Data); err != nil {
		return "", err
	}
	return urn, nil
}

func (p *LIPoster) uploadDocument(ctx context.Context, account string, gen *int64, access *string, owner string, doc *Document) (string, error) {
	if !bytes.HasPrefix(doc.Data, []byte("%PDF-")) {
		return "", &poster.Error{Kind: poster.Refused, Msg: "the document is not a PDF"}
	}
	urn, uploadURL, err := p.initUpload(ctx, account, gen, access, "/rest/documents", "document", owner)
	if err != nil {
		return "", err
	}
	if err := p.putBinary(ctx, account, gen, access, uploadURL, "application/pdf", doc.Data); err != nil {
		return "", err
	}
	return urn, nil
}

func (p *LIPoster) initUpload(ctx context.Context, account string, gen *int64, access *string, path, field, owner string) (urn, uploadURL string, err error) {
	raw, err := p.rest(ctx, account, gen, access, "POST", path+"?action=initializeUpload", map[string]any{
		"initializeUploadRequest": map[string]string{"owner": owner},
	}, "upload")
	if err != nil {
		return "", "", err
	}
	var out struct {
		Value struct {
			UploadURL string `json:"uploadUrl"`
			Image     string `json:"image"`
			Document  string `json:"document"`
		} `json:"value"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Value.UploadURL == "" {
		return "", "", &poster.Error{Kind: poster.Ambiguous, Msg: "LinkedIn accepted the upload request but the reply was unreadable"}
	}
	urn = out.Value.Image
	if field == "document" {
		urn = out.Value.Document
	}
	if !strings.HasPrefix(urn, "urn:li:") {
		return "", "", &poster.Error{Kind: poster.Ambiguous, Msg: "LinkedIn accepted the upload request but the reply was unreadable"}
	}
	return urn, out.Value.UploadURL, nil
}

func (p *LIPoster) putBinary(ctx context.Context, account string, gen *int64, access *string, uploadURL, mime string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, "PUT", uploadURL, bytes.NewReader(data))
	if err != nil {
		return &poster.Error{Kind: poster.NotSent, Msg: "could not build the upload"}
	}
	req.Header.Set("Authorization", "Bearer "+*access)
	req.Header.Set("Content-Type", mime)
	resp, err := p.Client.HTTP.Do(req)
	if err != nil {
		return transport(err, false)
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 == 2 {
		return nil
	}
	// The binary upload runs before POST /rest/posts, so nothing has been
	// published. 401 and other 4xx are refusals. 5xx stays not-sent.
	if resp.StatusCode == http.StatusUnauthorized {
		p.noteUnauthorized(ctx, account, *gen)
		return &poster.Error{Kind: poster.Refused, Status: resp.StatusCode, Msg: "LinkedIn rejected the access token"}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return &poster.Error{Kind: poster.RateLimited, Status: resp.StatusCode, Msg: "rate limited by LinkedIn"}
	}
	if resp.StatusCode/100 == 4 {
		return &poster.Error{Kind: poster.Refused, Status: resp.StatusCode, Msg: safeDetail(rb)}
	}
	return classifyHTTP(resp.StatusCode, rb, false)
}

func (p *LIPoster) createPost(ctx context.Context, account string, gen int64, access string, body map[string]any) (string, error) {
	raw, status, hdr, err := p.restFull(ctx, account, &gen, &access, "POST", "/rest/posts", body, true)
	if err != nil {
		return "", err
	}
	_ = raw
	_ = status
	urn := hdr.Get("X-Restli-Id")
	if !strings.HasPrefix(urn, "urn:li:") {
		return "", &poster.Error{Kind: poster.Ambiguous, Status: status, Msg: "LinkedIn accepted the post but the id was unreadable"}
	}
	return urn, nil
}

// rest calls a /rest/ endpoint. A failure before the post itself is not ambiguous.
func (p *LIPoster) rest(ctx context.Context, account string, gen *int64, access *string, method, path string, body any, what string) ([]byte, error) {
	post := what == "post"
	b, _, _, err := p.restFull(ctx, account, gen, access, method, path, body, post)
	return b, err
}

func (p *LIPoster) restFull(ctx context.Context, account string, gen *int64, access *string, method, path string, body any, post bool) ([]byte, int, http.Header, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, nil, &poster.Error{Kind: poster.NotSent, Msg: "could not build the request"}
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.Client.Cfg.APIURL+path, rdr)
	if err != nil {
		return nil, 0, nil, &poster.Error{Kind: poster.NotSent, Msg: "could not build the request"}
	}
	req.Header.Set("Authorization", "Bearer "+*access)
	req.Header.Set("Linkedin-Version", p.Client.Cfg.Version)
	req.Header.Set("X-Restli-Protocol-Version", RestliProtocol)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.Client.HTTP.Do(req)
	if err != nil {
		return nil, 0, nil, transport(err, post)
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		p.noteUnauthorized(ctx, account, *gen)
		return nil, resp.StatusCode, resp.Header, &poster.Error{Kind: poster.NotSent, Status: resp.StatusCode, Msg: "LinkedIn rejected the access token"}
	}
	if resp.StatusCode/100 != 2 {
		return nil, resp.StatusCode, resp.Header, classifyHTTP(resp.StatusCode, rb, post)
	}
	return rb, resp.StatusCode, resp.Header, nil
}

func (p *LIPoster) noteUnauthorized(ctx context.Context, account string, gen int64) {
	p.Store.MarkLIReconnect(ctx, account, gen, "LinkedIn rejected the access token")
}

func classify(err error) error {
	var pe *poster.Error
	if errors.As(err, &pe) {
		return pe
	}
	if errors.Is(err, ErrNotConnected) || errors.Is(err, ErrReconnect) || errors.Is(err, ErrNotLinkedIn) || errors.Is(err, ErrNotConfigured) {
		return &poster.Error{Kind: poster.NotSent, Msg: err.Error()}
	}
	return &poster.Error{Kind: poster.NotSent, Msg: "could not use the LinkedIn token"}
}

// classifyHTTP maps a non-2xx from LinkedIn.
// post is true only for POST /rest/posts, where a 409, a 5xx or a timeout
// may have created the post (Unknown, never retried). A media-not-ready 4xx
// is NotSent so the dispatcher retries it. 401 is handled by the caller.
func classifyHTTP(status int, body []byte, post bool) error {
	switch {
	case status == http.StatusTooManyRequests:
		return &poster.Error{Kind: poster.RateLimited, Status: status, Msg: "rate limited by LinkedIn"}
	case post && status == http.StatusConflict:
		return &poster.Error{Kind: poster.Ambiguous, Status: status, Msg: "LinkedIn returned a conflict; the post may or may not exist"}
	case post && (status/100 == 5 || status == http.StatusRequestTimeout):
		return &poster.Error{Kind: poster.Ambiguous, Status: status, Msg: "LinkedIn server error; the post may or may not exist"}
	case !post && (status/100 == 5 || status == http.StatusRequestTimeout || status == http.StatusConflict):
		return &poster.Error{Kind: poster.NotSent, Status: status, Msg: "LinkedIn did not accept the upload"}
	case mediaNotReady(status, body):
		return &poster.Error{Kind: poster.NotSent, Status: status, Msg: "LinkedIn media is not ready yet"}
	default:
		return &poster.Error{Kind: poster.Refused, Status: status, Msg: safeDetail(body)}
	}
}

func mediaNotReady(status int, body []byte) bool {
	if status != http.StatusBadRequest && status != http.StatusNotFound && status != http.StatusUnprocessableEntity {
		return false
	}
	s := strings.ToLower(string(body))
	return strings.Contains(s, "not ready") || strings.Contains(s, "media_not_ready") || strings.Contains(s, "asset_processing")
}

func safeDetail(b []byte) string {
	var p struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	json.Unmarshal(b, &p)
	msg := strings.TrimSpace(p.Message)
	if msg == "" {
		msg = strings.TrimSpace(p.Code)
	}
	if msg == "" {
		return "LinkedIn refused the request"
	}
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	if r := []rune(msg); len(r) > 180 {
		msg = string(r[:180])
	}
	return msg
}

// transport: a dial that never connected was not sent. A timeout or a drop
// on the post itself is ambiguous. The same failure on an upload is not,
// because no post was created.
func transport(err error, post bool) error {
	var op *net.OpError
	var dns *net.DNSError
	if errors.As(err, &dns) || (errors.As(err, &op) && op.Op == "dial") {
		return &poster.Error{Kind: poster.NotSent, Msg: "could not connect to LinkedIn"}
	}
	var ne net.Error
	timeout := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
	if post && (timeout || err != nil) {
		msg := "connection to LinkedIn failed; the post may or may not exist"
		if timeout {
			msg = "timed out waiting for LinkedIn; the post may or may not exist"
		}
		return &poster.Error{Kind: poster.Ambiguous, Msg: msg}
	}
	if timeout {
		return &poster.Error{Kind: poster.NotSent, Msg: "timed out waiting for LinkedIn"}
	}
	return &poster.Error{Kind: poster.NotSent, Msg: "could not reach LinkedIn"}
}
