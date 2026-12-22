package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestLimiter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	l := NewLimiter(3)
	l.now = func() time.Time { return now }
	r := gin.New()
	r.GET("/x", l.Middleware(func(c *gin.Context) string { return c.GetHeader("K") }), func(c *gin.Context) { c.Status(200) })
	call := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("K", key)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	for i := 0; i < 3; i++ {
		if w := call("a"); w.Code != 200 {
			t.Fatalf("request %d: %d", i+1, w.Code)
		}
	}
	w := call("a")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "20" {
		t.Fatalf("4th: %d Retry-After=%q, want 429 and 20", w.Code, w.Header().Get("Retry-After"))
	}
	if w := call("b"); w.Code != 200 {
		t.Fatal("another key has its own bucket")
	}
	now = now.Add(20 * time.Second)
	if w := call("a"); w.Code != 200 {
		t.Fatal("a token comes back after 20s")
	}
	if w := call(""); w.Code != 200 {
		t.Fatal("empty key is not limited")
	}
	now = now.Add(time.Hour)
	call("c")
	if len(l.buckets) != 1 {
		t.Fatalf("idle buckets should be dropped, have %d", len(l.buckets))
	}
	off := NewLimiter(0)
	r2 := gin.New()
	r2.GET("/x", off.Middleware(func(*gin.Context) string { return "k" }), func(c *gin.Context) { c.Status(200) })
	for i := 0; i < 100; i++ {
		w := httptest.NewRecorder()
		r2.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		if w.Code != 200 {
			t.Fatal("0 = off")
		}
	}
}
