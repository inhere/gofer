package jobstore

import (
	"math/rand"
	"regexp"
	"strings"
	"testing"
)

// redactStringReference is the redactString implementation before the fragment
// skip: every fragment of every literal is counted and replaced over the whole
// text. The equivalence tests pin the shipped one to it.
func redactStringReference(text string, literals []string, patterns []*regexp.Regexp) (string, int) {
	count := 0
	for _, literal := range literals {
		count += strings.Count(text, literal)
		text = strings.ReplaceAll(text, literal, redactReplacement)
		for _, frag := range literalFragments(literal) {
			count += strings.Count(text, frag)
			text = strings.ReplaceAll(text, frag, redactReplacement)
		}
	}
	for _, pattern := range patterns {
		matches := pattern.FindAllStringIndex(text, -1)
		count += len(matches)
		text = pattern.ReplaceAllString(text, redactReplacement)
	}
	return text, count
}

func benchRedactInput() (string, []string) {
	rng := rand.New(rand.NewSource(7))
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	rnd := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alpha[rng.Intn(len(alpha))]
		}
		return string(b)
	}
	lits := []string{rnd(32), rnd(48), rnd(64), rnd(40)}
	var sb strings.Builder
	for i := 0; sb.Len() < 48*1024; i++ {
		sb.WriteString("2026-12-06T10:00:00Z INFO worker step ")
		sb.WriteString(rnd(20))
		switch i % 97 {
		case 5:
			sb.WriteString(" token=" + lits[0]) // whole literal
		case 40:
			sb.WriteString(" cut=" + lits[1][:30]) // prefix fragment only
		case 70:
			sb.WriteString(" tail=" + lits[2][20:]) // suffix fragment only
		}
		sb.WriteByte('\n')
	}
	return sb.String(), lits // lits[3] never appears
}

func BenchmarkRedactString(b *testing.B) {
	text, lits := benchRedactInput()
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		redactString(text, lits, nil)
	}
}

func BenchmarkRedactStringReference(b *testing.B) {
	text, lits := benchRedactInput()
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		redactStringReference(text, lits, nil)
	}
}

func assertRedactSame(t *testing.T, name, text string, lits []string, pats []*regexp.Regexp) {
	t.Helper()
	wantText, wantN := redactStringReference(text, lits, pats)
	gotText, gotN := redactString(text, lits, pats)
	if gotText != wantText || gotN != wantN {
		t.Fatalf("%s: text=%q lits=%q\n got  %q (%d)\n want %q (%d)", name, text, lits, gotText, gotN, wantText, wantN)
	}
}

func TestRedactStringMatchesReferenceTable(t *testing.T) {
	sec := "YsweepFake8899secretQWERTYzx"
	long := "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGH"
	mb := "密钥密钥密钥密钥密钥密钥密钥密钥密钥密钥密钥密钥密钥密钥-éü" // multibyte
	cases := []struct {
		name string
		text string
		lits []string
	}{
		{"empty text", "", []string{sec}},
		{"whole", "a " + sec + " b", []string{sec}},
		{"twice", sec + sec, []string{sec}},
		{"prefix frag", "x " + sec[:20] + " y", []string{sec}},
		{"suffix frag", "x " + sec[9:] + " y", []string{sec}},
		{"both frags", sec[:15] + " | " + sec[12:], []string{sec}},
		{"adjacent frags", sec[:15] + sec[12:], []string{sec}},
		{"overlap self", sec[:20] + sec[10:], []string{sec}},
		{"below floor", sec[:13] + " " + sec[len(sec)-13:], []string{sec}},
		{"short literal", "abc abc", []string{"abc"}},
		{"13 rune literal", "x0123456789abc y 123456789abc", []string{"0123456789abc"}},
		{"nested literals", long + " " + long[5:30] + " " + long[:20], []string{long, long[5:40]}},
		{"contained literals reversed", long + " " + long[5:30], []string{long[5:40], long}},
		{"same literal twice", long, []string{long, long}},
		{"replacement-like literal", "a ***REDACTED*** b " + long, []string{"***REDACTED***" + long, long}},
		{"literal made of replacement", "***REDACTED******REDACTED***", []string{"***REDACTED******REDACTED***"}},
		{"replacement joins", "xx" + long[:30] + "yy", []string{long[:30] + "***RED", "ACTED***", long}},
		{"multibyte whole", "a " + mb + " b", []string{mb}},
		{"multibyte prefix", "a " + string([]rune(mb)[:20]) + " b", []string{mb}},
		{"multibyte suffix", "a " + string([]rune(mb)[10:]) + " b", []string{mb}},
		{"no match", "nothing here at all", []string{sec, long, mb}},
	}
	for _, c := range cases {
		assertRedactSame(t, c.name, c.text, c.lits, nil)
		assertRedactSame(t, c.name+"/pattern", c.text, c.lits, []*regexp.Regexp{regexp.MustCompile(`REDACTED|[0-9]{3}`)})
	}
}

func TestRedactStringMatchesReferenceRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(20261206))
	alphabets := []string{"ab", "abc*", "abcdefgh", "密钥éüab", "ab*REDACTED"}
	const iterations = 30000
	for it := 0; it < iterations; it++ {
		alpha := []rune(alphabets[rng.Intn(len(alphabets))])
		rnd := func(n int) []rune {
			r := make([]rune, n)
			for i := range r {
				r[i] = alpha[rng.Intn(len(alpha))]
			}
			return r
		}
		nl := 1 + rng.Intn(3)
		lits := make([]string, 0, nl)
		for i := 0; i < nl; i++ {
			switch {
			case i > 0 && rng.Intn(3) == 0: // contained in an earlier literal
				prev := []rune(lits[rng.Intn(len(lits))])
				a := rng.Intn(len(prev))
				b := a + 1 + rng.Intn(len(prev)-a)
				lits = append(lits, string(prev[a:b]))
			case i > 0 && rng.Intn(4) == 0: // contains an earlier literal
				lits = append(lits, string(rnd(rng.Intn(4)))+lits[rng.Intn(len(lits))]+string(rnd(rng.Intn(4))))
			default:
				lits = append(lits, string(rnd(1+rng.Intn(40))))
			}
		}
		var sb strings.Builder
		for p, parts := 0, rng.Intn(8); p < parts; p++ {
			lit := []rune(lits[rng.Intn(len(lits))])
			switch rng.Intn(6) {
			case 0:
				sb.WriteString(string(lit))
			case 1:
				sb.WriteString(string(lit[:1+rng.Intn(len(lit))])) // prefix
			case 2:
				sb.WriteString(string(lit[rng.Intn(len(lit)):])) // suffix
			case 3: // overlap of a tail and a head
				sb.WriteString(string(lit[:1+rng.Intn(len(lit))]))
				sb.WriteString(string(lit[rng.Intn(len(lit)):]))
			case 4:
				sb.WriteString(string(rnd(rng.Intn(6))))
			default:
				sb.WriteString(redactReplacement)
			}
		}
		assertRedactSame(t, "random", sb.String(), lits, nil)
	}
}
