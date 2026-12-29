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

func liEditForm(op, text, vis string, when time.Time) url.Values {
	return url.Values{
		"op":         {op},
		"text":       {text},
		"visibility": {vis},
		"date":       {when.UTC().Format("2006-01-02")},
		"time":       {when.UTC().Format("15:04")},
	}
}

func TestLinkedInEditOver280NoXLimitAlert(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	when := at(2, 9, 0)
	longText := "Short opening line.\n\n" + strings.Repeat("LinkedIn supports long posts well past 280 characters. ", 10)
	if len(longText) <= 400 {
		t.Fatalf("expected > 400 chars, got %d", len(longText))
	}
	id := proposeLI(t, e, sec, longText, when)

	page := c.get(path(id, ""))
	if page.status != http.StatusOK {
		t.Fatalf("GET edit: %d %s", page.status, page.body)
	}
	if strings.Contains(page.body, "style=") {
		t.Fatal("inline style in liedit template")
	}
	mustHave(t, page.body, `data-edit data-li data-limit="3000"`, "LinkedIn", "Alex Rivera", "$0.00", "Save and approve", "/ 3000")
	mustLack(t, page.body, "over the 280 limit", "Add part", "Fix part 1 to save", "@li:alex")

	// Editing to an even longer post (still <= 3000) and saving + approving works.
	updated := "Updated opening line.\n\n" + strings.Repeat("Still comfortably inside the 3000 UTF-16 unit LinkedIn limit. ", 14)
	r := c.post(path(id, ""), path(id, ""), e.ownerForm(id, liEditForm("approve", updated, "CONNECTIONS", when.Add(time.Hour))))
	if r.status != http.StatusSeeOther {
		t.Fatalf("save and approve >280: %d %s", r.status, r.body)
	}
	d := e.draft(id)
	if d.Status != store.StatusApproved || d.Parts[0].Text != updated || d.LI == nil || d.LI.Visibility != "CONNECTIONS" {
		t.Fatalf("after approve: status=%s vis=%+v len=%d", d.Status, d.LI, len(d.Parts[0].Text))
	}
}

func TestLinkedInEditOver3000SaveAndLintGate(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	when := at(2, 9, 0)
	id := proposeLI(t, e, sec, "Opening line.\n\nBody.", when)

	over := strings.Repeat("a", 3005)
	// Save keeps the draft in Pending even when over 3,000 units.
	r := c.post(path(id, ""), path(id, ""), e.ownerForm(id, liEditForm("save", over, "PUBLIC", when)))
	if r.status != http.StatusSeeOther {
		t.Fatalf("save over 3000: %d %s", r.status, r.body)
	}
	if d := e.draft(id); d.Status != store.StatusPending || d.Parts[0].Text != over {
		t.Fatalf("saved over 3000: %s len=%d", d.Status, len(d.Parts[0].Text))
	}

	// Re-opening shows LinkedIn's 3,000-unit lint error, never X's 280 warning.
	page := c.get(path(id, ""))
	mustHave(t, page.body, "3005 / 3000", "5 over", "3,000 UTF-16")
	mustLack(t, page.body, "over the 280 limit")

	// Save and approve is refused with HTTP 422 while over 3,000.
	r = c.post(path(id, ""), path(id, ""), e.ownerForm(id, liEditForm("approve", over, "PUBLIC", when)))
	if r.status != http.StatusUnprocessableEntity {
		t.Fatalf("approve over 3000: %d %s", r.status, r.body)
	}
	if d := e.draft(id); d.Status != store.StatusPending {
		t.Fatalf("approved over 3000: %s", d.Status)
	}

	// Queue approve also returns HTTP 422 instead of 500.
	qa := c.post("/queue", path(id, "/approve"), e.ownerForm(id, nil))
	if qa.status != http.StatusUnprocessableEntity {
		t.Fatalf("queue approve over 3000: %d %s", qa.status, qa.body)
	}
}

