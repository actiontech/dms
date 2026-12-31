package sql_workbench

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pkgConst "github.com/actiontech/dms/internal/dms/pkg/constant"
	jwtPkg "github.com/actiontech/dms/pkg/dms-common/api/jwt"
	utilLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
	"github.com/golang-jwt/jwt/v4"
	"github.com/labstack/echo/v4"
)

type loginNopLogger struct{}

func (loginNopLogger) Log(_ utilLog.Level, _ ...interface{}) error { return nil }

func newLoginTestService() *SqlWorkbenchService {
	return &SqlWorkbenchService{
		log: utilLog.NewHelper(loginNopLogger{}),
	}
}

func invokeWorkbenchLogin(svc *SqlWorkbenchService, cookieValue string) error {
	return invokeWorkbenchLoginWithContextUser(svc, cookieValue, nil)
}

func invokeWorkbenchLoginWithContextUser(svc *SqlWorkbenchService, cookieValue string, userToken interface{}) error {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/odc_query/", nil)
	if cookieValue != "" {
		req.AddCookie(&http.Cookie{Name: pkgConst.DMSToken, Value: cookieValue})
	}
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if userToken != nil {
		c.Set("user", userToken)
	}
	handler := svc.Login()(func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	})
	return handler(c)
}

func mustRefreshUserToken(t *testing.T) *jwt.Token {
	t.Helper()
	tokenStr, err := jwtPkg.GenRefreshToken(jwtPkg.WithUserId("700001"), jwtPkg.WithLoginSessionID("session-latest"))
	if err != nil {
		t.Fatalf("generate refresh token: %v", err)
	}
	token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
		return []byte("secret"), nil
	})
	if err != nil {
		t.Fatalf("parse refresh token: %v", err)
	}
	return token
}

func TestLoginEmptyTokenReturnsUnauthorized(t *testing.T) {
	err := invokeWorkbenchLogin(newLoginTestService(), "")
	httpErr, ok := err.(*echo.HTTPError)
	if !ok {
		t.Fatalf("want HTTPError, got %T %v", err, err)
	}
	if httpErr.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d", httpErr.Code)
	}
	if httpErr.Message != "dms user token is empty" {
		t.Fatalf("message=%v", httpErr.Message)
	}
}

func TestLoginInvalidTokenReturnsUnauthorized(t *testing.T) {
	err := invokeWorkbenchLogin(newLoginTestService(), "not-a-jwt")
	httpErr, ok := err.(*echo.HTTPError)
	if !ok {
		t.Fatalf("want HTTPError, got %T %v", err, err)
	}
	if httpErr.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d", httpErr.Code)
	}
	message, _ := httpErr.Message.(string)
	if !strings.HasPrefix(message, "parse dms user uid from token err:") {
		t.Fatalf("message=%v", httpErr.Message)
	}
}

func TestLoginExpiredTokenReturnsUnauthorized(t *testing.T) {
	token, err := jwtPkg.GenJwtTokenWithExpirationTime(jwt.NewNumericDate(time.Now().Add(-time.Hour)), func(claims jwt.MapClaims) {
		claims[jwtPkg.JWTUserId] = "700001"
	})
	if err != nil {
		t.Fatalf("generate expired token: %v", err)
	}

	loginErr := invokeWorkbenchLogin(newLoginTestService(), token)
	httpErr, ok := loginErr.(*echo.HTTPError)
	if !ok {
		t.Fatalf("want HTTPError, got %T %v", loginErr, loginErr)
	}
	if httpErr.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d", httpErr.Code)
	}
	message, _ := httpErr.Message.(string)
	if !strings.HasPrefix(message, "parse dms user uid from token err:") {
		t.Fatalf("message=%v", httpErr.Message)
	}
}

func TestResolveLoginUserIDUsesContextWhenAccessTokenMissing(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/odc_query/", nil)
	c := e.NewContext(req, httptest.NewRecorder())
	c.Set("user", mustRefreshUserToken(t))

	uid, err := resolveSqlWorkbenchLoginUserID(c, "")
	if err != nil {
		t.Fatalf("resolve uid: %v", err)
	}
	if uid != "700001" {
		t.Fatalf("uid=%q", uid)
	}
}

func TestResolveLoginUserIDUsesContextWhenAccessTokenExpired(t *testing.T) {
	expired, err := jwtPkg.GenJwtTokenWithExpirationTime(jwt.NewNumericDate(time.Now().Add(-time.Hour)), func(claims jwt.MapClaims) {
		claims[jwtPkg.JWTUserId] = "700001"
	})
	if err != nil {
		t.Fatalf("generate expired token: %v", err)
	}

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/odc_query/", nil)
	c := e.NewContext(req, httptest.NewRecorder())
	c.Set("user", mustRefreshUserToken(t))

	uid, resolveErr := resolveSqlWorkbenchLoginUserID(c, expired)
	if resolveErr != nil {
		t.Fatalf("resolve uid: %v", resolveErr)
	}
	if uid != "700001" {
		t.Fatalf("uid=%q", uid)
	}
}
