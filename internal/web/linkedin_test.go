package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/liauth"
	"github.com/scott/xpost/internal/liauth/lifake"
	"github.com/scott/xpost/internal/store"
)

func pdfBytes() []byte { return []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n") }

func TestPDFUploadAndRejection(t *testing.T) {
	e := newEnv(t, nil)
	_, sec := e.token("sample-agent")
	r := upload(e, sec, pdfBytes())
	var out struct {
		Ref    string `json:"media_ref"`
		MIME   string `json:"mime"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if r.status != http.StatusCreated {
		t.Fatalf("upload: %d %s", r.status, r.body)
	}
	if err := json.Unmarshal([]byte(r.body), &out); err != nil || out.Ref == "" || out.MIME != store.MimePDF || out.Width != 0 || out.Height != 0 {
		t.Fatalf("pdf json: %+v %s", out, r.body)
	}
	if r := upload(e, sec, []byte("this is not a pdf")); r.status != http.StatusBadRequest {
		t.Fatalf("non-pdf: %d %s", r.status, r.body)
	}
	e.st.PDFMaxBytes = 16
	if r := upload(e, sec, append([]byte("%PDF-"), bytesRepeat('x', 64)...)); r.status != http.StatusBadRequest || !strings.Contains(r.body, "PDF") {
		t.Fatalf("oversize: %d %s", r.status, r.body)
	}
	body := map[string]any{"account": sm, "proposed_at": testNow.Add(2 * time.Hour).Format(time.RFC3339),
		"parts": []map[string]any{{"text": "Example with a pdf", "media": []map[string]string{{"ref": out.Ref, "alt": "notes"}}}}}
	if r := e.api("POST", "/api/v1/drafts", sec, body); r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "PDF") {
		t.Fatalf("x draft: %d %s", r.status, r.body)
	}
	e.readyBlog("notes.example.test")
	blog := map[string]any{"kind": "blog", "site": "notes.example.test", "slug": "sample-pdf", "title": "Example post", "description": "Invented summary.",
		"markdown": "Example body.", "cover": map[string]string{"ref": out.Ref, "alt": "thumb"}}
	if r := e.api("POST", "/api/v1/drafts", sec, blog); r.status != http.StatusUnprocessableEntity || !strings.Contains(strings.ToLower(r.body), "thumbnail") {
		t.Fatalf("thumbnail: %d %s", r.status, r.body)
	}
	if r := e.api("POST", "/api/v1/drafts", sec, map[string]any{"kind": "linkedin", "account": "li:alex", "parts": []any{}}); r.status != http.StatusBadRequest {
		t.Fatalf("kind linkedin: %d %s", r.status, r.body)
	}
}

func TestLinkedInHiddenWhenOff(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	page := c.get("/settings/accounts")
	if page.status != http.StatusOK {
		t.Fatal(page.status)
	}
	mustLack(t, page.body, "Add a LinkedIn account", "data-addli", "data-li-banner", "li:alex", "Alex Rivera")
	mustHave(t, page.body, "X accounts")
	if r := c.get("/auth/linkedin/callback"); r.status != http.StatusNotFound {
		t.Fatalf("callback: %d", r.status)
	}
	if r := c.post("/settings/accounts", "/settings/accounts/li", url.Values{"handle": {"alex"}}); r.status != http.StatusNotFound {
		t.Fatalf("add: %d %s", r.status, r.loc)
	}
}

func TestLinkedInAccountsPage(t *testing.T) {
	fake := &lifake.Server{ClientID: "example-li-client-id", ClientSecret: "example-li-secret", AutoApprove: "alex",
		Members: map[string]lifake.Member{"alex": {Sub: "demoAlexSub", Name: "Alex Rivera", Picture: "https://example.com/alex.png"}}}
	fts := httptest.NewServer(fake.Handler())
	t.Cleanup(fts.Close)
	e := newEnv(t, func(c *Config) {
		c.LinkedInEnabled = true
		c.LI = &liauth.Config{ClientID: "example-li-client-id", ClientSecret: "example-li-secret",
			AuthorizeURL: fts.URL + "/oauth/v2/authorization", TokenURL: fts.URL + "/oauth/v2/accessToken",
			UserInfoURL: fts.URL + "/v2/userinfo", APIURL: fts.URL, Version: liauth.DefaultVersion}
	})
	fake.Now = e.clock
	c, _ := e.setupOwner()
	if strings.Contains(c.get("/settings/accounts").body, `style=`) {
		t.Fatal("inline style")
	}
	page := c.get("/settings/accounts")
	mustHave(t, page.body, "Add a LinkedIn account", "data-noli", ">Accounts</a>")
	if r := c.post("/settings/accounts", "/settings/accounts/li", url.Values{"handle": {"alex"}}); r.status != http.StatusSeeOther {
		t.Fatalf("add: %d %s %s", r.status, r.loc, r.body)
	}
	page = c.get("/settings/accounts")
	mustHave(t, page.body, `data-li-account="li:alex"`, `data-li-health="none"`, "Not connected")
	if !strings.Contains(page.h.Get("Content-Security-Policy"), fts.URL) {
		t.Fatalf("csp %s", page.h.Get("Content-Security-Policy"))
	}
	start := c.post("/settings/accounts", "/settings/accounts/li/alex/connect", nil)
	if start.status != http.StatusSeeOther || !strings.HasPrefix(start.loc, fts.URL+"/oauth/v2/authorization?") {
		t.Fatalf("connect: %d %s", start.status, start.loc)
	}
	auth, _ := url.Parse(start.loc)
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(auth.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cb, _ := url.Parse(resp.Header.Get("Location"))
	if cb == nil || cb.Path != liauth.CallbackPath {
		t.Fatalf("callback redirect %q", resp.Header.Get("Location"))
	}
	done := c.get(cb.RequestURI())
	if done.status != http.StatusSeeOther || !strings.Contains(done.loc, "done=li-connected") {
		t.Fatalf("done: %d %s %s", done.status, done.loc, done.body)
	}
	page = c.get("/settings/accounts")
	mustHave(t, page.body, "Alex Rivera", "urn:li:person:demoAlexSub", "Expires in", `data-li-health="connected"`, "Renew")
	if strings.Contains(page.body, "access-secret") || strings.Contains(page.body, "fake-li-") {
		t.Fatal("token rendered")
	}
	// 10 days left: expiring, banner level 14.
	exp := e.clock().Add(10 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if _, err := e.st.DB.Exec(`UPDATE li_connections SET expires_at = ? WHERE account = 'li:alex'`, exp); err != nil {
		t.Fatal(err)
	}
	page = c.get("/queue")
	mustHave(t, page.body, `data-li-banner="14"`, "expires in 10 days")
	acc := c.get("/settings/accounts")
	mustHave(t, acc.body, `data-li-health="expiring"`, "Expires in 10 days", "Renew")
	// 20 hours: one day.
	exp = e.clock().Add(20 * time.Hour).UTC().Format(time.RFC3339)
	e.st.DB.Exec(`UPDATE li_connections SET expires_at = ? WHERE account = 'li:alex'`, exp)
	mustHave(t, c.get("/queue").body, `data-li-banner="1"`, "expires in 1 day")
	// Stored reconnect, even with time left.
	e.st.DB.Exec(`UPDATE li_connections SET status = 'reconnect', expires_at = ? WHERE account = 'li:alex'`, e.clock().Add(30*24*time.Hour).UTC().Format(time.RFC3339))
	q := c.get("/queue")
	mustHave(t, q.body, `data-li-banner="expired"`, "expired on")
	acc = c.get("/settings/accounts")
	mustHave(t, acc.body, `data-li-health="reconnect"`, "Needs reconnect", "Reconnect")
	if r := c.post("/settings/accounts", "/settings/accounts/li/alex/disconnect", nil); r.status != http.StatusSeeOther {
		t.Fatalf("disconnect: %d", r.status)
	}
	if _, err := e.st.LIConnection(context.Background(), "li:alex"); err == nil {
		t.Fatal("connection remained")
	}
}

func TestWebComposeRejectsPDF(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	enableCost(e, "2000")
	f := composeForm("16:00", "Example with a document")
	f.Set("op", "draft")
	r := c.composeFiles(f, map[string][][]byte{"add_0": {pdfBytes()}})
	if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, "PDF") {
		t.Fatalf("compose pdf: %d %s", r.status, r.body)
	}
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
