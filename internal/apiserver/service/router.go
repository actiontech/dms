package service

import (
	"fmt"
	"net/http"
	"strings"

	dmsMiddleware "github.com/actiontech/dms/internal/apiserver/middleware"
	"github.com/actiontech/dms/internal/dms/biz"
	dmsService "github.com/actiontech/dms/internal/dms/service"
	"github.com/actiontech/dms/internal/dms/storage"
	"github.com/actiontech/dms/internal/pkg/locale"
	"github.com/actiontech/dms/internal/pkg/utils"
	sqlWorkbenchService "github.com/actiontech/dms/internal/sql_workbench/service"
	dmsV1 "github.com/actiontech/dms/pkg/dms-common/api/dms/v1"
	dmsV2 "github.com/actiontech/dms/pkg/dms-common/api/dms/v2"
	"github.com/actiontech/dms/pkg/dms-common/api/jwt"
	"github.com/actiontech/dms/pkg/dms-common/i18nPkg"
	commonLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
	echojwt "github.com/labstack/echo-jwt/v4"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

func (s *APIServer) initRouter() error {
	s.echo.GET("/swagger/*", s.DMSController.SwaggerHandler, SwaggerMiddleWare)

	v1 := s.echo.Group(dmsV1.CurrentGroupVersion)
	if err := s.initRouterDMS(v1); err != nil {
		return err
	}
	v2 := s.echo.Group(dmsV2.CurrentGroupVersion)
	// DMS RESTful resource
	{
		{
			v1.GET("/dms/basic_info", s.DMSController.GetBasicInfo)
			v1.GET(biz.PersonalizationUrl, s.DMSController.GetStaticLogo)
			v1.POST("/dms/personalization", s.DMSController.Personalization)
			v1.GET("/dms/db_services/driver_options", s.DMSController.ListDBServiceDriverOption)
			v1.GET("/dms/db_services", s.DeprecatedBy(dmsV2.GroupV2))
			v1.GET("/dms/db_services/tips", s.DMSController.ListGlobalDBServicesTips)
		}
		{
			v2.GET("/dms/db_services", s.DMSController.ListGlobalDBServicesV2)
		}

		dmsProxyV1 := v1.Group(dmsV1.ProxyRouterGroup)
		dmsProxyV1.POST("", s.DMSController.RegisterDMSProxyTarget)

		dmsPluginV1 := v1.Group(dmsV1.PluginRouterGroup)
		dmsPluginV1.POST("", s.DMSController.RegisterDMSPlugin)

		dbServiceV1 := v1.Group(dmsV1.DBServiceRouterGroup)
		{
			dbServiceV1.POST("", s.DeprecatedBy(dmsV2.GroupV2))
			dbServiceV1.GET("", s.DMSController.ListDBServicesV2) // 兼容jet brain插件，临时开放v1接口
			dbServiceV1.GET("/tips", s.DMSController.ListDBServiceTips)
			dbServiceV1.DELETE("/:db_service_uid", s.DMSController.DelDBService)
			dbServiceV1.PUT("/:db_service_uid", s.DeprecatedBy(dmsV2.GroupV2))
			dbServiceV1.POST("/connection", s.DMSController.CheckDBServiceIsConnectable)
			dbServiceV1.POST("/:db_service_uid/connection", s.DMSController.CheckDBServiceIsConnectableById)
			dbServiceV1.POST("/connections", s.DMSController.CheckProjectDBServicesConnections)
			dbServiceV1.POST("/import_check", s.DeprecatedBy(dmsV2.GroupV2))
			dbServiceV1.POST("/import", s.DeprecatedBy(dmsV2.GroupV2))
		}

		dbServiceV2 := v2.Group(dmsV2.DBServiceRouterGroup)
		{
			dbServiceV2.POST("", s.DMSController.AddDBServiceV2)
			dbServiceV2.POST("/import_check", s.DMSController.ImportDBServicesOfOneProjectCheckV2)
			dbServiceV2.POST("/import", s.DMSController.ImportDBServicesOfOneProjectV2)
			dbServiceV2.PUT("/:db_service_uid", s.DMSController.UpdateDBServiceV2)
			dbServiceV2.GET("", s.DMSController.ListDBServicesV2)
		}
		environmentTagV1 := v1.Group(dmsV1.DBEnvironmentTagGroup)
		environmentTagV1.POST("", s.DMSController.CreateEnvironmentTag)
		environmentTagV1.GET("", s.DMSController.ListEnvironmentTags)
		environmentTagV1.PUT("/:environment_tag_uid", s.DMSController.UpdateEnvironmentTag)
		environmentTagV1.DELETE("/:environment_tag_uid", s.DMSController.DeleteEnvironmentTag)

		opsTypeV1 := v1.Group(dmsV1.OpsTypeRouterGroup)
		opsTypeV1.POST("", s.DMSController.CreateOpsType)
		opsTypeV1.GET("", s.DMSController.ListOpsTypes)
		opsTypeV1.PUT("/:ops_type_uid", s.DMSController.UpdateOpsType)
		opsTypeV1.DELETE("/:ops_type_uid", s.DMSController.DeleteOpsType)

		dbServiceSyncTaskV1 := v1.Group("/dms/db_service_sync_tasks")
		dbServiceSyncTaskV1.GET("/tips", s.DMSController.ListDBServiceSyncTaskTips)
		dbServiceSyncTaskV1.GET("", s.DMSController.ListDBServiceSyncTasks)
		dbServiceSyncTaskV1.POST("", s.DMSController.AddDBServiceSyncTask)
		dbServiceSyncTaskV1.GET("/:db_service_sync_task_uid", s.DMSController.GetDBServiceSyncTask)
		dbServiceSyncTaskV1.PUT("/:db_service_sync_task_uid", s.DMSController.UpdateDBServiceSyncTask)
		dbServiceSyncTaskV1.DELETE("/:db_service_sync_task_uid", s.DMSController.DeleteDBServiceSyncTask)
		dbServiceSyncTaskV1.POST("/:db_service_sync_task_uid/sync", s.DMSController.SyncDBServices)

		userV1 := v1.Group(dmsV1.UserRouterGroup)
		userV1.POST("", s.DMSController.AddUser, s.DMSController.DMS.GatewayUsecase.Broadcast())
		userV1.GET("", s.DMSController.ListUsers)
		userV1.GET("/:user_uid", s.DMSController.GetUser)
		userV1.DELETE("/:user_uid", s.DMSController.DelUser, s.DMSController.DMS.GatewayUsecase.Broadcast())
		userV1.PUT("/:user_uid", s.DMSController.UpdateUser, s.DMSController.DMS.GatewayUsecase.Broadcast())
		userV1.GET(dmsV1.GetUserOpPermissionRouterWithoutPrefix(":user_uid"), s.DMSController.GetUserOpPermission)
		userV1.PUT("", s.DMSController.UpdateCurrentUser, s.DMSController.DMS.GatewayUsecase.Broadcast())
		userV1.POST("/gen_token", s.DMSController.GenAccessToken)
		userV1.POST("/verify_user_login", s.DMSController.VerifyUserLogin)

		sessionv1 := v1.Group(dmsV1.SessionRouterGroup)
		sessionv1.POST("", s.DMSController.AddSession)
		sessionv1.GET("/user", s.DMSController.GetUserBySession)
		sessionv1.DELETE("", s.DMSController.DelSession)
		sessionv1.POST("/refresh", s.DMSController.RefreshSession)

		userGroupV1 := v1.Group("/dms/user_groups")
		userGroupV1.POST("", s.DMSController.AddUserGroup)
		userGroupV1.GET("", s.DMSController.ListUserGroups)
		userGroupV1.DELETE("/:user_group_uid", s.DMSController.DelUserGroup)
		userGroupV1.PUT("/:user_group_uid", s.DMSController.UpdateUserGroup)

		roleV1 := v1.Group("/dms/roles")
		roleV1.POST("", s.DMSController.AddRole)
		roleV1.GET("", s.DMSController.ListRoles)
		roleV1.DELETE("/:role_uid", s.DMSController.DelRole)
		roleV1.PUT("/:role_uid", s.DMSController.UpdateRole)

		memberV1 := v1.Group(dmsV1.MemberRouterGroup)
		memberV1.POST("", s.DMSController.AddMember)
		memberV1.GET("/tips", s.DMSController.ListMemberTips)
		memberV1.GET("", s.DMSController.ListMembers)
		memberV1.GET(dmsV1.MemberForInternalRouterSuffix, s.DMSController.ListMembersForInternal)
		memberV1.DELETE("/:member_uid", s.DMSController.DelMember)
		memberV1.PUT("/:member_uid", s.DMSController.UpdateMember)

		memberGroupV1 := v1.Group("/dms/projects/:project_uid/member_groups")
		memberGroupV1.GET("", s.DMSController.ListMemberGroups)
		memberGroupV1.GET("/tips", s.DMSController.ListMemberGroupTips)
		memberGroupV1.GET("/:member_group_uid", s.DMSController.GetMemberGroup)
		memberGroupV1.POST("", s.DMSController.AddMemberGroup)
		memberGroupV1.PUT("/:member_group_uid", s.DMSController.UpdateMemberGroup)
		memberGroupV1.DELETE("/:member_group_uid", s.DMSController.DeleteMemberGroup)

		opPermissionV1 := v1.Group("/dms/op_permissions")
		opPermissionV1.GET("", s.DMSController.ListOpPermissions)

		projectV1 := v1.Group(dmsV2.ProjectRouterGroup)
		projectV1.GET("", s.DMSController.ListProjectsV2) // 兼容jet brain插件，临时开放v1接口
		projectV1.POST("", s.DeprecatedBy(dmsV2.GroupV2))
		projectV1.DELETE("/:project_uid", s.DMSController.DelProject)
		projectV1.PUT("/:project_uid", s.DeprecatedBy(dmsV2.GroupV2))
		projectV1.PUT("/:project_uid/archive", s.DMSController.ArchiveProject)
		projectV1.PUT("/:project_uid/unarchive", s.DMSController.UnarchiveProject)
		projectV1.POST("/import", s.DeprecatedBy(dmsV2.GroupV2))
		projectV1.GET("/import_template", s.DMSController.GetImportProjectsTemplate)
		projectV1.POST("/preview_import", s.DeprecatedBy(dmsV2.GroupV2))
		projectV1.GET("/export", s.DMSController.ExportProjects)
		projectV1.GET("/tips", s.DMSController.GetProjectTips)
		projectV1.GET("/import_db_services_template", s.DMSController.GetImportDBServicesTemplate)
		projectV1.POST("/import_db_services_check", s.DeprecatedBy(dmsV2.GroupV2))
		projectV1.POST("/import_db_services", s.DeprecatedBy(dmsV2.GroupV2))
		projectV1.POST("/db_services_connection", s.DeprecatedBy(dmsV2.GroupV2))
		projectV1.POST("/check_db_services_privileges", s.DMSController.CheckDBServicesPrivileges)
		projectV1.POST("/db_services_connections", s.DMSController.CheckGlobalDBServicesConnections)
		projectV1.POST("/business_tags", s.DMSController.CreateBusinessTag)
		projectV1.GET("/business_tags", s.DMSController.ListBusinessTags)
		projectV1.PUT("/business_tags/:business_tag_uid", s.DMSController.UpdateBusinessTag)
		projectV1.DELETE("/business_tags/:business_tag_uid", s.DMSController.DeleteBusinessTag)

		resourceOverviewV1 := v1.Group("/dms/resource_overview")
		resourceOverviewV1.GET("/statistics", s.DMSController.GetResourceOverviewStatistics)
		resourceOverviewV1.GET("/resource_type_distribution", s.DMSController.GetResourceOverviewResourceTypeDistribution)
		resourceOverviewV1.GET("/topology", s.DMSController.GetResourceOverviewTopology)
		resourceOverviewV1.GET("/resource_list", s.DMSController.GetResourceOverviewResourceList)
		resourceOverviewV1.GET("/download", s.DMSController.DownloadResourceOverviewList)

		userActivityV1 := v1.Group("/dms/statistic/user_activity")
		userActivityV1.GET("/summary", s.DMSController.GetUserActivitySummary)
		userActivityV1.GET("/daily_trend", s.DMSController.ListUserActivityDailyTrend)
		userActivityV1.GET("/module_distribution", s.DMSController.ListUserActivityModuleDistribution)
		userActivityV1.GET("/hourly_distribution", s.DMSController.ListUserActivityHourlyDistribution)
		userActivityV1.GET("/users", s.DMSController.ListUserActivityUsers)

		// oauth2 interface does not require login authentication
		oauth2V1 := v1.Group("/dms/oauth2")
		oauth2V1.GET("/tips", s.DMSController.GetOauth2Tips)
		oauth2V1.GET("/link", s.DMSController.Oauth2LinkOrCallback)
		oauth2V1.GET("/callback", s.DMSController.Oauth2LinkOrCallback)
		oauth2V1.POST("/user/bind", s.DMSController.BindOauth2User)
		oauth2V1.POST(biz.BackChannelLogoutUri, s.DMSController.BackChannelLogout)

		// company notice
		companyNoticeV1 := v1.Group("/dms/company_notice")
		companyNoticeV1.GET("", s.DMSController.GetCompanyNotice)
		companyNoticeV1.PATCH("", s.DMSController.UpdateCompanyNotice) /* TODO AdminUserAllowed()*/

		configurationV1 := v1.Group("/dms/configurations")
		configurationV1.GET("/login/tips", s.DMSController.GetLoginTips)
		configurationV1.PATCH("/login", s.DMSController.UpdateLoginConfiguration)       /* TODO AdminUserAllowed()*/
		configurationV1.GET("/oauth2", s.DMSController.GetOauth2Configuration)          /* TODO AdminUserAllowed()*/
		configurationV1.PATCH("/oauth2", s.DMSController.UpdateOauth2Configuration)     /* TODO AdminUserAllowed()*/
		configurationV1.GET("/ldap", s.DMSController.GetLDAPConfiguration)              /* TODO AdminUserAllowed()*/
		configurationV1.PATCH("/ldap", s.DMSController.UpdateLDAPConfiguration)         /* TODO AdminUserAllowed()*/
		configurationV1.GET("/smtp", s.DMSController.GetSMTPConfiguration)              /* TODO AdminUserAllowed()*/
		configurationV1.PATCH("/smtp", s.DMSController.UpdateSMTPConfiguration)         /* TODO AdminUserAllowed()*/
		configurationV1.POST("/smtp/test", s.DMSController.TestSMTPConfiguration)       /* TODO AdminUserAllowed()*/
		configurationV1.GET("/wechat", s.DMSController.GetWeChatConfiguration)          /* TODO AdminUserAllowed()*/
		configurationV1.PATCH("/wechat", s.DMSController.UpdateWeChatConfiguration)     /* TODO AdminUserAllowed()*/
		configurationV1.POST("/wechat/test", s.DMSController.TestWeChatConfiguration)   /* TODO AdminUserAllowed()*/
		configurationV1.GET("/feishu", s.DMSController.GetFeishuConfiguration)          /* TODO AdminUserAllowed()*/
		configurationV1.PATCH("/feishu", s.DMSController.UpdateFeishuConfiguration)     /* TODO AdminUserAllowed()*/
		configurationV1.POST("/feishu/test", s.DMSController.TestFeishuConfig)          /* TODO AdminUserAllowed()*/
		configurationV1.GET("/webhook", s.DMSController.GetWebHookConfiguration)        /* TODO AdminUserAllowed()*/
		configurationV1.PATCH("/webhook", s.DMSController.UpdateWebHookConfiguration)   /* TODO AdminUserAllowed()*/
		configurationV1.POST("/webhook/test", s.DMSController.TestWebHookConfiguration) /* TODO AdminUserAllowed()*/
		configurationV1.GET("/sql_query", s.SqlWorkbenchController.GetSQLQueryConfiguration)
		configurationV1.GET("/sms", s.DMSController.GetSmsConfiguration) /* TODO AdminUserAllowed()*/
		configurationV1.POST("/sms/test", s.DMSController.TestSmsConfiguration)
		configurationV1.PATCH("/sms", s.DMSController.UpdateSmsConfiguration)
		configurationV1.POST("/sms/send_code", s.DMSController.SendSmsCode)
		configurationV1.POST("/sms/verify_code", s.DMSController.VerifySmsCode)

		configurationV1.GET("/license", s.DMSController.GetLicense)                       /* TODO AdminUserAllowed()*/
		configurationV1.POST("/license", s.DMSController.SetLicense)                      /* TODO AdminUserAllowed()*/
		configurationV1.GET("/license/info", s.DMSController.GetLicenseInfo)              /* TODO AdminUserAllowed()*/
		configurationV1.POST("/license/check", s.DMSController.CheckLicense)              /* TODO AdminUserAllowed()*/
		configurationV1.GET("/license/usage", s.DMSController.GetLicenseUsage)            /* TODO AdminUserAllowed()*/
		configurationV1.GET("/system_variables", s.DMSController.GetSystemVariables)      /* TODO AdminUserAllowed()*/
		configurationV1.PATCH("/system_variables", s.DMSController.UpdateSystemVariables) /* TODO AdminUserAllowed()*/
		configurationV1.GET("/access_restriction", s.DMSController.GetAccessRestriction)
		configurationV1.PATCH("/access_restriction", s.DMSController.UpdateAccessRestriction)
		configurationV1.POST("/access_restriction/rules", s.DMSController.CreateAccessWhitelistRule)
		configurationV1.PUT("/access_restriction/rules/:rule_uid", s.DMSController.UpdateAccessWhitelistRule)
		configurationV1.DELETE("/access_restriction/rules/:rule_uid", s.DMSController.DeleteAccessWhitelistRule)
		configurationV1.GET("/access_restriction/client_ip", s.DMSController.GetAccessRestrictionClientIP)
		// notify
		notificationV1 := v1.Group(dmsV1.NotificationRouterGroup)
		notificationV1.POST("", s.DMSController.Notify) /* TODO AdminUserAllowed()*/
		// webhook
		webhookV1 := v1.Group(dmsV1.WebHookRouterGroup)
		webhookV1.POST("", s.DMSController.WebHookSendMessage) /* TODO AdminUserAllowed()*/

		dataExportWorkflowsV1 := v1.Group("/dms/projects/:project_uid/data_export_workflows")
		dataExportWorkflowsV1.POST("", s.DMSController.AddDataExportWorkflow)
		dataExportWorkflowsV1.GET("", s.DMSController.ListDataExportWorkflows)
		// 只读引用检查：供 SQLE 在跨库成本过高时查询本地冗余引用；软删模板不影响已建工单流转
		dataExportWorkflowsV1.GET("/workflow_template_used", s.DMSController.CheckDataExportWorkflowTemplateUsed)
		dataExportWorkflowsV1.GET("/:data_export_workflow_uid", s.DMSController.GetDataExportWorkflow)
		dataExportWorkflowsV1.POST("/:data_export_workflow_uid/approve", s.DMSController.ApproveDataExportWorkflow)
		dataExportWorkflowsV1.POST("/:data_export_workflow_uid/reject", s.DMSController.RejectDataExportWorkflow)
		dataExportWorkflowsV1.POST("/:data_export_workflow_uid/export", s.DMSController.ExportDataExportWorkflow)
		dataExportWorkflowsV1.GET("/:data_export_workflow_uid/original-export/download", s.DMSController.DownloadOriginalDataExportWorkflow)
		dataExportWorkflowsV1.POST("/cancel", s.DMSController.CancelDataExportWorkflow)

		// 内部接口，仅允许sys用户访问
		dataExportWorkflowsDashboardV1 := v1.Group("/dms/dashboard/data_export_workflows")
		dataExportWorkflowsDashboardV1.GET("", s.DMSController.GetGlobalDataExportWorkflows)

		allDataExportWorkflowsV1 := v1.Group("/dms/projects/data_export_workflows")
		allDataExportWorkflowsV1.GET("", s.DMSController.ListAllDataExportWorkflows)

		dataExportTaskV1 := v1.Group("/dms/projects/:project_uid/data_export_tasks")
		dataExportTaskV1.POST("", s.DMSController.AddDataExportTask)
		dataExportTaskV1.GET("", s.DMSController.BatchGetDataExportTask)
		dataExportTaskV1.GET("/:data_export_task_uid/data_export_task_sqls", s.DMSController.ListDataExportTaskSQLs)
		dataExportTaskV1.GET("/:data_export_task_uid/data_export_task_sqls/download", s.DMSController.DownloadDataExportTaskSQLs)
		dataExportTaskV1.GET("/:data_export_task_uid/download", s.DMSController.DownloadDataExportTask)

		cbOperationLogsV1 := v1.Group("/dms/projects/:project_uid/cb_operation_logs")
		cbOperationLogsV1.GET("", s.DMSController.ListCBOperationLogs)
		cbOperationLogsV1.GET("/export", s.DMSController.ExportCBOperationLogs)
		cbOperationLogsV1.GET("/tips", s.DMSController.GetCBOperationLogTips)

		operationRecordV1 := v1.Group("/dms/operation_records")
		operationRecordV1.POST("", s.DMSController.AddOperationRecord)
		operationRecordV1.GET("", s.DMSController.GetOperationRecordList)
		operationRecordV1.GET("/exports", s.DMSController.ExportOperationRecordList)

		gatewayV1 := v1.Group("/dms/gateways")

		gatewayV1.POST("", s.DMSController.AddGateway)
		gatewayV1.DELETE("/:gateway_id", s.DMSController.DeleteGateway)
		gatewayV1.PUT("/:gateway_id", s.DMSController.UpdateGateway)
		gatewayV1.GET("/:gateway_id", s.DMSController.GetGateway)
		gatewayV1.GET("", s.DMSController.ListGateways)
		gatewayV1.GET("/tips", s.DMSController.GetGatewayTips)
		gatewayV1.PUT("/", s.DMSController.SyncGateways, s.DMSController.DMS.GatewayUsecase.Broadcast())

		if s.SqlWorkbenchController.CloudbeaverService.CloudbeaverUsecase.IsCloudbeaverConfigured() {
			cloudbeaverV1 := s.echo.Group(s.SqlWorkbenchController.CloudbeaverService.CloudbeaverUsecase.GetRootUri())
			targets, err := s.SqlWorkbenchController.CloudbeaverService.ProxyUsecase.GetCloudbeaverProxyTarget()
			if err != nil {
				return err
			}

			cloudbeaverV1.Use(s.SqlWorkbenchController.CloudbeaverService.CloudbeaverUsecase.Login())
			cloudbeaverV1.Use(s.SqlWorkbenchController.CloudbeaverService.CloudbeaverUsecase.GraphQLDistributor())
			cloudbeaverV1.Use(middleware.ProxyWithConfig(middleware.ProxyConfig{
				Skipper:  middleware.DefaultSkipper,
				Balancer: middleware.NewRandomBalancer(targets),
			}))
		}

		if s.SqlWorkbenchController.SqlWorkbenchService.IsConfigured() {
			sqlWorkbenchV1 := s.echo.Group(s.SqlWorkbenchController.SqlWorkbenchService.GetRootUri())
			targets, err := s.SqlWorkbenchController.SqlWorkbenchService.GetOdcProxyTarget()
			if err != nil {
				return err
			}

			sqlWorkbenchV1.Use(s.SqlWorkbenchController.SqlWorkbenchService.Login())

			// 添加数据脱敏中间件
			sqlWorkbenchV1.Use(sqlWorkbenchService.GetDataMaskingMiddleware(sqlWorkbenchService.DataMaskingMiddlewareConfig{
				SqlResultMasker:          s.SqlWorkbenchController.SqlWorkbenchService.GetSqlResultMasker(),
				DBServiceUsecase:         s.DMSController.DMS.DBServiceUsecase,
				SqlWorkbenchService:      s.SqlWorkbenchController.SqlWorkbenchService,
				UnmaskingWorkflowUsecase: s.DMSController.DMS.UnmaskingWorkflowUsecase,
			}))

			// 添加查看原文 SQL 替换中间件
			sqlWorkbenchV1.Use(sqlWorkbenchService.GetUnmaskingWorkflowMiddleware(sqlWorkbenchService.DataMaskingMiddlewareConfig{
				DBServiceUsecase:         s.DMSController.DMS.DBServiceUsecase,
				SqlWorkbenchService:      s.SqlWorkbenchController.SqlWorkbenchService,
				UnmaskingWorkflowUsecase: s.DMSController.DMS.UnmaskingWorkflowUsecase,
			}))

			// 添加操作日志记录中间件
			sqlWorkbenchV1.Use(sqlWorkbenchService.GetOperationLogBodyDumpMiddleware(sqlWorkbenchService.OperationLogMiddlewareConfig{
				CbOperationLogUsecase: s.DMSController.DMS.CbOperationLogUsecase,
				DBServiceUsecase:      s.DMSController.DMS.DBServiceUsecase,
				SqlWorkbenchService:   s.SqlWorkbenchController.SqlWorkbenchService,
			}))

			sqlWorkbenchV1.Use(sqlWorkbenchService.GetPrivilegeDeniedMiddleware(sqlWorkbenchService.PrivilegeDeniedMiddlewareConfig{
				SqlWorkbenchService: s.SqlWorkbenchController.SqlWorkbenchService,
			}))

			sqlWorkbenchV1.Use(s.SqlWorkbenchController.SqlWorkbenchService.AuditMiddleware())
			sqlWorkbenchV1.Use(middleware.ProxyWithConfig(middleware.ProxyConfig{
				Skipper:  middleware.DefaultSkipper,
				Balancer: middleware.NewRandomBalancer(targets),
				Rewrite: map[string]string{
					"/odc_query":   "/",
					"/odc_query/*": "/$1",
				},
			}))
		}
	}

	{
		projectV2 := v2.Group(dmsV2.ProjectRouterGroup)
		projectV2.POST("", s.DMSController.AddProjectV2)
		projectV2.GET("", s.DMSController.ListProjectsV2)
		projectV2.PUT("/:project_uid", s.DMSController.UpdateProjectV2)
		projectV2.POST("/import", s.DMSController.ImportProjectsV2)
		projectV2.POST("/preview_import", s.DMSController.PreviewImportProjectsV2)
		projectV2.POST("/import_db_services_check", s.DMSController.ImportDBServicesOfProjectsCheckV2)
		projectV2.POST("/import_db_services", s.DMSController.ImportDBServicesOfProjectsV2)
	}
	return nil
}

func SwaggerMiddleWare(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		// swagger 请求分为两种,一种是swagger html页面请求,一种是swagger json请求. eg:
		// swagger/index.html 获取html
		// swagger/dms/doc.yaml 获取json
		hasPkPrefix := strings.HasPrefix(c.Request().RequestURI, "/swagger/index.html?urls.primaryName=")
		if hasPkPrefix {
			// 为了避免404
			c.Request().RequestURI = "/swagger/index.html"
		}

		return next(c)
	}
}

