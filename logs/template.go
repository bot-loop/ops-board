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
	// wordEnd는 단어 바로 뒤에 와서 그 단어가 끝났음을 보이는 글자다.
	wordEnd = " \t,.;:!?)"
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

// maskQuoted는 따옴표 안을 *로 바꾼다. 닫히지 않은 따옴표, glued인 따옴표, 뒤에 짝이 될 따옴표가 남은 아포스트로피는
// 그 뒤를 모두 지운다.
func maskQuoted(s string) string {
	var out strings.Builder
	checked := false // 한 아포스트로피 뒤에 남는 짝이 없으면 그 뒤의 아포스트로피에도 없다.
	for i := 0; i < len(s); i++ {
		c := s[i]
		mark := apostrophe(s, i) || trailingApostrophe(s, i)
		if glued(s, i) || mark && !checked && closesLater(s, i) {
			// 짝을 잘못 잡으면 뒤의 따옴표 값이 남으므로 닫는 따옴표를 찾지 않는다.
			out.WriteString("'*")
			break
		}
		checked = checked || mark
		if (c != '"' && c != '\'' && c != '`') || mark {
			out.WriteByte(c)
			continue
		}
		end := closing(s, i)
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

// closing은 i에서 연 따옴표를 닫는 자리다. 닫히지 않으면 len(s) 이상이다.
func closing(s string, i int) int {
	end := i + 1
	for end < len(s) && (s[end] != s[i] || apostrophe(s, end)) {
		if s[end] == '\\' {
			end++
		}
		end++
	}
	return end
}

// closesLater는 i의 아포스트로피가 사실은 값을 여는 따옴표일 때 짝이 될 작은따옴표가 뒤에 있는지 본다.
// is' 값', q'값', is't 값'은 users', O'Brien, can't와 앞모양이 같아 뒤를 봐야 갈린다.
// 뒤에서 따로 열고 닫힌 따옴표와 단어 사이의 아포스트로피는 짝으로 세지 않는다.
// 여는 모양이어도 닫히지 않으면 짝으로 센다. is' 값:'을의 닫는 따옴표와 can't open 'kim의 여는 따옴표는 모양이 같다.
func closesLater(s string, i int) bool {
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '"' || s[j] == '`' || opens(s, j):
			end := closing(s, j)
			if end >= len(s) {
				return strings.Contains(s[j:], "'")
			}
			j = end
		case s[j] == '\'' && (!apostrophe(s, j) || glued(s, j)):
			return true
		}
	}
	return false
}

// opens는 token 'x', token='x', b'x'처럼 여는 것이 분명한 작은따옴표인지 본다. i는 1 이상이다.
func opens(s string, i int) bool {
	if s[i] != '\'' || i+1 >= len(s) {
		return false
	}
	if letter(s[i-1]) {
		return letter(s[i+1]) && !apostrophe(s, i)
	}
	return strings.IndexByte(" \t=:,([{", s[i-1]) >= 0 && strings.IndexByte(wordEnd, s[i+1]) < 0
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
	return s[i] == '\'' && i > 0 && letter(s[i-1]) && (i+1 == len(s) || strings.IndexByte(wordEnd, s[i+1]) >= 0)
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
