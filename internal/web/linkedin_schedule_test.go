package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/store"
)

func liScheduleEnv(t *testing.T) (*env, *client, string) {
	t.Helper()
	e, sec := liEnv(t)
	ctx := context.Background()
	exp := e.clock().Add(40 * 24 * time.Hour)
	if err := e.st.SaveLIConnection(ctx, "li:alex", store.LIConn{
		PersonURN: "urn:li:person:demoAlexSub", Name: "Alex Rivera", ExpiresAt: exp, Scope: "w_member_social",
	}, store.LITokens{Access: "demo-li-access-not-a-real-token", Expiry: exp, Scope: "w_member_social"}); err != nil {
		t.Fatal(err)
	}
	c, _ := e.setupOwner()
	return e, c, sec
}

func proposeLI(t *testing.T, e *env, sec, text string, when time.Time) int64 {
	t.Helper()
	r := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": when.UTC().Format(time.RFC3339), "text": text,
	})
	if r.status != http.StatusCreated {
		t.Fatalf("linkedin propose: %d %s", r.status, r.body)
	}
	return decode(t, r).ID
}

func markLIPosted(t *testing.T, e *env, id int64) {
	t.Helper()
	ctx := context.Background()
	d := e.draft(id)
	if ok, err := e.st.Claim(ctx, store.Due{ID: id, Version: d.Version, Status: d.Status, Account: d.Account}, e.clock().Add(time.Minute)); err != nil || !ok {
		t.Fatalf("claim %d: %v %v", id, ok, err)
	}
	key := "li-posted-" + itoa(id)
	if err := e.st.BeginPart(ctx, store.LogEntry{DraftID: id, Account: d.Account, Part: 1, Parts: 1, IdemKey: key, Preview: "Example"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishPart(ctx, key, store.Outcome{Status: store.LogPosted, PostID: "urn:li:share:1001"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishLinkedIn(ctx, id, store.StatusPosted, ""); err != nil {
		t.Fatal(err)
	}
}

func TestLinkedInOffHidesScheduleFilter(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	e.propose(sec, sm, at(2, 11, 0), "Example X post")
	b := c.get("/schedule?from=2026-06-02").body
	mustLack(t, b, "kind=linkedin", `aria-label="Account"`, ">LinkedIn<", "li:alex")
	mustHave(t, b, "Two lanes per day:")
}

func TestLinkedInScheduleShowsDrafts(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	pending := proposeLI(t, e, sec, "Example pending LinkedIn post.", at(2, 9, 0))
	approved := proposeLI(t, e, sec, "Example approved LinkedIn post.", at(3, 10, 30))
	e.approveNow(approved)
	posted := proposeLI(t, e, sec, "Example posted LinkedIn post.", at(4, 14, 0))
	e.approveNow(posted)
	xid := e.propose(sec, sm, at(2, 11, 0), "Example X beside LinkedIn")
	markLIPosted(t, e, posted)

	b := c.get("/schedule?from=2026-06-02&day=2026-06-02").body
	mustHave(t, b, "/drafts/"+itoa(pending), "li:alex", "LinkedIn", `smk pe li`, `aria-label="Show"`, "kind=linkedin",
		`aria-label="Account"`, "· LinkedIn</tspan>")
	if strings.Contains(b, "@li:alex") {
		t.Error("LinkedIn account labeled with an extra @")
	}
	mustHave(t, b, "/drafts/"+itoa(xid))

	wed := c.get("/schedule?from=2026-06-02&day=2026-06-03").body
	mustHave(t, wed, "/drafts/"+itoa(approved), `smk ap li`, ">10:30 AM · LinkedIn</text>")

	thu := c.get("/schedule?from=2026-06-02&day=2026-06-04").body
	mustHave(t, thu, "/drafts/"+itoa(posted), `smk po li`)
}

func TestLinkedInScheduleFilters(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	e.readyBlog("notes.example.test")
	bo := decodeBlog(t, e.api("POST", "/api/v1/drafts", sec, blogBody("notes.example.test", "sample-week", "Example opening.")))
	lid := proposeLI(t, e, sec, "Example LinkedIn filter post.", at(2, 10, 30))
	e.approveNow(lid)
	xid := e.propose(sec, sm, at(2, 11, 0), "Example X filter post")
	day := "?from=2026-06-02&day=2026-06-02"

	all := c.get("/schedule" + day).body
	mustHave(t, all, "/drafts/"+itoa(lid), "/drafts/"+itoa(xid), `class="bban`, "kind=linkedin", "kind=x", "kind=blog")

	xs := c.get("/schedule" + day + "&kind=x").body
	mustHave(t, xs, "/drafts/"+itoa(xid))
	mustLack(t, xs, "/drafts/"+itoa(lid), `class="bban`)

	li := c.get("/schedule" + day + "&kind=linkedin").body
	mustHave(t, li, "/drafts/"+itoa(lid), "li:alex")
	mustLack(t, li, "/drafts/"+itoa(xid)+`"`, `class="bban`)

	blog := c.get("/schedule" + day + "&kind=blog").body
	mustHave(t, blog, `class="bban`)
	mustLack(t, blog, "/drafts/"+itoa(lid), "/drafts/"+itoa(xid)+`"`)

	acct := c.get("/schedule" + day + "&account=li:alex").body
	mustHave(t, acct, "/drafts/"+itoa(lid), `aria-label="li:alex"`)
	mustLack(t, acct, "/drafts/"+itoa(xid)+`"`, `aria-label="@sample_writer"`)

	xacct := c.get("/schedule" + day + "&account=sample_writer").body
	mustHave(t, xacct, "/drafts/"+itoa(xid), `aria-label="@sample_writer"`)
	mustLack(t, xacct, "/drafts/"+itoa(lid), `aria-label="li:alex"`)

	for _, h := range []string{"Previous week", "Next week"} {
		i := strings.Index(li, `aria-label="`+h+`"`)
		if i < 0 {
			t.Fatalf("no %s link", h)
		}
		a := li[strings.LastIndex(li[:i], "<a "):i]
		if !strings.Contains(a, "kind=linkedin") {
			t.Errorf("%s drops the LinkedIn filter: %s", h, a)
		}
	}
	kept := c.get("/schedule?from=2026-06-02&kind=linkedin&account=li:alex").body
	mustHave(t, kept, "kind=linkedin", "account=li%3Aalex")
	if bo.ID == 0 {
		t.Fatal("blog draft missing")
	}
}

func TestLinkedInSchedulePromoWait(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	e.readyBlog("notes.example.test")
	bo := decodeBlog(t, e.api("POST", "/api/v1/drafts", sec, blogBody("notes.example.test", "sample-week", "Example opening.")))
	r := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "text": "Example LinkedIn promo " + store.BlogURLToken, "promotes": bo.ID,
	})
	if r.status != http.StatusCreated {
		t.Fatalf("linkedin promo: %d %s", r.status, r.body)
	}
	pid := decode(t, r).ID
	e.approveNow(pid)
	d := e.draft(pid)
	day := "?from=" + d.ScheduledAt.UTC().Format("2006-01-02") + "&day=" + d.ScheduledAt.UTC().Format("2006-01-02")
	s := c.get("/schedule" + day).body
	mustHave(t, s, "/drafts/"+itoa(pid), "Waiting on blog", `fill="url(#xh-wb)"`, `smk wb li`)

	blog := c.get("/schedule" + day + "&kind=blog").body
	mustHave(t, blog, "/drafts/"+itoa(pid), "Waiting on blog")

	li := c.get("/schedule" + day + "&kind=linkedin").body
	mustHave(t, li, "/drafts/"+itoa(pid), "Waiting on blog")
}

func TestLinkedInScheduleReschedule(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	id := proposeLI(t, e, sec, "Example LinkedIn to move.", at(2, 16, 0))
	ret := "/schedule?from=2026-06-01&day=2026-06-02&kind=linkedin&account=li:alex"
	page := c.get("/drafts/" + itoa(id) + "/reschedule?date=2026-06-02&time=16:30&return=" + url.QueryEscape(ret))
	if page.status != 200 {
		t.Fatalf("reschedule form: %d", page.status)
	}
	mustHave(t, page.body, `name="return" value="/schedule?from=2026-06-01&amp;day=2026-06-02&amp;kind=linkedin&amp;account=li:alex"`, ">Schedule</a>")

	moved := c.post("/queue", "/drafts/"+itoa(id)+"/reschedule", e.ownerForm(id, url.Values{
		"op": {"move"}, "date": {"2026-06-02"}, "time": {"18:00"}, "return": {ret},
	}))
	if moved.status != 303 || !strings.Contains(moved.loc, "kind=linkedin") || !strings.Contains(moved.loc, "account=li") || !strings.Contains(moved.loc, "moved="+itoa(id)) {
		t.Fatalf("same-day schedule return: %d %s", moved.status, moved.loc)
	}
	if d := e.draft(id); !d.ScheduledAt.Equal(at(2, 18, 0)) {
		t.Fatalf("moved to %v, want 18:00 UTC", d.ScheduledAt)
	}
	land := c.get(moved.loc).body
	mustHave(t, land, "/drafts/"+itoa(id), ">6:00 PM · LinkedIn</text>")

	cross := c.post("/queue", "/drafts/"+itoa(id)+"/reschedule", e.ownerForm(id, url.Values{
		"op": {"move"}, "date": {"2026-06-03"}, "time": {"10:00"}, "return": {ret},
	}))
	if cross.status != 303 || !strings.Contains(cross.loc, "day=2026-06-02") || !strings.Contains(cross.loc, "moved="+itoa(id)) {
		t.Fatalf("cross-day schedule return: %d %s", cross.status, cross.loc)
	}
	if d := e.draft(id); !d.ScheduledAt.Equal(at(3, 10, 0)) {
		t.Fatalf("moved to %v, want Wednesday 10:00 UTC", d.ScheduledAt)
	}
	back := c.get(cross.loc).body
	mustHave(t, back, `data-moved-id="`+itoa(id)+`"`, ">Show moved post<")
	focus := c.get("/schedule?from=2026-06-01&day=2026-06-02&kind=linkedin&account=li:alex&focus=" + itoa(id))
	if focus.status != 303 || !strings.Contains(focus.loc, "day=2026-06-03") || !strings.Contains(focus.loc, "kind=linkedin") || !strings.Contains(focus.loc, "account=li") {
		t.Fatalf("focus keeps LinkedIn filters: %d %s", focus.status, focus.loc)
	}
}

func TestLinkedInScheduleKindChipsWithoutBlogs(t *testing.T) {
	_, c, sec := liScheduleEnv(t)
	e := c.e
	proposeLI(t, e, sec, "Example LinkedIn only week.", at(2, 10, 30))
	b := c.get("/schedule?from=2026-06-02").body
	mustHave(t, b, `aria-label="Show"`, "kind=x", "kind=linkedin")
	mustLack(t, b, "kind=blog")
	assertScheduleNesting(t, b, "All")
}
