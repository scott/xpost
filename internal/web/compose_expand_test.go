package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/store"
)

// multiEnv enables X, LinkedIn, and Blogs along with a rewrite-capable agent
// ("grokbot") pointed at a local TLS webhook receiver.
type multiEnv struct {
	*rwEnv
	blog *store.Blog
}

func newMultiEnv(t *testing.T, withBlog, withLI bool) *multiEnv {
	t.Helper()
	h := newHookRecv(t)
	e := newEnv(t, func(c *Config) {
		loopbackHooks(h)(c)
		c.BlogsEnabled = true
		c.LinkedInEnabled = true
	})
	c, _ := e.setupOwner()
	tok, sec := e.token("grokbot", store.ScopeDraftsWrite, store.ScopeLogRead, store.ScopeDraftsRevise)
	r := c.post("/settings", "/settings/webhooks/"+strconvI(tok.ID), url.Values{
		"op": {"save"}, "url": {h.srv.URL + "/hook"}, "key": {hookKey},
	})
	if r.status != http.StatusSeeOther || !strings.Contains(r.loc, "done=hooksaved") {
		t.Fatalf("save webhook: %d %s %s", r.status, r.loc, r.body)
	}
	var b *store.Blog
	if withBlog {
		b = e.readyBlog("notes.example.test")
	}
	if withLI {
		if _, err := e.st.AddLinkedInAccount(context.Background(), "alex"); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SaveLIConnection(context.Background(), "li:alex", store.LIConn{
			PersonURN: "urn:li:person:demoAlex",
			Name:      "Alex Rivera",
			Scope:     "openid profile w_member_social",
			Status:    store.LIConnected,
			ExpiresAt: testNow.Add(45 * 24 * time.Hour),
		}, store.LITokens{Access: "sample-li-token"}); err != nil {
			t.Fatal(err)
		}
	}
	return &multiEnv{rwEnv: &rwEnv{e, c, h, tok, sec}, blog: b}
}

func TestComposeKindSwitcherAndFlags(t *testing.T) {
	// X-only install (LinkedIn and Blogs off): no kind tabs, LinkedIn/Blog compose 404.
	e := newEnv(t, func(c *Config) { c.BlogsEnabled = false; c.LinkedInEnabled = false })
	c, _ := e.setupOwner()
	pg := c.get("/compose").body
	mustLack(t, pg, `class="seg kseg ckind"`, `/compose?kind=linkedin`, `/compose?kind=blog`)
	if r := c.get("/compose?kind=linkedin"); r.status != http.StatusNotFound {
		t.Fatalf("linkedin compose when off: %d", r.status)
	}
	if r := c.get("/compose?kind=blog"); r.status != http.StatusNotFound {
		t.Fatalf("blog compose when off: %d", r.status)
	}
	if r := c.post("/compose", "/compose", url.Values{"kind": {"blog"}, "op": {"draft"}}); r.status != http.StatusNotFound {
		t.Fatalf("POST blog compose when off: %d", r.status)
	}

	// Enabled install: X, LinkedIn, Blog switcher on all three composers and
	// queue kind tabs pre-select the matching composer kind.
	m := newMultiEnv(t, true, true)
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/compose", []string{`class="seg kseg ckind"`, `/compose?kind=x`, `/compose?kind=linkedin`, `/compose?kind=blog`, `Expand / Rewrite`, `grokbot`}},
		{"/compose?kind=linkedin", []string{`class="seg kseg ckind"`, `name="kind" value="linkedin"`, `li:alex`, `Expand / Rewrite`, `data-primary-submit name="op" value="save"`, `data-kbd-hint="to save as draft"`}},
		{"/compose?kind=blog", []string{`class="seg kseg ckind"`, `name="kind" value="blog"`, `notes.example.test`, `Expand / Rewrite`, `data-primary-submit name="op" value="draft"`, `data-kbd-hint="to save as draft"`}},
	} {
		r := m.c.get(tc.path)
		if r.status != http.StatusOK {
			t.Fatalf("GET %s: %d", tc.path, r.status)
		}
		mustHave(t, r.body, tc.want...)
		mustLack(t, r.body, "<script>", "onclick=", ` style="`)
		if n := checkPrimaries(t, tc.path, r.body); n != 1 {
			t.Errorf("%s: got %d primary-submit forms, want 1", tc.path, n)
		}
	}
	// LinkedIn composer form only shows LinkedIn account radio options, never X handles.
	liBody := m.c.get("/compose?kind=linkedin").body
	mustLack(t, liBody, `name="account" value="sample_writer"`, `name="account" value="sample_maker"`)
	// Queue kind views point their New post button at that kind.
	mustHave(t, m.c.get("/queue?kind=linkedin").body, `href="/compose?kind=linkedin"`)
	mustHave(t, m.c.get("/queue?kind=blog").body, `href="/compose?kind=blog"`)
	mustHave(t, m.c.get("/queue").body, `href="/compose"`)
}

