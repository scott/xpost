package liauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/db"
	"github.com/scott/xpost/internal/liauth/lifake"
	"github.com/scott/xpost/internal/poster"
	"github.com/scott/xpost/internal/secret"
	"github.com/scott/xpost/internal/store"
)

func newLI(t *testing.T) (*store.Store, *lifake.Server, *Client, *LIPoster) {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	k, _ := secret.NewKey()
	st := store.New(d, k)
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	st.Now = func() time.Time { return now }
	if _, err := st.AddAccount(ctx, "sample_writer"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddLinkedInAccount(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	fake := &lifake.Server{
		ClientID: "example-li-client-id", ClientSecret: "example-li-secret",
		Members: map[string]lifake.Member{
			"alex": {Sub: "demoAlexSub", Name: "Alex Rivera", Picture: "https://example.com/alex.png"},
		},
		AutoApprove: "alex",
		Now:         st.Now,
	}
	fts := httptest.NewServer(fake.Handler())
	t.Cleanup(fts.Close)
	cfg := &Config{
		ClientID: "example-li-client-id", ClientSecret: "example-li-secret",
		AuthorizeURL: fts.URL + "/oauth/v2/authorization",
		TokenURL:     fts.URL + "/oauth/v2/accessToken",
		UserInfoURL:  fts.URL + "/v2/userinfo",
		APIURL:       fts.URL,
		WebURL:       "https://www.linkedin.com",
		Version:      DefaultVersion,
		RedirectURL:  "http://127.0.0.1/auth/linkedin/callback",
	}
	c := NewClient(cfg)
	c.Now = st.Now
	p := &LIPoster{Store: st, Client: c}
	return st, fake, c, p
}

func connectStopped(t *testing.T, st *store.Store, c *Client) {
	t.Helper()
	ctx := context.Background()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(c.AuthURL("state-1"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := resp.Location()
	if err != nil || loc.Query().Get("code") == "" {
		t.Fatalf("authorize: %d %v", resp.StatusCode, err)
	}
	if !strings.Contains(c.AuthURL("s"), "scope=openid%20profile%20w_member_social") && !strings.Contains(c.AuthURL("s"), "scope=openid+profile+w_member_social") {
		t.Fatalf("auth url %s", c.AuthURL("s"))
	}
	tok, err := c.Exchange(ctx, loc.Query().Get("code"))
	if err != nil {
		t.Fatal(err)
	}
	me, err := c.UserInfo(ctx, tok.Access)
	if err != nil {
		t.Fatal(err)
	}
	if me.URN != "urn:li:person:demoAlexSub" || me.Name != "Alex Rivera" {
		t.Fatalf("profile %+v", me)
	}
	if err := st.SaveLIConnection(ctx, "li:alex", store.LIConn{
		PersonURN: me.URN, Name: me.Name, PictureURL: me.Picture, Scope: tok.Scope, ExpiresAt: tok.Expiry,
	}, store.LITokens{Access: tok.Access, Refresh: tok.Refresh, Expiry: tok.Expiry, Scope: tok.Scope}); err != nil {
		t.Fatal(err)
	}
}

func TestPublishTextImagePDFArticle(t *testing.T) {
	st, fake, c, p := newLI(t)
	connectStopped(t, st, c)
	ctx := context.Background()
	if err := p.Ready(ctx, "sample_writer"); !errors.Is(err, ErrNotLinkedIn) {
		t.Fatalf("ready x: %v", err)
	}
	if err := p.Ready(ctx, "li:alex"); err != nil {
		t.Fatal(err)
	}
	text := "Example note #tag and # heading and a link https://example.com/blog/zero-click-post/"
	out, err := p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: text})
	if err != nil {
		t.Fatal(err)
	}
	if out.CostMicros != 0 || !strings.HasPrefix(out.PostID, "urn:li:share:") || !strings.Contains(out.URL, "/feed/update/"+out.PostID+"/") || strings.Contains(out.URL, "%") {
		t.Fatalf("posted %+v", out)
	}
	posts := fake.Posts()
	if len(posts) != 1 || posts[0].Version != DefaultVersion || posts[0].Restli != RestliProtocol {
		t.Fatalf("post headers %+v", posts)
	}
	if posts[0].Commentary != `Example note #tag and \# heading and a link https://example.com/blog/zero-click-post/` {
		t.Fatalf("commentary %q", posts[0].Commentary)
	}
	if fake.LastPostHeaders.Get("Linkedin-Version") != DefaultVersion || fake.LastPostHeaders.Get("X-Restli-Protocol-Version") != RestliProtocol || !strings.HasPrefix(fake.LastPostHeaders.Get("Authorization"), "Bearer ") {
		t.Fatalf("headers %v", fake.LastPostHeaders)
	}

	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	img, err := p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "Example image", Image: &Image{MIME: "image/png", Data: buf.Bytes(), Alt: "Example alt"}})
	if err != nil {
		t.Fatal(err)
	}
	posts = fake.Posts()
	media, _ := posts[len(posts)-1].Content["media"].(map[string]any)
	if media["altText"] != "Example alt" || !strings.HasPrefix(media["id"].(string), "urn:li:image:") {
		t.Fatalf("image content %#v", posts[len(posts)-1].Content)
	}
	up, ok := fake.UploadByURN(media["id"].(string))
	if !ok || !up.Done || up.MIME != "image/png" || up.Bytes != buf.Len() {
		t.Fatalf("upload %+v %v", up, ok)
	}
	_ = img

	pdf := []byte("%PDF-1.4\nexample\n")
	if _, err := p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "Example pdf", Document: &Document{Data: pdf, Title: "Example notes"}}); err != nil {
		t.Fatal(err)
	}
	posts = fake.Posts()
	media, _ = posts[len(posts)-1].Content["media"].(map[string]any)
	if media["title"] != "Example notes" || !strings.HasPrefix(media["id"].(string), "urn:li:document:") {
		t.Fatalf("pdf content %#v", posts[len(posts)-1].Content)
	}

	if _, err := p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "Example card", Article: &Article{Source: "https://example.com/notes", Title: "Example", Description: "A sample page", Thumbnail: &Image{MIME: "image/png", Data: buf.Bytes(), Alt: "thumb"}}}); err != nil {
		t.Fatal(err)
	}
	posts = fake.Posts()
	art, _ := posts[len(posts)-1].Content["article"].(map[string]any)
	if art["source"] != "https://example.com/notes" || art["title"] != "Example" || !strings.HasPrefix(art["thumbnail"].(string), "urn:li:image:") {
		t.Fatalf("article %#v", art)
	}
}

