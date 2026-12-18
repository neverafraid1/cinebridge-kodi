// Package pinyin builds compact, toneless Pinyin full-syllable and initial-letter
// search tokens (with bounded polyphone expansion) for Chinese media titles and people.
package pinyin

import (
	"strings"
	"sync"
	"unicode"

	gopinyin "github.com/mozillazg/go-pinyin"
)

const (
	cjkMin        = 0x4E00
	cjkMax        = 0x9FFF
	maxInitCombos = 8
	maxFullCombos = 4
)

var (
	initOnce sync.Once
	// Pre-stripped toneless deduplicated syllables (up to 3 per character) for U+4E00..U+9FFF.
	bmpTable [cjkMax - cjkMin + 1][]string
	extTable map[rune][]string
)

func stripTone(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch r {
		case 'ā', 'á', 'ǎ', 'à':
			b.WriteByte('a')
		case 'ē', 'é', 'ě', 'è':
			b.WriteByte('e')
		case 'ō', 'ó', 'ǒ', 'ò':
			b.WriteByte('o')
		case 'ī', 'í', 'ǐ', 'ì':
			b.WriteByte('i')
		case 'ū', 'ú', 'ǔ', 'ù':
			b.WriteByte('u')
		case 'ü', 'ǘ', 'ǚ', 'ǜ':
			b.WriteByte('v')
		case 'ń', 'ň', 'ǹ':
			b.WriteByte('n')
		case 'ḿ':
			b.WriteByte('m')
		default:
			if r >= 'a' && r <= 'z' {
				b.WriteByte(byte(r))
			} else if r >= 'A' && r <= 'Z' {
				b.WriteByte(byte(r + ('a' - 'A')))
			}
		}
	}
	return b.String()
}

func parseDictEntry(val string) []string {
	var out []string
	start := 0
	for start <= len(val) {
		end := strings.IndexByte(val[start:], ',')
		var part string
		if end < 0 {
			part = val[start:]
			start = len(val) + 1
		} else {
			part = val[start : start+end]
			start += end + 1
		}
		s := stripTone(part)
		if s == "" {
			continue
		}
		dup := false
		for _, existing := range out {
			if existing == s {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, s)
			if len(out) == 3 {
				break
			}
		}
	}
	return out
}

func ensureTables() {
	initOnce.Do(func() {
		extTable = make(map[rune][]string, 2048)
		for code, raw := range gopinyin.PinyinDict {
			r := rune(code)
			sylls := parseDictEntry(raw)
			if len(sylls) == 0 {
				continue
			}
			if r >= cjkMin && r <= cjkMax {
				bmpTable[r-cjkMin] = sylls
			} else {
				extTable[r] = sylls
			}
		}
	})
}

// Syllables returns deduplicated toneless Pinyin readings for a Hanzi rune, or nil.
func Syllables(r rune) []string {
	if r < 0x3000 {
		return nil
	}
	ensureTables()
	if r >= cjkMin && r <= cjkMax {
		return bmpTable[r-cjkMin]
	}
	return extTable[r]
}

// HasHanzi reports whether s contains at least one character in the Pinyin dictionary.
func HasHanzi(s string) bool {
	for _, r := range s {
		if r >= 0x3000 && len(Syllables(r)) > 0 {
			return true
		}
	}
	return false
}

type tokenOptions struct {
	inits []string
	fulls []string
}

