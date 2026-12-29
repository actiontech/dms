package biz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	pkgConst "github.com/actiontech/dms/internal/dms/pkg/constant"
	jwtPkg "github.com/actiontech/dms/pkg/dms-common/api/jwt"
	"github.com/golang-jwt/jwt/v4"
	"github.com/labstack/echo/v4"
	"github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/assert"
)

const (
	ordinaryUserUID     = "700001"
	latestLoginSession  = "session-latest"
	staleLoginSession   = "session-stale"
	loginSessionPath    = "/v1/dms/db_services/driver_options"
	sessionInvalidMsg   = "login session is invalid, please login again"
	sessionKickedMsg    = "account has been logged in on another device"
	gatewayForwardedHdr = "X-Gateway-Forwarded"
)

type mockUserRepoForLoginSession struct {
	mockUserRepo
	latestSessionID string
	sessionExists   bool
}

func (m *mockUserRepoForLoginSession) GetLatestLoginSession(context.Context, string) (string, bool, error) {
	return m.latestSessionID, m.sessionExists, nil
}

func newLoginSessionUsecaseForTest(disableMultipleLogin bool, latestSessionID string, sessionExists bool) *AuthLoginSessionUsecase {
	logger := &noopLogger{}
	loginConfigurationUsecase := NewLoginConfigurationUsecase(logger, &mockTx{}, nil)
	loginConfigurationUsecase.disableMultipleLoginCache.Set("disable_multiple_login", disableMultipleLogin, cache.DefaultExpiration)
	userUsecase := &UserUsecase{
		repo: &mockUserRepoForLoginSession{
			latestSessionID: latestSessionID,
			sessionExists:   sessionExists,
		},
		loginConfigurationUsecase: loginConfigurationUsecase,
	}
	return NewAuthLoginSessionUsecase(logger, userUsecase, loginConfigurationUsecase)
}

func attachLoginJWT(uid, loginType, sessionID string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			claims := jwt.MapClaims{
				jwtPkg.JWTUserId: uid,
			}
			if loginType != "" {
				claims[jwtPkg.JWTLoginType] = loginType
			}
			if sessionID != "" {
				claims[jwtPkg.JWTLoginSessionID] = sessionID
			}
			c.Set("user", &jwt.Token{Claims: claims, Valid: true})
			return next(c)
		}
	}
}

func serveSingleActiveSession(t *testing.T, au *AuthLoginSessionUsecase, uid, loginType, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = func(err error, c echo.Context) {
		if httpErr, ok := err.(*echo.HTTPError); ok {
			_ = c.JSON(httpErr.Code, map[string]interface{}{
				"code":    httpErr.Code,
				"message": httpErr.Message,
			})
			return
		}
		_ = c.JSON(http.StatusInternalServerError, map[string]interface{}{
			"code":    http.StatusInternalServerError,
			"message": err.Error(),
		})
	}
	e.Use(attachLoginJWT(uid, loginType, sessionID))
	e.Use(au.CheckSingleActiveSession(gatewayForwardedHdr))
	e.GET(loginSessionPath, func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, loginSessionPath, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestCheckSingleActiveSession_SysUserEmptySessionAllowed(t *testing.T) {
	au := newLoginSessionUsecaseForTest(true, latestLoginSession, true)
	rec := serveSingleActiveSession(t, au, pkgConst.UIDOfUserSys, "", "")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestCheckSingleActiveSession_OrdinaryUserAndAdminEmptySessionRejected(t *testing.T) {
	au := newLoginSessionUsecaseForTest(true, latestLoginSession, true)
	for _, uid := range []string{ordinaryUserUID, pkgConst.UIDOfUserAdmin} {
		rec := serveSingleActiveSession(t, au, uid, "", "")
		assert.Equal(t, http.StatusUnauthorized, rec.Code, "uid=%s", uid)
		assert.Contains(t, rec.Body.String(), sessionInvalidMsg, "uid=%s", uid)
	}
}

func TestCheckSingleActiveSession_OrdinaryUserAndAdminSessionMismatchRejected(t *testing.T) {
	au := newLoginSessionUsecaseForTest(true, latestLoginSession, true)
	for _, uid := range []string{ordinaryUserUID, pkgConst.UIDOfUserAdmin} {
		rec := serveSingleActiveSession(t, au, uid, "", staleLoginSession)
		assert.Equal(t, http.StatusUnauthorized, rec.Code, "uid=%s", uid)
		assert.Contains(t, rec.Body.String(), sessionKickedMsg, "uid=%s", uid)
	}
}

func TestCheckSingleActiveSession_AccessTokenLoginAllowed(t *testing.T) {
	au := newLoginSessionUsecaseForTest(true, latestLoginSession, true)
	rec := serveSingleActiveSession(t, au, ordinaryUserUID, AccessTokenLogin, "")
	assert.Equal(t, http.StatusOK, rec.Code)
}