func TestPublishErrors(t *testing.T) {
	st, fake, c, p := newLI(t)
	connectStopped(t, st, c)
	ctx := context.Background()
	kind := func(err error) poster.Kind {
		t.Helper()
		var pe *poster.Error
		if !errors.As(err, &pe) {
			t.Fatalf("not a poster error: %v", err)
		}
		return pe.Kind
	}
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 429, Body: `{"message":"slow down"}`})
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.RateLimited {
		t.Fatal("429")
	}
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 409, Body: `{"message":"conflict"}`})
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.Ambiguous {
		t.Fatal("409")
	}
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 500, Body: `{"message":"down"}`})
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.Ambiguous {
		t.Fatal("500")
	}
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 422, Body: `{"message":"media not ready","code":"MEDIA_NOT_READY"}`})
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.NotSent {
		t.Fatal("not ready")
	}
	fake.Queue(lifake.Fault{Kind: lifake.Drop})
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.Ambiguous {
		t.Fatal("drop")
	}
	c.HTTP.Timeout = 50 * time.Millisecond
	fake.Queue(lifake.Fault{Kind: lifake.Hang})
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.Ambiguous {
		t.Fatal("timeout")
	}
	c.HTTP.Timeout = 30 * time.Second

	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 401, Body: `{"message":"expired"}`})
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.NotSent {
		t.Fatal("401")
	}
	conn, err := st.LIConnection(ctx, "li:alex")
	if err != nil || conn.Status != store.LIReconnect {
		t.Fatalf("status %+v %v", conn, err)
	}
	if err := p.Ready(ctx, "li:alex"); !errors.Is(err, ErrReconnect) {
		t.Fatalf("ready after 401: %v", err)
	}
	calls := fake.PostCount()
	if kind(second(p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "a"}))) != poster.NotSent {
		t.Fatal("publish while reconnect")
	}
	if fake.PostCount() != calls {
		t.Fatal("expired connection still called LinkedIn")
	}

	// classify the upload side without a live post.
	if k := classifyKind(classifyHTTP(http.StatusInternalServerError, nil, false)); k != poster.NotSent {
		t.Fatalf("upload 500 %v", k)
	}
	if k := classifyKind(classifyHTTP(http.StatusConflict, nil, false)); k != poster.NotSent {
		t.Fatalf("upload 409 %v", k)
	}
}

