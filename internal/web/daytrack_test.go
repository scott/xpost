package web

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/store"
)

func denver(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Denver")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func oneAccount() []store.Account {
	return []store.Account{{Handle: "sample_writer", Initials: "SW", Color: "sm"}}
}

func TestDayTrackSpringForward(t *testing.T) {
	loc := denver(t)
	start := time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	at := start.Add(150 * time.Minute) // 3:30 AM MDT, 2.5 hours after midnight
	if got := at.Format("3:04 PM MST"); got != "3:30 AM MDT" {
		t.Fatalf("spring instant %s, want 3:30 AM MDT", got)
	}
	day := &schedDay{Date: "2026-03-08", Label: "Sun, Mar 8", items: []*schedItem{{
		ID: 1, Acct: "sample_writer", At: at, Min: 3*60 + 30, Time: "3:30 AM", Short: "Single",
		Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "Example",
	}}}
	v := buildDay(day, oneAccount(), loc, start.Add(10*time.Hour), false, "/schedule?day=2026-03-08")
	if v.Span != 23*60 {
		t.Fatalf("span %d, want %d", v.Span, 23*60)
	}
	if v.Noon != 11*60 {
		t.Fatalf("local noon is %d minutes after midnight, want %d", v.Noon, 11*60)
	}
	for _, tk := range v.Ticks {
		if tk.Label == "2 AM" || strings.HasPrefix(tk.Label, "2:00") || strings.HasPrefix(tk.Label, "2:30") {
			t.Fatalf("missing hour is labeled %q", tk.Label)
		}
	}
	if len(v.Lanes) != 1 || len(v.Lanes[0].Cards) != 1 {
		t.Fatalf("cards %#v", v.Lanes)
	}
	c := v.Lanes[0].Cards[0]
	if c.X != dayX(150) {
		t.Fatalf("3:30 placed at %d, want elapsed x %d", c.X, dayX(150))
	}
	if c.X == dayX(210) {
		t.Fatal("placed by civil clock minutes, which hides the skipped hour")
	}
	if c.WinW != dayWinW || c.ChipW == c.WinW {
		t.Fatalf("hatch %d chip %d, want a 15-minute hatch and a separate chip", c.WinW, c.ChipW)
	}
	if v.W < c.ChipX+c.ChipW {
		t.Fatalf("track width %d clips the chip", v.W)
	}
}

func TestDayTrackFallBack(t *testing.T) {
	loc := denver(t)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	early := start.Add(90 * time.Minute) // 1:30 AM MDT
	late := start.Add(150 * time.Minute) // 1:30 AM MST
	if early.Format("3:04 PM MST") != "1:30 AM MDT" || late.Format("3:04 PM MST") != "1:30 AM MST" {
		t.Fatalf("fall instants %s and %s", early.Format("3:04 PM MST"), late.Format("3:04 PM MST"))
	}
	day := &schedDay{Date: "2026-11-01", Label: "Sun, Nov 1", items: []*schedItem{
		{ID: 1, Acct: "sample_writer", At: early, Min: 90, Time: "1:30 AM", Short: "Single", Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "Example early"},
		{ID: 2, Acct: "sample_writer", At: late, Min: 90, Time: "1:30 AM", Short: "Single", Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "Example late"},
	}}
	v := buildDay(day, oneAccount(), loc, start.Add(20*time.Hour), false, "/schedule")
	if v.Span != 25*60 {
		t.Fatalf("span %d, want %d", v.Span, 25*60)
	}
	var labels []string
	for _, tk := range v.Ticks {
		if tk.Label != "" {
			labels = append(labels, tk.Label)
		}
	}
	for _, want := range []string{"1:00 AM MDT", "1:00 AM MST", "1:30 AM MDT", "1:30 AM MST"} {
		if !strings.Contains(strings.Join(labels, "\n"), want) {
			t.Errorf("ticks missing %q\n%s", want, strings.Join(labels, "\n"))
		}
	}
	// A normal hour does not grow an offset.
	for _, lab := range labels {
		if lab == "12:00 AM MST" || lab == "3:00 AM MST" {
			t.Errorf("offset on a non-repeated hour: %q", lab)
		}
	}
	if len(v.Lanes[0].Cards) != 2 {
		t.Fatalf("%d cards", len(v.Lanes[0].Cards))
	}
	a, b := v.Lanes[0].Cards[0], v.Lanes[0].Cards[1]
	if a.X != dayX(90) || b.X != dayX(150) || a.X == b.X {
		t.Fatalf("repeated hour placed at %d and %d, want %d and %d", a.X, b.X, dayX(90), dayX(150))
	}
}

