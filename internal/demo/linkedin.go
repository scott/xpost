package demo

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"time"

	"github.com/scott/xpost/internal/store"
)

// LinkedInHandle is the invented personal account seed-demo adds when
// XPOST_LINKEDIN_ENABLED=1. It is not a real person.
const LinkedInHandle = "li:alex"

// seedLinkedIn adds that account and a sealed example token so Settings
// can show a connected profile. The token is invented. Nothing is sent.
func seedLinkedIn(ctx context.Context, st *store.Store, owner *store.User, now time.Time, loc *time.Location) (string, error) {
	if _, err := st.AddLinkedInAccount(ctx, "alex"); err != nil && !errors.Is(err, store.ErrLIAccountExists) {
		return "", err
	}
	exp := now.Add(6 * 24 * time.Hour)
	err := st.SaveLIConnection(ctx, LinkedInHandle, store.LIConn{
		PersonURN:  "urn:li:person:demoAlexSub",
		Name:       "Alex Rivera",
		PictureURL: "https://example.com/alex.png",
		Scope:      "openid profile w_member_social",
		ExpiresAt:  exp,
	}, store.LITokens{
		Access: "demo-li-access-not-a-real-token",
		Expiry: exp,
		Scope:  "openid profile w_member_social",
	})
	if err != nil {
		return "", err
	}
	if err := st.SetBannedTerms(ctx, LinkedInHandle, "game-changer"); err != nil {
		return "", err
	}
	local := now.In(loc)
	first := local.Add(2 * time.Hour).Truncate(15 * time.Minute)
	second := first.Add(5 * time.Hour)
	if second.Day() != first.Day() {
		second = first.Add(3 * time.Hour)
	}
	img, _, err := st.AddMedia(ctx, nil, demoPNG())
	if err != nil {
		return "", err
	}
	pdf, _, err := st.AddMedia(ctx, nil, demoPDF())
	if err != nil {
		return "", err
	}
	posts := []store.NewLinkedIn{
		{Account: LinkedInHandle, Text: "I drew our whole posting queue on one page, and it still had room to spare.\n\nEvery draft has exactly one owner. #buildinpublic", Visibility: "PUBLIC", ProposedAt: first, Loc: loc, Media: []store.MediaIn{{Ref: img, Alt: "Diagram of a posting queue: Pending, Approved, Claimed, Posted."}}},
		{Account: LinkedInHandle, Text: "Most scheduling bugs are really ownership bugs.\n\nOne worker claims a draft, posts it once, and writes the result down.", Visibility: "PUBLIC", ProposedAt: second, Loc: loc, DocTitle: "Zero-click architecture in 6 slides", Media: []store.MediaIn{{Ref: pdf, Title: "Zero-click architecture in 6 slides"}}},
		{Account: LinkedInHandle, Text: "A small rule for agent drafts: nothing posts until a person clicks Approve.", Visibility: "PUBLIC", ProposedAt: now.Add(8 * 24 * time.Hour), Loc: loc},
	}
	for _, in := range posts {
		if _, _, err := st.CreateOwnerLinkedIn(ctx, owner, in, false); err != nil {
			return "", err
		}
	}
	return "LinkedIn example account li:alex (Alex Rivera), invented token, three example drafts", nil
}

func demoPNG() []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	return buf.Bytes()
}

func demoPDF() []byte {
	return []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n")
}
