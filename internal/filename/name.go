package filename

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func Valid(s string) bool {
	if !utf8.ValidString(s) || len(s) == 0 || len(s) > 240 || strings.HasPrefix(s, ".") || strings.Trim(s, " .") != s ||
		strings.ContainsAny(s, "<>:\"/\\|?*") || strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) != -1 {
		return false
	}
	stem, _, _ := strings.Cut(strings.ToUpper(s), ".")
	stem = strings.TrimRight(stem, " ")
	switch stem {
	case "CON", "PRN", "NUL", "AUX", "CONIN$", "CONOUT$":
		return false
	}
	for _, base := range []string{"COM", "LPT"} {
		if suffix, ok := strings.CutPrefix(stem, base); ok && utf8.RuneCountInString(suffix) == 1 && strings.Contains("0123456789¹²³", suffix) {
			return false
		}
	}
	return true
}
