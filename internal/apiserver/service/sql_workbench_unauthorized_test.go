package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	dmsV1 "github.com/actiontech/dms/pkg/dms-common/api/dms/v1"
	jwtPkg "github.com/actiontech/dms/pkg/dms-common/api/jwt"
	"github.com/golang-jwt/jwt/v4"
	echojwt "github.com/labstack/echo-jwt/v4"
	"github.com/labstack/echo/v4"
)

func newUnauthorizedTestEcho() *echo.Echo {
	e := echo.New()
	e.HTTPErrorHandler = handleAPIServerError
	e.Use(echojwt.WithConfig(echojwt.Config{
		Skipper: func(c echo.Context) bool {
			return allowSqlWorkbenchDocumentByRefreshToken(c)
		},
		SigningKey:  dmsV1.JwtSigningKey,
		TokenLookup: "cookie:dms-token,header:Authorization:Bearer ",
	}))
	ok := func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	}
	e.GET("/odc_query", ok)
	e.GET("/odc_query/", ok)
	e.GET("/odc_query/index.html", ok)
	e.GET("/odc_query/api", ok)
	e.GET("/odc_query/api/v2/encryption/publicKey", ok)
	e.POST("/odc_query/", ok)
	e.GET("/sql_query/", ok)
	e.GET("/v1/dms/projects", ok)
	return e
}

func serveUnauthorized(e *echo.Echo, method, target string, headers map[string]string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func pageNavigationHeaders() map[string]string {
	return map[string]string{
		echo.HeaderAccept:  "text/html",
		secFetchModeHeader: fetchModeNavigate,
	}
}

func decodeGenericResp(t *testing.T, rec *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode json: %v body=%s", err, rec.Body.String())
	}
	return body
}

func mustExpiredToken(t *testing.T) string {
	t.Helper()
	token, err := jwtPkg.GenJwtTokenWithExpirationTime(jwt.NewNumericDate(time.Now().Add(-time.Hour)), func(claims jwt.MapClaims) {
		claims[jwtPkg.JWTUserId] = "700001"
		claims[jwtPkg.JWTUsername] = "admin"
	})
	if err != nil {
		t.Fatalf("generate expired token: %v", err)
	}
	return token
}

func TestWorkbenchPageNavigationMissingTokenRedirects(t *testing.T) {
	e := newUnauthorizedTestEcho()

	cases := []struct {
		target   string
		location string
	}{
		{target: "/odc_query/", location: "/login?target=%2Fodc_query%2F"},
		{target: "/odc_query", location: "/login?target=%2Fodc_query"},
		{target: "/odc_query/?foo=bar", location: "/login?target=%2Fodc_query%2F%3Ffoo%3Dbar"},
		{target: "/odc_query/index.html", location: "/login?target=%2Fodc_query%2Findex.html"},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			rec := serveUnauthorized(e, http.MethodGet, tc.target, pageNavigationHeaders(), nil)
			if rec.Code != http.StatusFound {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get(echo.HeaderLocation); got != tc.location {
				t.Fatalf("Location=%q want %q", got, tc.location)
			}
			if rec.Header().Get(echo.HeaderContentType) == echo.MIMEApplicationJSON {
				t.Fatalf("redirect should not return json error page: %s", rec.Body.String())
			}
		})
	}
}

