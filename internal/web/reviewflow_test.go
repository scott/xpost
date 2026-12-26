package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func pageOf(loc string) string { return strings.SplitN(loc, "#", 2)[0] }

// pending > 1, then == 1, then 0: Approve stays in Pending at the next
// card while anything is left, and lands on the approved card after the
// last one.
func TestApproveStaysInPendingUntilTheLast(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	a := e.propose(sec, sm, at(2, 9, 0), "Example post one")
	b := e.propose(sec, sm, at(2, 10, 0), "Example post two")
	d := e.propose(sec, jg, at(2, 11, 0), "Example post three")

	r := c.post("/queue", path(a, "/approve"), e.ownerForm(a, url.Values{"return": {"/queue"}}))
	if want := "/queue?done=approved#d" + strconvI(b); r.status != http.StatusSeeOther || r.loc != want {
		t.Fatalf("approve 1 of 3: %d %q want %q", r.status, r.loc, want)
	}
	pg := c.get(pageOf(r.loc)).body
	mustHave(t, pg, "<span>Approved. 2 left to review.</span>", `class="on" aria-current="true">Pending `, `id="d`+strconvI(b)+`"`)

	// From the edit page (Save and approve), last card in the list: anchor
	// to the one before it.
	r = c.post(path(d, ""), path(d, ""), e.ownerForm(d, url.Values{"op": {"approve"}, "date": {"2026-06-02"}, "time": {"11:00"}, "parts": {"1"}, "text_0": {"Example post three"}}))
	if want := "/queue?done=approved#d" + strconvI(b); r.status != http.StatusSeeOther || r.loc != want {
		t.Fatalf("edit approve: %d %q want %q", r.status, r.loc, want)
	}
	mustHave(t, c.get(pageOf(r.loc)).body, "<span>Approved. 1 left to review.</span>")

	// The last one: Approved, at its card.
	r = c.post("/queue", path(b, "/approve"), e.ownerForm(b, url.Values{"return": {"/queue"}}))
	if want := "/queue?status=approved&done=lastapproved#d" + strconvI(b); r.status != http.StatusSeeOther || r.loc != want {
		t.Fatalf("approve last: %d %q want %q", r.status, r.loc, want)
	}
	mustHave(t, c.get(pageOf(r.loc)).body, "<span>Approved. Nothing left to review.</span>", `class="on" aria-current="true">Approved `, `id="d`+strconvI(b)+`"`)
}

// A filtered Pending view that empties falls back to all of Pending.
func TestApproveLeavesAnEmptyFilter(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	a := e.propose(sec, sm, at(2, 9, 0), "Example post one")
	b := e.propose(sec, jg, at(2, 10, 0), "Example post two")
	r := c.post("/queue?account=sample_writer", path(a, "/approve"), e.ownerForm(a, url.Values{"return": {"/queue?account=sample_writer"}}))
	if r.loc != "/queue?done=approved" {
		t.Fatalf("emptied filter: %q", r.loc)
	}
	// One still left under the filter: stay there, at the next card.
	c2 := e.propose(sec, jg, at(2, 11, 0), "Example post three")
	r = c.post("/queue?account=sample_maker", path(b, "/approve"), e.ownerForm(b, url.Values{"return": {"/queue?account=sample_maker&done=approved"}}))
	if want := "/queue?account=sample_maker&done=approved#d" + strconvI(c2); r.loc != want {
		t.Fatalf("filter kept: %q want %q", r.loc, want)
	}
}

