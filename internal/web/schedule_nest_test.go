package web

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// Phone day chrome (.pdays, .ptl, the conflict hint) is hidden on desktop
// only because it sits inside .pview (display:none above 760px). schedkind
// is rendered in the week header and again in the day view, so a stray end
// tag there closes those ancestors early and the phone markup paints under
// the week grid. This walks the parsed schedule page the way a browser does.
func TestSchedulePhoneChromeStaysInDayView(t *testing.T) {
	_, c, _ := mockWeek(t)
	assertScheduleNesting(t, c.get("/schedule?from=2026-06-02").body, "")

	e := newEnv(t, nil)
	c2, _ := e.setupOwner()
	_, sec := e.token("sample-agent")
	e.readyBlog("notes.example.test")
	e.approveNow(e.propose(sec, sm, at(2, 10, 0), "Example beside a blog"))
	for _, tc := range []struct{ q, on string }{
		{"/schedule", "All"},
		{"/schedule?kind=x", "X"},
		{"/schedule?kind=blog", "Blog"},
		{"/schedule?day=2026-06-03", "All"}, // empty day: chips stay, timeline does not
	} {
		assertScheduleNesting(t, c2.get(tc.q).body, tc.on)
	}

	_, bare := noAccountsEnv(t)
	doc := parsePage(t, bare.get("/schedule").body)
	live := oneEl(t, doc, "live schedule region", byAttr("data-live", "sched"))
	mainEl := oneEl(t, doc, "main", byClass("main", "main"))
	if !inside(live, func(n *html.Node) bool { return n == mainEl }) || !inside(mainEl, byClass("div", "col")) {
		t.Fatal("empty-accounts schedule broke the page column")
	}
	note := oneEl(t, doc, "no-accounts note", byAttr("data-noaccts", ""))
	if note.Parent == nil || !inside(note, byAttr("data-live", "sched")) {
		t.Fatalf("no-accounts note is outside the live schedule region (%s)", chain(note))
	}
	if n := len(els(doc, byClass("nav", "pdays"))); n != 0 {
		t.Errorf("empty-accounts schedule rendered %d phone day strips", n)
	}
}

