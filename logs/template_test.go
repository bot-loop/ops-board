package logs

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTemplate(t *testing.T) {
	same := func(a, b, want string) func(*testing.T) {
		return func(t *testing.T) {
			if got, other := Template(a), Template(b); got != want || other != want {
				t.Errorf("Template = %q, %q, 기대 %q", got, other, want)
			}
		}
	}
	t.Run("999_and_1000", same("retry gave up after 999 attempts", "retry gave up after 1000 attempts",
		"retry gave up after * attempts"))
	// 자르기를 먼저 하면 숫자 길이에 따라 남는 뒤쪽이 달라진다. 4자리부터는 MaskText가 지우므로 3자리 이하로 비교한다.
	tail := strings.Repeat(" x", 150)
	t.Run("long_line_with_numbers", same("job 1"+tail, "job 123"+tail, ("job *" + tail)[:200]))
	t.Run("email", same("mail to kim@example.com failed", "mail to lee@test.io failed", "mail to * failed"))
	t.Run("quoted", same(`can't open "a b" or 'c' as `+"`d`", `can't open "x\"y" or 'it's' as `+"`zz`",
		`can't open "*" or '*' as `+"`*`"))
	t.Run("plural_possessive", same("users' token 'hunter' rejected", "users' token 'swordfish' rejected",
		"users' token '*' rejected"))
	t.Run("name_possessive", same("James' file 'salary' missing", "James' file 'bonus' missing", "James' file '*' missing"))
	t.Run("possessive_before_comma", same("the users', then 'alpha' lost", "the users', then 'beta' lost",
		"the users', then '*' lost"))
	// users'가 연 값을 admins'가 닫은 것과 모양이 같다.
	t.Run("two_possessives", same("users', admins' keys 'alpha' lost", "users', admins' keys 'beta' lost", "users'*"))
	t.Run("quoted_word_ending_in_s", same("table 'users' locked by 'kim'", "table 'jobs' locked by 'lee'",
		"table '*' locked by '*'"))
	t.Run("prefixed_quote", same("key b'hunter' and u'kim' bad", "key b'swordfish' and u'lee' bad", "key b'*' and u'*' bad"))
	t.Run("unclosed_quote", same("bad name 'kim", "bad name 'lee and more", "bad name '*"))
	t.Run("glued_quote", same("password is'hunter'", "password is'swordfish' rejected", "password is'*"))
	t.Run("glued_quote_punctuation", same("password is'!hunter' bad", "password is'.swordfish' bad", "password is'*"))
	// 붙은 따옴표의 짝을 잡으면 뒤의 따옴표 값이 밖에 남는다.
	t.Run("glued_long_word_then_quote", same("jean'paul file 'kim'", "jean'luc file 'lee'", "jean'*"))
	t.Run("glued_contraction_prefix", same("key is's3cret'", "key is'tok'", "key is'*"))
	apostrophes := "it isn't open, it's late, we're sure they've left, I'd say you'll see Tom's. O'Brien at 9 o'clock DON'T"
	t.Run("contractions", same(apostrophes, apostrophes, strings.Replace(apostrophes, "9", "*", 1)))
	t.Run("uuid", same("order 550e8400-e29b-41d4-a716-446655440000 lost", "order 123e4567-e89b-12d3-a456-426614174000 lost",
		"order * lost"))
	t.Run("token", same("token deadbeef0123456789 rejected", "token 0123456789abcdef0123 rejected", "token * rejected"))
	t.Run("first_line", same("panic: boom\ngoroutine 1", "panic: boom\r\nat x", "panic: boom"))
	t.Run("merged_stars", same("size 12kim@a.io34", "size 5", "size *"))
	if got := Template(strings.Repeat("가", 100)); len(got) > 200 || !utf8.ValidString(got) {
		t.Errorf("자르기: %d바이트", len(got))
	}
}

