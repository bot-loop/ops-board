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
	t.Run("possessive_before_comma", same("users', admins' keys 'alpha' lost", "users', admins' keys 'beta' lost",
		"users', admins' keys '*' lost"))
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

func TestFingerprintFixedValue(t *testing.T) {
	const want = "24b0cbb87a37dc80df60c78f0b6fcc4d2795dc9bf405a055f960389e2bb227af"
	if got := Fingerprint("silent-error", "demo-shop", "worker", "retry gave up after * attempts"); got != want {
		t.Errorf("Fingerprint = %s", got)
	}
}
