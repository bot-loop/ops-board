// Package logs는 운영 로그의 오류를 템플릿으로 묶고 알림이 울리지 않은 것을 고른다.
// 계약은 docs/design/v0.2.md의 #22 절에 있다.
package logs

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/bot-loop/ops-board/evidence"
)

const (
	maxInputBytes    = 4 << 10
	maxTemplateBytes = 200
)

var (
	digitRun = regexp.MustCompile(`[0-9]+`)
	starRun  = regexp.MustCompile(`\*{2,}`)
	// contraction은 isn't, it's, we're처럼 작은따옴표 뒤에 오는 영어 축약형이다.
	contraction = regexp.MustCompile(`^(?i:s|t|d|m|re|ve|ll)(?:$|[ \t,.;:!?)])`)
)

// Template은 로그 문장에서 값을 지운 모양이다. 순서를 바꾸면 같은 문장이 다른 템플릿이 된다.
func Template(body string) string {
	line, _, _ := strings.Cut(body, "\n")
	s := cut(strings.TrimSuffix(line, "\r"), maxInputBytes)
	s = maskQuoted(s)
	s = evidence.MaskText(s)
	s = starRun.ReplaceAllString(digitRun.ReplaceAllString(s, "*"), "*")
	return cut(s, maxTemplateBytes)
}

// cut은 글자를 쪼개지 않고 limit바이트 안에서 자른다.
func cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// maskQuoted는 따옴표 안을 *로 바꾼다. 닫히지 않은 따옴표와 glued인 따옴표는 뒤를 모두 지운다.
func maskQuoted(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if glued(s, i) {
			// 짝을 잘못 잡으면 뒤의 따옴표 값이 남으므로 닫는 따옴표를 찾지 않는다.
			out.WriteString("'*")
			break
		}
		if (c != '"' && c != '\'' && c != '`') || apostrophe(s, i) || trailingApostrophe(s, i) {
			out.WriteByte(c)
			continue
		}
		end := i + 1
		for end < len(s) && (s[end] != c || apostrophe(s, end)) {
			if s[end] == '\\' {
				end++
			}
			end++
		}
		out.WriteByte(c)
		out.WriteByte('*')
		if end >= len(s) {
			break
		}
		out.WriteByte(c)
		i = end
	}
	return out.String()
}

// apostrophe는 can't처럼 영문자 사이에 낀 작은따옴표인지 본다. b'값'처럼 한 글자 접두어에 붙은 것은 여는 따옴표다.
func apostrophe(s string, i int) bool {
	if s[i] != '\'' || i == 0 || i+1 >= len(s) || !letter(s[i-1]) || !letter(s[i+1]) {
		return false
	}
	alone := i == 1 || !letter(s[i-2])
	return !alone || !strings.ContainsRune("bBrRuUfFxX", rune(s[i-1]))
}

// trailingApostrophe는 users'처럼 단어 끝에 붙은 작은따옴표인지 본다. 닫는 따옴표와 모양이 같아 여는 자리에서만 쓴다.
func trailingApostrophe(s string, i int) bool {
	return s[i] == '\'' && i > 0 && letter(s[i-1]) && (i+1 == len(s) || strings.IndexByte(" \t,.;:!?)", s[i+1]) >= 0)
}

// glued는 두 글자 이상의 단어에 붙은 작은따옴표 가운데 축약형도 단어 끝 아포스트로피도 아닌 것인지 본다.
// is'값'처럼 값을 여는 따옴표일 수 있다.
func glued(s string, i int) bool {
	if s[i] != '\'' || i < 2 || !letter(s[i-1]) || !letter(s[i-2]) || contraction.MatchString(s[i+1:]) {
		return false
	}
	rest := strings.TrimLeft(s[i+1:], ",.;:!?)")
	return rest != "" && rest[0] != ' ' && rest[0] != '\t'
}

func letter(b byte) bool { return b|0x20 >= 'a' && b|0x20 <= 'z' }

// Fingerprint는 규칙 id, 서비스, scope 이름, 템플릿의 SHA-256이다.
func Fingerprint(ruleID, service, scope, template string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{"ops-board.log_error.v1", ruleID, service, scope, template}, "\x00")))
	return hex.EncodeToString(sum[:])
}
