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
