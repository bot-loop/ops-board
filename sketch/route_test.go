package sketch

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckRouteAcceptsTemplates(t *testing.T) {
	for _, route := range []string{
		"/", "/orders/{id}", "/users/:userID?",
		"my-controller/my-action/{id?}", "/uploads/:document_id",
		"articles/<int:year>/", "^articles/(?P<year>[0-9]{4})/$",
		"/static/*filepath", "/files/{path...}", "/{**slug}", "/{$}",
		"/orders/:id(.:format)", "/flights/:from-:to",
		"/posts/[id]", "/docs/[...slug]",
		"{controller=Home}/{action=Index}/{id?}", "/v1/{name=projects/*}:cancel",
		"/oauth2/callback", "/api/v2/sha256/{digest}", "/a/{id:[0-9]{4}}",
		"/x/{$}", "/x/{$id}", "/x/{page=1}",
		"/x/{id:int}", "/x/{id:min(2000)}", "/x/{id:range(1000,9999)}", "/x/{id:[0-9]{4}}",
		"/v1/{name=projects/*/locations/*}",
		"/o/:id(.:format)", "/a(/:id)",
		"/x/[...slug]", "/x/{file}.{ext}", "/x/<path:rest>",
		"/u/<string(length=2):lang>", "/u/<int(min=1):id>", "/u/<any(a,b):x>",
		"/u/<default(minlength=1,maxlength=200):s>", "/u/<int(fixed_digits=4,signed=True):year>",
		"/u/<int(min=-5,max=999):n>", "/u/<float(min=0.5,signed=False):ratio>",
		"/u/<any(about,help,foo-bar,v1.0,404):page>",
	} {
		if err := CheckRoute(route); err != nil {
			t.Errorf("CheckRoute(%q) = %v", route, err)
		}
	}
}

func TestCheckRouteRejectsRawPaths(t *testing.T) {
	const uuid = "3f2a9c1e-7b44-4c55-9d11-0a1b2c3d4e5f"
	for _, route := range []string{
		"", "/orders/12345", "/orders/7",
		"/orders/" + uuid, "/orders/{" + uuid + "}", "/orders/{a" + uuid[1:] + "}",
		"/o/507f1f77bcf86cd799439011", "/commit/0a1b2c3d4e5f",
		"/o/01ARZ3NDEKTSV4RRFFQ69G5FAV", "/o/order-12345",
		"/reports/2026-12-21", "/404",
		"/search?q=a", "/a%20b", "/u/a@example.com", "http://h/x?a",
		"/Products(5)", "/o/{id", "/x/{12}", "/x/:12",
		"GET /items/{id}", "/a\tb", "/" + strings.Repeat("a/", 100),
		"/a\ufffd", "/a\xff", "/o/id}", "/x/{order-12345}", "/x/:abc12345",
		"/x/{$98765432}", "/x/{id=98765432}", "/x/{id/98765432}",
		"/x/{id:98765432}", "/x/{id:a@b.com}", "/x/<int:98765432>",
		"/x/{name=orders/98765432}", "/x/{id/abc}",
		"/x/(?P<id>98765432)", "/x/(.:98765432)",
		"/x/[id/98765432]", "/x/{id@a.com}",
		"/x/(?<id>a@b.com)", "/x/(/:id507f1f77bcf86cd799439011)",
		// 변환기 인자 자리의 원시 값
		"/u/<int(min=98765432):id>", "/u/<int(max=-98765432):id>", "/u/<float(min=1.98765432):id>",
		"/u/<string(length=98765432):id>", "/u/<any(a,98765432):x>", "/u/<any(a@b.com):x>",
		"/u/<any(507f1f77bcf86cd799439011):x>",
		// 모르는 변환기, 모르는 인자, 빈 인자, 이름이 ID 모양, `<>` 밖
		"/u/<order(min=1):id>", "/u/<int(length=2):id>", "/u/<string(min=1):s>",
		"/u/<int(98765432):id>", "/u/<int(min=abc):id>", "/u/<float(length=2):r>", "/u/<int(signed=1):id>",
		"/u/<float(signed=98765432):r>", "/u/<float(min=a/98765432):r>", "/u/<string(length=a/98765432):s>",
		// 인자와 변환기 앞뒤에 덧붙은 값, 모르는 signed 꼴 이름, 값이 든 이름
		"/u/<string(98765432length=1):s>", "/u/<string(length=1/98765432):s>",
		"/u/<int(98765432min=1):id>", "/u/<int(min=1/98765432):id>", "/u/<int(abc=True):id>",
		"/u/<float(98765432min=1):r>", "/u/<float(min=1/98765432):r>", "/u/<float(abc=True):r>",
		"/u/<98765432int(min=1):id>", "/u/<int(min=1):a@b.com>",
		"/u/<int():id>", "/u/<any():x>", "/u/<any(a,):x>", "/u/<any(a/98765432):x>",
		"/u/<any((98765432)):x>", "/u/<int(min=1):abc12345>", "/u/<int(min=1)>",
		"/u/<int(min=1):id/98765432>", "/u/{string(length=2):lang}", "/u/[any(a,b):x]",
		// README 「확인한 것과 못 한 것」의 공백, 따옴표 항목, 네 자리 이상 숫자
		"/u/<any(a, b):x>", `/u/<any("a,b"):x>`, "/u/<any('a'):x>", "/u/<int(max=9999):id>", "/u/<int(min=1000):id>",
	} {
		err := CheckRoute(route)
		if !errors.Is(err, ErrRawRoute) {
			t.Errorf("CheckRoute(%q) = %v, ErrRawRoute가 아님", route, err)
			continue
		}
		if route != "" && strings.Contains(err.Error(), route) {
			t.Errorf("오류 문구에 입력값이 있음: %v", err)
		}
	}
}
