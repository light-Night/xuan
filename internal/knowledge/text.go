package knowledge

import (
	"iter"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	chunkRunes = 1024
	queryRunes = 128
)

// A paragraph is a nonempty block separated by blank lines. Long blocks
// overlap so that a phrase crossing a chunk boundary remains searchable.
func chunks(text string) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		text = strings.TrimPrefix(text, "\ufeff")
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.ReplaceAll(text, "\r", "\n")
		var paragraph int
		var block strings.Builder
		flush := func() bool {
			if block.Len() == 0 {
				return true
			}
			paragraph++
			runes := []rune(block.String())
			block.Reset()
			for len(runes) > chunkRunes {
				if !yield(paragraph, string(runes[:chunkRunes])) {
					return false
				}
				runes = runes[chunkRunes-queryRunes:]
			}
			return yield(paragraph, string(runes))
		}
		for line := range strings.SplitSeq(text, "\n") {
			if strings.TrimSpace(line) == "" {
				if !flush() {
					return
				}
				continue
			}
			if block.Len() > 0 {
				block.WriteByte('\n')
			}
			block.WriteString(line)
		}
		flush()
	}
}

// unicode61 treats uninterrupted Chinese as one word. Give each Han rune a
// position so FTS5 phrase matching can find words inside unspaced sentences.
// Non-Han words keep the default Unicode case/diacritic folding.
func tokenize(text string) string {
	var b strings.Builder
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Each whitespace-delimited term is a literal phrase; operators and column
// names from user input must never be interpreted as FTS query syntax.
func matchExpr(query string) (string, error) {
	if !utf8.ValidString(query) || utf8.RuneCountInString(query) > queryRunes || strings.ContainsRune(query, 0) {
		return "", ErrInvalid
	}
	var phrases []string
	for term := range strings.FieldsSeq(query) {
		if strings.IndexFunc(term, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
			continue
		}
		phrases = append(phrases, phrase(term))
	}
	if len(phrases) == 0 {
		return "", ErrInvalid
	}
	return strings.Join(phrases, " AND "), nil
}

func phrase(term string) string {
	return `"` + strings.ReplaceAll(tokenize(term), `"`, `""`) + `"`
}

func promptTerms(prompt string) []string {
	seen := make(map[string]bool)
	var terms []string
	add := func(term string) {
		switch term {
		case "the", "and", "or", "is", "are", "in", "of", "to", "do", "does", "for", "from",
			"on", "at", "me", "my", "you", "can", "please", "tell", "what", "when", "where", "how", "which",
			"请问", "请帮", "帮我", "告诉", "诉我", "一下", "什么", "怎么", "如何", "可以", "是否", "哪些",
			"根据", "文档", "资料", "关于", "总结", "查找", "检索", "回答", "问题", "时候", "多少":
			return
		}
		if !seen[term] && len(term) <= queryRunes && utf8.RuneCountInString(term) > 1 {
			terms = append(terms, term)
			seen[term] = true
		}
	}
	var word strings.Builder
	var prevHan rune
	flush := func() {
		if word.Len() > 0 {
			add(word.String())
			word.Reset()
		}
	}
	for _, r := range prompt {
		if unicode.Is(unicode.Han, r) {
			flush()
			if prevHan != 0 {
				add(string([]rune{prevHan, r}))
			}
			prevHan = r
			continue
		}
		prevHan = 0
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			word.WriteRune(unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	return terms
}

// Use overlapping Han bigrams and whole non-Han words as independent BM25
// phrases. E.g. “西湖游船几点开？” can match “西湖的游船” even though the
// question, punctuation and intervening characters differ.
func promptExpr(prompt string) string {
	terms := promptTerms(prompt)
	// Bound FTS expression cost without discarding a question placed after
	// a long block of context.
	const half = 32
	if len(terms) > 2*half {
		terms = append(terms[:half], terms[len(terms)-half:]...)
	}
	for i, term := range terms {
		terms[i] = phrase(term)
	}
	return strings.Join(terms, " OR ")
}