func TestWorkbenchPageNavigationExpiredOrInvalidTokenRedirects(t *testing.T) {
	e := newUnauthorizedTestEcho()
	headers := pageNavigationHeaders()

	expired := serveUnauthorized(e, http.MethodGet, "/odc_query/", headers, []*http.Cookie{
		{Name: "dms-token", Value: mustExpiredToken(t)},
	})
	if expired.Code != http.StatusFound {
		t.Fatalf("expired token status=%d body=%s", expired.Code, expired.Body.String())
	}
	if got := expired.Header().Get(echo.HeaderLocation); got != "/login?target=%2Fodc_query%2F" {
		t.Fatalf("expired Location=%q", got)
	}

	invalid := serveUnauthorized(e, http.MethodGet, "/odc_query/", headers, []*http.Cookie{
		{Name: "dms-token", Value: "not-a-jwt"},
	})
	if invalid.Code != http.StatusFound {
		t.Fatalf("invalid token status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	if got := invalid.Header().Get(echo.HeaderLocation); got != "/login?target=%2Fodc_query%2F" {
		t.Fatalf("invalid Location=%q", got)
	}
}

func assertWorkbenchAPIUnauthorizedJSON(t *testing.T, rec *httptest.ResponseRecorder, wantMessage string) {
	t.Helper()
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(echo.HeaderLocation) != "" {
		t.Fatalf("should not redirect, Location=%q", rec.Header().Get(echo.HeaderLocation))
	}
	contentType := rec.Header().Get(echo.HeaderContentType)
	if contentType != echo.MIMEApplicationJSON && contentType != echo.MIMEApplicationJSONCharsetUTF8 {
		t.Fatalf("Content-Type=%q", contentType)
	}
	body := decodeGenericResp(t, rec)
	if body["code"] != float64(http.StatusUnauthorized) {
		t.Fatalf("code=%v", body["code"])
	}
	if body["message"] != wantMessage {
		t.Fatalf("message=%v want %q", body["message"], wantMessage)
	}
}

func TestWorkbenchAPIMissingTokenReturnsUnauthorizedJSON(t *testing.T) {
	e := newUnauthorizedTestEcho()
	target := "/odc_query/api/v2/encryption/publicKey?notLogin=true"
	rec := serveUnauthorized(e, http.MethodGet, target, nil, nil)
	assertWorkbenchAPIUnauthorizedJSON(t, rec, "missing or malformed jwt")
}

func TestWorkbenchAPIExpiredTokenReturnsUnauthorizedJSON(t *testing.T) {
	e := newUnauthorizedTestEcho()
	target := "/odc_query/api/v2/encryption/publicKey?notLogin=true"
	rec := serveUnauthorized(e, http.MethodGet, target, nil, []*http.Cookie{
		{Name: "dms-token", Value: mustExpiredToken(t)},
	})
	assertWorkbenchAPIUnauthorizedJSON(t, rec, "invalid or expired jwt")
}

func TestWorkbenchAPIIllegalTokenReturnsUnauthorizedJSON(t *testing.T) {
	e := newUnauthorizedTestEcho()
	target := "/odc_query/api/v2/encryption/publicKey?notLogin=true"
	illegalCookies := []*http.Cookie{
		{Name: "dms-token", Value: "not-a-valid-jwt"},
	}

	rec := serveUnauthorized(e, http.MethodGet, target, nil, illegalCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, rec, "invalid or expired jwt")

	htmlRec := serveUnauthorized(e, http.MethodGet, target, map[string]string{
		echo.HeaderAccept: "text/html",
	}, illegalCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, htmlRec, "invalid or expired jwt")
}

func TestWorkbenchAPIAcceptHTMLStillUnauthorizedJSON(t *testing.T) {
	e := newUnauthorizedTestEcho()
	headers := map[string]string{echo.HeaderAccept: "text/html"}

	for _, target := range []string{
		"/odc_query/api",
		"/odc_query/api/v2/encryption/publicKey?notLogin=true",
	} {
		rec := serveUnauthorized(e, http.MethodGet, target, headers, nil)
		assertWorkbenchAPIUnauthorizedJSON(t, rec, "missing or malformed jwt")
	}
}

func TestWorkbenchNonNavigationUnauthorizedStaysJSON(t *testing.T) {
	e := newUnauthorizedTestEcho()

	jsonGet := serveUnauthorized(e, http.MethodGet, "/odc_query/", map[string]string{
		echo.HeaderAccept: "application/json",
	}, nil)
	if jsonGet.Code != http.StatusUnauthorized {
		t.Fatalf("json get status=%d", jsonGet.Code)
	}

	post := serveUnauthorized(e, http.MethodPost, "/odc_query/", pageNavigationHeaders(), nil)
	if post.Code != http.StatusUnauthorized {
		t.Fatalf("post status=%d", post.Code)
	}
	if post.Header().Get(echo.HeaderLocation) != "" {
		t.Fatalf("post should not redirect")
	}
}

func TestNonWorkbenchUnauthorizedDoesNotRedirect(t *testing.T) {
	e := newUnauthorizedTestEcho()
	headers := pageNavigationHeaders()

	projects := serveUnauthorized(e, http.MethodGet, "/v1/dms/projects", headers, nil)
	if projects.Code != http.StatusUnauthorized {
		t.Fatalf("projects status=%d", projects.Code)
	}
	if projects.Header().Get(echo.HeaderLocation) != "" {
		t.Fatalf("projects should not redirect")
	}

	cloudbeaver := serveUnauthorized(e, http.MethodGet, "/sql_query/", headers, nil)
	if cloudbeaver.Code != http.StatusUnauthorized {
		t.Fatalf("sql_query status=%d", cloudbeaver.Code)
	}
	if cloudbeaver.Header().Get(echo.HeaderLocation) != "" {
		t.Fatalf("sql_query should not redirect")
	}
}

func mustValidSessionToken(t *testing.T, sessionID string) string {
	t.Helper()
	token, err := jwtPkg.GenJwtToken(jwtPkg.WithUserId("700001"), jwtPkg.WithLoginSessionID(sessionID))
	if err != nil {
		t.Fatalf("generate valid session token: %v", err)
	}
	return token
}

func mustValidRefreshToken(t *testing.T, sessionID string) string {
	t.Helper()
	token, err := jwtPkg.GenRefreshToken(jwtPkg.WithUserId("700001"), jwtPkg.WithLoginSessionID(sessionID))
	if err != nil {
		t.Fatalf("generate valid refresh token: %v", err)
	}
	return token
}

func mustExpiredRefreshToken(t *testing.T) string {
	t.Helper()
	token, err := jwtPkg.GenJwtTokenWithExpirationTime(jwt.NewNumericDate(time.Now().Add(-time.Hour)), func(claims jwt.MapClaims) {
		claims[jwtPkg.JWTUserId] = "700001"
		claims[jwtPkg.JWTType] = "dms-refresh-token"
	})
	if err != nil {
		t.Fatalf("generate expired refresh token: %v", err)
	}
	return token
}

func newKickedSessionTestEcho(latestSessionID string) *echo.Echo {
	e := newUnauthorizedTestEcho()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			tokenDetail, err := jwtPkg.GetTokenDetailFromContext(c)
			if err != nil {
				return echo.NewHTTPError(http.StatusUnauthorized, fmt.Sprintf("get token detail failed, err:%v", err))
			}
			if tokenDetail.UID == "" {
				return next(c)
			}
			if tokenDetail.LoginSessionID == "" {
				return echo.NewHTTPError(http.StatusUnauthorized, "login session is invalid, please login again")
			}
			if tokenDetail.LoginSessionID != latestSessionID {
				return echo.NewHTTPError(http.StatusUnauthorized, "account has been logged in on another device")
			}
			return next(c)
		}
	})
	return e
}