// 아포스트로피와 앞모양이 같은 여는 따옴표는 뒤에 짝이 될 따옴표가 있으면 값으로 보고 지운다.
func TestTemplateMasksApostropheLikeQuote(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"space_after_quote":      {"a is' hunter'", "a is'*"},
		"single_letter":          {"q'hunter'", "q'*"},
		"contraction":            {"is't hunter'", "is'*"},
		"punctuation_after":      {"is', hunter' bad", "is'*"},
		"value_ends_in_digit":    {"is' hunter2' bad", "is'*"},
		"value_ends_in_mark":     {"is' hunter:' bad", "is'*"},
		"value_ends_in_space":    {"is' hunter ' bad", "is'*"},
		"brace_after_value":      {"{is' hunter'}", "{is'*"},
		"korean_after_value":     {"is' 홍길동'을 못 찾음", "is'*"},
		"word_after_value":       {"is' hunter'and more", "is'*"},
		"apostrophe_in_value":    {"is' it's hunter' bad", "is'*"},
		"pair_in_value":          {"is' my 'x' hunter' bad", "is'*"},
		"double_quotes_between":  {`is' my "x" hunter' bad`, "is'*"},
		"unclosed_double_quote":  {`is' hunter "x' bad`, "is'*"},
		"after_masked_pair":      {"file 'kim' is' hunter' bad", "file '*' is'*"},
		"after_real_apostrophe":  {"can't log in, is' hunter' bad", "can'*"},
		"contraction_possessive": {"can't load users' table", "can'*"},
		// 값을 닫는 따옴표가 새 값을 여는 따옴표처럼 보인다.
		"mark_then_korean":  {"is' hunter:'을", "is'*"},
		"mark_then_word":    {"q'SECRET:'and", "q'*"},
		"space_then_word":   {"is' hunter 'and more", "is'*"},
		"mark_after_pair":   {"is' my 'x' hunter:'을", "is'*"},
		"two_marked_values": {"is' hunter:'을 is' kim:'을", "is'*"},
		"unclosed_opener":   {"can't open 'kim", "can'*"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Template(c.body); got != c.want {
				t.Errorf("Template(%q) = %q, 기대 %q", c.body, got, c.want)
			}
		})
	}
}

// 뒤의 따옴표가 저희끼리 짝이 맞으면 아포스트로피로 보고 문장을 남긴다.
func TestTemplateKeepsApostropheBeforePairs(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"possessive_at_end":      {"no rows for users'", "no rows for users'"},
		"two_pairs":              {"can't move 'a b' to 'c'", "can't move '*' to '*'"},
		"name":                   {"O'Brien's file 'salary' isn't here", "O'Brien's file '*' isn't here"},
		"prefixed":               {"can't find b'kim' or u'lee'", "can't find b'*' or u'*'"},
		"apostrophe_in_quotes":   {"can't open 'it's here' now", "can't open '*' now"},
		"possessive_in_double":   {`can't open "the users' list" now`, `can't open "*" now`},
		"possessive_in_backtick": {"can't open `the users' list` now", "can't open `*` now"},
		"escaped_in_quotes":      {`can't open 'a\' b' now`, `can't open '*' now`},
		"empty":                  {"users' token '' missing", "users' token '*' missing"},
		"unclosed_double":        {`can't open "kim`, `can't open "*`},
		"after_equal":            {"can't use k='v'", "can't use k='*'"},
		"after_colon":            {"can't use k:'v'", "can't use k:'*'"},
		"after_comma":            {"can't use 'a','b'", "can't use '*','*'"},
		"after_parenthesis":      {"can't use f('v')", "can't use f('*')"},
		"after_bracket":          {"can't use ['v']", "can't use ['*']"},
		"after_brace":            {"can't use {'v'}", "can't use {'*'}"},
		"after_tab":              {"can't use\t'v'", "can't use?'*'"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Template(c.body); got != c.want {
				t.Errorf("Template(%q) = %q, 기대 %q", c.body, got, c.want)
			}
		})
	}
}

// 'd와 'm은 앞 단어가 두 글자 이상일 때만 붙은 따옴표와 갈린다. who'm은 'm을 보려고 만든 문장이다.
// 축약형은 뒤에 문장 부호나 탭이 와도 남긴다. users' 뒤의 문장 부호와 탭은 단어가 끝난 것으로 보고 뒤의 따옴표 값만 지운다.
func TestTemplateKeepsContractionsAndPossessives(t *testing.T) {
	same := func(body, want string) {
		t.Helper()
		if got := Template(body); got != want {
			t.Errorf("Template(%q) = %q, 기대 %q", body, got, want)
		}
	}
	same("they'd retry", "they'd retry")
	same("who'm I to judge", "who'm I to judge")
	for _, mark := range []string{",", ".", ";", ":", "!", "?", ")"} {
		same("they'd"+mark+" retry", "they'd"+mark+" retry")
	}
	for _, mark := range []string{".", ";", ":", "!", "?", ")"} {
		same("the users'"+mark+" then 'alpha' lost", "the users'"+mark+" then '*' lost")
	}
	// 탭은 MaskText가 ?로 바꾼다.
	same("they'd\tretry", "they'd?retry")
	same("the users'\tthen 'alpha' lost", "the users'?then '*' lost")
}

func TestFingerprintFixedValue(t *testing.T) {
	const want = "24b0cbb87a37dc80df60c78f0b6fcc4d2795dc9bf405a055f960389e2bb227af"
	if got := Fingerprint("silent-error", "demo-shop", "worker", "retry gave up after * attempts"); got != want {
		t.Errorf("Fingerprint = %s", got)
	}
}
