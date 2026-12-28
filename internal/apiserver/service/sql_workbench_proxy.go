package service

const (
	sqlWorkbenchProxyRootTarget      = "/"
	sqlWorkbenchProxyQueryRootTarget = "/?$1"
	sqlWorkbenchProxyChildTarget     = "/$1"
)

// sqlWorkbenchProxyRewrite strips the /odc_query prefix before forwarding to ODC.
// Echo matches Rewrite rules against RequestURI (path + query) with a trailing $.
// Without the ?* rule, GET /odc_query?foo=bar would keep the original path and ODC returns 404.
func sqlWorkbenchProxyRewrite() map[string]string {
	return map[string]string{
		sqlWorkbenchRootPath:        sqlWorkbenchProxyRootTarget,
		sqlWorkbenchRootPath + "?*": sqlWorkbenchProxyQueryRootTarget,
		sqlWorkbenchRootPath + "/*": sqlWorkbenchProxyChildTarget,
	}
}
