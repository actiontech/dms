package service

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

func TestSqlWorkbenchProxyRewriteKeepsQueryOnDocumentPaths(t *testing.T) {
	type captured struct {
		path  string
		query string
	}
	var got captured

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = captured{path: r.URL.Path, query: r.URL.RawQuery}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	targetURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream url: %v", err)
	}

	e := echo.New()
	group := e.Group(sqlWorkbenchRootPath)
	group.Use(middleware.ProxyWithConfig(middleware.ProxyConfig{
		Skipper:  middleware.DefaultSkipper,
		Balancer: middleware.NewRandomBalancer([]*middleware.ProxyTarget{{URL: targetURL}}),
		Rewrite:  sqlWorkbenchProxyRewrite(),
	}))

	cases := []struct {
		name      string
		target    string
		wantPath  string
		wantQuery string
	}{
		{name: "root without slash", target: "/odc_query", wantPath: "/", wantQuery: ""},
		{name: "root with slash", target: "/odc_query/", wantPath: "/", wantQuery: ""},
		{name: "root query without slash", target: "/odc_query?foo=bar", wantPath: "/", wantQuery: "foo=bar"},
		{name: "root query with slash", target: "/odc_query/?foo=bar", wantPath: "/", wantQuery: "foo=bar"},
		{name: "static child", target: "/odc_query/index.html", wantPath: "/index.html", wantQuery: ""},
		{name: "api child with query", target: "/odc_query/api/v2/encryption/publicKey?notLogin=true", wantPath: "/api/v2/encryption/publicKey", wantQuery: "notLogin=true"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got = captured{}
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if got.path != tc.wantPath {
				t.Fatalf("upstream path = %q, want %q", got.path, tc.wantPath)
			}
			if got.query != tc.wantQuery {
				t.Fatalf("upstream query = %q, want %q", got.query, tc.wantQuery)
			}
		})
	}
}
