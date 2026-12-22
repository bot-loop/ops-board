package sketch

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxRouteBytes = 200

// placeholder는 검사를 마친 자리표시자 자리에 넣는 표시다. 입력의 제어 문자는 먼저 거부하므로 겹치지 않는다.
const placeholder = "\x00"

var (
	bracketName = regexp.MustCompile(`^[.*+$]*([A-Za-z_][A-Za-z0-9_-]*)(.*)$`)
	groupName   = regexp.MustCompile(`^(?:\?P?<|[./]:)([A-Za-z_][A-Za-z0-9_]*)>?(.*)$`)
	word        = regexp.MustCompile(`^[A-Za-z0-9_.@-]+$`)
	colonName   = regexp.MustCompile(`(^|[.-]):([A-Za-z_][A-Za-z0-9_]*)[?*+]?`)
	starSegment = regexp.MustCompile(`^(\*{1,2}|\*[A-Za-z_][A-Za-z0-9_]*)$`)
	fourDigits  = regexp.MustCompile(`[0-9]{4}`)
	allDigits   = regexp.MustCompile(`^[0-9]+$`)
	uuidShape   = regexp.MustCompile(`[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`)
	hexToken    = regexp.MustCompile(`^[0-9A-Fa-f]{12,}$`)

	// Werkzeug 기본 변환기의 `<변환기(인자):이름>` 꼴
	converterBody = regexp.MustCompile(`^([a-z]+)\((.*)\):([A-Za-z_][A-Za-z0-9_]*)$`)
	lengthArg     = regexp.MustCompile(`^(?:minlength|maxlength|length)=([0-9]+)$`)
	// 변환기마다 받는 인자 하나의 꼴. 첫 묶음이 원시 값 검사를 받는 값이다.
	converterArg = map[string]*regexp.Regexp{
		"default": lengthArg,
		"string":  lengthArg,
		"int":     regexp.MustCompile(`^(?:(?:fixed_digits|min|max)=(-?[0-9]+)|signed=(?:True|False))$`),
		"float":   regexp.MustCompile(`^(?:(?:min|max)=(-?[0-9]+(?:\.[0-9]+)?)|signed=(?:True|False))$`),
		"any":     regexp.MustCompile(`^([A-Za-z0-9_.-]+)$`),
	}
)

// CheckRoute는 라우트 템플릿이 아니면 ErrRawRoute를 돌려준다. 오류 문구에 입력값을 넣지 않는다.
func CheckRoute(route string) error {
	if route == "" || len(route) > maxRouteBytes || !utf8.ValidString(route) {
		return ErrRawRoute
	}
	for _, r := range route {
		if r == utf8.RuneError || unicode.IsSpace(r) || unicode.IsControl(r) {
			return ErrRawRoute
		}
	}
	replaced, ok := replaceBrackets(route)
	if !ok {
		return ErrRawRoute
	}
	for _, segment := range strings.Split(replaced, "/") {
		if !templateSegment(segment) {
			return ErrRawRoute
		}
	}
	return nil
}

// replaceBrackets는 바깥 괄호 한 쌍을 자리표시자 하나로 바꾼다. 짝이 안 맞거나 자리표시자 꼴이 아니면 false다.
func replaceBrackets(route string) (string, bool) {
	var out strings.Builder
	var closers []byte
	start := 0 // 바깥 괄호가 열린 위치
	for i := 0; i < len(route); i++ {
		c := route[i]
		switch c {
		case '{', '<', '[', '(':
			if len(closers) == 0 {
				start = i
			}
			closers = append(closers, map[byte]byte{'{': '}', '<': '>', '[': ']', '(': ')'}[c])
		case '}', '>', ']', ')':
			if len(closers) == 0 || closers[len(closers)-1] != c {
				return "", false
			}
			closers = closers[:len(closers)-1]
			if len(closers) == 0 {
				if !placeholderBody(route[start], route[start+1:i]) {
					return "", false
				}
				out.WriteString(placeholder)
			}
		default:
			if len(closers) == 0 {
				out.WriteByte(c)
			}
		}
	}
	return out.String(), len(closers) == 0
}

// placeholderBody는 바깥 괄호 안쪽이 자리표시자 꼴이고 원시 값을 품지 않는지 본다.
func placeholderBody(open byte, body string) bool {
	if open == '(' {
		m := groupName.FindStringSubmatch(body)
		return m != nil && !looksLikeID(m[1]) && !rawValue(m[2])
	}
	if body == "$" {
		return true
	}
	if m := converterBody.FindStringSubmatch(body); open == '<' && m != nil {
		return converterArgs(m[1], m[2]) && !looksLikeID(m[3])
	}
	m := bracketName.FindStringSubmatch(body)
	return m != nil && !looksLikeID(m[1]) && nameSuffix(m[2])
}

// converterArgs는 변환기 인자가 모두 아는 꼴이고 원시 값이 아닌지 본다. 모르는 변환기는 거부한다.
func converterArgs(converter, args string) bool {
	re := converterArg[converter]
	if re == nil {
		return false
	}
	for _, arg := range strings.Split(args, ",") {
		m := re.FindStringSubmatch(arg)
		if m == nil || rawValue(m[1]) {
			return false
		}
	}
	return true
}

// nameSuffix는 자리표시자 이름 뒤에 올 수 있는 꼴인지 본다.
func nameSuffix(rest string) bool {
	switch {
	case rest == "" || rest == "?" || rest == "*" || rest == "+" || rest == "...":
		return true
	case rest[0] == ':':
		return !rawValue(rest[1:])
	case rest[0] == '=':
		return !slices.ContainsFunc(strings.Split(rest[1:], "/"), rawValue)
	}
	return false
}

// rawValue는 제약식이나 기본값 자리에 실제 값이 들어온 것인지 본다. 세 자리 이하 숫자는 기본값으로 둔다.
func rawValue(s string) bool {
	if !word.MatchString(s) || len(s) <= 3 && allDigits.MatchString(s) {
		return false
	}
	return strings.Contains(s, "@") || looksLikeID(s)
}

func templateSegment(segment string) bool {
	if strings.HasPrefix(segment, ":") || strings.Contains(segment, ".:") || strings.Contains(segment, "-:") {
		for _, m := range colonName.FindAllStringSubmatch(segment, -1) {
			if looksLikeID(m[2]) {
				return false
			}
		}
		segment = colonName.ReplaceAllString(segment, "${1}"+placeholder)
	}
	if starSegment.MatchString(segment) {
		return true
	}
	if strings.HasPrefix(segment, ":") || strings.ContainsAny(segment, `?#%@=&;"'`) {
		return false
	}
	return !looksLikeID(segment)
}

// looksLikeID는 값이 템플릿 이름보다 실제 식별자에 가까운지 본다.
func looksLikeID(s string) bool {
	if allDigits.MatchString(s) || fourDigits.MatchString(s) || uuidShape.MatchString(s) {
		return true
	}
	tokens := strings.FieldsFunc(s, func(r rune) bool { return !isASCIILetter(r) && !isDigit(r) })
	for _, t := range tokens {
		hasDigit := strings.IndexFunc(t, isDigit) >= 0
		if hasDigit && hexToken.MatchString(t) {
			return true
		}
		if hasDigit && len(t) >= 16 && strings.IndexFunc(t, isASCIILetter) >= 0 {
			return true
		}
	}
	return false
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func isASCIILetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }
