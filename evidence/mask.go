package evidence

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxNameBytes = 200

var (
	// '@'를 품은 토막. 토막은 공백과 URL 구분자에서 끊는다.
	atToken = regexp.MustCompile(`[^\s/?&=#,;]*@[^\s/?&=#,;]*`)
	uuid    = regexp.MustCompile(`[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`)
	hexRun  = regexp.MustCompile(`[0-9A-Fa-f]{12,}`)
	digits  = regexp.MustCompile(`[0-9]{4,}`)
)

// Mask는 span 이름과 대상에서 제어 문자와 ID 모양의 값을 지우고 200바이트에서 자른다.
func Mask(s string) string {
	s = MaskText(s)
	if len(s) <= maxNameBytes {
		return s
	}
	cut := maxNameBytes
	for !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// MaskText는 Mask에서 자르기를 뺀 것이다. '@'를 품은 토막, UUID, 긴 16진수, 4자리 이상 숫자, 제어 문자를 지운다.
func MaskText(s string) string {
	// 잘못된 UTF-8은 range에서 utf8.RuneError로 읽힌다.
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
	s = atToken.ReplaceAllString(s, "*")
	s = uuid.ReplaceAllString(s, "*")
	s = hexRun.ReplaceAllStringFunc(s, func(run string) string {
		if strings.ContainsAny(run, "0123456789") {
			return "*"
		}
		return run
	})
	return digits.ReplaceAllString(s, "*")
}
