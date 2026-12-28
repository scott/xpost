package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/liauth"
	"github.com/scott/xpost/internal/store"
)

func TestLinkedInUnknownResolvedFromLog(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.LinkedInEnabled = true })
	ctx := context.Background()
	if _, err := e.st.AddLinkedInAccount(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	exp := e.clock().Add(40 * 24 * time.Hour)
	if err := e.st.SaveLIConnection(ctx, "li:alex", store.LIConn{
		PersonURN: "urn:li:person:demoAlexSub", Name: "Alex Rivera", ExpiresAt: exp, Scope: "w_member_social",
	}, store.LITokens{Access: "demo-li-access-not-a-real-token", Expiry: exp, Scope: "w_member_social"}); err != nil {
		t.Fatal(err)
	}
	c, _ := e.setupOwner()
	mk := func(text string) int64 {
		t.Helper()
		d, _, err := e.st.CreateOwnerLinkedIn(ctx, e.owner, store.NewLinkedIn{
			Account: "li:alex", Text: text, ProposedAt: e.clock().Add(2 * time.Hour), Loc: time.UTC,
		}, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.DB.Exec(`UPDATE drafts SET status = 'posting' WHERE id = ?`, d.ID); err != nil {
			t.Fatal(err)
		}
		key := "li-" + text
		if err := e.st.BeginPart(ctx, store.LogEntry{DraftID: d.ID, Account: "li:alex", Part: 1, Parts: 1, Preview: text, IdemKey: key}); err != nil {
			t.Fatal(err)
		}
		if err := e.st.FinishPart(ctx, key, store.Outcome{Status: store.LogUnknown, Error: store.ReviewMessageLinkedIn()}); err != nil {
			t.Fatal(err)
		}
		if err := e.st.FinishLinkedIn(ctx, d.ID, store.StatusFailed, store.ReviewMessageLinkedIn()); err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	marked := mk("Example one")
	retried := mk("Example two")
	page := c.get("/log?status=failed")
	for _, want := range []string{"Mark posted", "On LinkedIn?", "urn:li:share", "Open LinkedIn feed", "It did not post", "Check LinkedIn", "$0.00"} {
		if !strings.Contains(page.body, want) {
			t.Errorf("log lacks %q", want)
		}
	}
	if strings.Contains(page.body, "Part 1 on X?") {
		t.Fatal("LinkedIn unknown row uses the X resolve form")
	}
	if !strings.Contains(page.body, liauth.DefaultWebURL+"/feed/") {
		t.Fatal("feed link missing")
	}
	if r := c.post("/log", path(marked, "/resolve"), e.ownerForm(marked, url.Values{"part": {"1"}, "outcome": {"posted"}, "post": {"1234"}, "account": {"li:alex"}})); r.status != http.StatusBadRequest {
		t.Fatalf("numeric id: %d %s", r.status, r.body)
	}
	feed := liauth.DefaultWebURL + "/feed/update/urn:li:share:4242/"
	if r := c.post("/log", path(marked, "/resolve"), e.ownerForm(marked, url.Values{"part": {"1"}, "outcome": {"posted"}, "post": {feed}, "account": {"li:alex"}})); r.status != http.StatusSeeOther {
		t.Fatalf("mark posted: %d %s", r.status, r.body)
	}
	rows, err := e.st.DraftLog(ctx, marked)
	if err != nil || len(rows) != 1 || rows[0].Status != store.LogPosted || rows[0].PostID != "urn:li:share:4242" || rows[0].CostMicros != 0 {
		t.Fatalf("row %+v %v", rows, err)
	}
	if r := c.post("/log", path(retried, "/retry"), e.ownerForm(retried, nil)); r.status != http.StatusConflict {
		t.Fatalf("retry while unknown: %d", r.status)
	}
	if r := c.post("/log", path(retried, "/resolve"), e.ownerForm(retried, url.Values{"part": {"1"}, "outcome": {"not_posted"}, "account": {"li:alex"}})); r.status != http.StatusSeeOther {
		t.Fatalf("not posted: %d %s", r.status, r.body)
	}
	again := c.get("/log?status=failed")
	if !strings.Contains(again.body, ">Retry<") {
		t.Fatalf("retry missing after confirm: %s", again.body)
	}
	if r := c.post("/log", path(retried, "/retry"), e.ownerForm(retried, nil)); r.status != http.StatusSeeOther {
		t.Fatalf("retry: %d %s", r.status, r.body)
	}
	if d := e.draft(retried); d.Status != store.StatusPosting {
		t.Fatalf("after retry: %s", d.Status)
	}
}
