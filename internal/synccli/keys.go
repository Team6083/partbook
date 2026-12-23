package synccli

import (
	"strconv"
	"strings"

	"github.com/team6083/partbook/internal/external"
)

// slug is the lower-case ASCII form of s usable in a key, "" when nothing of s
// is. A single "." or "_" is kept, everything else that is not a letter or a
// digit becomes "-".
func slug(s string) string {
	var b strings.Builder
	var gap []rune
	for _, c := range s {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c < 'a' || c > 'z' {
			if c < '0' || c > '9' {
				gap = append(gap, c)
				continue
			}
		}
		if len(gap) > 0 && b.Len() > 0 {
			if len(gap) == 1 && (gap[0] == '.' || gap[0] == '_') {
				b.WriteRune(gap[0])
			} else {
				b.WriteByte('-')
			}
		}
		gap = gap[:0]
		b.WriteRune(c)
	}
	out := b.String()
	// A folder or file named like a record file would be in the way.
	for _, ext := range []string{".yaml", ".yml", ".json"} {
		if rest, ok := strings.CutSuffix(out, ext); ok {
			out = rest + "-" + ext[1:]
		}
	}
	return truncateKey(out, external.MaxKeyLen)
}

func truncateKey(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.TrimRight(s, "._-")
}

// keySet hands out keys that are not taken yet.
type keySet map[string]bool

// take returns base, or fallback when base is empty, numbered if needed.
func (k keySet) take(base, fallback string) string {
	if base == "" {
		base = fallback
	}
	key := base
	for i := 2; k[key]; i++ {
		suffix := "-" + strconv.Itoa(i)
		key = truncateKey(base, external.MaxKeyLen-len(suffix)) + suffix
	}
	k[key] = true
	return key
}