// onChip is the All/X/Blog chip that should be current. Empty means the
// page has no blogs, so neither header renders kind chips.
func assertScheduleNesting(t *testing.T, body, onChip string) {
	t.Helper()
	doc := parsePage(t, body)
	live := oneEl(t, doc, "live schedule region", byAttr("data-live", "sched"))
	sched := oneEl(t, doc, "week schedule", byClass("div", "sched"))
	wk := oneEl(t, doc, "week grid", byClass("section", "wk"))
	wkh := oneEl(t, doc, "week header", byClass("div", "wkh"))
	pview := oneEl(t, doc, "phone day view", byClass("section", "pview"))
	zoom := oneEl(t, doc, "zoom panel", byAttr("id", "zoom"))

	if !inside(sched, same(live)) || !inside(live, byClass("main", "main")) {
		t.Fatalf("schedule region escaped main (%s)", chain(sched))
	}
	if !inside(wk, same(sched)) || !inside(zoom, same(sched)) || !inside(pview, same(sched)) {
		t.Fatalf("week grid, zoom, or phone day view escaped .sched (week %s; phone %s)", chain(wk), chain(pview))
	}
	days := els(wk, byClass("div", "wday"))
	if len(days) != 7 {
		t.Fatalf("%d day rows inside the week grid, want 7", len(days))
	}
	for _, d := range els(doc, byClass("div", "wday")) {
		if !inside(d, byClass("section", "wk")) || !inside(d, byClass("div", "sched")) {
			t.Errorf("day row escaped the week grid (%s)", chain(d))
		}
	}
	head := textOf(wkh)
	if (!strings.Contains(head, "Two lanes per day:") && !strings.Contains(head, "One lane per account:")) || !inside(oneEl(t, wkh, "desktop legend", byClass("div", "lgd")), byClass("div", "wkh")) {
		t.Fatalf("week header lost its legend or lane note (%s)", chain(wkh))
	}

	pdays := oneEl(t, doc, "phone day strip", byClass("nav", "pdays"))
	if !inside(pdays, byClass("section", "pview")) || !inside(pdays, byAttr("data-live", "sched")) {
		t.Fatalf("phone day strip escaped .pview (%s)", chain(pdays))
	}
	if n := len(els(pdays, byClass("a", "pdc"))); n != 7 {
		t.Errorf("%d phone day chips inside .pdays, want 7", n)
	}
	for _, sel := range []func(*html.Node) bool{byClass("div", "ptl"), byClass("div", "pempty")} {
		for _, n := range findAll(doc, sel) {
			if !inside(n, byClass("section", "pview")) {
				t.Errorf("phone block %s escaped .pview (%s)", n.Data, chain(n))
			}
		}
	}
	ptl, empty := els(pview, byClass("div", "ptl")), els(pview, byClass("div", "pempty"))
	if len(ptl)+len(empty) == 0 {
		t.Error("phone day view has neither a timeline nor an empty state")
	}
	// The legend follows the timeline, so an empty day has the empty card only.
	if len(ptl) > 0 && len(els(pview, byClass("div", "lgd"))) != 1 {
		t.Error("phone timeline is missing its legend")
	}
	for _, n := range els(live, byClass("div", "hint")) {
		if !inside(n, byClass("section", "pview")) {
			t.Errorf("schedule hint escaped .pview (%s)", chain(n))
		}
	}

	kinds := els(doc, byClass("nav", "skind"))
	if onChip == "" {
		if len(kinds) != 0 {
			t.Errorf("%d kind chip bars without a blog", len(kinds))
		}
		return
	}
	if len(kinds) != 2 {
		t.Fatalf("%d kind chip bars, want one in the week header and one in the day view", len(kinds))
	}
	for _, nav := range kinds {
		inHeader := inside(nav, byClass("div", "wkh"))
		inPhone := inside(nav, byClass("section", "pview"))
		if inHeader == inPhone {
			t.Fatalf("kind chips are not split across the week header and the day view (%s)", chain(nav))
		}
		var labels []string
		var on string
		for c := nav.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode || c.Data != "a" {
				continue
			}
			label := strings.TrimSpace(textOf(c))
			labels = append(labels, label)
			if hasClass(c, "on") {
				on = label
				if attr(c, "aria-current") != "true" {
					t.Errorf("current %s chip missing aria-current", label)
				}
			}
			switch label {
			case "X":
				if !strings.Contains(attr(c, "href"), "kind=x") {
					t.Errorf("X chip href %q", attr(c, "href"))
				}
			case "LinkedIn":
				if !strings.Contains(attr(c, "href"), "kind=linkedin") {
					t.Errorf("LinkedIn chip href %q", attr(c, "href"))
				}
			case "Blog":
				if !strings.Contains(attr(c, "href"), "kind=blog") {
					t.Errorf("Blog chip href %q", attr(c, "href"))
				}
			case "All":
				if strings.Contains(attr(c, "href"), "kind=") {
					t.Errorf("All chip keeps a kind filter: %q", attr(c, "href"))
				}
			}
		}
		got := strings.Join(labels, ",")
		if got != "All,X,Blog" && got != "All,X,LinkedIn" && got != "All,X,LinkedIn,Blog" {
			t.Errorf("kind chips %q, want All, X, Blog or with LinkedIn", labels)
		}
		if on != onChip {
			t.Errorf("current kind chip %q, want %q", on, onChip)
		}
	}
}

func parsePage(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse schedule: %v", err)
	}
	return doc
}

func byClass(tag, class string) func(*html.Node) bool {
	return func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == tag && hasClass(n, class)
	}
}

func byAttr(key, val string) func(*html.Node) bool {
	return func(n *html.Node) bool {
		if n.Type != html.ElementNode {
			return false
		}
		got, ok := attrOK(n, key)
		if !ok {
			return false
		}
		return val == "" || got == val
	}
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func attr(n *html.Node, key string) string {
	v, _ := attrOK(n, key)
	return v
}

func attrOK(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

func els(root *html.Node, pred func(*html.Node) bool) []*html.Node {
	return findAll(root, pred)
}

func findAll(n *html.Node, pred func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if pred(n) {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return out
}

func oneEl(t *testing.T, root *html.Node, what string, pred func(*html.Node) bool) *html.Node {
	t.Helper()
	got := findAll(root, pred)
	if len(got) != 1 {
		t.Fatalf("%s: found %d, want 1", what, len(got))
	}
	return got[0]
}

func same(el *html.Node) func(*html.Node) bool {
	return func(n *html.Node) bool { return n == el }
}

func inside(n *html.Node, pred func(*html.Node) bool) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if pred(p) {
			return true
		}
	}
	return false
}

func textOf(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func chain(n *html.Node) string {
	var parts []string
	for ; n != nil && n.Type == html.ElementNode; n = n.Parent {
		label := n.Data
		if c := attr(n, "class"); c != "" {
			label += "." + strings.Join(strings.Fields(c), ".")
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, " < ")
}
