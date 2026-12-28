// Package lilint checks a personal LinkedIn post before it can be scheduled.
// The same rules run for the composer, the queue, draft intake and revise.
// Spacing and the token gate are decided by the store, which knows the
// account's other posts and its connection. This package only looks at text
// and the shape of the attachment.
package lilint

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/scott/xpost/internal/liauth/little"
)

// Levels.
const (
	Block = "block"
	Warn  = "warn"
)

// Rule names returned to the API and the UI.
const (
	RuleTooLong   = "too_long"
	RuleEmDash    = "em_dash"
	RuleBanned    = "banned_term"
	RuleStructure = "structure"
	RuleHook      = "hook_length"
	RuleHashtag   = "hashtag"
	RuleLinkCard  = "link_card"
	RuleSpacing   = "spacing"
	RuleToken     = "token"
)

// FoldRunes is where the composer draws the "see more" marker. It is not a lint.
const FoldRunes = 210

// HookRunes is the opening line length that draws a warning.
const HookRunes = 60

// MaxDocTitle is the document title limit, in runes.
const MaxDocTitle = 200

// MaxBlogURL is the stand-in length used when {{blog_url}} has no known URL yet.
// Each stand-in character is reserved in little text, so it counts as two
// UTF-16 units after escaping. The dispatcher checks the real URL again
// before it posts, and refuses when that escaped post would pass 3,000.
const MaxBlogURL = 256

// BlogURLToken is the placeholder substituted with the live blog URL.
const BlogURLToken = "{{blog_url}}"

// Finding is one lint result.
type Finding struct {
	Rule    string
	Level   string
	Where   string
	Message string
	Excerpt string
}

// Blocks reports whether any finding blocks scheduling.
func Blocks(fs []Finding) bool {
	for _, f := range fs {
		if f.Level == Block {
			return true
		}
	}
	return false
}

// Input is one post to check. MediaMIME is set when one file is attached.
// ThumbMIME is set when an article thumbnail is attached. URL, when not
// empty, replaces every {{blog_url}} before the length check. When it is
// empty and the text contains the token, a conservative stand-in is used.
type Input struct {
	Text               string
	Alt                string
	DocTitle           string
	ArticleURL         string
	ArticleTitle       string
	ArticleDescription string
	Parts              int
	HasReply           bool
	Media              int
	MediaMIME          string
	ThumbMIME          string // set only when a thumbnail id was given
	HasThumb           bool
	Banned             []string
	URL                string // known blog URL, if any
}

// Check runs the text and structure rules. Spacing and the token gate are
// added by the caller.
func Check(in Input) []Finding {
	var out []Finding
	out = append(out, structure(in)...)
	out = append(out, textRules(in)...)
	if strings.TrimSpace(in.ArticleURL) != "" {
		out = append(out, Finding{
			Rule: RuleLinkCard, Level: Warn, Where: "link",
			Message: "Low reach, not blocking. Link preview cards average ~0.51x reach on LinkedIn. Prefer an inline URL in the bottom fifth of the post.",
			Excerpt: trimExcerpt(in.ArticleURL),
		})
	}
	return out
}