func TestComposeOnlyLinkedInOrOnlyBlogNoXAccounts(t *testing.T) {
	// No X accounts, only a blog: /compose opens Blog composer instead of noaccts redirect.
	e := newEnv(t, func(c *Config) { c.BlogsEnabled = true })
	e.st.DB.ExecContext(context.Background(), `DELETE FROM accounts WHERE kind = 'x' AND network = 'x'`)
	c, _ := e.setupOwner()
	e.readyBlog("notes.example.test")
	r := c.get("/compose")
	if r.status != http.StatusOK {
		t.Fatalf("blog-only /compose: %d %s", r.status, r.loc)
	}
	mustHave(t, r.body, `name="kind" value="blog"`, `notes.example.test`)
	// Clicking X tab shows friendly empty state instead of crashing.
	rx := c.get("/compose?kind=x")
	if rx.status != http.StatusOK || !strings.Contains(rx.body, "No X accounts yet.") {
		t.Fatalf("blog-only /compose?kind=x: %d", rx.status)
	}

	// No X accounts, only LinkedIn: /compose opens LinkedIn composer.
	e2 := newEnv(t, func(c *Config) { c.LinkedInEnabled = true })
	e2.st.DB.ExecContext(context.Background(), `DELETE FROM accounts WHERE kind = 'x' AND network = 'x'`)
	c2, _ := e2.setupOwner()
	if _, err := e2.st.AddLinkedInAccount(context.Background(), "alex"); err != nil {
		t.Fatal(err)
	}
	r2 := c2.get("/compose")
	if r2.status != http.StatusOK {
		t.Fatalf("li-only /compose: %d %s", r2.status, r2.loc)
	}
	mustHave(t, r2.body, `name="kind" value="linkedin"`, `li:alex`)
}

