// Package little escapes LinkedIn's "little" text format at send time.
// Drafts keep the approved plain text. Only the poster calls Escape.
package little

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reserved characters. Each one is escaped with a leading backslash, even
// when it is not used as markup. Source: LinkedIn little text format.
const reserved = "|{}@[]()<>#\\*_~"

// MaxUnits is the post limit, counted in UTF-16 code units on both the
// raw text and the escaped text. LinkedIn's product limit is 3,000.
const MaxUnits = 3000

// Escape returns text with every reserved character prefixed by a backslash.
// A '#' stays unescaped only when it starts a hashtag: it is at the start
// of the text or after whitespace, and the next rune is a letter or a digit
// (#tag, #tag1, #1). A '#' after any other character is escaped, including
// a URL fragment (https://example.com/a#section) and a mid-word hash (foo#bar).
func Escape(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	var prev rune
	atStart := true
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if strings.ContainsRune(reserved, r) && !hashStays(atStart, prev, r, text[i+size:]) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		prev = r
		atStart = false
		i += size
	}
	return b.String()
}

// hashStays reports whether this '#' is a hashtag and must not be escaped.
// The rune before it has to be the start of the text or whitespace, and the
// next rune has to be a letter or a digit.
func hashStays(atStart bool, prev, r rune, rest string) bool {
	if r != '#' {
		return false
	}
	if !atStart && !unicode.IsSpace(prev) {
		return false
	}
	return hashIsTag(rest)
}

// hashIsTag reports whether the text after a '#' starts with a letter or a
// digit. A space, punctuation, or the end of the string does not.
func hashIsTag(rest string) bool {
	r, _ := utf8.DecodeRuneInString(rest)
	if r == utf8.RuneError && rest == "" {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// UTF16Len counts UTF-16 code units. A rune above U+FFFF is a surrogate
// pair and counts as two. Invalid UTF-8 counts as one (the replacement rune).
func UTF16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
			continue
		}
		n++
	}
	return n
}

// TooLong reports whether raw or its escaped form is over MaxUnits.
func TooLong(raw string) bool {
	return UTF16Len(raw) > MaxUnits || UTF16Len(Escape(raw)) > MaxUnits
}
