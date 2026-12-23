package knowledge

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

type lexicalTerms struct {
	words       map[string]float64
	identifiers map[string]bool
}

var identifierToken = regexp.MustCompile(`[A-Za-z0-9]+(?:[._:/#-]+[A-Za-z0-9]+)*(?:\+\+|#)?`)
var quantityToken = regexp.MustCompile(`\b[0-9]+[ \t]+[A-Za-z]{1,4}\b`)

func parseLexical(text string) lexicalTerms {
	t := lexicalTerms{words: map[string]float64{}, identifiers: map[string]bool{}}
	for _, word := range terms(text) {
		r := []rune(word)
		if !unicode.Is(unicode.Han, r[0]) {
			if !englishStopWord(word) {
				t.words[word]++
			}
			continue
		}
		for j := 1; j < len(r); j++ {
			bigram := string(r[j-1 : j+1])
			switch bigram {
			case "什么", "哪些", "怎么", "如何", "哪里", "在哪", "需要", "我的", "请问", "帮我", "可以", "我们", "是否", "这个", "那个", "关于", "时候", "一下", "应该", "笔记", "记录":
				continue
			}
			t.words[bigram]++
		}
	}
	for _, raw := range identifierToken.FindAllString(text, -1) {
		word := strings.ToLower(raw)
		if !englishStopWord(word) {
			t.identifiers[word] = t.identifiers[word] || technicalIdentifier(raw)
		}
	}
	for _, raw := range quantityToken.FindAllString(text, -1) {
		word := strings.ToLower(strings.Join(strings.Fields(raw), ""))
		t.identifiers[word] = true
	}
	return t
}

func englishStopWord(word string) bool {
	switch word {
	case "a", "an", "and", "are", "can", "do", "does", "for", "how", "i", "in", "is", "it", "me", "my", "of", "on", "or", "please", "should", "that", "the", "to", "us", "was", "what", "when", "where", "which", "with", "you":
		return true
	}
	return false
}

func technicalIdentifier(word string) bool {
	letter, digit, separator := false, false, false
	for j, r := range word {
		switch {
		case r >= 'A' && r <= 'Z':
			if j > 0 {
				return true
			}
			letter = true
		case r >= 'a' && r <= 'z':
			letter = true
		case r >= '0' && r <= '9':
			digit = true
		default:
			separator = true
		}
	}
	return letter && (digit || separator)
}

// Build one project-local term space. A repeated title or summary contributes
// only once per term and does not change the text embedded by pgvector.
func lexicalIndex(chunks []passage) map[string]float64 {
	df := make(map[string]float64)
	for i := range chunks {
		p := &chunks[i]
		if p.start == 0 {
			p.source.titleTerms = parseLexical(p.hit.Title)
			p.source.summaryTerms = parseLexical(p.source.summary)
		}
		p.terms = parseLexical(p.hit.Snippet)
		p.weights = make(map[string]float64, len(p.terms.words))
		for word, freq := range p.terms.words {
			p.weights[word] = freq
		}
		for word := range p.source.titleTerms.words {
			p.weights[word] = max(1.25, p.weights[word])
		}
		for word := range p.source.summaryTerms.words {
			p.weights[word] = max(0.8, p.weights[word])
		}
		for word := range p.weights {
			df[word]++
		}
	}
	for word, count := range df {
		df[word] = 1 + math.Log(float64(len(chunks)+1)/(count+1))
	}
	for i := range chunks {
		normalizeWeights(chunks[i].weights, df)
	}
	return df
}

// Out-of-vocabulary terms do not dilute cosine similarity, but still count
// toward coverage so one accidental bigram cannot become an exact match.
func normalizeWeights(words, idf map[string]float64) {
	var squared float64
	for word, tf := range words {
		w := (1 + math.Log(tf)) * idf[word]
		words[word] = w
		squared += w * w
	}
	if squared > 0 {
		norm := math.Sqrt(squared)
		for word := range words {
			words[word] /= norm
		}
	}
}

type lexicalMatch struct {
	score   float64
	strong  bool
	matches int
}

func matchLexical(query lexicalTerms, p passage) lexicalMatch {
	var result lexicalMatch
	bodyMatches := 0
	for word, q := range query.words {
		if p.weights[word] > 0 {
			result.matches++
			if p.terms.words[word] > 0 {
				bodyMatches++
			}
			result.score += q * p.weights[word]
		}
	}
	n := len(query.words)
	// Only metadata matched. Avoid preferring a short tail solely because
	// it has a smaller vector norm than the first passage.
	if bodyMatches == 0 && n > 0 {
		result.score = 0.10 * float64(result.matches) / float64(n)
	}
	if result.matches > 0 && (result.matches == n || result.matches >= 2 && 2*result.matches >= n) {
		result.strong = true
		result.score += 0.08 * float64(result.matches) / float64(n)
	}
	// Multiple literal codes/names in the same passage can disambiguate
	// similar notes, even if the identifiers are all lowercase.
	literal := 0
	for word, marked := range query.identifiers {
		if _, ok := p.terms.identifiers[word]; ok && len(word) >= 2 {
			literal++
		}
		if exactIdentifier(p.terms, word, marked) || exactIdentifier(p.source.titleTerms, word, marked) || exactIdentifier(p.source.summaryTerms, word, marked) {
			result.strong = true
			result.score += 0.14
			return result
		}
	}
	if literal >= 2 {
		result.strong = true
		result.score += 0.10
	}
	return result
}

func exactIdentifier(t lexicalTerms, word string, marked bool) bool {
	technical, found := t.identifiers[word]
	return found && (marked || technical)
}

// Two overlapping windows complement each other when each contains a query
// term absent from the other window.
func complementaryTerms(a, b lexicalTerms, queries ...lexicalTerms) (int, int) {
	left, right := 0, 0
	seen := map[string]bool{}
	for _, q := range queries {
		for word := range q.words {
			if seen[word] {
				continue
			}
			seen[word] = true
			if a.words[word] > 0 && b.words[word] == 0 {
				left++
			}
			if b.words[word] > 0 && a.words[word] == 0 {
				right++
			}
		}
		for word, marked := range q.identifiers {
			if seen[word] {
				continue
			}
			seen[word] = true
			inA, inB := exactIdentifier(a, word, marked), exactIdentifier(b, word, marked)
			if inA && !inB {
				left++
			}
			if inB && !inA {
				right++
			}
		}
	}
	return left, right
}
