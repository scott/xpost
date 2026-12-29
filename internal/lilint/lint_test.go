package lilint

import (
	"strings"
	"testing"

	"github.com/scott/xpost/internal/liauth/little"
)

func TestEmDashBlocksBodyAltAndTitle(t *testing.T) {
	dash := "\u2014"
	fs := Check(Input{Text: "Line one.\nA pause " + dash + " then more.", Parts: 1})
	if !Blocks(fs) || fs[0].Rule != RuleEmDash || fs[0].Where != "line 2" {
		t.Fatalf("body: %+v", fs)
	}
	fs = Check(Input{Text: "Fine.", Alt: "a " + dash + " b", Parts: 1, Media: 1, MediaMIME: "image/png"})
	if !has(fs, RuleEmDash, Block) {
		t.Fatalf("alt: %+v", fs)
	}
	fs = Check(Input{Text: "Fine.", DocTitle: "Title " + dash, Parts: 1, Media: 1, MediaMIME: "application/pdf"})
	if !has(fs, RuleEmDash, Block) {
		t.Fatalf("title: %+v", fs)
	}
}

func TestBannedTermWholeWord(t *testing.T) {
	fs := Check(Input{Text: "This was a game-changer for the queue.", Parts: 1, Banned: []string{"game-changer"}})
	if !has(fs, RuleBanned, Block) {
		t.Fatalf("phrase: %+v", fs)
	}
	fs = Check(Input{Text: "The game-changers arrived.", Parts: 1, Banned: []string{"game-changer"}})
	if has(fs, RuleBanned, Block) {
		t.Fatalf("suffix should not match: %+v", fs)
	}
	fs = Check(Input{Text: "GAME-CHANGER in caps.", Parts: 1, Banned: []string{"game-changer"}})
	if !has(fs, RuleBanned, Block) {
		t.Fatalf("case: %+v", fs)
	}
}

func TestTooLongRawAndEscapedAndBlogURL(t *testing.T) {
	raw := strings.Repeat("a", little.MaxUnits+1)
	if !has(Check(Input{Text: raw, Parts: 1}), RuleTooLong, Block) {
		t.Fatal("raw")
	}
	star := strings.Repeat("*", little.MaxUnits)
	if little.UTF16Len(star) != little.MaxUnits || !little.TooLong(star) {
		t.Fatal("setup")
	}
	if !has(Check(Input{Text: star, Parts: 1}), RuleTooLong, Block) {
		t.Fatal("escaped")
	}
	// An unknown URL counts as a reserved-character stand-in. A short post
	// still fits. Filling the rest of the limit must block, because the
	// stand-in escapes to two units per character.
	body := "Read it: " + BlogURLToken
	_, esc := LengthText(body, "")
	if little.UTF16Len(esc) > little.MaxUnits {
		t.Fatalf("short promo should fit the stand-in, esc %d", little.UTF16Len(esc))
	}
	if has(Check(Input{Text: body, Parts: 1}), RuleTooLong, Block) {
		t.Fatal("short unknown url blocked")
	}
	tight := strings.Repeat("a", little.MaxUnits-400) + BlogURLToken
	if _, esc = LengthText(tight, ""); little.UTF16Len(esc) <= little.MaxUnits {
		t.Fatalf("stand-in should push a long promo over, esc %d", little.UTF16Len(esc))
	}
	if !has(Check(Input{Text: tight, Parts: 1}), RuleTooLong, Block) {
		t.Fatal("unknown url")
	}
	short := "https://notes.example.com/essays/queues"
	plain, esc := LengthText(body, short)
	if little.UTF16Len(plain) > little.MaxUnits || little.UTF16Len(esc) > little.MaxUnits {
		t.Fatalf("known url plain %d esc %d", little.UTF16Len(plain), little.UTF16Len(esc))
	}
	if has(Check(Input{Text: body, Parts: 1, URL: short}), RuleTooLong, Block) {
		t.Fatal("known url blocked")
	}
}

func TestStructureAndWarnings(t *testing.T) {
	fs := Check(Input{Text: "Hi", Parts: 2})
	if !has(fs, RuleStructure, Block) {
		t.Fatal("parts")
	}
	fs = Check(Input{Text: "Hi", Parts: 1, HasReply: true})
	if !has(fs, RuleStructure, Block) {
		t.Fatal("reply")
	}
	fs = Check(Input{Text: "Hi", Parts: 1, Media: 1, MediaMIME: "application/pdf"})
	if !has(fs, RuleStructure, Block) {
		t.Fatal("pdf title")
	}
	fs = Check(Input{Text: "Hi", Parts: 1, Media: 1, MediaMIME: "application/pdf", DocTitle: "Six slides", ArticleURL: "https://notes.example.com/a", ArticleTitle: "A"})
	if !has(fs, RuleStructure, Block) {
		t.Fatal("mix")
	}
	fs = Check(Input{Text: "Hi", Parts: 1, ArticleURL: "https://notes.example.com/a", ArticleTitle: "A", HasThumb: true, ThumbMIME: "application/pdf"})
	if !has(fs, RuleStructure, Block) {
		t.Fatal("pdf thumb")
	}
	long := strings.Repeat("a", HookRunes+1)
	fs = Check(Input{Text: long + "\n\nRest #buildinpublic", Parts: 1, ArticleURL: "https://notes.example.com/a", ArticleTitle: "Notes"})
	if !has(fs, RuleHook, Warn) || !has(fs, RuleHashtag, Warn) || !has(fs, RuleLinkCard, Warn) || Blocks(fs) {
		t.Fatalf("warns: %+v", fs)
	}
}

func has(fs []Finding, rule, level string) bool {
	for _, f := range fs {
		if f.Rule == rule && f.Level == level {
			return true
		}
	}
	return false
}
