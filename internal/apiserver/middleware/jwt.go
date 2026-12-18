package middleware

import (
	"fmt"
	"strings"

	"github.com/labstack/echo/v4"
)

// JWT auth scheme previously provided by echo/v4 middleware.DefaultJWTConfig.AuthScheme.
const jwtAuthScheme = "Bearer"

// JWTTokenAdapter is a `echo` middleware,　by rewriting the header, the jwt token support header
// "Authorization: {token}" and "Authorization: Bearer {token}".
func JWTTokenAdapter() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			auth := c.Request().Header.Get(echo.HeaderAuthorization)
			if auth != "" && !strings.HasPrefix(auth, jwtAuthScheme) {
				c.Request().Header.Set(echo.HeaderAuthorization,
					fmt.Sprintf("%s %s", jwtAuthScheme, auth))
			}
			return next(c)
		}
	}
}