// 解码 Gzip 数据
func decodeGzip(data []byte) string {
	gzipBytes, err := utils.DecodeGzipBytes(data)
	if err != nil {
		return fmt.Sprintf("Gzip decode error: %v", err)
	}
	return string(gzipBytes)
}

const (
	gzipSkipSqlePathPrefix      = "/sqle/v"
	gzipSkipProvisionPathPrefix = "/provision/v"
	gzipSkipCloudbeaverRootPath = "/sql_query"
	gzipSkipOdcQueryRootPath    = "/odc_query"
)

func isExactPathOrSubPath(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

// gzipSkipper skips DMS gzip on reverse-proxy paths to avoid double compression.
func (s *APIServer) gzipSkipper(c echo.Context) bool {
	path := c.Request().URL.Path
	if isExactPathOrSubPath(path, gzipSkipOdcQueryRootPath) {
		return true
	}
	if isExactPathOrSubPath(path, gzipSkipCloudbeaverRootPath) {
		return true
	}
	if strings.HasPrefix(path, gzipSkipSqlePathPrefix) || strings.HasPrefix(path, gzipSkipProvisionPathPrefix) {
		return true
	}
	if s != nil && s.DMSController != nil && s.DMSController.DMS != nil {
		if proxyUsecase := s.DMSController.DMS.DmsProxyUsecase; proxyUsecase != nil && !proxyUsecase.Skipper(c) {
			return true
		}
		if gatewayUsecase := s.DMSController.DMS.GatewayUsecase; gatewayUsecase != nil && !gatewayUsecase.Skipper(c) {
			return true
		}
	}
	return false
}

func (s *APIServer) installMiddleware() error {
	allowedMethods := []string{"GET", "POST", "PUT", "DELETE", "PATCH"}
	s.echo.Use(func(allowedMethods []string) echo.MiddlewareFunc {
		methodSet := make(map[string]struct{})
		for _, m := range allowedMethods {
			methodSet[strings.ToUpper(m)] = struct{}{}
		}

		return func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				if _, ok := methodSet[strings.ToUpper(c.Request().Method)]; !ok {
					return echo.NewHTTPError(http.StatusMethodNotAllowed, "Method not allowed")
				}
				return next(c)
			}
		}
	}(allowedMethods))

	// Access restriction: early global gate (before JWT). Order: register never-block → off allow → registered IP → whitelist → 403.
	s.echo.Use(dmsMiddleware.AccessRestriction(s.DMSController.DMS.AccessRestrictionUsecase, s.DMSController.DMS.DmsProxyUsecase))

	var skipJWTPaths = []string{
		dmsV1.SessionRouterGroup,
		"/v1/dms/sessions/refresh",
		"/v1/dms/oauth2",
		"/v1/dms/configurations/login/tips",
		"/v1/dms/personalization/logo",
		"/v1/dms/configurations/license",
		"/v1/dms/users/verify_user_login",
		"/v1/dms/configurations/sms/send_code",
		"/v1/dms/configurations/sms/verify_code",
		"/v1/dms/basic_info",
	}
	var notSkipJWTPaths = []string{
		sqlWorkbenchService.SQL_WORKBENCH_URL,
	}
	s.echo.Use(dmsMiddleware.JWTTokenAdapter(), echojwt.WithConfig(echojwt.Config{
		Skipper: middleware.Skipper(func(c echo.Context) bool {
			uri := c.Request().RequestURI
			for _, skipPath := range skipJWTPaths {
				if strings.HasSuffix(uri, skipPath) || strings.HasPrefix(uri, skipPath) {
					return true
				}
			}
			for _, notSkipPath := range notSkipJWTPaths {
				if strings.HasSuffix(uri, notSkipPath) || strings.HasPrefix(uri, notSkipPath) {
					return false
				}
			}
			// Non-DMS component's own uri
			return !(strings.HasPrefix(uri, dmsV1.CurrentGroupVersion) || strings.HasPrefix(uri, dmsV2.CurrentGroupVersion))
		}),
		SigningKey:  dmsV1.JwtSigningKey,
		TokenLookup: "cookie:dms-token,header:Authorization:Bearer ", // tell the middleware where to get token: from cookie and header,
	}))
	s.echo.Use(s.DMSController.DMS.AuthLoginSessionUsecase.CheckSingleActiveSession(biz.GatewayForwardedHeader))
	s.echo.Use(s.DMSController.DMS.Oauth2ConfigurationUsecase.CheckBackChannelLogoutEvent())
	// middleware gateway
	s.echo.Use(middleware.ProxyWithConfig(middleware.ProxyConfig{
		Skipper:  s.DMSController.DMS.GatewayUsecase.Skipper,
		Balancer: s.DMSController.DMS.GatewayUsecase,
	}))

	// Middleware
	s.echo.Use(middleware.BodyDumpWithConfig(middleware.BodyDumpConfig{
		Skipper: func(c echo.Context) bool {
			return !strings.HasPrefix(c.Request().RequestURI, dmsV1.GroupV1)
		},
		Handler: func(context echo.Context, req []byte, reply []byte) {
			userUid, _ := jwt.GetUserUidStrFromContext(context)

			// 将请求转为字符串
			reqStr := string(req)
			// 尝试解码 reply（gzip 格式）
			var replyStr string
			if utils.IsGzip(reply) {
				replyStr = decodeGzip(reply)
			} else {
				replyStr = string(reply)
			}

			commonLog.NewHelper(s.logger).Log(
				commonLog.LevelDebug,
				"middleware.uri", context.Request().RequestURI,
				"user_id", userUid,
				"req", reqStr, // 输出处理后的请求数据
				"reply", replyStr, // 输出处理后的响应数据
			)
		},
	}))

	s.echo.Use(middleware.GzipWithConfig(middleware.GzipConfig{
		Skipper: s.gzipSkipper,
		Level:   5,
	}))

	s.echo.Use(middleware.StaticWithConfig(middleware.StaticConfig{
		Skipper: middleware.Skipper(func(c echo.Context) bool {
			// 必须先跳过 /odc_query，避免 DMS 自身的 static fallback 把
			// `/odc_query/`、`/odc_query/index.html` 等子路径返回为 DMS index.html，
			// 导致 ODC SQL 工作台跳转被截获。无尾斜杠的 /odc_query 由 Group route
			// 直接走 ProxyConfig 代理到 ODC 8989，本 Skipper 不影响。
			if strings.HasPrefix(c.Request().URL.Path, s.SqlWorkbenchController.SqlWorkbenchService.GetRootUri()) {
				return true
			}
			if strings.HasPrefix(c.Request().URL.Path, s.SqlWorkbenchController.CloudbeaverService.CloudbeaverUsecase.GetRootUri()) {
				return true
			}
			if strings.HasPrefix(c.Request().URL.Path, "/provision/v") ||
				strings.HasPrefix(c.Request().URL.Path, "/sqle/v") {
				return true
			}

			return strings.Contains(c.Request().URL.Path, "/swagger")
		}),
		Root:   "static",
		Index:  "index.html",
		HTML5:  true,
		Browse: false,
	}))
	s.echo.Match(allowedMethods, "", echo.NotFoundHandler)
	s.echo.Match(allowedMethods, "/*", echo.NotFoundHandler)

	s.echo.Use(dmsMiddleware.LicenseAdapter(s.DMSController.DMS.LicenseUsecase))

	s.echo.Use(s.DMSController.DMS.AuthAccessTokenUseCase.CheckLatestAccessToken())

	s.echo.Use(dmsMiddleware.UserActivityMiddleware(s.DMSController.DMS))

	s.echo.Use(middleware.ProxyWithConfig(middleware.ProxyConfig{
		Skipper:  s.DMSController.DMS.DmsProxyUsecase.GetEchoProxySkipper(),
		Balancer: s.DMSController.DMS.DmsProxyUsecase.GetEchoProxyBalancer(),
		Rewrite:  s.DMSController.DMS.DmsProxyUsecase.GetEchoProxyRewrite(),
	}))

	s.echo.Use(locale.Bundle.EchoMiddlewareByCustomFunc(
		s.DMSController.DMS.UserUsecase.GetUserLanguageByEchoCtx,
		i18nPkg.GetLangByAcceptLanguage,
	))

	s.echo.Use(dmsMiddleware.OperationRecordMiddleware(s.DMSController.DMS))

	return nil
}

