package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/scott/xpost/internal/poster"
	"github.com/scott/xpost/internal/secret"
	"github.com/scott/xpost/internal/store"
	"github.com/scott/xpost/internal/xauth"
)

func TestLinkedInAccountAndXIsolation(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	a, err := f.st.AddLinkedInAccount(ctx, "Alex")
	if err != nil {
		t.Fatal(err)
	}
	if a.Handle != "li:alex" || a.Network != store.NetworkLinkedIn || a.MinSpacingMinutes != store.LinkedInSpacingMinutes {
		t.Fatalf("account: %+v", a)
	}
	if _, err := f.st.AddLinkedInAccount(ctx, "li:alex"); !errors.Is(err, store.ErrLIAccountExists) {
		t.Fatalf("dup: %v", err)
	}
	if _, err := f.st.AddLinkedInAccount(ctx, "has space"); !errors.Is(err, store.ErrBadLISlug) {
		t.Fatalf("slug: %v", err)
	}
	xs, err := f.st.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range xs {
		if x.Handle == "li:alex" || x.Network != store.NetworkX {
			t.Fatalf("X list includes %s network %s", x.Handle, x.Network)
		}
	}
	var gap int
	if err := f.st.DB.QueryRow(`SELECT min_spacing_minutes FROM accounts WHERE handle = 'sample_writer'`).Scan(&gap); err != nil || gap != 15 {
		t.Fatalf("x spacing %d %v", gap, err)
	}

	soon := f.now.Add(2 * time.Hour)
	dueAt := f.now.Add(-time.Minute)
	// Slice 1 has no LinkedIn draft API. Seed the row the way a later slice
	// would, and prove the X claim path still ignores it.
	if _, _, err := f.st.CreateDraft(ctx, f.a, store.NewDraft{Account: "li:alex", Parts: []store.PartIn{{Text: "Example"}}, ProposedAt: soon}); !errors.Is(err, store.ErrBadInput) {
		t.Fatalf("agent API accepted a LinkedIn account: %v", err)
	}
	res, err := f.st.DB.Exec(`INSERT INTO drafts(account, kind, network, status, proposed_at, scheduled_at, source, created_at, updated_at) VALUES ('li:alex', 'x', 'linkedin', 'pending', ?, ?, 'test', ?, ?)`, soon.Unix(), soon.Unix(), f.now.Unix(), f.now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	liID, _ := res.LastInsertId()
	if n := f.st.PendingCount(ctx); n != 0 {
		t.Fatalf("pending count includes the LinkedIn draft: %d", n)
	}
	q, err := f.st.Queue(ctx, store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range q {
		if d.ID == liID {
			t.Fatal("queue listed the LinkedIn draft")
		}
	}
	if _, err := f.st.DB.Exec(`UPDATE drafts SET status = 'approved', approved_at = ?, scheduled_at = ? WHERE id = ?`, f.now.Unix(), dueAt.Unix(), liID); err != nil {
		t.Fatal(err)
	}
	x, _, err := f.st.CreateDraft(ctx, f.a, store.NewDraft{Account: "sample_writer", Parts: []store.PartIn{{Text: "Example X note"}}, ProposedAt: soon, IdempotencyKey: "x-1"})
	if err != nil {
		t.Fatal(err)
	}
	if x.Network != store.NetworkX {
		t.Fatalf("x draft network %q", x.Network)
	}
	if _, err := f.st.DB.Exec(`UPDATE drafts SET status = 'approved', approved_at = ?, scheduled_at = ? WHERE id = ?`, f.now.Unix(), dueAt.Unix(), x.ID); err != nil {
		t.Fatal(err)
	}

	due, err := f.st.DueDrafts(ctx, f.now)
	if err != nil {
		t.Fatal(err)
	}
	sawX := false
	for _, d := range due {
		if d.ID == liID || d.Account == "li:alex" {
			t.Fatalf("DueDrafts returned the LinkedIn draft: %+v", d)
		}
		if d.ID == x.ID {
			sawX = true
		}
	}
	if !sawX {
		t.Fatal("DueDrafts missed the due X draft")
	}
	if _, err := f.st.DB.Exec(`UPDATE drafts SET status = 'posting', lease_until = ? WHERE id = ?`, f.now.Add(-time.Minute).Unix(), liID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.st.Reconcile(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := f.st.DB.QueryRow(`SELECT status FROM drafts WHERE id = ?`, liID).Scan(&status); err != nil || status != "posting" {
		t.Fatalf("sweep changed the LinkedIn draft to %q (%v)", status, err)
	}

	p := &xauth.XPoster{M: &xauth.Manager{Store: f.st, Client: xauth.NewClient(&xauth.Config{})}}
	if err := p.Ready(ctx, "li:alex"); !errors.Is(err, xauth.ErrNotConnected) {
		t.Fatalf("XPoster.Ready: %v", err)
	}
	if _, err := p.Post(ctx, poster.Request{Account: "li:alex", Text: "Example"}); err == nil {
		t.Fatal("XPoster.Post sent a LinkedIn account")
	}
}

func TestOAuthProvidersStayApart(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.st.AddLinkedInAccount(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	sess := "session-token-example"
	if err := f.st.SaveOAuthState(ctx, "x-state", sess, "sample_writer", "verifier"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SaveLIAuthState(ctx, "li-state", sess, "li:alex"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.st.TakeOAuthState(ctx, "li-state", sess); !errors.Is(err, store.ErrOAuthState) {
		t.Fatalf("X took a LinkedIn state: %v", err)
	}
	if _, err := f.st.TakeLIAuthState(ctx, "x-state", sess); !errors.Is(err, store.ErrOAuthState) {
		t.Fatalf("LinkedIn took an X state: %v", err)
	}
	acct, err := f.st.TakeLIAuthState(ctx, "li-state", sess)
	if err != nil || acct != "li:alex" {
		t.Fatalf("take linkedin: %q %v", acct, err)
	}
	acct, ver, err := f.st.TakeOAuthState(ctx, "x-state", sess)
	if err != nil || acct != "sample_writer" || ver != "verifier" {
		t.Fatalf("take x: %q %q %v", acct, ver, err)
	}
}

func TestLITokensAreSealed(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.st.AddLinkedInAccount(ctx, "alex"); err != nil {
		t.Fatal(err)
	}
	exp := f.now.Add(40 * 24 * time.Hour)
	err := f.st.SaveLIConnection(ctx, "li:alex", store.LIConn{
		PersonURN: "urn:li:person:demoAlexSub", Name: "Alex Rivera", PictureURL: "https://example.com/alex.png",
		Scope: "openid profile w_member_social", ExpiresAt: exp,
	}, store.LITokens{Access: "access-secret", Refresh: "refresh-secret", Expiry: exp, Scope: "openid profile w_member_social"})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.st.LITokensFor(ctx, "li:alex")
	if err != nil || tok.Access != "access-secret" || tok.Refresh != "refresh-secret" {
		t.Fatalf("tokens: %+v %v", tok, err)
	}
	var blob []byte
	if err := f.st.DB.QueryRow(`SELECT access_enc FROM li_connections WHERE account = 'li:alex'`).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Key.Open(blob, []byte("li_connections:li:alex:refresh")); err == nil {
		t.Fatal("access token opened with the refresh AAD")
	}
	if _, err := f.st.Key.Open(blob, []byte("x_connections.access:li:alex")); err == nil {
		t.Fatal("access token opened with the X AAD")
	}
	plain, err := f.st.Key.Open(blob, []byte("li_connections:li:alex:access"))
	if err != nil || string(plain) != "access-secret" {
		t.Fatalf("open: %q %v", plain, err)
	}
	other, _ := secret.NewKey()
	if _, err := other.Open(blob, []byte("li_connections:li:alex:access")); err == nil {
		t.Fatal("opened with a different key")
	}
}

func TestPDFMediaRules(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	pdf := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	ref, _, err := f.st.AddMedia(ctx, f.a, pdf)
	if err != nil {
		t.Fatal(err)
	}
	mime, blob, err := f.st.Media(ctx, ref)
	if err != nil || mime != store.MimePDF || string(blob) != string(pdf) {
		t.Fatalf("stored %s %d %v", mime, len(blob), err)
	}
	if _, _, err := f.st.AddMedia(ctx, f.a, []byte("not a pdf and not an image")); err == nil {
		t.Fatal("non-pdf accepted")
	}
	f.st.PDFMaxBytes = 8
	if _, _, err := f.st.AddMedia(ctx, f.a, []byte("%PDF-1.4 too big")); err == nil {
		t.Fatal("oversize pdf accepted")
	}
	_, id, err := f.st.AddMedia(ctx, f.a, pdf[:8]) // cap is 8; this equals the cap
	if err != nil {
		// 8 bytes starting with %PDF- is within an 8 byte cap.
		t.Fatal(err)
	}
	_ = id
	at := f.now.Add(2 * time.Hour)
	_, _, err = f.st.CreateDraft(ctx, f.a, store.NewDraft{
		Account: "sample_writer", Parts: []store.PartIn{{Text: "Example", Media: []store.MediaIn{{Ref: ref}}}},
		ProposedAt: at,
	})
	var ue *store.UnprocessableError
	if !errors.As(err, &ue) {
		t.Fatalf("pdf on an X draft: %v", err)
	}
}