func TestPutUploadStatus(t *testing.T) {
	var pngData bytes.Buffer
	png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	cases := []struct {
		status    int
		kind      poster.Kind
		reconnect bool
	}{
		{http.StatusUnauthorized, poster.Refused, true},
		{http.StatusTooManyRequests, poster.RateLimited, false},
		{http.StatusBadRequest, poster.Refused, false},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			st, _, c, p := newLI(t)
			ctx := context.Background()
			exp := st.Now().Add(40 * 24 * time.Hour)
			if err := st.SaveLIConnection(ctx, "li:alex", store.LIConn{
				PersonURN: "urn:li:person:demoAlexSub", Name: "Alex Rivera", ExpiresAt: exp, Scope: "w_member_social",
			}, store.LITokens{Access: "example-access-token", Expiry: exp, Scope: "w_member_social"}); err != nil {
				t.Fatal(err)
			}
			var puts, posts int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/rest/images":
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]any{"value": map[string]any{
						"uploadUrl": "http://" + r.Host + "/upload",
						"image":     "urn:li:image:example",
					}})
				case r.Method == http.MethodPut && r.URL.Path == "/upload":
					puts++
					w.WriteHeader(tc.status)
				case r.Method == http.MethodPost && r.URL.Path == "/rest/posts":
					posts++
					w.WriteHeader(http.StatusCreated)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			c.Cfg.APIURL = srv.URL
			_, err := p.Publish(ctx, PublishInput{
				Account: "li:alex", Commentary: "Example image",
				Image: &Image{MIME: "image/png", Data: pngData.Bytes(), Alt: "Example alt"},
			})
			var pe *poster.Error
			if !errors.As(err, &pe) || pe.Kind != tc.kind || pe.Status != tc.status {
				t.Fatalf("got %v", err)
			}
			if puts != 1 || posts != 0 {
				t.Fatalf("puts %d posts %d", puts, posts)
			}
			conn, err := st.LIConnection(ctx, "li:alex")
			if err != nil {
				t.Fatal(err)
			}
			if tc.reconnect && conn.Status != store.LIReconnect {
				t.Fatalf("status %s", conn.Status)
			}
			if !tc.reconnect && conn.Status == store.LIReconnect {
				t.Fatal("marked reconnect")
			}
		})
	}
}

func second(p Posted, err error) error { return err }

func classifyKind(err error) poster.Kind {
	var pe *poster.Error
	if errors.As(err, &pe) {
		return pe.Kind
	}
	return -1
}

func TestExpiredTokenDoesNotCall(t *testing.T) {
	st, fake, c, p := newLI(t)
	connectStopped(t, st, c)
	ctx := context.Background()
	if _, err := st.DB.Exec(`UPDATE li_connections SET expires_at = ?`, st.Now().Add(-time.Hour).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	calls := fake.PostCount()
	var pe *poster.Error
	_, err := p.Publish(ctx, PublishInput{Account: "li:alex", Commentary: "too late"})
	if !errors.As(err, &pe) || pe.Kind != poster.NotSent {
		t.Fatalf("expired: %v", err)
	}
	if fake.PostCount() != calls {
		t.Fatal("expired token called LinkedIn")
	}
	conn, _ := st.LIConnection(ctx, "li:alex")
	if Health(conn.Status, conn.ExpiresAt, st.Now()) != StatusReconnect {
		t.Fatalf("health %s exp %s", conn.Status, conn.ExpiresAt)
	}
}