func TestDayTrackKeepsBoundaryPosts(t *testing.T) {
	loc := time.UTC
	start := time.Date(2026, 6, 2, 0, 0, 0, 0, loc)
	late := start.Add(23*time.Hour + 50*time.Minute)
	day := &schedDay{Date: "2026-06-02", Label: "Tue, Jun 2", items: []*schedItem{
		{ID: 1, Acct: "sample_writer", At: start, Time: "12:00 AM", Short: "Single", Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "Example start"},
		{ID: 2, Acct: "sample_writer", At: late, Time: "11:50 PM", Short: "Single", Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "Example end"},
	}}
	v := buildDay(day, oneAccount(), loc, start.Add(15*time.Hour), false, "/schedule")
	if len(v.Lanes[0].Cards) != 2 {
		t.Fatalf("%d cards, want both edges", len(v.Lanes[0].Cards))
	}
	a, b := v.Lanes[0].Cards[0], v.Lanes[0].Cards[1]
	if a.X != 0 || b.X != dayX(23*60+50) {
		t.Fatalf("edges at %d and %d", a.X, b.X)
	}
	if v.W < b.ChipX+b.ChipW {
		t.Fatalf("track %d clips the 11:50 chip ending at %d", v.W, b.ChipX+b.ChipW)
	}
}

func TestDayTrackEmptyDayStillHasTheFullScale(t *testing.T) {
	loc := time.UTC
	day := &schedDay{Date: "2026-06-05", Label: "Fri, Jun 5"}
	v := buildDay(day, oneAccount(), loc, time.Date(2026, 6, 1, 15, 0, 0, 0, loc), false, "/schedule?day=2026-06-01")
	if !v.Empty || v.Span != 24*60 || v.Noon != 12*60 || v.Today || v.ShowNow {
		t.Fatalf("empty day %#v", v)
	}
	if v.Ticks[0].Label != "12 AM" || v.Ticks[0].Anchor != "start" {
		t.Fatalf("first tick %+v", v.Ticks[0])
	}
	last := v.Ticks[len(v.Ticks)-1]
	if last.Label != "12 AM" || last.Anchor != "end" || last.X != dayX(24*60) {
		t.Fatalf("last tick %+v", last)
	}
	if len(v.Lanes) != 1 || v.Lanes[0].H < 72 {
		t.Fatalf("empty lane %#v", v.Lanes)
	}
}

func TestScheduleTodayCentersOnNowData(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	b := c.get("/schedule").body
	mustHave(t, b, "<h3>Mon, Jun 1 · full day · UTC</h3>", ">At now<", ">Now 3:00 PM<",
		`data-today="1"`, `data-now-min="900"`, `data-span="1440"`, `data-noon="720"`,
		`transform="translate(3840 0)"`, `class="dayempty">No posts scheduled</p>`, `data-show-moved`)
	if strings.Contains(b, ">Go to today<") {
		t.Error("today offers Go to today")
	}
}

func TestScheduleDemoNowCopy(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.Demo = true })
	c, _ := e.setupOwner()
	b := c.get("/schedule").body
	mustHave(t, b, ">Example now 3:00 PM<", ">At example now<")
	if strings.Contains(b, ">Now 3:00 PM<") {
		t.Error("demo pill dropped the example prefix")
	}
}

func TestScheduleGoToTodayKeepsTheWeekWhenTodayIsInIt(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	e.approveNow(e.propose(sec, sm, at(2, 9, 0), "Example"))
	b := c.get("/schedule?day=2026-06-02").body
	mustHave(t, b, `href="/schedule?from=2026-06-01&amp;day=2026-06-01">Go to today`)
	// Today is not in the June 2 week, so Go to today opens today's own week.
	other := c.get("/schedule?from=2026-06-02&day=2026-06-04").body
	mustHave(t, other, `href="/schedule?day=2026-06-01">Go to today`)
}