// The bare /queue: pending empty with approvals today shows Approved, today
// first; nothing today shows Pending; an explicit status or filter wins.
func TestDefaultQueueView(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	old := e.propose(sec, sm, at(3, 9, 0), "Example post approved days ago")
	today := e.propose(sec, sm, at(9, 9, 0), "Example post approved today")
	for _, id := range []int64{old, today} {
		c.post("/queue", path(id, "/approve"), e.ownerForm(id, url.Values{"return": {"/queue"}}))
	}
	// Make "old" an approval from three days back, due next week.
	ago := testNow.Add(-72 * time.Hour).Unix()
	if _, err := e.st.DB.ExecContext(context.Background(), `UPDATE drafts SET approved_at = ?, scheduled_at = ? WHERE id = ?`, ago, at(8, 9, 0).Unix(), old); err != nil {
		t.Fatal(err)
	}
	q := c.get("/queue").body
	mustHave(t, q, `class="on" aria-current="true">Approved `, "Nothing left to review. Showing what is approved, today first.", `href="/queue?status=pending">Show Pending</a>`)
	if i, j := strings.Index(q, `id="d`+strconvI(today)+`"`), strings.Index(q, `id="d`+strconvI(old)+`"`); i < 0 || j < 0 || i > j {
		t.Fatalf("today first: today at %d, older at %d", i, j)
	}
	// Explicit links keep working.
	for _, p := range []string{"/queue?status=pending", "/queue?kind=x", "/queue?account=sample_writer"} {
		pg := c.get(p).body
		mustHave(t, pg, `aria-current="true">Pending `)
		mustLack(t, pg, "Showing what is approved, today first.")
	}
	mustHave(t, c.get("/queue?status=rejected").body, `aria-current="true">Rejected `)
	// The Pending chip on that view names its status.
	mustHave(t, q, `href="/queue?status=pending">Pending `)

	// Nothing approved today: Pending as before.
	if _, err := e.st.DB.ExecContext(context.Background(), `UPDATE drafts SET approved_at = ?, scheduled_at = ?`, ago, at(8, 9, 0).Unix()); err != nil {
		t.Fatal(err)
	}
	q = c.get("/queue").body
	mustHave(t, q, `aria-current="true">Pending `)
	mustLack(t, q, "Showing what is approved, today first.")

	// Something pending: Pending, even with approvals today.
	e.propose(sec, jg, at(9, 10, 0), "Example post waiting")
	if _, err := e.st.DB.ExecContext(context.Background(), `UPDATE drafts SET approved_at = ? WHERE status = 'approved'`, testNow.Unix()); err != nil {
		t.Fatal(err)
	}
	mustHave(t, c.get("/queue").body, `aria-current="true">Pending `, "Example post waiting")
}

// A reply approved while others wait: back to Pending anchored at the
// approved reply's own card (kept in place with Open on X to post and
// Copy text directly on the card, opening in a new tab) alongside the
// top flash (a POST, so opened_at is recorded; the queue's CSP allows
// the X origin).
func TestReplyApproveWithOthersPending(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	xid := e.propose(sec, sm, testNow.Add(2*time.Hour), "Example post")
	text := "Example reply: small releases."
	id := e.proposeReply(sec, replyBody(sm, text, nil)).ID
	r := c.post("/queue", path(id, "/approve"), e.ownerForm(id, url.Values{"return": {"/queue"}}))
	if want := "/queue?done=replyleft&reply=" + strconvI(id) + "#d" + strconvI(id); r.status != http.StatusSeeOther || r.loc != want {
		t.Fatalf("approve reply: %d %q want %q", r.status, r.loc, want)
	}
	pg := c.get(pageOf(r.loc))
	mustHave(t, pg.body, `class="hint ok flash rflash"`, "Approved. Open on X to post it. 1 left to review.",
		`<form method="post" action="/drafts/`+strconvI(id)+`/open-x" target="_blank"`, `name="v" value="`,
		`href="/queue?status=approved&amp;kind=reply#d`+strconvI(id)+`">View</a>`, `aria-current="true">Pending `)
	want := "https://x.com/intent/post?text=" + strings.ReplaceAll(url.QueryEscape(text), "+", "%20") + "&in_reply_to=" + replyOrigID
	card := replyCardHTML(t, pg.body, id)
	mustHave(t, card, "Approved. Post it on X yourself.",
		`action="/drafts/`+strconvI(id)+`/open-x" target="_blank" data-openx="`+strings.ReplaceAll(want, "&", "&amp;")+`"`,
		"Open on X to post", "Copy text", `data-copy="copy`+strconvI(id)+`"`, "Unapprove")
	if csp := pg.h.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://x.com;") {
		t.Fatalf("pending queue CSP %q", csp)
	}
	r = c.post(pageOf(r.loc), path(id, "/open-x"), e.ownerForm(id, url.Values{"return": {pageOf(r.loc)}}))
	if r.status != http.StatusSeeOther || r.loc != want {
		t.Fatalf("open-x from the card: %d %q", r.status, r.loc)
	}
	if d := e.draft(id); d.Reply == nil || d.Reply.OpenedAt == nil {
		t.Fatal("opened_at not recorded")
	}
	// Once opened, the card on the pending queue switches to Mark posted,
	// Open on X again, and Put back in queue.
	openedBody := c.get(pageOf("/queue?done=replyleft&reply=" + strconvI(id))).body
	openedCard := replyCardHTML(t, openedBody, id)
	mustHave(t, openedCard, "Opened on X at", "Mark posted", "Open on X again", "Put back in queue",
		`href="/queue?mark=`+strconvI(id)+`&amp;reply=`+strconvI(id)+`#d`+strconvI(id)+`"`)
	// Mark posted dialog opens right on the pending queue and returns cleanly there.
	markPage := c.get("/queue?mark=" + strconvI(id) + "&reply=" + strconvI(id)).body
	mustHave(t, markPage, `aria-current="true">Pending `, "Mark as posted", `action="/drafts/`+strconvI(id)+`/mark-posted"`)
	// Invalid link keeps the dialog open on the pending queue.
	bad := c.post("/queue?mark="+strconvI(id)+"&reply="+strconvI(id), path(id, "/mark-posted"),
		e.ownerForm(id, url.Values{"return": {"/queue?reply=" + strconvI(id) + "#d" + strconvI(id)}, "link": {"https://example.test/bad"}}))
	if bad.status != http.StatusBadRequest || !strings.Contains(bad.body, "Mark as posted") || !strings.Contains(bad.body, "This is not an x.com link.") {
		t.Fatalf("bad mark-posted on pending queue: %d", bad.status)
	}
	// Valid mark-posted succeeds and returns cleanly to Pending without stale reply= or #d.
	done := c.post("/queue?mark="+strconvI(id)+"&reply="+strconvI(id), path(id, "/mark-posted"),
		e.ownerForm(id, url.Values{"return": {"/queue?reply=" + strconvI(id) + "#d" + strconvI(id)}, "link": {""}}))
	if done.status != http.StatusSeeOther || done.loc != "/queue?done=replyposted" {
		t.Fatalf("mark-posted return: %d %q", done.status, done.loc)
	}
	// Posted reply no longer appears on Pending even if ?reply=<id> is revisited.
	mustLack(t, c.get("/queue?done=replyleft&reply="+strconvI(id)).body, `id="d`+strconvI(id)+`"`, "rflash")

	// A stale or wrong reply id shows no flash buttons and injects no card.
	for _, bad := range []string{"999", strconvI(xid), "x"} {
		b := c.get("/queue?done=replyleft&reply=" + bad).body
		mustLack(t, b, "rflash")
	}
}