func structure(in Input) []Finding {
	var out []Finding
	where := "post"
	add := func(msg string) {
		out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: where, Message: msg})
	}
	if in.Parts > 1 {
		add("A LinkedIn post is a single post. LinkedIn has no threads.")
	}
	if in.HasReply {
		add("A LinkedIn post cannot be a reply.")
	}
	if in.Media > 1 {
		add("A LinkedIn post can have one image or one PDF, not more.")
	}
	link := strings.TrimSpace(in.ArticleURL) != ""
	if link && in.Media > 0 {
		add("A link card cannot be combined with an image or a PDF. Remove one of them.")
	}
	pdf := in.MediaMIME == "application/pdf"
	image := in.Media > 0 && !pdf && in.MediaMIME != ""
	if pdf && link {
		add("A link card cannot be combined with a PDF.")
	}
	if image && pdf {
		add("Attach an image or a PDF, not both.")
	}
	if pdf {
		title := strings.TrimSpace(in.DocTitle)
		if title == "" {
			out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "doc_title", Message: "A PDF post needs a document title."})
		} else if len([]rune(title)) > MaxDocTitle {
			out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "doc_title", Message: "The document title is over 200 characters."})
		}
	} else if strings.TrimSpace(in.DocTitle) != "" && in.Media == 0 {
		out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "doc_title", Message: "A document title needs a PDF attachment."})
	}
	if in.HasThumb {
		if !link {
			out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "thumb", Message: "A thumbnail belongs on a link card."})
		}
		if in.ThumbMIME == "application/pdf" {
			out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "thumb", Message: "A PDF cannot be a link card thumbnail."})
		} else if in.ThumbMIME != "" && !imageMIME(in.ThumbMIME) {
			out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "thumb", Message: "A link card thumbnail must be a PNG, JPEG or GIF."})
		}
	}
	if image && !imageMIME(in.MediaMIME) {
		out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "media", Message: "A LinkedIn image must be a PNG, JPEG or GIF."})
	}
	if link {
		if u := strings.TrimSpace(in.ArticleURL); !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "link", Message: "The article URL must start with http:// or https://."})
		}
		if strings.TrimSpace(in.ArticleTitle) == "" {
			out = append(out, Finding{Rule: RuleStructure, Level: Block, Where: "link", Message: "A link card needs a title."})
		}
	}
	return out
}

func imageMIME(m string) bool {
	switch m {
	case "image/png", "image/jpeg", "image/gif":
		return true
	}
	return false
}

func textRules(in Input) []Finding {
	var out []Finding
	fields := []struct{ where, text string }{
		{"text", in.Text},
		{"alt", in.Alt},
		{"doc_title", in.DocTitle},
		{"article_title", in.ArticleTitle},
		{"article_description", in.ArticleDescription},
		{"article_url", in.ArticleURL},
	}
	for _, f := range fields {
		if f.text == "" {
			continue
		}
		if line, excerpt, ok := findEmDash(f.text); ok {
			where := f.where
			msg := "Em dash found. Replace it with a period, comma, or colon."
			if f.where == "text" {
				where = "line " + itoa(line)
				msg = "Em dash found on line " + itoa(line) + ". Replace it with a period, comma, or colon."
			}
			out = append(out, Finding{Rule: RuleEmDash, Level: Block, Where: where, Message: msg, Excerpt: excerpt})
		}
	}
	if terms := hitBanned(in.Text, in.Banned); len(terms) > 0 {
		for _, h := range terms {
			out = append(out, Finding{
				Rule: RuleBanned, Level: Block, Where: "line " + itoa(h.line),
				Message: "Banned term \"" + h.term + "\" on line " + itoa(h.line) + ". It is on the banned-terms list for this account (Settings > Accounts). Reword it.",
				Excerpt: h.excerpt,
			})
		}
	}
	plain, escaped := LengthText(in.Text, in.URL)
	if little.UTF16Len(plain) > little.MaxUnits || little.UTF16Len(escaped) > little.MaxUnits {
		out = append(out, Finding{
			Rule: RuleTooLong, Level: Block, Where: "text",
			Message: "The post is over 3,000 characters after LinkedIn escaping. Shorten it.",
			Excerpt: trimExcerpt(plain),
		})
	}
	if line := firstLine(in.Text); len([]rune(line)) > HookRunes {
		out = append(out, Finding{
			Rule: RuleHook, Level: Warn, Where: "line 1",
			Message: "Opening line is " + itoa(len([]rune(line))) + " characters. Hooks over 60 often wrap before the fold. Not blocking.",
			Excerpt: trimExcerpt(line),
		})
	}
	if tags := hashtags(in.Text); len(tags) > 0 {
		out = append(out, Finding{
			Rule: RuleHashtag, Level: Warn, Where: "text",
			Message: "Hashtag " + tags[0] + " detected. 2026 LinkedIn guidance recommends zero hashtags. Not blocking: you can still schedule.",
			Excerpt: tags[0],
		})
	}
	return out
}

// LengthText returns the text with {{blog_url}} replaced, and that text
// escaped for little. An unknown URL uses a reserved-character stand-in so
// a later live URL cannot push the escaped post over 3,000.
func LengthText(raw, url string) (plain, escaped string) {
	sub := url
	if strings.Contains(raw, BlogURLToken) && sub == "" {
		sub = strings.Repeat("_", MaxBlogURL)
	}
	plain = strings.ReplaceAll(raw, BlogURLToken, sub)
	return plain, little.Escape(plain)
}