func TestScheduleDayTrackDSTInThePage(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	if r := c.post("/settings", "/settings", url.Values{"tz": {"America/Denver"}, "cap": {"10.00"}}); r.status != 303 {
		t.Fatalf("settings: %d", r.status)
	}
	_, sec := e.token("sample-agent")
	loc := denver(t)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	e.approveNow(e.propose(sec, sm, start.Add(90*time.Minute), "Example first 1:30"))
	e.approveNow(e.propose(sec, sm, start.Add(150*time.Minute), "Example second 1:30"))
	b := c.get("/schedule?from=2026-11-01").body
	mustHave(t, b, "<h3>Sun, Nov 1 · full day · America/Denver</h3>", `data-span="1500"`,
		">1:00 AM MDT</text>", ">1:00 AM MST</text>", ">1:30 AM MDT</text>", ">1:30 AM MST</text>",
		`x="384"`, `x="640"`)
	spring := time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	e.advance(-92 * 24 * time.Hour) // June 1 back to March 1, so the spring post is still ahead
	e.approveNow(e.propose(sec, sm, spring.Add(150*time.Minute), "Example after the jump"))
	e.advance(92 * 24 * time.Hour)
	sb := c.get("/schedule?from=2026-03-02&day=2026-03-08").body
	mustHave(t, sb, `data-span="1380"`, ">3:30 AM · Single</text>", `x="640"`)
	if regexp.MustCompile(`class="dax hr"[^>]*>2 AM</text>`).MatchString(sb) {
		t.Error("spring day labels the missing 2 AM hour")
	}
}

func TestDayTrackNoteReservesItsRow(t *testing.T) {
	loc := time.UTC
	start := time.Date(2026, 6, 2, 0, 0, 0, 0, loc)
	at := func(h, m int) time.Time {
		return start.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
	}
	day := &schedDay{Date: "2026-06-02", Label: "Tue, Jun 2", items: []*schedItem{
		{ID: 1, Acct: "sample_writer", At: at(9, 5), Time: "9:05 AM", Short: "Single", Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "A"},
		{ID: 4, Acct: "sample_writer", At: at(9, 40), Time: "9:40 AM", Short: "Single", Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "D"},
		{ID: 2, Acct: "sample_writer", At: at(9, 15), Time: "9:15 AM", Short: "Pending", Status: "pending", Cls: "co", Fill: "url(#xh-co)", Preview: "B",
			Conflict: true, GapMin: 10, GapRel: "after", GapRef: "9:05", Move: "9:20 AM", MoveHref: "/drafts/2/reschedule", MoveAt: at(9, 20)},
		{ID: 3, Acct: "sample_writer", At: at(10, 0), Time: "10:00 AM", Short: "Single", Status: "approved", Cls: "ap", Fill: "url(#xh-ap)", Preview: "C"},
	}}
	v := buildDay(day, oneAccount(), loc, start.Add(8*time.Hour), false, "/schedule")
	lane := v.Lanes[0]
	if len(lane.Notes) != 1 {
		t.Fatalf("notes %#v", lane.Notes)
	}
	note := lane.Notes[0]
	noteEnd := note.X + dayLabelPx(note.Text)
	if note.Link != "" {
		noteEnd += dayLabelPx(" " + note.Link)
	}
	var conflict, later dayCard
	for _, c := range lane.Cards {
		if c.ID == 2 {
			conflict = c
		}
		if c.ID == 3 {
			later = c
		}
	}
	if later.ID == 0 || conflict.ID == 0 {
		t.Fatal("missing cards")
	}
	if later.ChipY <= conflict.ChipY {
		t.Fatalf("10:00 stayed beside the warning (chip y %d, conflict y %d, note %d-%d)", later.ChipY, conflict.ChipY, note.X, noteEnd)
	}
	for _, c := range lane.Cards {
		if c.Ghost || c.ChipY != conflict.ChipY {
			continue
		}
		if c.ChipX < noteEnd && note.X < c.ChipX+c.ChipW {
			t.Fatalf("warning %d-%d overlaps card %d at x %d", note.X, noteEnd, c.ID, c.ChipX)
		}
	}
}