func TestLinkedInEditPreservesPDFAndLinkCard(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	when := at(2, 9, 0)

	// PDF draft: editing text preserves PDF and doc title.
	pdf := upload(e, sec, pdfBytes())
	var doc struct {
		Ref string `json:"media_ref"`
	}
	if pdf.status != http.StatusCreated || json.Unmarshal([]byte(pdf.body), &doc) != nil {
		t.Fatalf("pdf upload: %d %s", pdf.status, pdf.body)
	}
	r := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": when.UTC().Format(time.RFC3339),
		"text":     "Six slides on queues.",
		"document": map[string]string{"ref": doc.Ref, "title": "Queue slides"},
	})
	if r.status != http.StatusCreated {
		t.Fatalf("pdf draft: %d %s", r.status, r.body)
	}
	pdfID := decode(t, r).ID
	d := e.draft(pdfID)

	page := c.get(path(pdfID, ""))
	mustHave(t, page.body, "Queue slides", "Download PDF", `name="doc_title"`)

	f := liEditForm("save", "Six slides on queues, revised.", "PUBLIC", when)
	f.Set("media_id", itoa(d.Parts[0].Media[0].ID))
	f.Set("media_ref", d.Parts[0].Media[0].Ref)
	f.Set("doc_title", "Queue slides v2")
	res := c.post(path(pdfID, ""), path(pdfID, ""), e.ownerForm(pdfID, f))
	if res.status != http.StatusSeeOther {
		t.Fatalf("save pdf edit: %d %s", res.status, res.body)
	}
	d = e.draft(pdfID)
	if len(d.Parts[0].Media) != 1 || d.Parts[0].Media[0].Mime != store.MimePDF || d.LI.DocTitle != "Queue slides v2" {
		t.Fatalf("after pdf edit: media=%+v li=%+v", d.Parts[0].Media, d.LI)
	}

	// Link preview card + thumbnail draft: editing preserves card and thumb; rmarticle clears it.
	img := upload(e, sec, pngBytes(t))
	var th struct {
		Ref string `json:"media_ref"`
	}
	if img.status != http.StatusCreated || json.Unmarshal([]byte(img.body), &th) != nil {
		t.Fatalf("thumb upload: %d %s", img.status, img.body)
	}
	lr := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": at(4, 9, 0).UTC().Format(time.RFC3339),
		"text": "Notes from the week.",
		"link": map[string]string{"url": "https://notes.example.com/queues", "title": "Queue notes", "description": "Short summary", "thumb_ref": th.Ref},
	})
	if lr.status != http.StatusCreated {
		t.Fatalf("link draft: %d %s", lr.status, lr.body)
	}
	linkID := decode(t, lr).ID
	ld := e.draft(linkID)

	lf := liEditForm("save", "Notes from the week, updated.", "PUBLIC", at(4, 9, 0))
	lf.Set("article_url", ld.LI.ArticleURL)
	lf.Set("article_title", ld.LI.ArticleTitle)
	lf.Set("article_description", ld.LI.ArticleDescription)
	lf.Set("thumb_id", itoa(ld.LI.Thumb.ID))
	lf.Set("thumb_ref", ld.LI.Thumb.Ref)
	if res := c.post(path(linkID, ""), path(linkID, ""), e.ownerForm(linkID, lf)); res.status != http.StatusSeeOther {
		t.Fatalf("save link edit: %d %s", res.status, res.body)
	}
	ld = e.draft(linkID)
	if ld.LI.ArticleURL != "https://notes.example.com/queues" || ld.LI.ArticleTitle != "Queue notes" || ld.LI.ArticleDescription != "Short summary" || ld.LI.Thumb == nil {
		t.Fatalf("link card lost on save: %+v", ld.LI)
	}

	// Removing the link card clears it on re-render; saving persists the removal.
	rm := liEditForm("rmarticle", ld.Parts[0].Text, "PUBLIC", at(4, 9, 0))
	rm.Set("article_url", ld.LI.ArticleURL)
	rm.Set("article_title", ld.LI.ArticleTitle)
	rm.Set("article_description", ld.LI.ArticleDescription)
	rm.Set("thumb_id", itoa(ld.LI.Thumb.ID))
	rm.Set("thumb_ref", ld.LI.Thumb.Ref)
	rmRes := c.post(path(linkID, ""), path(linkID, ""), e.ownerForm(linkID, rm))
	if rmRes.status != http.StatusOK {
		t.Fatalf("rmarticle: %d %s", rmRes.status, rmRes.body)
	}
	mustLack(t, rmRes.body, "https://notes.example.com/queues", "Remove link card")
	saveCleared := liEditForm("save", ld.Parts[0].Text, "PUBLIC", at(4, 9, 0))
	if res := c.post(path(linkID, ""), path(linkID, ""), e.ownerForm(linkID, saveCleared)); res.status != http.StatusSeeOther {
		t.Fatalf("save cleared link: %d %s", res.status, res.body)
	}
	ld = e.draft(linkID)
	if ld.LI.ArticleURL != "" || ld.LI.ArticleTitle != "" || ld.LI.ArticleDescription != "" || ld.LI.Thumb != nil {
		t.Fatalf("link card not cleared: %+v", ld.LI)
	}
}

func TestLinkedInEditStaleAndReadOnly(t *testing.T) {
	e, c, sec := liScheduleEnv(t)
	when := at(2, 9, 0)
	id := proposeLI(t, e, sec, "Original LinkedIn text.", when)

	// Stale version refuses and reloads current version.
	stale := liEditForm("save", "My edit", "PUBLIC", when)
	stale.Set("v", "999")
	r := c.post(path(id, ""), path(id, ""), stale)
	if r.status != http.StatusConflict || !strings.Contains(r.body, "This draft changed since you opened it.") {
		t.Fatalf("stale: %d %s", r.status, r.body)
	}

	// Posted draft is read-only.
	e.approveNow(id)
	markLIPosted(t, e, id)
	ro := c.get(path(id, ""))
	if ro.status != http.StatusOK {
		t.Fatalf("posted GET: %d", ro.status)
	}
	mustHave(t, ro.body, "This draft is posted, so it can't be edited.")
	mustLack(t, ro.body, "Save and approve", "over the 280 limit")

	postRO := c.post(path(id, ""), path(id, ""), e.ownerForm(id, liEditForm("save", "Nope", "PUBLIC", when)))
	if postRO.status != http.StatusConflict {
		t.Fatalf("posted POST: %d", postRO.status)
	}
}

func TestLinkedInEditHiddenWhenFeatureOff(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	if _, err := e.st.AddLinkedInAccount(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	c, _ := e.setupOwner()
	d, _, err := e.st.CreateOwnerLinkedIn(ctx, e.owner, store.NewLinkedIn{
		Account: "li:alex", Text: "Hidden when disabled.", ProposedAt: at(2, 9, 0), Loc: time.UTC,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := c.get(path(d.ID, "")); r.status != http.StatusNotFound {
		t.Fatalf("GET when off: %d", r.status)
	}
}
