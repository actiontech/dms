package biz

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	utilLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

func newProxyTarget(name, rawURL string, prefixes []string) *ProxyTarget {
	u, err := url.Parse(rawURL)
	if err != nil {
		panic(err)
	}
	t := &ProxyTarget{
		ProxyTarget: middleware.ProxyTarget{
			Name: name,
			URL:  u,
			Meta: echo.Map{},
		},
	}
	t.SetProxyUrlPrefix(prefixes)
	return t
}

func startUpstream(t *testing.T, marker string, hits *atomic.Int32, lastPath *atomic.Value) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastPath.Store(r.URL.Path)
		w.Header().Set("X-Upstream-Marker", marker)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, marker)
	}))
}

func newProxyUsecaseForTest(sqleURL, webhookURL, selfURL string) *DmsProxyUsecase {
	self, err := url.Parse(selfURL)
	if err != nil {
		panic(err)
	}
	return &DmsProxyUsecase{
		targets: []*ProxyTarget{
			newProxyTarget("sqle", sqleURL, []string{"/sqle/v"}),
			newProxyTarget("webhook", webhookURL, []string{"/webhook"}),
		},
		defaultTargetSelf: &ProxyTarget{
			ProxyTarget: middleware.ProxyTarget{
				Name: "dms",
				URL:  self,
			},
		},
		rewrite: map[string]string{
			"/sqle/*":    "/$1",
			"/webhook/*": "/$1",
		},
		logger: &noopLogger{},
	}
}

func startDmsProxyEcho(t *testing.T, d *DmsProxyUsecase) *httptest.Server {
	t.Helper()
	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.ProxyWithConfig(middleware.ProxyConfig{
		Skipper:  d.GetEchoProxySkipper(),
		Balancer: d.GetEchoProxyBalancer(),
		Rewrite:  d.GetEchoProxyRewrite(),
	}))
	e.Any("/*", func(c echo.Context) error {
		return c.String(http.StatusOK, "dms-self-handler")
	})
	return httptest.NewServer(e)
}

func TestDmsProxyWithConfig_ForwardsSqleAndWebhookToUpstream(t *testing.T) {
	var sqleHits, webhookHits, selfHits atomic.Int32
	var sqlePath, webhookPath, selfPath atomic.Value

	sqleUp := startUpstream(t, "sqle-upstream", &sqleHits, &sqlePath)
	defer sqleUp.Close()
	webhookUp := startUpstream(t, "webhook-upstream", &webhookHits, &webhookPath)
	defer webhookUp.Close()
	selfUp := startUpstream(t, "dms-self", &selfHits, &selfPath)
	defer selfUp.Close()

	d := newProxyUsecaseForTest(sqleUp.URL, webhookUp.URL, selfUp.URL)
	front := startDmsProxyEcho(t, d)
	defer front.Close()

	cases := []struct {
		name           string
		path           string
		wantMarker     string
		wantPath       string
		wantSqleHits   int32
		wantWebhookHit int32
	}{
		{
			name:           "sqle v1 path rewritten to real sqle upstream",
			path:           "/sqle/v1/configurations/drivers",
			wantMarker:     "sqle-upstream",
			wantPath:       "/v1/configurations/drivers",
			wantSqleHits:   1,
			wantWebhookHit: 0,
		},
		{
			name:           "webhook path rewritten to real webhook upstream",
			path:           "/webhook/gitlab/callback",
			wantMarker:     "webhook-upstream",
			wantPath:       "/gitlab/callback",
			wantSqleHits:   1,
			wantWebhookHit: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Get(front.URL + tc.path)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			if string(body) != tc.wantMarker {
				t.Fatalf("path %s forwarded to unexpected target: body=%q want=%q selfHits=%d", tc.path, body, tc.wantMarker, selfHits.Load())
			}
			if selfHits.Load() != 0 {
				t.Fatalf("path %s fell back to dms self, selfPath=%v", tc.path, selfPath.Load())
			}
			if sqleHits.Load() != tc.wantSqleHits {
				t.Fatalf("sqle hits=%d want=%d", sqleHits.Load(), tc.wantSqleHits)
			}
			if webhookHits.Load() != tc.wantWebhookHit {
				t.Fatalf("webhook hits=%d want=%d", webhookHits.Load(), tc.wantWebhookHit)
			}
			if tc.wantMarker == "sqle-upstream" {
				if got, _ := sqlePath.Load().(string); got != tc.wantPath {
					t.Fatalf("sqle upstream path=%q want=%q", got, tc.wantPath)
				}
			}
			if tc.wantMarker == "webhook-upstream" {
				if got, _ := webhookPath.Load().(string); got != tc.wantPath {
					t.Fatalf("webhook upstream path=%q want=%q", got, tc.wantPath)
				}
			}
		})
	}
}

func TestDmsProxySkipperStoresTargetForNextAfterRewrite(t *testing.T) {
	sqleURL, _ := url.Parse("http://127.0.0.1:10001")
	webhookURL, _ := url.Parse("http://127.0.0.1:10002")
	selfURL, _ := url.Parse("http://127.0.0.1:10000")
	d := &DmsProxyUsecase{
		targets: []*ProxyTarget{
			{
				ProxyTarget: middleware.ProxyTarget{Name: "sqle", URL: sqleURL, Meta: echo.Map{}},
			},
			{
				ProxyTarget: middleware.ProxyTarget{Name: "webhook", URL: webhookURL, Meta: echo.Map{}},
			},
		},
		defaultTargetSelf: &ProxyTarget{
			ProxyTarget: middleware.ProxyTarget{Name: "dms", URL: selfURL},
		},
		logger: utilLog.NewMyLogger(io.Discard),
	}
	d.targets[0].SetProxyUrlPrefix([]string{"/sqle/v"})
	d.targets[1].SetProxyUrlPrefix([]string{"/webhook"})

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/sqle/v1/projects", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	if d.Skipper(c) {
		t.Fatal("Skipper should not skip /sqle/v1/projects")
	}
	req.URL.Path = "/v1/projects"
	got := d.Next(c)
	if got == nil || got.Name != "sqle" || got.URL.String() != sqleURL.String() {
		t.Fatalf("Next after rewrite selected %+v, want sqle %s (self fallback is the echo/v4 regression)", got, sqleURL)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/webhook/notify", nil)
	c2 := e.NewContext(req2, httptest.NewRecorder())
	if d.Skipper(c2) {
		t.Fatal("Skipper should not skip /webhook/notify")
	}
	req2.URL.Path = "/notify"
	got2 := d.Next(c2)
	if got2 == nil || got2.Name != "webhook" || got2.URL.String() != webhookURL.String() {
		t.Fatalf("Next after rewrite selected %+v, want webhook %s", got2, webhookURL)
	}
}