func TestDayLabelsHaveNoRowCeiling(t *testing.T) {
	items := make([]*schedItem, 17)
	start := time.Date(2026, 6, 4, 18, 0, 0, 0, time.UTC)
	for i := range items {
		items[i] = &schedItem{ID: int64(i + 1), Acct: "sample_writer", At: start.Add(time.Duration(i) * time.Minute), Time: "6:00 PM", Short: "Pending", Status: "pending", Cls: "pe", Fill: "url(#xh-pe)", Preview: "Example"}
	}
	day := &schedDay{Date: "2026-06-04", Label: "Thu, Jun 4", items: items}
	accts := []store.Account{
		{Handle: "sample_writer", Initials: "SW", Color: "sm"},
		{Handle: "sample_maker", Initials: "SM", Color: "jg"},
	}
	v := buildDay(day, accts, time.UTC, start.Add(-time.Hour), false, "/schedule")
	if v.Lanes[0].Rows <= 16 {
		t.Fatalf("stacked lane has %d rows", v.Lanes[0].Rows)
	}
	if v.Lanes[0].H != dayLaneH(v.Lanes[0].Rows) {
		t.Fatalf("lane height %d, want %d", v.Lanes[0].H, dayLaneH(v.Lanes[0].Rows))
	}
	if v.Lanes[1].Y != dayAxisH+v.Lanes[0].H {
		t.Fatalf("next lane starts at %d, want %d", v.Lanes[1].Y, dayAxisH+v.Lanes[0].H)
	}
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	for i := 0; i < 17; i++ {
		e.propose(sec, sm, start.Add(time.Duration(i)*time.Minute), "Example stack")
	}
	e.propose(sec, jg, start.Add(3*time.Hour), "Example next lane")
	b := c.get("/schedule?from=2026-06-01&day=2026-06-04").body
	// The label's box is an in-flow SVG whose height attribute is the lane
	// height. That attribute has been the used height of an SVG in Safari,
	// Chrome, and Firefox for as long as SVG has been in HTML. Typed CSS
	// attr() (Chrome 133) is not in released Safari, and a browser that does
	// not understand it also ignores the fallback inside attr(), so the
	// stylesheet must not size .daywho that way. This server has no Safari
	// to execute; the rendered height attribute is the contract those
	// browsers already implement, and the Chrome run checks the used height.
	ms := regexp.MustCompile(`class="daywho" data-rows="(\d+)"><svg class="dayspacer" width="100%" height="(\d+)"`).FindAllStringSubmatch(b, -1)
	if len(ms) < 2 {
		t.Fatalf("account labels: %v", ms)
	}
	n := 0
	for _, m := range ms {
		rows, h := 0, 0
		fmt.Sscan(m[1], &rows)
		fmt.Sscan(m[2], &h)
		if rows > n {
			n = rows
		}
		if h != dayLaneH(rows) {
			t.Fatalf("spacer height %d for %d rows, want %d", h, rows, dayLaneH(rows))
		}
	}
	if n <= 16 {
		t.Fatalf("rendered lane has %d rows, the old CSS ceiling", n)
	}
	if strings.Contains(b, "dz17") || strings.Contains(b, `class="daywho dz`) || strings.Contains(b, "style=") {
		t.Error("lane height depends on a dz class or an inline style")
	}
	css, err := staticFS.ReadFile("static/xpost.css")
	if err != nil {
		t.Fatal(err)
	}
	sheet := string(css)
	if strings.Contains(sheet, "attr(") {
		t.Error("label height uses CSS attr(), which released Safari does not apply")
	}
	if !strings.Contains(sheet, ".dayspacer{display:block") {
		t.Error("label spacer is not in normal flow")
	}
}