// Spacing is a non-blocking same-day or under-12h warning.
func Spacing(message, excerpt string) Finding {
	return Finding{Rule: RuleSpacing, Level: Warn, Where: "schedule", Message: message, Excerpt: excerpt}
}

// Token is the approve-time block when the connection cannot cover scheduled_at.
func Token(message string) Finding {
	return Finding{Rule: RuleToken, Level: Block, Where: "connection", Message: message}
}

func findEmDash(s string) (line int, excerpt string, ok bool) {
	dash := "\u2014"
	if !strings.Contains(s, dash) {
		return 0, "", false
	}
	n := 1
	for _, row := range strings.Split(s, "\n") {
		if i := strings.Index(row, dash); i >= 0 {
			return n, excerptAt(row, i, len(dash)), true
		}
		n++
	}
	return 1, dash, true
}

type bannedHit struct {
	term, excerpt string
	line          int
}

func hitBanned(text string, terms []string) []bannedHit {
	var out []bannedHit
	seen := map[string]bool{}
	for _, term := range terms {
		term = strings.TrimSpace(term)
		if term == "" || seen[strings.ToLower(term)] {
			continue
		}
		seen[strings.ToLower(term)] = true
		re, err := regexp.Compile(`(?i)(?:^|[^\p{L}\p{N}])(` + regexp.QuoteMeta(term) + `)(?:$|[^\p{L}\p{N}])`)
		if err != nil {
			continue
		}
		lines := strings.Split(text, "\n")
		for i, row := range lines {
			m := re.FindStringSubmatchIndex(row)
			if m == nil {
				continue
			}
			out = append(out, bannedHit{term: term, line: i + 1, excerpt: excerptAt(row, m[2], m[3]-m[2])})
			break
		}
	}
	return out
}

func hashtags(text string) []string {
	var out []string
	var prev rune
	atStart := true
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == '#' && (atStart || unicode.IsSpace(prev)) {
			rest := text[i+size:]
			if tag, ok := readTag(rest); ok {
				out = append(out, "#"+tag)
			}
		}
		prev = r
		atStart = r == '\n'
		i += size
	}
	return out
}

func readTag(rest string) (string, bool) {
	if rest == "" {
		return "", false
	}
	i := 0
	r, size := utf8.DecodeRuneInString(rest)
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
		return "", false
	}
	i += size
	for i < len(rest) {
		r, size = utf8.DecodeRuneInString(rest[i:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			i += size
			continue
		}
		break
	}
	return rest[:i], true
}

func firstLine(s string) string {
	s = strings.TrimLeft(s, "\n")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimRight(s[:i], "\r")
	}
	return s
}

func excerptAt(row string, byteAt, n int) string {
	if byteAt < 0 {
		byteAt = 0
	}
	if byteAt > len(row) {
		byteAt = len(row)
	}
	end := byteAt + n
	if end > len(row) {
		end = len(row)
	}
	start := byteAt
	for i := 0; i < 24 && start > 0; i++ {
		_, size := utf8.DecodeLastRuneInString(row[:start])
		start -= size
	}
	stop := end
	for i := 0; i < 24 && stop < len(row); i++ {
		_, size := utf8.DecodeRuneInString(row[stop:])
		stop += size
	}
	ex := row[start:stop]
	if start > 0 {
		ex = "..." + ex
	}
	if stop < len(row) {
		ex += "..."
	}
	return ex
}

func trimExcerpt(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80]) + "..."
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// SplitTerms splits a banned-term list on commas and newlines.
func SplitTerms(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, ",", "\n")
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(s, "\n") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		k := strings.ToLower(p)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	return out
}

// MergeTerms appends extra terms that are not already in base (case-insensitive).
func MergeTerms(base, extra []string) []string {
	out := append([]string{}, base...)
	seen := map[string]bool{}
	for _, t := range out {
		seen[strings.ToLower(t)] = true
	}
	for _, t := range extra {
		t = strings.TrimSpace(t)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	return out
}