func segmentTokens(seg []rune) (inits []string, fulls []string, hasCJK bool) {
	var steps []tokenOptions
	var asciiBuf strings.Builder
	flushASCII := func() {
		if asciiBuf.Len() == 0 {
			return
		}
		s := asciiBuf.String()
		asciiBuf.Reset()
		steps = append(steps, tokenOptions{inits: []string{s}, fulls: []string{s}})
	}

	for _, r := range seg {
		if sylls := Syllables(r); len(sylls) > 0 {
			flushASCII()
			hasCJK = true
			var chInits []string
			var chFulls []string
			for _, sy := range sylls {
				ch := sy[:1]
				dupI := false
				for _, e := range chInits {
					if e == ch {
						dupI = true
						break
					}
				}
				if !dupI && len(chInits) < 2 {
					chInits = append(chInits, ch)
				}
				if len(chFulls) < 2 {
					chFulls = append(chFulls, sy)
					if strings.IndexByte(sy, 'v') >= 0 && len(chFulls) < 2 {
						uForm := strings.ReplaceAll(sy, "v", "u")
						if uForm != sy {
							chFulls = append(chFulls, uForm)
						}
					}
				}
			}
			// Always allow u-for-ü alternative on single-reading syllables like 绿(lv->lu), 女(nv->nu).
			if len(sylls) == 1 && strings.IndexByte(sylls[0], 'v') >= 0 {
				uForm := strings.ReplaceAll(sylls[0], "v", "u")
				if len(chFulls) == 1 {
					chFulls = append(chFulls, uForm)
				}
			}
			steps = append(steps, tokenOptions{inits: chInits, fulls: chFulls})
		} else if r < 0x80 && (unicode.IsLetter(r) || unicode.IsNumber(r)) {
			asciiBuf.WriteRune(unicode.ToLower(r))
		}
	}
	flushASCII()
	if !hasCJK || len(steps) == 0 {
		return nil, nil, false
	}

	inits = []string{""}
	for _, st := range steps {
		next := make([]string, 0, min(maxInitCombos, len(inits)*len(st.inits)))
		for _, prefix := range inits {
			for _, add := range st.inits {
				if len(next) < maxInitCombos {
					next = append(next, prefix+add)
				}
			}
		}
		inits = next
	}

	fulls = []string{""}
	for _, st := range steps {
		next := make([]string, 0, min(maxFullCombos, len(fulls)*len(st.fulls)))
		for _, prefix := range fulls {
			for _, add := range st.fulls {
				if len(next) < maxFullCombos {
					next = append(next, prefix+add)
				}
			}
		}
		fulls = next
	}
	return inits, fulls, true
}

// SearchTokens returns space-separated lowercase Pinyin initial and full-syllable
// tokens for s (including per-segment tokens across separators like "·", ":", " ",
// plus combined whole-title tokens). Returns "" if s contains no Hanzi characters.
func SearchTokens(s string) string {
	if !HasHanzi(s) {
		return ""
	}
	var segments [][]rune
	var cur []rune
	var whole []rune
	for _, r := range s {
		if len(Syllables(r)) > 0 || (r < 0x80 && (unicode.IsLetter(r) || unicode.IsNumber(r))) {
			cur = append(cur, r)
			whole = append(whole, r)
		} else if len(cur) > 0 {
			segments = append(segments, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		segments = append(segments, cur)
	}
	if len(whole) == 0 {
		return ""
	}

	var out []string
	seen := make(map[string]struct{}, 16)
	add := func(tok string) {
		if tok == "" {
			return
		}
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}

	// Emit combined whole-string initials first so primary prefix ranking hits index 0.
	wInits, wFulls, _ := segmentTokens(whole)
	for _, t := range wInits {
		add(t)
	}
	// If there were trailing digits (e.g. "疯狂动物城2" -> "fkdwc2"), also emit pure-Hanzi base ("fkdwc").
	if n := len(whole); n > 1 && whole[n-1] >= '0' && whole[n-1] <= '9' {
		trimIdx := n
		for trimIdx > 0 && whole[trimIdx-1] >= '0' && whole[trimIdx-1] <= '9' {
			trimIdx--
		}
		if trimIdx > 0 {
			baseInits, _, ok := segmentTokens(whole[:trimIdx])
			if ok {
				for _, t := range baseInits {
					add(t)
				}
			}
		}
	}
	if len(segments) > 1 {
		for _, seg := range segments {
			sInits, _, ok := segmentTokens(seg)
			if ok {
				for _, t := range sInits {
					add(t)
				}
			}
		}
	}
	for _, t := range wFulls {
		add(t)
	}
	if len(segments) > 1 {
		for _, seg := range segments {
			_, sFulls, ok := segmentTokens(seg)
			if ok {
				for _, t := range sFulls {
					add(t)
				}
			}
		}
	}
	return strings.Join(out, " ")
}
