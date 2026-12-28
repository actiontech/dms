package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/actiontech/dms/internal/dms/biz"
	"github.com/actiontech/dms/internal/dms/pkg/constant"
	dmsService "github.com/actiontech/dms/internal/dms/service"
	utilLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
	"github.com/labstack/echo/v4"
)

func newTestLogoutController() *DMSController {
	return &DMSController{
		log: utilLog.NewHelper(nopLogger{}, utilLog.WithMessageKey("test")),
		CloudbeaverService: &dmsService.CloudbeaverService{
			CloudbeaverUsecase: &biz.CloudbeaverUsecase{},
		},
	}
}

func serveLogout(ctl *DMSController, cookies []*http.Cookie) *httptest.ResponseRecorder {
	e := echo.New()
	req := httptest.NewRequest(http.MethodDelete, "/v1/dms/sessions", nil)
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if err := ctl.DelSession(c); err != nil {
		panic(err)
	}
	return rec
}

func serveRefresh(ctl *DMSController, cookies []*http.Cookie) *httptest.ResponseRecorder {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/v1/dms/sessions/refresh", nil)
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if err := ctl.RefreshSession(c); err != nil {
		panic(err)
	}
	return rec
}

func setCookieHeaders(rec *httptest.ResponseRecorder) []string {
	return rec.Result().Header.Values("Set-Cookie")
}

func findSetCookie(headers []string, name string) string {
	prefix := name + "="
	for _, header := range headers {
		if strings.HasPrefix(header, prefix) {
			return header
		}
	}
	return ""
}

func assertExpiredRefreshCookie(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	header := findSetCookie(setCookieHeaders(rec), constant.DMSRefreshToken)
	if header == "" {
		t.Fatalf("missing Set-Cookie for %s; headers=%v", constant.DMSRefreshToken, setCookieHeaders(rec))
	}
	pair := strings.SplitN(header, ";", 2)[0]
	parts := strings.SplitN(pair, "=", 2)
	if len(parts) != 2 || parts[1] != "" {
		t.Fatalf("refresh cookie value not empty: %s", header)
	}
	if !strings.Contains(header, "Path=/") {
		t.Fatalf("refresh cookie missing Path=/: %s", header)
	}
	if !strings.Contains(header, "Max-Age=0") && !strings.Contains(header, "Max-Age=-1") {
		t.Fatalf("refresh cookie missing expired Max-Age: %s", header)
	}
	if !strings.Contains(header, "HttpOnly") {
		t.Fatalf("refresh cookie missing HttpOnly: %s", header)
	}
	if !strings.Contains(header, "SameSite=Strict") {
		t.Fatalf("refresh cookie missing SameSite=Strict: %s", header)
	}
}

func assertClearedAccessCookie(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	header := findSetCookie(setCookieHeaders(rec), constant.DMSToken)
	if header == "" {
		t.Fatalf("missing Set-Cookie for %s; headers=%v", constant.DMSToken, setCookieHeaders(rec))
	}
	if !strings.Contains(header, "Path=/") {
		t.Fatalf("access cookie missing Path=/: %s", header)
	}
	if !strings.Contains(header, "Max-Age=0") && !strings.Contains(header, "Max-Age=-1") {
		t.Fatalf("access cookie missing expired Max-Age: %s", header)
	}
}

func TestDelSessionWithAccessTokenClearsBothCookies(t *testing.T) {
	ctl := newTestLogoutController()
	rec := serveLogout(ctl, []*http.Cookie{
		{Name: constant.DMSToken, Value: "access-token"},
		{Name: constant.DMSRefreshToken, Value: "refresh-token"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	assertClearedAccessCookie(t, rec)
	assertExpiredRefreshCookie(t, rec)
}

func TestDelSessionWithoutAccessTokenStillExpiresRefreshToken(t *testing.T) {
	ctl := newTestLogoutController()

	noCookie := serveLogout(ctl, nil)
	if noCookie.Code != http.StatusOK {
		t.Fatalf("no cookie status=%d body=%s", noCookie.Code, noCookie.Body.String())
	}
	assertExpiredRefreshCookie(t, noCookie)
	if findSetCookie(setCookieHeaders(noCookie), constant.DMSToken) != "" {
		t.Fatalf("logout without access token should not invent dms-token cookie")
	}

	refreshOnly := serveLogout(ctl, []*http.Cookie{
		{Name: constant.DMSRefreshToken, Value: "refresh-token"},
	})
	if refreshOnly.Code != http.StatusOK {
		t.Fatalf("refresh only status=%d body=%s", refreshOnly.Code, refreshOnly.Body.String())
	}
	assertExpiredRefreshCookie(t, refreshOnly)
}

func TestRefreshAfterLogoutFailsWithoutCookie(t *testing.T) {
	ctl := newTestLogoutController()
	logoutRec := serveLogout(ctl, []*http.Cookie{
		{Name: constant.DMSToken, Value: "access-token"},
		{Name: constant.DMSRefreshToken, Value: "refresh-token"},
	})
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout status=%d body=%s", logoutRec.Code, logoutRec.Body.String())
	}
	assertExpiredRefreshCookie(t, logoutRec)

	refreshRec := serveRefresh(ctl, nil)
	if refreshRec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh status=%d body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	if !strings.Contains(refreshRec.Body.String(), "refresh token not found") {
		t.Fatalf("refresh body=%s", refreshRec.Body.String())
	}
}