func TestComposeBlogSaveScheduleAndExpand(t *testing.T) {
	m := newMultiEnv(t, true, false)
	ctx := context.Background()

	// 1. Preview renders Markdown without saving.
	f := url.Values{
		"kind": {"blog"}, "blog_id": {strconvI(m.blog.ID)},
		"title": {"Preview test"}, "markdown": {"Hello **world**."},
		"date": {"2026-06-03"}, "time": {"07:00"}, "op": {"preview"},
	}
	prev := m.c.post("/compose?kind=blog", "/compose", f)
	if prev.status != http.StatusOK || !strings.Contains(prev.body, "<strong>world</strong>") {
		t.Fatalf("preview: %d %s", prev.status, prev.body)
	}

	// 2. Save as draft with rough notes only (no title, no description, no slug):
	// title and slug are derived automatically, and empty description blocks Approve.
	f = url.Values{
		"kind": {"blog"}, "blog_id": {strconvI(m.blog.ID)},
		"markdown": {"Shipped SQLite WAL backups today.\n\nPoint 1: fast snapshots."},
		"date":     {"2026-06-03"}, "time": {"07:00"}, "op": {"draft"},
	}
	r := m.c.post("/compose?kind=blog", "/compose", f)
	if r.status != http.StatusSeeOther || !strings.Contains(r.loc, "/queue?kind=blog&done=drafted") {
		t.Fatalf("blog draft: %d %s %s", r.status, r.loc, r.body)
	}
	ds, _ := m.st.Queue(ctx, store.Filter{Status: store.StatusPending, Kind: store.KindBlog})
	if len(ds) != 1 {
		t.Fatalf("expected 1 pending blog draft, got %d", len(ds))
	}
	d := ds[0]
	if d.TokenID != 0 || d.Source != store.OwnerSource || d.Post.Title != "Shipped SQLite WAL backups today." || d.Post.Slug != "shipped-sqlite-wal-backups-today" || d.Post.Description != "" {
		t.Fatalf("draft post: %+v", d.Post)
	}
	// Approve blocked until description is filled.
	if ar := m.c.post("/queue?kind=blog", path(d.ID, "/approve"), m.ownerForm(d.ID, url.Values{"return": {"/queue?kind=blog"}})); ar.status != http.StatusConflict || !strings.Contains(ar.body, "one-line description") {
		t.Fatalf("approve without description: %d %s", ar.status, ar.body)
	}

	// 3. Schedule directly on a ready blog creates an approved blog post.
	f = url.Values{
		"kind": {"blog"}, "blog_id": {strconvI(m.blog.ID)},
		"title": {"Full blog post"}, "description": {"One-line summary."},
		"tags": {"go, sqlite"}, "markdown": {"Body paragraph for full post."},
		"date": {"2026-06-04"}, "time": {"07:00"}, "op": {"schedule"},
	}
	r = m.c.post("/compose?kind=blog", "/compose", f)
	if r.status != http.StatusSeeOther || !strings.Contains(r.loc, "/queue?kind=blog&status=approved") {
		t.Fatalf("blog schedule: %d %s %s", r.status, r.loc, r.body)
	}
	appr, _ := m.st.Queue(ctx, store.Filter{Status: store.StatusApproved, Kind: store.KindBlog})
	if len(appr) != 1 || appr[0].Post.Slug != "full-blog-post" || appr[0].Status != store.StatusApproved {
		t.Fatalf("approved blog: %+v", appr)
	}

	// 4. Expand / Rewrite starting from a single statement sends a blog rewrite
	// webhook to grokbot, and grokbot's revision completes the post.
	f = url.Values{
		"kind": {"blog"}, "blog_id": {strconvI(m.blog.ID)},
		"markdown": {"Single statement: zero-JS forms keep our latency predictable."},
		"rw_agent": {strconvI(m.tok.ID)},
		"rw_note":  {"Expand into a 3-paragraph post with a catchy title and description."},
		"date":     {"2026-06-05"}, "time": {"07:00"}, "op": {"expand"},
	}
	r = m.c.post("/compose?kind=blog", "/compose", f)
	if r.status != http.StatusSeeOther || !strings.Contains(r.loc, "/queue?kind=blog") || !strings.Contains(r.loc, "done=rewrite") {
		t.Fatalf("blog expand: %d %s %s", r.status, r.loc, r.body)
	}
	hits := m.hook.hits()
	if len(hits) != 1 {
		t.Fatalf("webhook hits: %d", len(hits))
	}
	var payload struct {
		Type      string `json:"type"`
		Kind      string `json:"kind"`
		RequestID int64  `json:"request_id"`
		DraftID   int64  `json:"draft_id"`
		Note      string `json:"note"`
		Post      struct {
			Site     string `json:"site"`
			Slug     string `json:"slug"`
			Title    string `json:"title"`
			Markdown string `json:"markdown"`
		} `json:"post"`
	}
	if err := json.Unmarshal(hits[0].body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Type != "rewrite.requested" || payload.Kind != "blog" || payload.Post.Site != "notes.example.test" ||
		payload.Note != "Expand into a 3-paragraph post with a catchy title and description." ||
		!strings.Contains(payload.Post.Markdown, "zero-JS forms") {
		t.Fatalf("blog expand payload: %s", hits[0].body)
	}
	// Queue shows Written by you + Waiting on grokbot.
	q := m.c.get("/queue?kind=blog").body
	mustHave(t, q, "Written by you", "Waiting on grokbot", `st rewriting`)
	mustLack(t, q, "from grokbot")

	// grokbot completes the post via /revise.
	rev := m.reviseBlog(m.sec, payload.DraftID, payload.RequestID, map[string]any{
		"title":       "Why Zero-JS Forms Keep Latency Predictable",
		"description": "How server-rendered HTML forms eliminate client bundles and keep interactions crisp.",
		"tags":        []string{"web", "performance"},
		"markdown":    "Zero-JS forms keep our latency predictable.\n\nNo bundle hydration means every interaction is a single round trip.",
	})
	if rev.status != http.StatusOK || !strings.Contains(rev.body, `"result":"revised"`) {
		t.Fatalf("blog expand revise: %d %s", rev.status, rev.body)
	}
	q = m.c.get("/queue?kind=blog").body
	mustHave(t, q, "Written by you", "revised by grokbot", "Previous version", "from you", "Why Zero-JS Forms Keep Latency Predictable")
	// Now Approve succeeds!
	if ar := m.c.post("/queue?kind=blog", path(payload.DraftID, "/approve"), m.ownerForm(payload.DraftID, url.Values{"return": {"/queue?kind=blog"}})); ar.status != http.StatusSeeOther {
		t.Fatalf("approve expanded blog: %d %s", ar.status, ar.body)
	}
}

func TestComposeXAndLinkedInExpandAndMultiAgent(t *testing.T) {
	m := newMultiEnv(t, false, true)
	enableCost(m.env, "2000")
	ctx := context.Background()

	// Add a second eligible agent to verify agent selection and isolation.
	h2 := newHookRecv(t)
	tok2, sec2 := m.token("other-bot", store.ScopeDraftsWrite, store.ScopeDraftsRevise)
	if err := m.st.SetAgentWebhook(ctx, m.owner, tok2.ID, h2.srv.URL+"/hook", hookKey); err != nil {
		t.Fatal(err)
	}

	// 1. X compose Expand / Rewrite with empty rw_note uses the default expand note
	// and sends to the chosen agent (grokbot).
	f := composeForm("16:00", "Shipped dark mode, zero JS, pure CSS variables.")
	f.Set("kind", "x")
	f.Set("rw_agent", strconvI(m.tok.ID))
	f.Set("op", "expand")
	r := m.c.compose(f)
	if r.status != http.StatusSeeOther || !strings.Contains(r.loc, "done=rewrite") {
		t.Fatalf("x expand: %d %s %s", r.status, r.loc, r.body)
	}
	hits := m.hook.hits()
	if len(hits) != 1 {
		t.Fatalf("grokbot hits: %d", len(hits))
	}
	var xp struct {
		Account   string                  `json:"account"`
		DraftID   int64                   `json:"draft_id"`
		RequestID int64                   `json:"request_id"`
		Note      string                  `json:"note"`
		Parts     []struct{ Text string } `json:"parts"`
	}
	json.Unmarshal(hits[0].body, &xp)
	if xp.Account != sm || xp.Note != defaultExpandNote || len(xp.Parts) != 1 {
		t.Fatalf("x expand payload: %s", hits[0].body)
	}
	// other-bot cannot hijack or read this draft.
	if bad := m.revise(sec2, xp.DraftID, xp.RequestID, "Hijacked"); bad.status != http.StatusNotFound {
		t.Fatalf("other-bot hijack: %d %s", bad.status, bad.body)
	}
	if bad := m.api("GET", "/api/v1"+path(xp.DraftID, ""), sec2, nil); bad.status != http.StatusNotFound {
		t.Fatalf("other-bot get: %d", bad.status)
	}
	// grokbot CAN read GET /api/v1/drafts/{id} and expand into a 2-part thread.
	if ok := m.api("GET", "/api/v1"+path(xp.DraftID, ""), m.sec, nil); ok.status != http.StatusOK || !strings.Contains(ok.body, `"state":"open"`) {
		t.Fatalf("grokbot get: %d %s", ok.status, ok.body)
	}
	rev := m.revise(m.sec, xp.DraftID, xp.RequestID, "We just shipped dark mode with zero JavaScript.", "Everything runs on CSS variables so there is no flash on load.")
	if rev.status != http.StatusOK || !strings.Contains(rev.body, `"result":"revised"`) {
		t.Fatalf("grokbot x revise: %d %s", rev.status, rev.body)
	}
	q := m.c.get("/queue").body
	mustHave(t, q, "Written by you", "revised by grokbot", "Previous version", "from you", "We just shipped dark mode with zero JavaScript.")
	mustLack(t, q, "from grokbot")

	// 2. LinkedIn compose Expand / Rewrite even when rough notes contain an em dash.
	lf := url.Values{
		"kind": {"linkedin"}, "account": {"li:alex"}, "visibility": {"PUBLIC"},
		"text": {"Quick note \u2014 we cut deploy time in half with immutable builds."},
		"date": {"2026-06-04"}, "time": {"08:30"},
		"rw_agent": {strconvI(m.tok.ID)},
		"rw_note":  {"Remove the em dash and turn into a crisp LinkedIn story."},
		"op":       {"expand"},
	}
	lr := m.c.post("/compose?kind=linkedin", "/compose", lf)
	if lr.status != http.StatusSeeOther || !strings.Contains(lr.loc, "/queue?kind=linkedin") || !strings.Contains(lr.loc, "done=rewrite") {
		t.Fatalf("li expand: %d %s %s", lr.status, lr.loc, lr.body)
	}
	hits = m.hook.hits()
	if len(hits) != 2 {
		t.Fatalf("expected 2 webhook hits, got %d", len(hits))
	}
	var lp struct {
		Kind      string `json:"kind"`
		Account   string `json:"account"`
		DraftID   int64  `json:"draft_id"`
		RequestID int64  `json:"request_id"`
		Note      string `json:"note"`
	}
	json.Unmarshal(hits[1].body, &lp)
	if lp.Kind != "linkedin" || lp.Account != "li:alex" || lp.Note != "Remove the em dash and turn into a crisp LinkedIn story." {
		t.Fatalf("li expand payload: %s", hits[1].body)
	}
	lrev := m.revise(m.sec, lp.DraftID, lp.RequestID, "Immutable builds cut our deploy time in half.\n\nNo more flaky server state.")
	if lrev.status != http.StatusOK || !strings.Contains(lrev.body, `"result":"revised"`) {
		t.Fatalf("li expand revise: %d %s", lrev.status, lrev.body)
	}
	lq := m.c.get("/queue?kind=linkedin").body
	mustHave(t, lq, "Written by you", "revised by grokbot", "Previous version", "<ins>", "<del>", "No more flaky server state.")
	if got := m.draft(lp.DraftID).Parts[0].Text; got != "Immutable builds cut our deploy time in half.\n\nNo more flaky server state." {
		t.Fatalf("revised linkedin text: %q", got)
	}

	// 3. Edit page Expand / Rewrite saves edits and triggers webhook.
	er := m.c.post(path(xp.DraftID, ""), path(xp.DraftID, ""), m.ownerForm(xp.DraftID, url.Values{
		"parts": {"1"}, "text_0": {"Updated rough note from edit page."},
		"date": {"2026-06-02"}, "time": {"16:00"},
		"rw_agent": {strconvI(m.tok.ID)}, "rw_note": {"Make it punchier"},
		"op": {"expand"},
	}))
	if er.status != http.StatusSeeOther || !strings.Contains(er.loc, "done=rewrite") {
		t.Fatalf("edit expand: %d %s %s", er.status, er.loc, er.body)
	}
	if d := m.draft(xp.DraftID); d.Parts[0].Text != "Updated rough note from edit page." {
		t.Fatalf("edit not saved before expand: %+v", d.Parts)
	}
	if len(m.hook.hits()) != 3 {
		t.Fatalf("expected 3 webhook hits after edit expand, got %d", len(m.hook.hits()))
	}

	// 4. Failed webhook delivery during compose expand still preserves the draft as Pending.
	m.hook.setStatus(http.StatusInternalServerError)
	f2 := composeForm("17:00", "Notes that should not be lost on webhook failure.")
	f2.Set("kind", "x")
	f2.Set("rw_agent", strconvI(m.tok.ID))
	f2.Set("op", "expand")
	r2 := m.c.compose(f2)
	if r2.status != http.StatusConflict || !strings.Contains(r2.body, "Saved as a pending draft") || !strings.Contains(r2.body, "HTTP 500") {
		t.Fatalf("failed expand: %d %s", r2.status, r2.body)
	}
	found := false
	for _, d := range owned(m.env) {
		if len(d.Parts) > 0 && d.Parts[0].Text == "Notes that should not be lost on webhook failure." && d.Status == store.StatusPending {
			found = true
		}
	}
	if !found {
		t.Fatal("draft was lost when expand webhook failed")
	}
}
