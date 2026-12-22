package evidence

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMask(t *testing.T) {
	long := strings.Repeat("가", 100) // 300바이트
	cases := []struct{ in, want string }{
		{"GET /stock/{id}", "GET /stock/{id}"},
		{"GET /stock/12345", "GET /stock/*"},
		{"GET /stock/67890", "GET /stock/*"},
		{"GET /v2/items/123", "GET /v2/items/123"},
		{"a\x00b\nc\u0085d", "a?b?c?d"},
		{"a\xffb", "a?b"},
		{"u/550e8400-e29b-41d4-a716-446655440000/x", "u/*/x"},
		{"obj 507f1f77bcf86cd799439011", "obj *"},
		{"abcdefabcdef", "abcdefabcdef"},
		{"abcdef1abcdef", "*"},
		{"GET /users/a.b@example.com/x?to=c@d.io&n=1", "GET /users/*/x?to=*&n=1"},
		{long, strings.Repeat("가", 66)},
	}
	for _, c := range cases {
		got := Mask(c.in)
		if got != c.want || len(got) > 200 || !utf8.ValidString(got) {
			t.Errorf("Mask(%q) = %q, 기대 %q", c.in, got, c.want)
		}
	}
}

func TestMaskTextDoesNotCut(t *testing.T) {
	long := strings.Repeat("a", 300)
	if got := MaskText(long + " u@example.com 12345"); got != long+" * *" {
		t.Errorf("MaskText = %q", got)
	}
}
