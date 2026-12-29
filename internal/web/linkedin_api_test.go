package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/store"
)

func liEnv(t *testing.T) (*env, string) {
	t.Helper()
	e := newEnv(t, func(c *Config) { c.LinkedInEnabled = true })
	ctx := context.Background()
	if _, err := e.st.AddLinkedInAccount(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetBannedTerms(ctx, "li:alex", "game-changer"); err != nil {
		t.Fatal(err)
	}
	tok, sec := e.token("sample-agent", store.ScopeDraftsWrite, store.ScopeDraftsRevise, store.ScopeLogRead)
	if err := e.st.SetAgentWebhook(ctx, e.owner, tok.ID, "https://agents.example.test/xpost-rewrite", "sample-signing-key-0000000000000000"); err != nil {
		t.Fatal(err)
	}
	return e, sec
}

func TestLinkedInDraftAPI(t *testing.T) {
	e, sec := liEnv(t)
	at := testNow.Add(48 * time.Hour).Format(time.RFC3339)
	img := upload(e, sec, pngBytes(t))
	var media struct {
		Ref string `json:"media_ref"`
	}
	if img.status != http.StatusCreated || json.Unmarshal([]byte(img.body), &media) != nil || media.Ref == "" {
		t.Fatalf("image upload: %d %s", img.status, img.body)
	}
	pdf := upload(e, sec, pdfBytes())
	var doc struct {
		Ref string `json:"media_ref"`
	}
	if pdf.status != http.StatusCreated || json.Unmarshal([]byte(pdf.body), &doc) != nil {
		t.Fatalf("pdf upload: %d %s", pdf.status, pdf.body)
	}

	ok := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": at,
		"text":            "Queues fail quietly.\n\nOne owner per draft.",
		"idempotency_key": "li-1",
	})
	if ok.status != http.StatusCreated || !strings.Contains(ok.body, `"kind":"linkedin"`) {
		t.Fatalf("text: %d %s", ok.status, ok.body)
	}
	again := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": "different", "idempotency_key": "li-1",
	})
	if again.status != http.StatusOK || !strings.Contains(again.body, "Queues fail quietly.") {
		t.Fatalf("replay: %d %s", again.status, again.body)
	}

	withImg := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": testNow.Add(72 * time.Hour).Format(time.RFC3339),
		"parts": []any{map[string]any{"text": strings.Repeat("A", 61) + "\n\nRest #buildinpublic", "media": []any{map[string]string{"ref": media.Ref, "alt": "A diagram"}}}},
	})
	if withImg.status != http.StatusCreated || !strings.Contains(withImg.body, `"rule":"hashtag"`) || !strings.Contains(withImg.body, `"rule":"hook_length"`) {
		t.Fatalf("image warns: %d %s", withImg.status, withImg.body)
	}

	withPDF := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": testNow.Add(96 * time.Hour).Format(time.RFC3339),
		"text":     "Six slides on one rule.",
		"document": map[string]string{"ref": doc.Ref, "title": "Six slides"},
	})
	if withPDF.status != http.StatusCreated || !strings.Contains(withPDF.body, `"doc_title":"Six slides"`) {
		t.Fatalf("pdf: %d %s", withPDF.status, withPDF.body)
	}

	link := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": testNow.Add(120 * time.Hour).Format(time.RFC3339),
		"text": "Notes from the week.",
		"link": map[string]string{"url": "https://notes.example.com/queues", "title": "Queue notes"},
	})
	if link.status != http.StatusCreated || !strings.Contains(link.body, `"rule":"link_card"`) {
		t.Fatalf("link: %d %s", link.status, link.body)
	}

	// Same local day as the first post: a warning, not a block.
	same := e.api("POST", "/api/v1/drafts", sec, map[string]any{
		"kind": "linkedin", "account": "li:alex", "proposed_at": testNow.Add(50 * time.Hour).Format(time.RFC3339),
		"text": "A second post that day.",
	})
	if same.status != http.StatusCreated || !strings.Contains(same.body, `"rule":"spacing"`) {
		t.Fatalf("spacing: %d %s", same.status, same.body)
	}

	dash := "\u2014"
	block := func(body map[string]any, rule string) {
		t.Helper()
		r := e.api("POST", "/api/v1/drafts", sec, body)
		if r.status != http.StatusUnprocessableEntity || !strings.Contains(r.body, `"rule":"`+rule+`"`) || !strings.Contains(r.body, `"level":"block"`) {
			t.Fatalf("%s: %d %s", rule, r.status, r.body)
		}
	}
	block(map[string]any{"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": "Line\nA pause " + dash + " here"}, "em_dash")
	block(map[string]any{"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": "This was a game-changer for the queue."}, "banned_term")
	block(map[string]any{"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": strings.Repeat("a", 3001)}, "too_long")
	block(map[string]any{"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": strings.Repeat("*", 2000)}, "too_long")
	block(map[string]any{"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": "A pdf", "document": map[string]string{"ref": doc.Ref, "title": ""}}, "structure")
	block(map[string]any{"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": "Both",
		"document": map[string]string{"ref": doc.Ref, "title": "T"},
		"link":     map[string]string{"url": "https://notes.example.com/a", "title": "A"}}, "structure")
	block(map[string]any{"kind": "linkedin", "account": "li:alex", "proposed_at": at, "text": "Thumb",
		"link": map[string]string{"url": "https://notes.example.com/a", "title": "A", "thumb_ref": doc.Ref}}, "structure")
	if r := e.api("POST", "/api/v1/drafts", sec, map[string]any{"kind": "linkedin", "account": "sample_writer", "proposed_at": at, "text": "No"}); r.status != http.StatusBadRequest {
		t.Fatalf("x account: %d %s", r.status, r.body)
	}

	// Revise a pending draft.
	var created struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal([]byte(ok.body), &created) != nil || created.ID == 0 {
		t.Fatal(ok.body)
	}
	req, err := e.st.StartRewrite(context.Background(), e.owner, created.ID, 1, "shorter")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(created.ID, 10)
	badRev := e.api("POST", "/api/v1/drafts/"+id+"/revise", sec, map[string]any{
		"request_id": req.ID, "parts": []any{map[string]string{"text": "Still a game-changer."}},
	})
	if badRev.status != http.StatusUnprocessableEntity || !strings.Contains(badRev.body, "banned_term") {
		t.Fatalf("revise block: %d %s", badRev.status, badRev.body)
	}
	rev := e.api("POST", "/api/v1/drafts/"+id+"/revise", sec, map[string]any{
		"request_id": req.ID, "parts": []any{map[string]string{"text": "Shorter, and still one owner."}},
	})
	if rev.status != http.StatusOK || !strings.Contains(rev.body, `"result":"revised"`) || !strings.Contains(rev.body, "Shorter") {
		t.Fatalf("revise: %d %s", rev.status, rev.body)
	}
}
