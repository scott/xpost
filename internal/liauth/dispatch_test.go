package liauth

import (
	"context"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/scott/xpost/internal/liauth/lifake"
	"github.com/scott/xpost/internal/poster"
	"github.com/scott/xpost/internal/store"
)

type liBridge struct{ p *LIPoster }

func (b liBridge) Publish(ctx context.Context, in poster.LIRequest) (poster.LIPosted, error) {
	req := PublishInput{Account: in.Account, Commentary: in.Commentary, Visibility: in.Visibility}
	if in.Image != nil {
		req.Image = &Image{MIME: in.Image.MIME, Data: in.Image.Data, Alt: in.Image.Alt}
	}
	if in.Document != nil {
		req.Document = &Document{Data: in.Document.Data, Title: in.Document.Title}
	}
	if in.Article != nil {
		req.Article = &Article{Source: in.Article.Source, Title: in.Article.Title, Description: in.Article.Description}
		if in.Article.Thumbnail != nil {
			req.Article.Thumbnail = &Image{MIME: in.Article.Thumbnail.MIME, Data: in.Article.Thumbnail.Data, Alt: in.Article.Thumbnail.Alt}
		}
	}
	out, err := b.p.Publish(ctx, req)
	if err != nil {
		return poster.LIPosted{}, err
	}
	return poster.LIPosted{PostID: out.PostID, URL: out.URL, CostMicros: out.CostMicros}, nil
}

func liPNG() []byte {
	var buf bytesBuf
	png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	return buf.b
}

type bytesBuf struct{ b []byte }

func (w *bytesBuf) Write(p []byte) (int, error) { w.b = append(w.b, p...); return len(p), nil }

func TestDispatchTextImagePDFAndFaults(t *testing.T) {
	st, fake, c, p := newLI(t)
	connectStopped(t, st, c)
	ctx := context.Background()
	st.LinkedIn = true
	owner, _, err := st.CreateOwner(ctx, "owner@example.com", "Sample Owner")
	if err != nil {
		t.Fatal(err)
	}
	slot := st.Now().Add(2 * time.Hour)
	mk := func(text string, media []store.MediaIn, title string) *store.Draft {
		t.Helper()
		if !slot.After(st.Now()) {
			slot = st.Now().Add(2 * time.Hour)
		}
		d, _, err := st.CreateOwnerLinkedIn(ctx, owner, store.NewLinkedIn{
			Account: "li:alex", Text: text, Media: media, DocTitle: title, ProposedAt: slot, Loc: time.UTC,
		}, true)
		if err != nil {
			t.Fatal(err)
		}
		slot = slot.Add(24 * time.Hour)
		return d
	}
	ref, id, err := st.AddMedia(ctx, nil, liPNG())
	if err != nil {
		t.Fatal(err)
	}
	pref, _, err := st.AddMedia(ctx, nil, []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"))
	if err != nil {
		t.Fatal(err)
	}
	_ = id
	textD := mk("Queues fail quietly.", nil, "")
	imgD := mk("One diagram.", []store.MediaIn{{Ref: ref, Alt: "A queue"}}, "")
	pdfD := mk("Six slides.", []store.MediaIn{{Ref: pref}}, "Six slides")

	d := &poster.LIDispatcher{Store: st, Poster: liBridge{p: p}, Loc: time.UTC}
	// Not due yet.
	if err := d.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	if n := len(fake.Posts()); n != 0 {
		t.Fatalf("early posts %d", n)
	}
	clock := slot.Add(time.Hour)
	st.Now = func() time.Time { return clock }
	if err := d.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	posts := fake.Posts()
	if len(posts) != 3 {
		t.Fatalf("posts %d", len(posts))
	}
	for _, want := range []*store.Draft{textD, imgD, pdfD} {
		got, err := st.Draft(ctx, want.ID)
		if err != nil || got.Status != store.StatusPosted {
			t.Fatalf("draft %d status %v %v", want.ID, got, err)
		}
	}
	var sawImage, sawDoc, sawArticle bool
	for _, p := range posts {
		if p.Content == nil {
			continue
		}
		if _, ok := p.Content["media"]; ok {
			if _, ok := p.Content["media"].(map[string]any)["title"]; ok {
				sawDoc = true
			} else {
				sawImage = true
			}
		}
		if _, ok := p.Content["article"]; ok {
			sawArticle = true
		}
		if p.Commentary == "" || p.URN == "" {
			t.Fatalf("post %+v", p)
		}
	}
	if !sawImage || !sawDoc || sawArticle {
		t.Fatalf("image %v doc %v article %v", sawImage, sawDoc, sawArticle)
	}
	rows, _ := st.PostLog(ctx, time.Unix(0, 0), store.LogPosted, 20)
	for _, e := range rows {
		if e.CostMicros != 0 || e.PostID == "" {
			t.Fatalf("log %+v", e)
		}
	}

	// 401 holds the draft and marks the connection reconnect.
	held := mk("Hold me.", nil, "")
	clock = slot
	st.Now = func() time.Time { return clock }
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 401, Body: `{"message":"expired"}`})
	if err := d.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	held, _ = st.Draft(ctx, held.ID)
	if held.Status != store.StatusApproved {
		t.Fatalf("401 status %s err %s", held.Status, held.Error)
	}
	conn, err := st.LIConnection(ctx, "li:alex")
	if err != nil || conn.Status != store.LIReconnect {
		t.Fatalf("conn %+v %v", conn, err)
	}
	if n := len(fake.Posts()); n != 3 {
		t.Fatalf("401 created a post: %d", n)
	}

	// Renew the token and cover 429, media-not-ready, then 500.
	// Park the held draft so this run has one due post.
	if err := st.Reject(ctx, owner, held.ID, held.Version, "parked"); err != nil {
		t.Fatal(err)
	}
	connectStopped(t, st, c)
	again := mk("Retry me.", nil, "")
	clock = slot
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 429, Body: `{"message":"slow down"}`})
	if err := d.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	again, _ = st.Draft(ctx, again.ID)
	if again.Status != store.StatusPosting {
		t.Fatalf("429 status %s %s", again.Status, again.Error)
	}
	clock = clock.Add(48 * time.Hour)
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 400, Body: `{"message":"media not ready"}`})
	if err := d.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	again, _ = st.Draft(ctx, again.ID)
	if again.Status != store.StatusPosting {
		t.Fatalf("not-ready status %s %s", again.Status, again.Error)
	}
	clock = clock.Add(48 * time.Hour)
	fake.Queue(lifake.Fault{Kind: lifake.Status, Status: 500, Body: `{"message":"unavailable"}`})
	if err := d.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	again, _ = st.Draft(ctx, again.ID)
	if again.Status != store.StatusFailed || again.Error == "" {
		t.Fatalf("500 status %s %s", again.Status, again.Error)
	}
	clock = clock.Add(48 * time.Hour)
	if err := d.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	again, _ = st.Draft(ctx, again.ID)
	if again.Status != store.StatusFailed {
		t.Fatalf("unknown was retried: %s", again.Status)
	}
	if n := len(fake.Posts()); n != 3 {
		t.Fatalf("faults created posts: %d", n)
	}
}

