package little

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func TestEscapeReserved(t *testing.T) {
	// Every reserved character, including the backslash itself.
	in := "|{}@[]()<>#\\*_~"
	// '#' is followed by a backslash, not a letter or digit, so every
	// character in this string is escaped exactly once.
	var want strings.Builder
	for _, r := range in {
		want.WriteByte('\\')
		want.WriteRune(r)
	}
	if got := Escape(in); got != want.String() {
		t.Fatalf("reserved:\n got %q\nwant %q", got, want.String())
	}
	for _, r := range reserved {
		got := Escape(string(r))
		if r == '#' {
			if got != `\#` {
				t.Fatalf("bare hash: %q", got)
			}
			continue
		}
		if got != `\`+string(r) {
			t.Fatalf("%q -> %q", string(r), got)
		}
	}
}

func TestEscapeHashTagVersusNumber(t *testing.T) {
	cases := []struct{ in, want string }{
		{"#tag", "#tag"},
		{"#tag1", "#tag1"},
		{"#1", "#1"},                // digit follows, so the hash stays (a hashtag)
		{"# heading", `\# heading`}, // space follows, standalone hash
		{"#", `\#`},
		{"see #tag and #1.", "see #tag and #1."},
		{"cost is #1 today", "cost is #1 today"},
		{"#é", "#é"}, // Unicode letter
		{"(#)", `\(\#\)`},
		{"(#tag)", `\(\#tag\)`}, // a hash after '(' is not a hashtag
		{"a # b", `a \# b`},
		{"foo#bar", `foo\#bar`},
		{"a#1", `a\#1`},
		{"\t#tag", "\t#tag"}, // whitespace before a hashtag keeps it
	}
	for _, c := range cases {
		if got := Escape(c.in); got != c.want {
			t.Errorf("Escape(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestEscapeURLs(t *testing.T) {
	plain := "https://example.com/blog/zero-click-post/"
	if got := Escape(plain); got != plain {
		t.Fatalf("plain url changed: %q", got)
	}
	// Underscore, parens, tilde and a fragment. The fragment is not a
	// hashtag: a non-space character precedes '#', so it is escaped.
	in := "Read https://example.com/a_b_(c)~x/#section today"
	want := `Read https://example.com/a\_b\_\(c\)\~x/\#section today`
	if got := Escape(in); got != want {
		t.Fatalf("url:\n got %q\nwant %q", got, want)
	}
	if got, want := Escape("https://example.com/a#section"), `https://example.com/a\#section`; got != want {
		t.Fatalf("fragment: %q", got)
	}
	if got, want := Escape("see #tag"), "see #tag"; got != want {
		t.Fatalf("standalone hashtag: %q", got)
	}
	// A fragment that is not a hashtag is escaped.
	in2 := "https://example.com/doc/#"
	if got, want := Escape(in2), `https://example.com/doc/\#`; got != want {
		t.Fatalf("bare fragment: %q", got)
	}
}

func TestUTF16LenEmojiAndLimit(t *testing.T) {
	// 😀 is U+1F600, one rune, one surrogate pair, two UTF-16 units.
	emoji := "😀"
	if n := UTF16Len(emoji); n != 2 || len(utf16.Encode([]rune(emoji))) != 2 {
		t.Fatalf("emoji units %d", n)
	}
	// A raw string of exactly 3,000 units is allowed. One more is not.
	raw := strings.Repeat("a", MaxUnits)
	if UTF16Len(raw) != MaxUnits || TooLong(raw) {
		t.Fatal("exact limit should pass")
	}
	if !TooLong(raw + "a") {
		t.Fatal("raw over the limit should fail")
	}
	// Escaping a reserved character adds a unit. 2,999 letters plus one
	// star is 3,000 raw and 3,001 escaped.
	star := strings.Repeat("a", MaxUnits-1) + "*"
	if UTF16Len(star) != MaxUnits || UTF16Len(Escape(star)) != MaxUnits+1 || !TooLong(star) {
		t.Fatalf("escaped len raw %d esc %d", UTF16Len(star), UTF16Len(Escape(star)))
	}
	// Emoji plus text: the pair counts as two on both sides (no reserved chars).
	mix := "hi " + emoji
	if UTF16Len(mix) != 5 || UTF16Len(Escape(mix)) != 5 || TooLong(mix) {
		t.Fatalf("mix %d", UTF16Len(mix))
	}
	// A string of surrogate pairs at the boundary.
	pairs := strings.Repeat(emoji, MaxUnits/2)
	if UTF16Len(pairs) != MaxUnits || TooLong(pairs) {
		t.Fatal("pairs at the limit")
	}
	if !TooLong(pairs + emoji) {
		t.Fatal("one more pair")
	}
}

func TestEscapeDoesNotDoubleEscape(t *testing.T) {
	// A backslash is escaped once, not twice, and we do not escape the
	// backslashes we ourselves inserted.
	if got := Escape(`\`); got != `\\` {
		t.Fatalf("backslash %q", got)
	}
	// The backslash and the star are each reserved, so both are escaped
	// and the inserted backslashes are not escaped again.
	got := Escape(`already \* plain`)
	want := `already \\\* plain`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