func TestScheduleRescheduleReturnsToTheDay(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	id := e.propose(sec, sm, at(2, 16, 0), "Example afternoon")
	ret := "/schedule?from=2026-06-01&day=2026-06-02"
	page := c.get("/drafts/" + itoa(id) + "/reschedule?date=2026-06-02&time=16:30&return=" + url.QueryEscape(ret))
	if page.status != 200 {
		t.Fatalf("reschedule form: %d", page.status)
	}
	mustHave(t, page.body, `name="return" value="/schedule?from=2026-06-01&amp;day=2026-06-02"`, `href="/schedule?from=2026-06-01&amp;day=2026-06-02"`, ">Schedule</a>")
	moved := c.post("/queue", "/drafts/"+itoa(id)+"/reschedule", e.ownerForm(id, url.Values{
		"op": {"move"}, "date": {"2026-06-03"}, "time": {"10:00"}, "return": {ret},
	}))
	if moved.status != 303 || !strings.Contains(moved.loc, "from=2026-06-01") || !strings.Contains(moved.loc, "day=2026-06-02") || !strings.Contains(moved.loc, "moved="+itoa(id)) || strings.HasPrefix(moved.loc, "/queue") {
		t.Fatalf("schedule return: %d %s", moved.status, moved.loc)
	}
	land := c.get(moved.loc)
	mustHave(t, land.body, `data-moved-id="`+itoa(id)+`"`, ">Show moved post<")
	if strings.Contains(land.body, `data-show-moved hidden`) {
		t.Fatal("cross-date move hid Show moved post")
	}
	// The queue's own Move still returns to the queue.
	id2 := e.propose(sec, sm, at(2, 18, 0), "Example from the queue")
	q := c.post("/queue", "/drafts/"+itoa(id2)+"/reschedule", e.ownerForm(id2, url.Values{
		"op": {"move"}, "date": {"2026-06-02"}, "time": {"18:30"}, "return": {"/queue"},
	}))
	if q.status != 303 || !strings.HasPrefix(q.loc, "/queue") {
		t.Fatalf("queue return: %d %s", q.status, q.loc)
	}
	id3 := e.propose(sec, sm, at(2, 19, 0), "Example elsewhere")
	evil := c.post("/queue", "/drafts/"+itoa(id3)+"/reschedule", e.ownerForm(id3, url.Values{
		"op": {"move"}, "date": {"2026-06-02"}, "time": {"19:30"}, "return": {"https://evil.example/schedule"},
	}))
	if evil.status != 303 || !strings.HasPrefix(evil.loc, "/queue") {
		t.Fatalf("open redirect: %d %s", evil.status, evil.loc)
	}
	slash := c.post("/queue", "/drafts/"+itoa(id3)+"/reschedule", e.ownerForm(id3, url.Values{
		"op": {"move"}, "date": {"2026-06-02"}, "time": {"19:45"}, "return": {"/schedule/../queue"},
	}))
	if slash.status != 303 || !strings.HasPrefix(slash.loc, "/queue") {
		t.Fatalf("path return: %d %s", slash.status, slash.loc)
	}
	qpage := c.get("/drafts/" + itoa(id2) + "/reschedule")
	mustHave(t, qpage.body, `name="return" value="/queue"`, ">Review queue</a>")
}

func TestScheduleFocusOpensThePostsDay(t *testing.T) {
	e := newEnv(t, nil)
	c, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	id := e.propose(sec, sm, at(3, 10, 0), "Example wednesday")
	r := c.get("/schedule?from=2026-06-01&day=2026-06-01&focus=" + itoa(id))
	if r.status != 303 || !strings.Contains(r.loc, "day=2026-06-03") || !strings.Contains(r.loc, "focus="+itoa(id)) {
		t.Fatalf("focus redirect: %d %s", r.status, r.loc)
	}
	b := c.get(r.loc).body
	mustHave(t, b, `data-focus="1"`, `data-focus-min="600"`)
}

func TestDayScrollScriptIsTabScoped(t *testing.T) {
	b, err := staticFS.ReadFile("static/xpost.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"sessionStorage", "xpost.dayView", "Return to now", "ArrowLeft", "data-show-moved", "data-now-line", "resolveWall", "fold"} {
		if !strings.Contains(s, want) {
			t.Errorf("day script missing %q", want)
		}
	}
	if strings.Contains(s, "localStorage") {
		t.Error("day scroll remembers the minute beyond this tab")
	}
}

func TestDayHeaderGivesNowRoom(t *testing.T) {
	b, err := staticFS.ReadFile("static/xpost.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	pill := lastRule(css, ".pillnow")
	if !strings.Contains(pill, "min-width:176px") || !strings.Contains(pill, "nowrap") {
		t.Fatalf("now pill can be crushed: %q", pill)
	}
	acts := lastRule(css, ".deth .acts .btn")
	if !strings.Contains(acts, "min-width:156px") || !strings.Contains(acts, "flex:none") || !strings.Contains(acts, "width:auto") {
		t.Fatalf("now button can be crushed: %q", acts)
	}
	phone := phoneCSS(t)
	if regexp.MustCompile(`overflow-x:(auto|scroll)`).MatchString(phone) {
		t.Error("phone CSS scrolls sideways")
	}
	if strings.Contains(phone, ".dayscroll{") {
		t.Error("day scroller rule is inside the phone block")
	}
}
