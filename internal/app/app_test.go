package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestParseVersion(t *testing.T) {
	for in, want := range map[string]version{
		"1.4.2": {1, 4, 2}, "1.4.2+57": {1, 4, 2}, "v2": {2, 0, 0}, "1.10": {1, 10, 0}, "3.0.0-beta.1": {3, 0, 0},
	} {
		got, ok := parseVersion(in)
		if !ok || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
			t.Errorf("%q: got %v %v, want %v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "abc", "1.2.3.4", "1..2", "-1"} {
		if _, ok := parseVersion(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
	a, _ := parseVersion("1.9.9")
	b, _ := parseVersion("1.10.0")
	if !a.less(b) || b.less(a) || a.less(a) {
		t.Fatal("1.9.9 < 1.10.0 numerically")
	}
}

func TestRequireVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewHandler(Settings{MinVersion: "1.4.0", UpdateURLAndroid: "https://play.example/app"})
	r := gin.New()
	g := r.Group("/api/v1", h.RequireVersion())
	h.Register(g)
	g.GET("/me", func(c *gin.Context) { c.Status(http.StatusOK) })
	for _, tc := range []struct {
		path, version string
		want          int
	}{
		{"/api/v1/me", "1.3.9+12", http.StatusUpgradeRequired},
		{"/api/v1/me", "1.4.0+13", http.StatusOK},
		{"/api/v1/me", "2.0", http.StatusOK},
		{"/api/v1/me", "", http.StatusOK},        // admin tools, scripts
		{"/api/v1/me", "garbage", http.StatusOK}, // not a version
		{"/api/v1/app/config", "0.1", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.version != "" {
			req.Header.Set(VersionHeader, tc.version)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s with %q: got %d, want %d (%s)", tc.path, tc.version, w.Code, tc.want, w.Body)
		}
	}
}