func TestWorkbenchKickedSessionPageNavigationRedirects(t *testing.T) {
	e := newKickedSessionTestEcho("session-latest")
	headers := pageNavigationHeaders()
	kickedCookies := []*http.Cookie{
		{Name: "dms-token", Value: mustValidSessionToken(t, "session-kicked")},
	}

	rec := serveUnauthorized(e, http.MethodGet, "/odc_query/", headers, kickedCookies)
	if rec.Code != http.StatusFound {
		t.Fatalf("kicked page status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(echo.HeaderLocation); got != "/login?target=%2Fodc_query%2F" {
		t.Fatalf("kicked page Location=%q", got)
	}
	if rec.Header().Get(echo.HeaderContentType) == echo.MIMEApplicationJSON {
		t.Fatalf("kicked page should not return json error page: %s", rec.Body.String())
	}

	latest := serveUnauthorized(e, http.MethodGet, "/odc_query/", headers, []*http.Cookie{
		{Name: "dms-token", Value: mustValidSessionToken(t, "session-latest")},
	})
	if latest.Code != http.StatusOK {
		t.Fatalf("latest session page status=%d body=%s", latest.Code, latest.Body.String())
	}
}

func TestWorkbenchKickedSessionAPIReturnsUnauthorizedJSON(t *testing.T) {
	e := newKickedSessionTestEcho("session-latest")
	target := "/odc_query/api/v2/encryption/publicKey?notLogin=true"
	kickedCookies := []*http.Cookie{
		{Name: "dms-token", Value: mustValidSessionToken(t, "session-kicked")},
	}

	rec := serveUnauthorized(e, http.MethodGet, target, nil, kickedCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, rec, "account has been logged in on another device")

	htmlRec := serveUnauthorized(e, http.MethodGet, target, map[string]string{
		echo.HeaderAccept: "text/html",
	}, kickedCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, htmlRec, "account has been logged in on another device")

	latest := serveUnauthorized(e, http.MethodGet, target, nil, []*http.Cookie{
		{Name: "dms-token", Value: mustValidSessionToken(t, "session-latest")},
	})
	if latest.Code != http.StatusOK {
		t.Fatalf("latest session api status=%d body=%s", latest.Code, latest.Body.String())
	}
}

const thirdPartyLogoutMessage = "the session has been logged out by a third-party platform"

type constructedOAuth2Session struct {
	Sub             string
	Sid             string
	LastLogoutEvent string
}

func mustOAuth2SessionToken(t *testing.T, sub, sid string) string {
	t.Helper()
	token, err := jwtPkg.GenJwtToken(
		jwtPkg.WithUserId("700001"),
		jwtPkg.WithSub(sub),
		jwtPkg.WithSid(sid),
	)
	if err != nil {
		t.Fatalf("generate oauth2 session token: %v", err)
	}
	return token
}

func oauth2ClaimString(claims jwt.MapClaims, key string) string {
	value, ok := claims[key]
	if !ok {
		return ""
	}
	typed, ok := value.(string)
	if !ok {
		return ""
	}
	return typed
}

func backChannelLogoutTestDouble(sessions []constructedOAuth2Session) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			rawToken := c.Get("user")
			if rawToken == nil {
				return next(c)
			}
			token, ok := rawToken.(*jwt.Token)
			if !ok {
				return next(c)
			}
			claims, ok := token.Claims.(jwt.MapClaims)
			if !ok {
				return next(c)
			}
			sub := oauth2ClaimString(claims, "sub")
			sid := oauth2ClaimString(claims, "sid")
			if sub == "" && sid == "" {
				return next(c)
			}

			matched := make([]constructedOAuth2Session, 0, len(sessions))
			for _, session := range sessions {
				if session.Sub == sub && session.Sid == sid {
					matched = append(matched, session)
				}
			}
			if len(matched) == 0 {
				return echo.NewHTTPError(http.StatusUnauthorized, thirdPartyLogoutMessage)
			}
			for _, session := range matched {
				if session.LastLogoutEvent != "" {
					return echo.NewHTTPError(http.StatusUnauthorized, thirdPartyLogoutMessage)
				}
			}
			return next(c)
		}
	}
}

func newOAuth2BackChannelLogoutTestEcho(sessions ...constructedOAuth2Session) *echo.Echo {
	e := newUnauthorizedTestEcho()
	e.Use(backChannelLogoutTestDouble(sessions))
	return e
}

func TestWorkbenchOAuth2LogoutPageNavigationRedirects(t *testing.T) {
	headers := pageNavigationHeaders()
	oauthCookies := []*http.Cookie{
		{Name: "dms-token", Value: mustOAuth2SessionToken(t, "oauth-sub-1", "oauth-sid-1")},
	}

	loggedOut := newOAuth2BackChannelLogoutTestEcho(constructedOAuth2Session{
		Sub:             "oauth-sub-1",
		Sid:             "oauth-sid-1",
		LastLogoutEvent: "1735689600",
	})
	rec := serveUnauthorized(loggedOut, http.MethodGet, "/odc_query/", headers, oauthCookies)
	if rec.Code != http.StatusFound {
		t.Fatalf("logged-out page status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(echo.HeaderLocation); got != "/login?target=%2Fodc_query%2F" {
		t.Fatalf("logged-out page Location=%q", got)
	}
	if rec.Header().Get(echo.HeaderContentType) == echo.MIMEApplicationJSON {
		t.Fatalf("logged-out page should not return json error page: %s", rec.Body.String())
	}

	cleared := newOAuth2BackChannelLogoutTestEcho()
	clearedRec := serveUnauthorized(cleared, http.MethodGet, "/odc_query/", headers, oauthCookies)
	if clearedRec.Code != http.StatusFound {
		t.Fatalf("cleared-session page status=%d body=%s", clearedRec.Code, clearedRec.Body.String())
	}
	if got := clearedRec.Header().Get(echo.HeaderLocation); got != "/login?target=%2Fodc_query%2F" {
		t.Fatalf("cleared-session page Location=%q", got)
	}

	active := newOAuth2BackChannelLogoutTestEcho(constructedOAuth2Session{
		Sub: "oauth-sub-1",
		Sid: "oauth-sid-1",
	})
	activeRec := serveUnauthorized(active, http.MethodGet, "/odc_query/", headers, oauthCookies)
	if activeRec.Code != http.StatusOK {
		t.Fatalf("active oauth2 session page status=%d body=%s", activeRec.Code, activeRec.Body.String())
	}

	localLogin := newOAuth2BackChannelLogoutTestEcho()
	localRec := serveUnauthorized(localLogin, http.MethodGet, "/odc_query/", headers, []*http.Cookie{
		{Name: "dms-token", Value: mustValidSessionToken(t, "session-local")},
	})
	if localRec.Code != http.StatusOK {
		t.Fatalf("local login without oauth claims page status=%d body=%s", localRec.Code, localRec.Body.String())
	}
}

func TestWorkbenchOAuth2LogoutAPIReturnsUnauthorizedJSON(t *testing.T) {
	target := "/odc_query/api/v2/encryption/publicKey?notLogin=true"
	oauthCookies := []*http.Cookie{
		{Name: "dms-token", Value: mustOAuth2SessionToken(t, "oauth-sub-1", "oauth-sid-1")},
	}

	loggedOut := newOAuth2BackChannelLogoutTestEcho(constructedOAuth2Session{
		Sub:             "oauth-sub-1",
		Sid:             "oauth-sid-1",
		LastLogoutEvent: "1735689600",
	})
	rec := serveUnauthorized(loggedOut, http.MethodGet, target, nil, oauthCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, rec, thirdPartyLogoutMessage)

	htmlRec := serveUnauthorized(loggedOut, http.MethodGet, target, map[string]string{
		echo.HeaderAccept: "text/html",
	}, oauthCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, htmlRec, thirdPartyLogoutMessage)

	apiRootRec := serveUnauthorized(loggedOut, http.MethodGet, "/odc_query/api", map[string]string{
		echo.HeaderAccept: "text/html",
	}, oauthCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, apiRootRec, thirdPartyLogoutMessage)

	cleared := newOAuth2BackChannelLogoutTestEcho()
	clearedRec := serveUnauthorized(cleared, http.MethodGet, target, nil, oauthCookies)
	assertWorkbenchAPIUnauthorizedJSON(t, clearedRec, thirdPartyLogoutMessage)

	active := newOAuth2BackChannelLogoutTestEcho(constructedOAuth2Session{
		Sub: "oauth-sub-1",
		Sid: "oauth-sid-1",
	})
	activeRec := serveUnauthorized(active, http.MethodGet, target, nil, oauthCookies)
	if activeRec.Code != http.StatusOK {
		t.Fatalf("active oauth2 session api status=%d body=%s", activeRec.Code, activeRec.Body.String())
	}
}

func TestWorkbenchUnauthorizedEntrancesShareRedirect(t *testing.T) {
	e := echo.New()
	e.HTTPErrorHandler = handleAPIServerError
	e.GET("/odc_query/", func(c echo.Context) error {
		return echo.NewHTTPError(http.StatusUnauthorized, c.Request().Header.Get("X-Unauthorized-Reason"))
	})
	e.GET("/odc_query/api/v2/encryption/publicKey", func(c echo.Context) error {
		return echo.NewHTTPError(http.StatusUnauthorized, "missing or malformed jwt")
	})

	reasons := []string{
		"missing or malformed jwt",
		"invalid or expired jwt",
		"account has been logged in on another device",
		"login session is invalid, please login again",
		"the session has been logged out by a third-party platform",
		"dms user token is empty",
		"parse dms user uid from token err: invalid",
		"get token detail failed, err:missing",
	}
	for _, reason := range reasons {
		headers := pageNavigationHeaders()
		headers["X-Unauthorized-Reason"] = reason
		rec := serveUnauthorized(e, http.MethodGet, "/odc_query/", headers, nil)
		if rec.Code != http.StatusFound {
			t.Fatalf("reason=%q status=%d body=%s", reason, rec.Code, rec.Body.String())
		}
		if rec.Header().Get(echo.HeaderLocation) == "" {
			t.Fatalf("reason=%q missing Location", reason)
		}
	}

	api := serveUnauthorized(e, http.MethodGet, "/odc_query/api/v2/encryption/publicKey", pageNavigationHeaders(), nil)
	if api.Code != http.StatusUnauthorized {
		t.Fatalf("api status=%d", api.Code)
	}
	if api.Header().Get(echo.HeaderLocation) != "" {
		t.Fatalf("api should not redirect")
	}
}

func TestWorkbenchDownstreamFailureKeepsJSON(t *testing.T) {
	e := echo.New()
	e.HTTPErrorHandler = handleAPIServerError
	e.GET("/odc_query/", func(c echo.Context) error {
		return fmt.Errorf("failed to get user")
	})

	rec := serveUnauthorized(e, http.MethodGet, "/odc_query/", pageNavigationHeaders(), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(echo.HeaderLocation) != "" {
		t.Fatalf("downstream failure should not redirect")
	}
	body := decodeGenericResp(t, rec)
	if body["code"] != float64(7001) {
		t.Fatalf("code=%v", body["code"])
	}
}

func TestWorkbenchDocumentNavigationWithRefreshTokenOpensPage(t *testing.T) {
	e := newUnauthorizedTestEcho()
	headers := pageNavigationHeaders()
	refreshCookie := []*http.Cookie{
		{Name: "dms-refresh-token", Value: mustValidRefreshToken(t, "session-latest")},
	}

	targets := []string{
		"/odc_query",
		"/odc_query/",
		"/odc_query?foo=bar",
		"/odc_query/?foo=bar",
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			rec := serveUnauthorized(e, http.MethodGet, target, headers, refreshCookie)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get(echo.HeaderLocation) != "" {
				t.Fatalf("should not redirect, Location=%q", rec.Header().Get(echo.HeaderLocation))
			}
		})
	}

	expiredAccess := serveUnauthorized(e, http.MethodGet, "/odc_query?foo=bar", headers, []*http.Cookie{
		{Name: "dms-token", Value: mustExpiredToken(t)},
		{Name: "dms-refresh-token", Value: mustValidRefreshToken(t, "session-latest")},
	})
	if expiredAccess.Code != http.StatusOK {
		t.Fatalf("expired access with refresh status=%d body=%s", expiredAccess.Code, expiredAccess.Body.String())
	}
}