// Approving a reply in the middle of the Replies queue keeps its card in
// the exact same position so Open on X to post appears right where the
// owner was reviewing.
func TestReplyApproveKeepsCardInPlace(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")

	r1 := e.proposeReply(sec, replyBody(sm, "Example reply oldest", nil)).ID
	e.advance(5 * time.Minute)
	r2 := e.proposeReply(sec, replyBody(sm, "Example reply middle", nil)).ID
	e.advance(5 * time.Minute)
	r3 := e.proposeReply(sec, replyBody(sm, "Example reply newest", nil)).ID

	r := c.post("/queue?kind=reply", path(r2, "/approve"), e.ownerForm(r2, url.Values{"return": {"/queue?kind=reply"}}))
	if want := "/queue?kind=reply&done=replyleft&reply=" + strconvI(r2) + "#d" + strconvI(r2); r.status != http.StatusSeeOther || r.loc != want {
		t.Fatalf("approve middle reply: %d %q want %q", r.status, r.loc, want)
	}
	pg := c.get(pageOf(r.loc)).body
	if got, want := cardIDs(pg), []string{strconvI(r3), strconvI(r2), strconvI(r1)}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("cards order %v, want %v (r2 kept in place)", got, want)
	}
	mustHave(t, replyCardHTML(t, pg, r2), "Approved. Post it on X yourself.", "Open on X to post", `target="_blank"`)
	// Unapproving returns cleanly to /queue?kind=reply without stale done/reply params.
	u := c.post(pageOf(r.loc), path(r2, "/unapprove"), e.ownerForm(r2, url.Values{"return": {"/queue?kind=reply"}}))
	if u.status != http.StatusSeeOther || u.loc != "/queue?kind=reply&done=unapproved" {
		t.Fatalf("unapprove: %d %q", u.status, u.loc)
	}
}

// Reject and send back already return to the page they came from, so
// they stay in Pending while anything is left.
func TestRejectAndSendBackStayInPending(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	a := e.propose(sec, sm, at(2, 9, 0), "Example post one")
	e.propose(sec, sm, at(2, 10, 0), "Example post two")
	r := c.post("/queue", path(a, "/reject"), e.ownerForm(a, url.Values{"return": {"/queue"}}))
	if r.status != http.StatusSeeOther || r.loc != "/queue?done=rejected" {
		t.Fatalf("reject: %d %q", r.status, r.loc)
	}
	mustHave(t, c.get(r.loc).body, `aria-current="true">Pending `, "Example post two", "<span>Rejected.</span>")

	rw := newRewriteEnv(t)
	id := rw.propose(rw.sec, sm, testNow.Add(2*time.Hour), "Sample first part.")
	rw.propose(rw.sec, sm, testNow.Add(3*time.Hour), "Sample other draft.")
	r = rw.rewrite(id, "Example note")
	if r.status != http.StatusSeeOther || r.loc != "/queue?done=rewrite" {
		t.Fatalf("send back: %d %q", r.status, r.loc)
	}
	mustHave(t, rw.c.get(r.loc).body, `aria-current="true">Pending `, "Sample other draft.")
}