func TestDispatchPromoSubstitutesURLAndKeepsMedia(t *testing.T) {
	st, fake, c, p := newLI(t)
	connectStopped(t, st, c)
	ctx := context.Background()
	st.LinkedIn = true
	owner, _, err := st.CreateOwner(ctx, "owner@example.com", "Sample Owner")
	if err != nil {
		t.Fatal(err)
	}
	blog, err := st.CreateBlog(ctx, owner, store.BlogIn{Name: "notes", SiteURL: "https://notes.example.com", Method: store.MethodAPI})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := st.CreateAgentToken(ctx, owner, "sample-agent", []string{store.ScopeDraftsWrite})
	if err != nil {
		t.Fatal(err)
	}
	now := st.Now().Unix()
	res, err := st.DB.Exec(`INSERT INTO drafts(kind, network, account, status, proposed_at, scheduled_at, token_id, source, created_at, updated_at) VALUES ('blog','blog',?,'pending',?,?,?,?,?,?)`,
		blog.Account, now, now, tok.ID, tok.Name, now, now)
	if err != nil {
		t.Fatal(err)
	}
	bid, _ := res.LastInsertId()
	if _, err := st.DB.Exec(`INSERT INTO blog_posts(draft_id, blog_id, slug, title, description, tags, markdown) VALUES (?,?,?,?,?,?,?)`,
		bid, blog.ID, "queues", "Queues", "Notes", "[]", "Hello"); err != nil {
		t.Fatal(err)
	}
	ref, _, err := st.AddMedia(ctx, nil, liPNG())
	if err != nil {
		t.Fatal(err)
	}
	when := st.Now().Add(time.Hour)
	d, _, err := st.CreateOwnerLinkedIn(ctx, owner, store.NewLinkedIn{
		Account: "li:alex", Text: "The write-up: {{blog_url}}", Promotes: bid,
		ProposedAt: when, Loc: time.UTC, Media: []store.MediaIn{{Ref: ref, Alt: "A diagram"}},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	disp := &poster.LIDispatcher{Store: st, Poster: liBridge{p: p}, Loc: time.UTC}
	st.Now = func() time.Time { return when.Add(time.Minute) }
	if err := disp.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	if n := len(fake.Posts()); n != 0 {
		t.Fatalf("posted before the blog was live: %d", n)
	}
	held, _ := st.Draft(ctx, d.ID)
	if held.Status != store.StatusApproved {
		t.Fatalf("status %s", held.Status)
	}
	url := "https://notes.example.com/essays/queues"
	if _, err := st.DB.Exec(`UPDATE drafts SET status = 'posted' WHERE id = ?`, bid); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`UPDATE blog_posts SET published_url = ? WHERE draft_id = ?`, url, bid); err != nil {
		t.Fatal(err)
	}
	if err := disp.RunDue(ctx, st.Now()); err != nil {
		t.Fatal(err)
	}
	posts := fake.Posts()
	if len(posts) != 1 {
		t.Fatalf("posts %d", len(posts))
	}
	got := posts[0]
	if got.Commentary != "The write-up: "+url {
		t.Fatalf("commentary %q", got.Commentary)
	}
	if got.Content == nil {
		t.Fatal("no content")
	}
	if _, ok := got.Content["article"]; ok {
		t.Fatal("promo built a link card")
	}
	if _, ok := got.Content["media"]; !ok {
		t.Fatal("image was dropped")
	}
	stored, _ := st.Draft(ctx, d.ID)
	if stored.Status != store.StatusPosted || len(stored.Parts) == 0 || !strings.Contains(stored.Parts[0].Text, "{{blog_url}}") {
		t.Fatalf("stored status %s text %v", stored.Status, stored.Parts)
	}
}
