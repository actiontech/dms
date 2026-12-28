package service

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	pkgConst "github.com/actiontech/dms/internal/dms/pkg/constant"
	dmsV1 "github.com/actiontech/dms/pkg/dms-common/api/dms/v1"
	dmsjwt "github.com/actiontech/dms/pkg/dms-common/api/jwt"
	jwtv4 "github.com/golang-jwt/jwt/v4"
	echojwt "github.com/labstack/echo-jwt/v4"
	"github.com/labstack/echo/v4"
)

const (
	sqlWorkbenchRootPath      = "/odc_query"
	sqlWorkbenchAPIPath       = "/odc_query/api"
	sqlWorkbenchAPIPathPrefix = "/odc_query/api/"
	dmsLoginPath              = "/login"
	loginTargetQueryKey       = "target"
	fetchModeNavigate         = "navigate"
	acceptHTML                = "text/html"
	secFetchModeHeader        = "Sec-Fetch-Mode"
)

func unauthorizedStatusCode(err error, statusCode int) int {
	if statusCode == http.StatusUnauthorized {
		return statusCode
	}
	if errors.Is(err, echojwt.ErrJWTMissing) {
		return http.StatusUnauthorized
	}
	return statusCode
}

func isSqlWorkbenchAPIPath(path string) bool {
	return path == sqlWorkbenchAPIPath || strings.HasPrefix(path, sqlWorkbenchAPIPathPrefix)
}

func isSqlWorkbenchPagePath(path string) bool {
	if isSqlWorkbenchAPIPath(path) {
		return false
	}
	return path == sqlWorkbenchRootPath || strings.HasPrefix(path, sqlWorkbenchRootPath+"/")
}

func isBrowserPageNavigation(c echo.Context) bool {
	if c.Request().Method != http.MethodGet {
		return false
	}
	if c.Request().Header.Get(secFetchModeHeader) == fetchModeNavigate {
		return true
	}
	return strings.Contains(c.Request().Header.Get(echo.HeaderAccept), acceptHTML)
}

func shouldRedirectSqlWorkbenchUnauthorized(c echo.Context, statusCode int) bool {
	if statusCode != http.StatusUnauthorized {
		return false
	}
	if !isSqlWorkbenchPagePath(c.Request().URL.Path) {
		return false
	}
	return isBrowserPageNavigation(c)
}

func sqlWorkbenchRequestURI(c echo.Context) string {
	if c.Request().URL != nil {
		if requestURI := c.Request().URL.RequestURI(); requestURI != "" {
			return requestURI
		}
	}
	return c.Request().RequestURI
}

func sqlWorkbenchLoginLocation(c echo.Context) string {
	return dmsLoginPath + "?" + loginTargetQueryKey + "=" + url.QueryEscape(sqlWorkbenchRequestURI(c))
}

func isSqlWorkbenchDocumentPath(path string) bool {
	return path == sqlWorkbenchRootPath || path == sqlWorkbenchRootPath+"/"
}

func dmsAccessTokenFromRequest(c echo.Context) string {
	if cookie, err := c.Cookie(pkgConst.DMSToken); err == nil && cookie.Value != "" {
		return cookie.Value
	}
	auth := strings.TrimSpace(c.Request().Header.Get(echo.HeaderAuthorization))
	if auth == "" {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
}

func dmsAccessTokenUsable(c echo.Context) bool {
	token := dmsAccessTokenFromRequest(c)
	if token == "" {
		return false
	}
	_, err := dmsjwt.ParseUidFromJwtTokenStr(token)
	return err == nil
}

func parseValidRefreshJWT(c echo.Context) (*jwtv4.Token, bool) {
	cookie, err := c.Cookie(pkgConst.DMSRefreshToken)
	if err != nil || cookie.Value == "" {
		return nil, false
	}
	uid, _, _, expired, err := dmsjwt.ParseRefreshToken(cookie.Value)
	if err != nil || expired || uid == "" {
		return nil, false
	}
	token, err := jwtv4.Parse(cookie.Value, func(token *jwtv4.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwtv4.SigningMethodHMAC); !ok {
			return nil, jwtv4.ErrSignatureInvalid
		}
		return dmsV1.JwtSigningKey, nil
	})
	if err != nil || token == nil || !token.Valid {
		return nil, false
	}
	return token, true
}

// allowSqlWorkbenchDocumentByRefreshToken lets a workbench document open when
// the access token is missing or expired but the refresh token is still valid.
// API paths stay on the JWT 401 contract.
func allowSqlWorkbenchDocumentByRefreshToken(c echo.Context) bool {
	if !isSqlWorkbenchDocumentPath(c.Request().URL.Path) {
		return false
	}
	if !isBrowserPageNavigation(c) {
		return false
	}
	if dmsAccessTokenUsable(c) {
		return false
	}
	token, ok := parseValidRefreshJWT(c)
	if !ok {
		return false
	}
	c.Set("user", token)
	return true
}
