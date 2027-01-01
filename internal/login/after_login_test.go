package login

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

func TestAlreadySignedInLoginResumesAuthorization(t *testing.T) {
	const destination = "/auth/oauth/authorize?client_id=wick_app_fixture&state=a%2Bb"
	for _, path := range []string{"/auth/login", "/auth/login-google"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct{ name, destination, want string }{
				{"pending oauth", destination, destination},
				{"no pending login", "", "/"},
				{"unsafe redirect", "//evil.example", "/"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := &Handler{}
					r := httptest.NewRequest(http.MethodGet, "https://wick.example"+path, nil)
					r = r.WithContext(WithUser(r.Context(), &entity.User{Approved: true}, nil))
					if tc.destination != "" {
						r.AddCookie(&http.Cookie{Name: afterLoginCookie, Value: tc.destination})
					}
					w := httptest.NewRecorder()
					if path == "/auth/login" {
						h.loginPage(w, r)
					} else {
						h.loginGoogle(w, r)
					}
					if w.Code != http.StatusFound || w.Header().Get("Location") != tc.want {
						t.Fatalf("redirect %d %q, want %q", w.Code, w.Header().Get("Location"), tc.want)
					}
					if tc.destination != "" {
						for _, cookie := range w.Result().Cookies() {
							if cookie.Name == afterLoginCookie && cookie.MaxAge < 0 {
								return
							}
						}
						t.Fatal("pending redirect cookie was not consumed")
					}
				})
			}
		})
	}
}
