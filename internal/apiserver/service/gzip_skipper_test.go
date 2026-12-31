package service

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

const gzipSkipperTestPayload = "gzip-skipper-payload-should-be-long-enough-to-compress-gzip-skipper-payload-should-be-long-enough-to-compress"

func newGzipSkipperTestEcho() *echo.Echo {
	e := echo.New()
	s := &APIServer{}
	e.Use(middleware.GzipWithConfig(middleware.GzipConfig{
		Skipper: s.gzipSkipper,
		Level:   5,
	}))
	handler := func(c echo.Context) error {
		return c.String(http.StatusOK, gzipSkipperTestPayload)
	}
	e.GET("/odc_query", handler)
	e.GET("/odc_query/umi.js", handler)
	e.GET("/odc_query/api/v2/encryption/publicKey", handler)
	e.GET("/sql_query", handler)
	e.GET("/sql_query/index.html", handler)
	e.GET("/sqle/v1/audit_plan_metas", handler)
	e.GET("/provision/v1/auth/users", handler)
	e.GET("/v1/dms/configurations/login/tips", handler)
	e.GET("/assets/index.js", handler)
	return e
}

func serveGzipSkipper(e *echo.Echo, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set(echo.HeaderAcceptEncoding, "gzip")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func isGzipBody(body []byte) bool {
	return len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b
}

func TestGzipSkipperSkipsReverseProxyAndKeepsDMSGzip(t *testing.T) {
	e := newGzipSkipperTestEcho()

	skipCases := []string{
		"/odc_query",
		"/odc_query/umi.js",
		"/odc_query/api/v2/encryption/publicKey?notLogin=true",
		"/sql_query",
		"/sql_query/index.html",
		"/sqle/v1/audit_plan_metas",
		"/provision/v1/auth/users",
	}
	for _, target := range skipCases {
		t.Run("skip "+target, func(t *testing.T) {
			rec := serveGzipSkipper(e, target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get(echo.HeaderContentEncoding) == "gzip" {
				t.Fatalf("Content-Encoding = gzip, want uncompressed proxy path")
			}
			if isGzipBody(rec.Body.Bytes()) {
				t.Fatalf("body starts with gzip magic, want uncompressed proxy path")
			}
			if rec.Body.String() != gzipSkipperTestPayload {
				t.Fatalf("body = %q, want original payload", rec.Body.String())
			}
		})
	}

	keepCases := []string{
		"/v1/dms/configurations/login/tips",
		"/assets/index.js",
	}
	for _, target := range keepCases {
		t.Run("gzip "+target, func(t *testing.T) {
			rec := serveGzipSkipper(e, target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get(echo.HeaderContentEncoding) != "gzip" {
				t.Fatalf("Content-Encoding = %q, want gzip", rec.Header().Get(echo.HeaderContentEncoding))
			}
			if !isGzipBody(rec.Body.Bytes()) {
				t.Fatalf("body does not start with gzip magic")
			}
			reader, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
			if err != nil {
				t.Fatalf("gzip reader: %v", err)
			}
			decoded, err := io.ReadAll(reader)
			_ = reader.Close()
			if err != nil {
				t.Fatalf("gzip decode: %v", err)
			}
			if string(decoded) != gzipSkipperTestPayload {
				t.Fatalf("decoded = %q, want original payload", decoded)
			}
		})
	}
}

func TestGzipSkipperPathMatching(t *testing.T) {
	s := &APIServer{}
	e := echo.New()
	cases := []struct {
		path string
		skip bool
	}{
		{path: "/odc_query", skip: true},
		{path: "/odc_query/", skip: true},
		{path: "/odc_query/umi.js", skip: true},
		{path: "/odc_query/api/v2/encryption/publicKey", skip: true},
		{path: "/odc_query_extra", skip: false},
		{path: "/sql_query", skip: true},
		{path: "/sql_query/index.html", skip: true},
		{path: "/sqle/v1/rules", skip: true},
		{path: "/provision/v1/auth/users", skip: true},
		{path: "/v1/dms/configurations/login/tips", skip: false},
		{path: "/assets/index.js", skip: false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		c := e.NewContext(req, rec)
		got := s.gzipSkipper(c)
		if got != tc.skip {
			t.Fatalf("path %s skip = %v, want %v", tc.path, got, tc.skip)
		}
	}
}
