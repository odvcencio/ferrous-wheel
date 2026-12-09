package ferrouswheel

import (
	"fmt"
	"unicode"
	"unicode/utf8"

	gotreesitter "github.com/odvcencio/gotreesitter"
)

// ParseError reports source that the parser could not read. Format, Lint and
// the transpiler all return it for the same input, so a caller can tell a
// syntax fault from any other failure with errors.As.
type ParseError struct {
	message string
}

func (e *ParseError) Error() string { return e.message }

// namesThatAreValues parse as literals, not as names, and are not keywords.
var namesThatAreValues = map[string]bool{"true": true, "false": true, "nil": true, "iota": true}

// keywordHinter adds advice to a parse error when the error sits on or right
// after a Ferrous Wheel keyword. The usual cause is a variable or parameter
// that has the name of a keyword, such as `guard := 3`: the parser then
// reports the next token, which says nothing about the name.
//
// The hinter asks the grammar which words are keywords, so there is no list
// to keep in step with it: a word is a keyword here when `word := 0` does
// not parse.
type keywordHinter struct {
	lang     *gotreesitter.Language
	src      []byte
	keyword  map[string]bool
	reported map[string]bool
}

func newKeywordHinter(lang *gotreesitter.Language, src []byte) *keywordHinter {
	return &keywordHinter{lang: lang, src: src, keyword: map[string]bool{}, reported: map[string]bool{}}
}

// forNode returns the hint for an ERROR or MISSING node, or "". Each keyword
// is reported once per diagnostic.
func (h *keywordHinter) forNode(n *gotreesitter.Node) string {
	if h == nil || h.lang == nil || n == nil {
		return ""
	}
	start, end := int(n.StartByte()), int(n.EndByte())
	if start > len(h.src) || end > len(h.src) || start > end {
		return ""
	}
	for _, word := range []string{firstWord(h.src[start:end]), wordBefore(h.src, start)} {
		if word == "" || goReservedWords[word] || namesThatAreValues[word] || !h.isKeyword(word) {
			continue
		}
		if h.reported[word] {
			return ""
		}
		h.reported[word] = true
		return fmt.Sprintf("%q is a Ferrous Wheel keyword. If it is a variable or parameter name here, rename it.", word)
	}
	return ""
}

func (h *keywordHinter) isKeyword(word string) bool {
	if known, ok := h.keyword[word]; ok {
		return known
	}
	probe := []byte(word + " := 0\n_ = " + word + "\n")
	tree, err := gotreesitter.NewParser(h.lang).Parse(probe)
	if err != nil {
		h.keyword[word] = false
		return false
	}
	defer tree.Release()
	root := tree.RootNode()
	h.keyword[word] = root != nil && root.HasError()
	return h.keyword[word]
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// firstWord returns text when all of it is one identifier-shaped word.
func firstWord(text []byte) string {
	if len(text) == 0 || len(text) > 64 {
		return ""
	}
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRune(text[i:])
		if !isWordRune(r) || (i == 0 && unicode.IsDigit(r)) {
			return ""
		}
		i += size
	}
	return string(text)
}

// wordBefore returns the identifier-shaped word that ends just before offset
// on the same line, with only spaces or tabs between them.
func wordBefore(src []byte, offset int) string {
	end := offset
	for end > 0 && (src[end-1] == ' ' || src[end-1] == '\t') {
		end--
	}
	begin := end
	for begin > 0 {
		r, size := utf8.DecodeLastRune(src[:begin])
		if !isWordRune(r) {
			break
		}
		begin -= size
	}
	return firstWord(src[begin:end])
}