func (s *APIServer) installController() error {
	sqlWorkbenchController, err := NewSqlWorkbenchController(s.logger, s.opts)
	if nil != err {
		return fmt.Errorf("failed to create SqlWorkbenchController: %v", err)
	}

	DMSController, err := NewDMSController(s.logger, s.opts, sqlWorkbenchController.CloudbeaverService)
	if nil != err {
		return fmt.Errorf("failed to create DMSController: %v", err)
	}

	s.DMSController = DMSController
	s.SqlWorkbenchController = sqlWorkbenchController

	// 初始化 SQL Workbench 脱敏组件，与 DMS 共用同一套存储配置
	st, err := storage.NewStorage(s.logger, &storage.StorageConfig{
		User:        s.opts.ServiceOpts.Database.UserName,
		Password:    s.opts.ServiceOpts.Database.Password,
		Host:        s.opts.ServiceOpts.Database.Host,
		Port:        s.opts.ServiceOpts.Database.Port,
		Schema:      s.opts.ServiceOpts.Database.Database,
		Debug:       s.opts.ServiceOpts.Database.Debug,
		AutoMigrate: s.opts.ServiceOpts.Database.AutoMigrate,
	})
	if err != nil {
		return fmt.Errorf("failed to initialize storage for masker: %v", err)
	}
	masker, err := dmsService.NewSQLWorkbenchSQLResultMasker(s.logger, st)
	if err != nil {
		return fmt.Errorf("failed to create sql result masker: %v", err)
	}
	s.SqlWorkbenchController.SqlWorkbenchService.SetSqlResultMasker(masker)

	// 策略 B：DMS 删用户时清理 SqlWorkbench 缓存/会话并禁用 ODC 对应用户
	s.DMSController.DMS.UserUsecase.SetSqlWorkbenchLifecycle(s.SqlWorkbenchController.SqlWorkbenchService)
	// 数据源增删改后失效 ODC 会话，下次进入工作台重新同步列表
	s.DMSController.DMS.DBServiceUsecase.SetSqlWorkbenchDatasourceSync(s.SqlWorkbenchController.SqlWorkbenchService)

	// s.AuthController.RegisterPlugin(s.DMSController.GetRegisterPluginFn())
	return nil
}

func (s *APIServer) Shutdown() error {
	if err := s.echo.Close(); nil != err {
		return fmt.Errorf("failed to close echo: %v", err)
	}
	if err := s.DMSController.shutdownCallback(); nil != err {
		return fmt.Errorf("failed to shutdown dmsController: %v", err)
	}
	return nil
}

// DeprecatedBy is a controller used to mark deprecated and used to replace the original controller.
func (s *APIServer) DeprecatedBy(version string) func(echo.Context) error {
	return func(ctx echo.Context) error {
		return echo.NewHTTPError(http.StatusForbidden, fmt.Sprintf(
			"the API has been deprecated, please using the %s version", version))
	}
}