func TestWorkbenchDocumentNavigationExpiredRefreshStillRedirects(t *testing.T) {
	e := newUnauthorizedTestEcho()
	rec := serveUnauthorized(e, http.MethodGet, "/odc_query/", pageNavigationHeaders(), []*http.Cookie{
		{Name: "dms-refresh-token", Value: mustExpiredRefreshToken(t)},
	})
	if rec.Code != http.StatusFound {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(echo.HeaderLocation); got != "/login?target=%2Fodc_query%2F" {
		t.Fatalf("Location=%q", got)
	}
}

func TestWorkbenchAPIRefreshTokenStillUnauthorizedJSON(t *testing.T) {
	e := newUnauthorizedTestEcho()
	target := "/odc_query/api/v2/encryption/publicKey?notLogin=true"
	rec := serveUnauthorized(e, http.MethodGet, target, pageNavigationHeaders(), []*http.Cookie{
		{Name: "dms-refresh-token", Value: mustValidRefreshToken(t, "session-latest")},
	})
	assertWorkbenchAPIUnauthorizedJSON(t, rec, "missing or malformed jwt")
}

func TestWorkbenchKickedRefreshDocumentStillRedirects(t *testing.T) {
	e := newKickedSessionTestEcho("session-latest")
	rec := serveUnauthorized(e, http.MethodGet, "/odc_query/", pageNavigationHeaders(), []*http.Cookie{
		{Name: "dms-token", Value: mustExpiredToken(t)},
		{Name: "dms-refresh-token", Value: mustValidRefreshToken(t, "session-kicked")},
	})
	if rec.Code != http.StatusFound {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(echo.HeaderLocation); got != "/login?target=%2Fodc_query%2F" {
		t.Fatalf("Location=%q", got)
	}
}
