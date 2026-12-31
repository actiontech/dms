package sql_workbench

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/actiontech/dms/internal/pkg/cloudbeaver"
	"github.com/actiontech/dms/internal/pkg/utils"

	dmsV1 "github.com/actiontech/dms/api/dms/service/v1"
	"github.com/actiontech/dms/internal/apiserver/conf"
	"github.com/actiontech/dms/internal/dms/biz"
	pkgConst "github.com/actiontech/dms/internal/dms/pkg/constant"
	"github.com/actiontech/dms/internal/dms/storage"
	dbmodel "github.com/actiontech/dms/internal/dms/storage/model"
	"github.com/actiontech/dms/internal/pkg/locale"
	"github.com/actiontech/dms/internal/sql_workbench/client"
	config "github.com/actiontech/dms/internal/sql_workbench/config"
	"github.com/actiontech/dms/internal/sql_workbench/sqlresultmasker"
	"github.com/actiontech/dms/pkg/dms-common/api/jwt"
	"github.com/actiontech/dms/pkg/dms-common/i18nPkg"
	_const "github.com/actiontech/dms/pkg/dms-common/pkg/const"
	pkgHttp "github.com/actiontech/dms/pkg/dms-common/pkg/http"
	utilLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
	pkgRand "github.com/actiontech/dms/pkg/rand"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"golang.org/x/text/language"
)

const SQL_WORKBENCH_URL = "/odc_query"
const SQL_WORKBENCH_PREFIX = "DMS-"
const SQL_WORKBENCH_DEFAULT_PASSWORD = "DMS123__"
const SQL_WORKBENCH_REAL_PASSWORD = "DMS123__@"
const INDIVIDUAL_SPACE = 4

// ODC 会话相关的 cookie 名称
const (
	ODCSessionCookieName   = "JSESSIONID"
	ODCXsrfTokenCookieName = "XSRF-TOKEN"
)

// odcSession ODC 会话缓存结构
type odcSession struct {
	dmsToken   string
	jsessionID string
	xsrfToken  string
}

var (
	dmsUserIdODCSessionMap = make(map[string]odcSession)
	odcSessionMutex        = &sync.Mutex{}
	odcSessionGeneration   uint64
	ensureUserLocks        sync.Map // accountName -> *sync.Mutex，串行化同账号 ensure，避免并发重置密码
)

func lockEnsureSqlWorkbenchUser(accountName string) func() {
	v, _ := ensureUserLocks.LoadOrStore(accountName, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// generateSqlWorkbenchUsername 生成 SQL Workbench 用户名
func (s *SqlWorkbenchService) generateSqlWorkbenchUsername(dmsUserName string) string {
	return SQL_WORKBENCH_PREFIX + dmsUserName
}

// TempDBAccount 临时数据库账号
type TempDBAccount struct {
	DBAccountUid string            `json:"db_account_uid"`
	AccountInfo  AccountInfo       `json:"account_info"`
	Explanation  string            `json:"explanation"`
	ExpiredTime  string            `json:"expired_time"`
	DbService    dmsV1.UidWithName `json:"db_service"`
}

// AccountInfo 账号信息
type AccountInfo struct {
	User     string `json:"user"`
	Hostname string `json:"hostname"`
	Password string `json:"password"`
}

// ListDBAccountReply 数据库账号列表响应
type ListDBAccountReply struct {
	Data    []*TempDBAccount `json:"data"`
	Code    int              `json:"code"`
	Message string           `json:"message"`
}

type SqlWorkbenchService struct {
	cfg                        *config.SqlWorkbenchOpts
	log                        *utilLog.Helper
	client                     *client.SqlWorkbenchClient
	userUsecase                *biz.UserUsecase
	dbServiceUsecase           *biz.DBServiceUsecase
	projectUsecase             *biz.ProjectUsecase
	opPermissionVerifyUsecase  *biz.OpPermissionVerifyUsecase
	sqlWorkbenchUserRepo       biz.SqlWorkbenchUserRepo
	sqlWorkbenchDatasourceRepo biz.SqlWorkbenchDatasourceRepo
	proxyTargetRepo            biz.ProxyTargetRepo
	cbOperationLogUsecase      *biz.CbOperationLogUsecase
	maintenanceTimeUsecase     *biz.MaintenanceTimeUsecase
	sqlResultMasker            sqlresultmasker.SQLResultMasker
}

func (sqlWorkbenchService *SqlWorkbenchService) SetSqlResultMasker(masker sqlresultmasker.SQLResultMasker) {
	sqlWorkbenchService.sqlResultMasker = masker
}

func (sqlWorkbenchService *SqlWorkbenchService) GetSqlResultMasker() sqlresultmasker.SQLResultMasker {
	return sqlWorkbenchService.sqlResultMasker
}

func NewAndInitSqlWorkbenchService(logger utilLog.Logger, opts *conf.DMSOptions) (*SqlWorkbenchService, error) {
	var sqlWorkbenchClient *client.SqlWorkbenchClient
	if opts.SqlWorkBenchOpts != nil {
		sqlWorkbenchClient = client.NewSqlWorkbenchClient(opts.SqlWorkBenchOpts, logger)
	}

	// 初始化存储层
	st, err := storage.NewStorage(logger, &storage.StorageConfig{
		User:        opts.ServiceOpts.Database.UserName,
		Password:    opts.ServiceOpts.Database.Password,
		Host:        opts.ServiceOpts.Database.Host,
		Port:        opts.ServiceOpts.Database.Port,
		Schema:      opts.ServiceOpts.Database.Database,
		Debug:       opts.ServiceOpts.Database.Debug,
		AutoMigrate: opts.ServiceOpts.Database.AutoMigrate,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to initialize storage: %v", err)
	}

	// 初始化事务生成器
	tx := storage.NewTXGenerator()

	// 初始化基础存储层
	userRepo := storage.NewUserRepo(logger, st)
	opPermissionVerifyRepo := storage.NewOpPermissionVerifyRepo(logger, st)
	opPermissionVerifyUsecase := biz.NewOpPermissionVerifyUsecase(logger, tx, opPermissionVerifyRepo, userRepo)

	// 初始化用户相关
	userGroupRepo := storage.NewUserGroupRepo(logger, st)
	pluginRepo := storage.NewPluginRepo(logger, st)
	pluginUsecase, err := biz.NewDMSPluginUsecase(logger, pluginRepo)
	if err != nil {
		return nil, fmt.Errorf("failed to new dms plugin usecase: %v", err)
	}

	opPermissionRepo := storage.NewOpPermissionRepo(logger, st)
	opPermissionUsecase := biz.NewOpPermissionUsecase(logger, tx, opPermissionRepo, pluginUsecase)

	cloudbeaverRepo := storage.NewCloudbeaverRepo(logger, st)
	loginConfigurationRepo := storage.NewLoginConfigurationRepo(logger, st)
	loginConfigurationUsecase := biz.NewLoginConfigurationUsecase(logger, tx, loginConfigurationRepo)

	ldapConfigurationRepo := storage.NewLDAPConfigurationRepo(logger, st)
	ldapConfigurationUsecase := biz.NewLDAPConfigurationUsecase(logger, tx, ldapConfigurationRepo)

	userUsecase := biz.NewUserUsecase(logger, tx, userRepo, userGroupRepo, pluginUsecase, opPermissionUsecase, opPermissionVerifyUsecase, loginConfigurationUsecase, ldapConfigurationUsecase, cloudbeaverRepo, nil)

	// 初始化项目相关
	memberUsecase := &biz.MemberUsecase{}
	environmentTagUsecase := biz.EnvironmentTagUsecase{}
	opsTypeUsecase := biz.OpsTypeUsecase{}
	businessTagUsecase := biz.NewBusinessTagUsecase(storage.NewBusinessTagRepo(logger, st), logger)
	projectRepo := storage.NewProjectRepo(logger, st)
	projectUsecase := biz.NewProjectUsecase(logger, tx, projectRepo, memberUsecase, opPermissionVerifyUsecase, pluginUsecase, businessTagUsecase, &environmentTagUsecase, &opsTypeUsecase)

	// 初始化数据源相关
	dbServiceRepo := storage.NewDBServiceRepo(logger, st)
	environmentTagUsecase = *biz.NewEnvironmentTagUsecase(storage.NewEnvironmentTagRepo(logger, st), logger, projectUsecase, opPermissionVerifyUsecase)
	opsTypeUsecase = *biz.NewOpsTypeUsecase(storage.NewOpsTypeRepo(logger, st), logger, projectUsecase, opPermissionVerifyUsecase)
	proxyTargetRepo := storage.NewProxyTargetRepo(logger, st)
	discoveryTaskRepo := storage.NewSensitiveDataDiscoveryTaskRepo(logger, st)
	dbServiceUsecase := biz.NewDBServiceUsecase(logger, dbServiceRepo, discoveryTaskRepo, pluginUsecase, opPermissionVerifyUsecase, projectUsecase, proxyTargetRepo, &environmentTagUsecase)

	// 初始化SqlWorkbench相关的存储层
	sqlWorkbenchUserRepo := storage.NewSqlWorkbenchRepo(logger, st)
	sqlWorkbenchDatasourceRepo := storage.NewSqlWorkbenchDatasourceRepo(logger, st)

	// 初始化操作日志相关
	cbOperationLogRepo := storage.NewCbOperationLogRepo(logger, st)
	cbOperationLogUsecase := biz.NewCbOperationLogUsecase(logger, cbOperationLogRepo, opPermissionVerifyUsecase, proxyTargetRepo, biz.NewSystemVariableUsecase(logger, storage.NewSystemVariableRepo(logger, st)))
	maintenanceTimeUsecase := biz.NewMaintenanceTimeUsecase(logger, opPermissionVerifyUsecase)

	return &SqlWorkbenchService{
		cfg:                        opts.SqlWorkBenchOpts,
		log:                        utilLog.NewHelper(logger, utilLog.WithMessageKey("sql_workbench.service")),
		client:                     sqlWorkbenchClient,
		userUsecase:                userUsecase,
		dbServiceUsecase:           dbServiceUsecase,
		projectUsecase:             projectUsecase,
		opPermissionVerifyUsecase:  opPermissionVerifyUsecase,
		sqlWorkbenchUserRepo:       sqlWorkbenchUserRepo,
		sqlWorkbenchDatasourceRepo: sqlWorkbenchDatasourceRepo,
		proxyTargetRepo:            proxyTargetRepo,
		cbOperationLogUsecase:      cbOperationLogUsecase,
		maintenanceTimeUsecase:     maintenanceTimeUsecase,
	}, nil
}

func (sqlWorkbenchService *SqlWorkbenchService) IsConfigured() bool {
	if sqlWorkbenchService.cfg == nil {
		return false
	}
	return sqlWorkbenchService.cfg != nil && sqlWorkbenchService.cfg.Host != "" && sqlWorkbenchService.cfg.Port != ""
}

func (sqlWorkbenchService *SqlWorkbenchService) GetOdcProxyTarget() ([]*middleware.ProxyTarget, error) {
	cfg := sqlWorkbenchService.cfg
	rawUrl, err := url.Parse(fmt.Sprintf("http://%v:%v", cfg.Host, cfg.Port))
	if err != nil {
		return nil, err
	}
	sqlWorkbenchService.log.Infof("ODC proxy target URL: %s", rawUrl.String())
	return []*middleware.ProxyTarget{
		{
			URL: rawUrl,
		},
	}, nil
}

func (sqlWorkbenchService *SqlWorkbenchService) GetRootUri() string {
	return SQL_WORKBENCH_URL
}

func (sqlWorkbenchService *SqlWorkbenchService) Login() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			// 从Cookie中获取DMS token
			var dmsToken string
			for _, cookie := range c.Cookies() {
				if cookie.Name == pkgConst.DMSToken {
					dmsToken = cookie.Value
					break
				}
			}

			if dmsToken == "" {
				sqlWorkbenchService.log.Errorf("dmsToken is empty")
				return fmt.Errorf("dms user token is empty")
			}

			dmsUserId, err := jwt.ParseUidFromJwtTokenStr(dmsToken)
			if err != nil {
				sqlWorkbenchService.log.Errorf("ParseUidFromJwtTokenStr err: %v", err)
				return fmt.Errorf("parse dms user uid from token err: %v", err)
			}

			// 检查缓存中是否有有效的 ODC 会话
			odcSession := sqlWorkbenchService.getODCSession(dmsUserId, dmsToken)
			if odcSession != nil {
				// 验证会话是否有效
				if sqlWorkbenchService.validateODCSession(odcSession.jsessionID, odcSession.xsrfToken) {
					// 会话有效，设置 cookie 到请求中
					sqlWorkbenchService.setODCCookiesToRequest(c, odcSession.jsessionID, odcSession.xsrfToken)
					sqlWorkbenchService.log.Debugf("Using cached ODC session for user: %s", dmsUserId)
					return next(c)
				}
				// 会话无效，清除缓存
				sqlWorkbenchService.log.Debugf("Cached ODC session invalid, clearing cache for user: %s", dmsUserId)
				sqlWorkbenchService.clearODCSession(dmsUserId)
			}

			// 缓存不存在或会话无效，需要重新登录
			sqlWorkbenchService.log.Debugf("No valid cached ODC session, performing login for user: %s", dmsUserId)

			// 快照世代：删改失效会递增；本段 Login/sync 结束时世代变化则不得写回会话
			sessionGeneration := sqlWorkbenchService.currentODCSessionGeneration()

			// 1. 根据dmsUserId从数据库获取用户信息
			user, err := sqlWorkbenchService.userUsecase.GetUser(c.Request().Context(), dmsUserId)
			if err != nil {
				sqlWorkbenchService.log.Errorf("Failed to get user by dmsUserId %s: %v", dmsUserId, err)
				return err
			}

			// 2. 从数据库表SqlWorkbenchUserCache中判断sqlworkbench中是否存在该用户
			sqlWorkbenchUser, exists, err := sqlWorkbenchService.sqlWorkbenchUserRepo.GetSqlWorkbenchUserByDMSUserID(c.Request().Context(), dmsUserId)
			if err != nil {
				sqlWorkbenchService.log.Errorf("Failed to get sql workbench user cache: %v", err)
				return err
			}

			// 3. 缓存未命中：策略 A — 先查 ODC 再创建，冲突再查绑定
			if !exists {
				err = sqlWorkbenchService.ensureSqlWorkbenchUser(c.Request().Context(), user)
				if err != nil {
					sqlWorkbenchService.log.Errorf("Failed to ensure sql workbench user: %v", err)
					return err
				}
				// 重新获取绑定/创建后的用户信息
				sqlWorkbenchUser, _, err = sqlWorkbenchService.sqlWorkbenchUserRepo.GetSqlWorkbenchUserByDMSUserID(c.Request().Context(), dmsUserId)
				if err != nil {
					sqlWorkbenchService.log.Errorf("Failed to get created sql workbench user: %v", err)
					return err
				}
			}

			// 4. 将DMS中的数据源同步给SqlWorkbench。整轮同步与浏览器请求取消解耦，不与单次映射落库共用 30s。
			syncCtx, cancelSync := sqlWorkbenchDatasourceSyncContext(c.Request().Context())
			err = sqlWorkbenchService.syncDatasources(syncCtx, user, sqlWorkbenchUser)
			cancelSync()
			if err != nil {
				sqlWorkbenchService.log.Errorf("Failed to sync datasources: %v", err)
				return err
			}
			if currentGeneration := sqlWorkbenchService.currentODCSessionGeneration(); currentGeneration != sessionGeneration {
				sqlWorkbenchService.log.Infof("ODC session generation changed during datasource sync, re-syncing for user: %s", dmsUserId)
				sessionGeneration = currentGeneration
				resyncCtx, cancelResync := sqlWorkbenchDatasourceSyncContext(c.Request().Context())
				err = sqlWorkbenchService.syncDatasources(resyncCtx, user, sqlWorkbenchUser)
				cancelResync()
				if err != nil {
					sqlWorkbenchService.log.Errorf("Failed to re-sync datasources after generation change: %v", err)
					return err
				}
			}

			// 5. 调用登录接口进行登录，并且从登录接口的返回值中获取Cookie设置到c echo.Context的上下文中
			jsessionID, xsrfToken, err := sqlWorkbenchService.loginSqlWorkbenchUser(c, user)
			if err != nil {
				sqlWorkbenchService.log.Errorf("Failed to login sql workbench user: %v", err)
				return err
			}

			if !sqlWorkbenchService.setODCSessionIfGeneration(sessionGeneration, dmsUserId, dmsToken, jsessionID, xsrfToken) {
				sqlWorkbenchService.log.Infof("skip caching ODC session for user %s: generation changed during login/sync", dmsUserId)
			}

			// 将新会话设置到请求中
			sqlWorkbenchService.setODCCookiesToRequest(c, jsessionID, xsrfToken)

			return next(c)
		}
	}
}

// ensureSqlWorkbenchUser 策略 A：映射缺失时先查 ODC，命中则复用绑定；无则创建；创建冲突再查绑定
func (sqlWorkbenchService *SqlWorkbenchService) ensureSqlWorkbenchUser(ctx context.Context, dmsUser *biz.User) error {
	accountName := sqlWorkbenchService.generateSqlWorkbenchUsername(dmsUser.Name)
	unlock := lockEnsureSqlWorkbenchUser(accountName)
	defer unlock()

	cookie, _, publicKey, err := sqlWorkbenchService.getUserCookie(sqlWorkbenchService.cfg.AdminUser, sqlWorkbenchService.cfg.AdminPassword)
	if err != nil {
		return err
	}

	odcUser, err := sqlWorkbenchService.findExactSqlWorkbenchUser(accountName, cookie)
	if err != nil {
		return err
	}
	if odcUser != nil {
		sqlWorkbenchService.log.Infof("Found existing sql workbench user %s (ID: %d), binding for DMS user %s", accountName, odcUser.ID, dmsUser.Name)
		return sqlWorkbenchService.bindExistingSqlWorkbenchUser(ctx, dmsUser, odcUser, publicKey, cookie)
	}

	createUserReq := []client.CreateUserRequest{
		{
			AccountName: accountName,
			Name:        dmsUser.Name,
			Password:    SQL_WORKBENCH_DEFAULT_PASSWORD,
			Enabled:     true,
			RoleIDs:     []int64{INDIVIDUAL_SPACE},
		},
	}

	createUserResp, err := sqlWorkbenchService.client.CreateUsers(createUserReq, publicKey, cookie)
	if err != nil {
		// 冲突（DuplicatedExists）或并发创建写冲突（如 DataAccessError）：再查绑定
		sqlWorkbenchService.log.Infof("Create sql workbench user failed for %s: %v; re-list and try bind", accountName, err)
		odcUser, listErr := sqlWorkbenchService.findExactSqlWorkbenchUser(accountName, cookie)
		if listErr != nil {
			return fmt.Errorf("failed to create user in sql workbench: %v (re-list: %v)", err, listErr)
		}
		if odcUser != nil {
			if client.IsCreateUsersConflict(err) {
				sqlWorkbenchService.log.Infof("Create conflict for %s, binding existing user", accountName)
			} else {
				sqlWorkbenchService.log.Infof("Create failed but user %s now exists, binding", accountName)
			}
			return sqlWorkbenchService.bindExistingSqlWorkbenchUser(ctx, dmsUser, odcUser, publicKey, cookie)
		}
		return fmt.Errorf("failed to create user in sql workbench: %v", err)
	}

	if len(createUserResp.Data.Contents) == 0 {
		return fmt.Errorf("no user created in sql workbench")
	}

	activateUserResp, err := sqlWorkbenchService.client.ActivateUser(
		accountName,
		SQL_WORKBENCH_DEFAULT_PASSWORD,
		SQL_WORKBENCH_REAL_PASSWORD,
		publicKey,
		cookie,
	)
	if err != nil {
		return fmt.Errorf("failed to activate user in sql workbench: %v", err)
	}

	sqlWorkbenchUser := &biz.SqlWorkbenchUser{
		SqlWorkbenchUsername: accountName,
		DMSUserID:            dmsUser.UID,
		SqlWorkbenchUserId:   activateUserResp.Data.ID,
	}
	if err = sqlWorkbenchService.sqlWorkbenchUserRepo.SaveSqlWorkbenchUserCache(ctx, sqlWorkbenchUser); err != nil {
		return fmt.Errorf("failed to save sql workbench user cache: %v", err)
	}

	sqlWorkbenchService.log.Infof("Successfully created and activated sql workbench user for DMS user %s (ID: %d)", dmsUser.Name, activateUserResp.Data.ID)
	return nil
}

// findExactSqlWorkbenchUser 按 accountName 精确匹配；0 返回 nil；>1 硬失败
func (sqlWorkbenchService *SqlWorkbenchService) findExactSqlWorkbenchUser(accountName, cookie string) (*client.User, error) {
	listResp, err := sqlWorkbenchService.client.ListUsers(accountName, cookie)
	if err != nil {
		return nil, fmt.Errorf("failed to list sql workbench users: %v", err)
	}

	matches := make([]client.User, 0)
	for _, u := range listResp.Data.Contents {
		if u.AccountName == accountName {
			matches = append(matches, u)
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		user := matches[0]
		return &user, nil
	default:
		return nil, fmt.Errorf("ambiguous sql workbench users for accountName %s: found %d", accountName, len(matches))
	}
}

// bindExistingSqlWorkbenchUser 复用已有 ODC 账户：ensureUsable 后写本地映射
func (sqlWorkbenchService *SqlWorkbenchService) bindExistingSqlWorkbenchUser(ctx context.Context, dmsUser *biz.User, odcUser *client.User, publicKey, cookie string) error {
	if err := sqlWorkbenchService.ensureSqlWorkbenchUserUsable(odcUser, publicKey, cookie); err != nil {
		return err
	}

	sqlWorkbenchUser := &biz.SqlWorkbenchUser{
		SqlWorkbenchUsername: sqlWorkbenchService.generateSqlWorkbenchUsername(dmsUser.Name),
		DMSUserID:            dmsUser.UID,
		SqlWorkbenchUserId:   odcUser.ID,
	}
	if err := sqlWorkbenchService.sqlWorkbenchUserRepo.SaveSqlWorkbenchUserCache(ctx, sqlWorkbenchUser); err != nil {
		return fmt.Errorf("failed to save sql workbench user cache: %v", err)
	}

	sqlWorkbenchService.log.Infof("Successfully bound existing sql workbench user %s (ID: %d) for DMS user %s", sqlWorkbenchUser.SqlWorkbenchUsername, odcUser.ID, dmsUser.Name)
	return nil
}

// ensureSqlWorkbenchUserUsable 启用（若禁用）并强制对齐代管登录密码。
// ODC admin resetPassword 会将 active 置为 false，故先重置为 DEFAULT 再 Activate(DEFAULT→REAL)，
// 最终密码为 SQL_WORKBENCH_REAL_PASSWORD 且账户可用（与新建路径一致）。
// 若代管密码已可登录则跳过重置，避免并发绑定互相踩密码。
func (sqlWorkbenchService *SqlWorkbenchService) ensureSqlWorkbenchUserUsable(odcUser *client.User, publicKey, cookie string) error {
	if !odcUser.Enabled {
		if _, err := sqlWorkbenchService.client.SetUserEnabled(odcUser.ID, true, cookie); err != nil {
			return fmt.Errorf("failed to enable sql workbench user: %v", err)
		}
	}

	if _, err := sqlWorkbenchService.client.Login(odcUser.AccountName, SQL_WORKBENCH_REAL_PASSWORD, publicKey); err == nil {
		sqlWorkbenchService.log.Infof("sql workbench user %s already usable with managed password, skip reset", odcUser.AccountName)
		return nil
	}

	if _, err := sqlWorkbenchService.client.ResetUserPassword(odcUser.ID, SQL_WORKBENCH_DEFAULT_PASSWORD, publicKey, cookie); err != nil {
		return fmt.Errorf("failed to reset sql workbench user password: %v", err)
	}

	if _, err := sqlWorkbenchService.client.ActivateUser(
		odcUser.AccountName,
		SQL_WORKBENCH_DEFAULT_PASSWORD,
		SQL_WORKBENCH_REAL_PASSWORD,
		publicKey,
		cookie,
	); err != nil {
		return fmt.Errorf("failed to activate sql workbench user after password reset: %v", err)
	}
	return nil
}

// createSqlWorkbenchUser 保留为 ensure 新建路径的语义别名（测试/兼容调用）
func (sqlWorkbenchService *SqlWorkbenchService) createSqlWorkbenchUser(ctx context.Context, dmsUser *biz.User) error {
	return sqlWorkbenchService.ensureSqlWorkbenchUser(ctx, dmsUser)
}

// loginSqlWorkbenchUser 使用SqlWorkbench用户登录并设置Cookie
// 返回 jsessionID 和 xsrfToken；会话缓存由 Login 按世代决定是否写入
func (sqlWorkbenchService *SqlWorkbenchService) loginSqlWorkbenchUser(c echo.Context, dmsUser *biz.User) (string, string, error) {
	// 获取公钥
	publicKey, err := sqlWorkbenchService.client.GetPublicKey()
	if err != nil {
		return "", "", fmt.Errorf("failed to get public key: %v", err)
	}

	// 使用SqlWorkbench用户登录
	loginResp, err := sqlWorkbenchService.client.Login(sqlWorkbenchService.generateSqlWorkbenchUsername(dmsUser.Name), SQL_WORKBENCH_REAL_PASSWORD, publicKey)
	if err != nil {
		return "", "", fmt.Errorf("failed to login sql workbench user: %v", err)
	}

	// 获取组织信息
	orgResp, err := sqlWorkbenchService.client.GetOrganizations(loginResp.Cookie)
	if err != nil {
		return "", "", fmt.Errorf("failed to get organizations: %v", err)
	}

	// 提取cookie值
	jsessionID := sqlWorkbenchService.client.ExtractCookieValue(loginResp.Cookie, ODCSessionCookieName)
	xsrfToken := sqlWorkbenchService.client.ExtractCookieValue(orgResp.XsrfToken, ODCXsrfTokenCookieName)

	// 设置Cookie到echo.Context中
	c.SetCookie(&http.Cookie{
		Name:     ODCSessionCookieName,
		Value:    jsessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   false,
	})

	c.SetCookie(&http.Cookie{
		Name:     ODCXsrfTokenCookieName,
		Value:    xsrfToken,
		Path:     "/",
		HttpOnly: false, // XSRF-TOKEN通常需要JavaScript访问
		Secure:   false,
	})

	sqlWorkbenchService.log.Infof("Successfully logged in sql workbench user %s", dmsUser.Name)
	return jsessionID, xsrfToken, nil
}

// getODCSession 获取缓存的 ODC 会话
func (sqlWorkbenchService *SqlWorkbenchService) getODCSession(dmsUserId, dmsToken string) *odcSession {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()

	if item, ok := dmsUserIdODCSessionMap[dmsUserId]; ok {
		if dmsToken == item.dmsToken {
			// 返回副本以避免并发安全问题
			session := item
			return &session
		}
	}

	return nil
}

func (sqlWorkbenchService *SqlWorkbenchService) currentODCSessionGeneration() uint64 {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()
	return odcSessionGeneration
}

// setODCSession 设置 ODC 会话缓存
func (sqlWorkbenchService *SqlWorkbenchService) setODCSession(dmsUserId, dmsToken, jsessionID, xsrfToken string) {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()

	dmsUserIdODCSessionMap[dmsUserId] = odcSession{
		dmsToken:   dmsToken,
		jsessionID: jsessionID,
		xsrfToken:  xsrfToken,
	}
}

// setODCSessionIfGeneration 仅在世代未变时写入会话。失效后进行中的 Login 不得把删除前旧会话写回。
func (sqlWorkbenchService *SqlWorkbenchService) setODCSessionIfGeneration(expectedGeneration uint64, dmsUserId, dmsToken, jsessionID, xsrfToken string) bool {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()

	if odcSessionGeneration != expectedGeneration {
		return false
	}
	dmsUserIdODCSessionMap[dmsUserId] = odcSession{
		dmsToken:   dmsToken,
		jsessionID: jsessionID,
		xsrfToken:  xsrfToken,
	}
	return true
}

// clearODCSession 清除 ODC 会话缓存
func (sqlWorkbenchService *SqlWorkbenchService) clearODCSession(dmsUserId string) {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()

	delete(dmsUserIdODCSessionMap, dmsUserId)
}

// clearAllODCSessions 清空全部内存 ODC 会话，并递增世代，使进行中的 Login 无法写回旧会话。
func (sqlWorkbenchService *SqlWorkbenchService) clearAllODCSessions() {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()

	dmsUserIdODCSessionMap = make(map[string]odcSession)
	odcSessionGeneration++
}

// InvalidateODCSessionsOnDatasourceChange 数据源增删改后失效已登录用户的 ODC 会话缓存。
// Login 在会话有效时会跳过 syncDatasources；失效后下次进入或刷新 SQL 工作台即可看到与 DMS 一致的列表。
func (sqlWorkbenchService *SqlWorkbenchService) InvalidateODCSessionsOnDatasourceChange() {
	sqlWorkbenchService.clearAllODCSessions()
	if sqlWorkbenchService.log != nil {
		sqlWorkbenchService.log.Infof("invalidated ODC session cache after DMS datasource change")
	}
}

// CleanupOnDMSUserDelete 策略 B：删除 DMS 用户时清理 SqlWorkbench 缓存/会话并对 ODC 用户禁用（非删除）
// B1–B3 缓存失败返回 error（阻断 DMS 删除）；B4 忽略不存在；B5 ODC 禁用失败仅记日志不返回 error。
func (sqlWorkbenchService *SqlWorkbenchService) CleanupOnDMSUserDelete(ctx context.Context, dmsUserID, dmsUserName string) error {
	// B1: 读用户缓存（记下 ODC user id，供 B5）
	cachedUser, _, err := sqlWorkbenchService.sqlWorkbenchUserRepo.GetSqlWorkbenchUserByDMSUserID(ctx, dmsUserID)
	if err != nil {
		return fmt.Errorf("get sql workbench user cache failed: %v", err)
	}

	var odcUserID int64
	var odcUsername string
	if cachedUser != nil {
		odcUserID = cachedUser.SqlWorkbenchUserId
		odcUsername = cachedUser.SqlWorkbenchUsername
	}

	// B2: 删数据源缓存
	if err := sqlWorkbenchService.sqlWorkbenchDatasourceRepo.DeleteSqlWorkbenchDatasourceCachesByUserID(ctx, dmsUserID); err != nil {
		return fmt.Errorf("delete sql workbench datasource caches failed: %v", err)
	}

	// B3: 删用户缓存
	if err := sqlWorkbenchService.sqlWorkbenchUserRepo.DeleteSqlWorkbenchUserCache(ctx, dmsUserID); err != nil {
		return fmt.Errorf("delete sql workbench user cache failed: %v", err)
	}

	// B4: 清内存会话
	sqlWorkbenchService.clearODCSession(dmsUserID)

	// B5: ODC 禁用（失败不阻断）
	sqlWorkbenchService.disableODCUserOnDMSDelete(odcUserID, odcUsername, dmsUserName)

	sqlWorkbenchService.log.Infof("SqlWorkbench cleanup on DMS user delete done: dmsUserId=%s name=%s", dmsUserID, dmsUserName)
	return nil
}

// disableODCUserOnDMSDelete 对 ODC 对应用户执行 setEnabled(false)；任何失败只记日志
func (sqlWorkbenchService *SqlWorkbenchService) disableODCUserOnDMSDelete(odcUserID int64, cachedUsername, dmsUserName string) {
	if !sqlWorkbenchService.IsConfigured() || sqlWorkbenchService.client == nil {
		sqlWorkbenchService.log.Infof("SqlWorkbench not configured, skip ODC disable for DMS user %s", dmsUserName)
		return
	}

	cookie, _, _, err := sqlWorkbenchService.getUserCookie(sqlWorkbenchService.cfg.AdminUser, sqlWorkbenchService.cfg.AdminPassword)
	if err != nil {
		sqlWorkbenchService.log.Errorf("ODC disable skipped: admin login failed for DMS user %s: %v", dmsUserName, err)
		return
	}

	targetID := odcUserID
	if targetID == 0 {
		accountName := cachedUsername
		if accountName == "" {
			accountName = sqlWorkbenchService.generateSqlWorkbenchUsername(dmsUserName)
		}
		odcUser, listErr := sqlWorkbenchService.findExactSqlWorkbenchUser(accountName, cookie)
		if listErr != nil {
			sqlWorkbenchService.log.Errorf("ODC disable skipped: list user %s failed: %v", accountName, listErr)
			return
		}
		if odcUser == nil {
			sqlWorkbenchService.log.Infof("ODC disable no-op: no unique user for %s", accountName)
			return
		}
		targetID = odcUser.ID
	}

	if _, err := sqlWorkbenchService.client.SetUserEnabled(targetID, false, cookie); err != nil {
		sqlWorkbenchService.log.Errorf("ODC disable failed for user id=%d (DMS user %s): %v", targetID, dmsUserName, err)
		return
	}
	sqlWorkbenchService.log.Infof("ODC user id=%d disabled after DMS user %s delete", targetID, dmsUserName)
}

// validateODCSession 验证 ODC 会话是否有效
// 通过调用 GetOrganizations API 来验证会话
func (sqlWorkbenchService *SqlWorkbenchService) validateODCSession(jsessionID, xsrfToken string) bool {
	cookie := fmt.Sprintf("%s=%s; %s=%s", ODCSessionCookieName, jsessionID, ODCXsrfTokenCookieName, xsrfToken)
	_, err := sqlWorkbenchService.client.GetOrganizations(cookie)
	if err != nil {
		sqlWorkbenchService.log.Debugf("ODC session validation failed: %v", err)
		return false
	}
	return true
}

// setODCCookiesToRequest 将 ODC cookies 设置到请求中
func (sqlWorkbenchService *SqlWorkbenchService) setODCCookiesToRequest(c echo.Context, jsessionID, xsrfToken string) {
	// 更新请求的 Cookie header
	// 获取请求中现有的 Cookie header，用于保留客户端已有的 cookies
	currentCookies := c.Request().Header.Get("Cookie")
	cookieMap := make(map[string]string)
	// 解析现有 Cookie 字符串为 map，避免覆盖客户端已有的 cookies
	// Cookie 格式为 "key1=value1; key2=value2"，使用分号分隔
	if currentCookies != "" {
		existingCookies := strings.Split(currentCookies, ";")
		for _, cookie := range existingCookies {
			cookie = strings.TrimSpace(cookie)
			if cookie != "" {
				// 使用 SplitN 限制分割次数为 2，防止 cookie 值中包含 "=" 时被错误分割
				parts := strings.SplitN(cookie, "=", 2)
				if len(parts) == 2 {
					cookieMap[parts[0]] = parts[1]
				}
			}
		}
	}

	// 设置 ODC cookies
	cookieMap[ODCSessionCookieName] = jsessionID
	cookieMap[ODCXsrfTokenCookieName] = xsrfToken

	// 构建新的 Cookie header
	var cookieStrings []string
	for name, value := range cookieMap {
		cookieStrings = append(cookieStrings, fmt.Sprintf("%s=%s", name, value))
	}

	if len(cookieStrings) > 0 {
		c.Request().Header.Set("Cookie", strings.Join(cookieStrings, "; "))
	}

	// 更新请求 header 中的 X-XSRF-TOKEN
	c.Request().Header.Set("X-XSRF-TOKEN", xsrfToken)
}

// syncDatasources 同步DMS数据源到SqlWorkbench
func (sqlWorkbenchService *SqlWorkbenchService) syncDatasources(ctx context.Context, dmsUser *biz.User, sqlWorkbenchUser *biz.SqlWorkbenchUser) error {
	// 获取用户有权限访问的数据源
	activeDBServices, err := sqlWorkbenchService.getUserAccessibleDBServices(ctx, dmsUser)
	if err != nil {
		return fmt.Errorf("failed to get user accessible db services: %v", err)
	}

	// 获取当前用户Cookie
	userCookie, organizationId, _, err := sqlWorkbenchService.getUserCookie(sqlWorkbenchService.generateSqlWorkbenchUsername(dmsUser.Name), SQL_WORKBENCH_REAL_PASSWORD)
	if err != nil {
		return fmt.Errorf("failed to get user cookie: %v", err)
	}

	// 同步数据源
	return sqlWorkbenchService.syncDBServicesToSqlWorkbench(ctx, activeDBServices, sqlWorkbenchUser, userCookie, organizationId)
}

// getUserAccessibleDBServices 获取用户有权限访问的数据源
func (sqlWorkbenchService *SqlWorkbenchService) getUserAccessibleDBServices(ctx context.Context, dmsUser *biz.User) ([]*biz.DBService, error) {
	// 获取所有活跃的数据源
	activeDBServices, err := sqlWorkbenchService.dbServiceUsecase.GetActiveDBServices(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get active db services: %v", err)
	}

	// 检查用户是否有全局权限。工作台数据源同步属于业务写场景，需传入 isBusinessWrite=true，
	// 与 CloudBeaver 的 connectManagement 保持一致：系统管理员关闭业务写权后不再放行全部数据源，
	// 而是走项目/数据源级权限过滤。
	hasGlobalOpPermission, err := sqlWorkbenchService.opPermissionVerifyUsecase.CanOpGlobal(ctx, dmsUser.UID, true)
	if err != nil {
		return nil, fmt.Errorf("failed to check global op permission: %v", err)
	}

	if hasGlobalOpPermission {
		return activeDBServices, nil
	}

	// 获取用户的项目和数据源权限
	opPermissions, err := sqlWorkbenchService.opPermissionVerifyUsecase.GetUserOpPermission(ctx, dmsUser.UID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user op permissions: %v", err)
	}

	// 过滤有权限的数据源
	activeDBServices, err = sqlWorkbenchService.filterDBServicesByPermissions(ctx, activeDBServices, opPermissions)
	if err != nil {
		return nil, fmt.Errorf("failed to filter db services by permissions: %v", err)
	}

	// 根据 provision “账号管理” 功能配置的权限进行过滤、修改连接用户
	activeDBServices, err = sqlWorkbenchService.ResetDbServiceByAuth(ctx, activeDBServices, dmsUser.UID)
	if err != nil {
		return nil, fmt.Errorf("failed to reset db service by auth: %v", err)
	}

	return activeDBServices, nil
}

// filterDBServicesByPermissions 根据权限过滤数据源
func (sqlWorkbenchService *SqlWorkbenchService) filterDBServicesByPermissions(ctx context.Context, dbServices []*biz.DBService, opPermissions []biz.OpPermissionWithOpRange) ([]*biz.DBService, error) {
	projectIdMap := make(map[string]struct{})
	dbServiceIdMap := make(map[string]struct{})

	for _, opPermission := range opPermissions {
		// 项目权限
		if opPermission.OpRangeType == biz.OpRangeTypeProject && opPermission.OpPermissionUID == pkgConst.UIDOfOpPermissionProjectAdmin {
			for _, rangeUid := range opPermission.RangeUIDs {
				projectIdMap[rangeUid] = struct{}{}
			}
		}

		// 数据源权限
		if opPermission.OpRangeType == biz.OpRangeTypeDBService && opPermission.OpPermissionUID == pkgConst.UIDOfOpPermissionSQLQuery {
			for _, rangeUid := range opPermission.RangeUIDs {
				dbServiceIdMap[rangeUid] = struct{}{}
			}
		}
	}

	var filteredDBServices []*biz.DBService
	for _, dbService := range dbServices {
		// 检查项目权限
		if _, hasProjectPermission := projectIdMap[dbService.ProjectUID]; hasProjectPermission {
			filteredDBServices = append(filteredDBServices, dbService)
			continue
		}

		// 检查数据源权限
		if _, hasDBServicePermission := dbServiceIdMap[dbService.UID]; hasDBServicePermission {
			filteredDBServices = append(filteredDBServices, dbService)
		}
	}

	return filteredDBServices, nil
}

// getUserCookie 获取当前用户Cookie
func (sqlWorkbenchService *SqlWorkbenchService) getUserCookie(dmsUsername string, dmsUserPassword string) (string, int64, string, error) {
	// 获取公钥
	publicKey, err := sqlWorkbenchService.client.GetPublicKey()
	if err != nil {
		return "", 0, "", fmt.Errorf("failed to get public key: %v", err)
	}

	// 使用当前用户账号登录
	loginResp, err := sqlWorkbenchService.client.Login(dmsUsername, dmsUserPassword, publicKey)
	if err != nil {
		return "", 0, publicKey, fmt.Errorf("failed to login as user: %v", err)
	}

	// 获取组织信息
	orgResp, err := sqlWorkbenchService.client.GetOrganizations(loginResp.Cookie)
	if err != nil {
		return "", 0, publicKey, fmt.Errorf("failed to get organizations: %v", err)
	}

	// 检查是否有足够的组织
	if len(orgResp.Data.Contents) < 2 {
		return "", 0, publicKey, fmt.Errorf("insufficient organizations, expected at least 2, got %d", len(orgResp.Data.Contents))
	}

	// 合并Cookie
	return sqlWorkbenchService.client.MergeCookies(orgResp.XsrfToken, loginResp.Cookie), orgResp.Data.Contents[1].ID, publicKey, nil
}

// getEnvironmentID 获取环境ID
func (sqlWorkbenchService *SqlWorkbenchService) getEnvironmentID(organizationID int64, cookie string) (int64, error) {
	// 调用GetEnvironments接口获取环境信息
	envResp, err := sqlWorkbenchService.client.GetEnvironments(organizationID, cookie)
	if err != nil {
		return 0, fmt.Errorf("failed to get environments: %v", err)
	}

	// 检查是否有环境
	if len(envResp.Data.Contents) == 0 {
		return 0, fmt.Errorf("no environments found")
	}

	// 优先选择"默认"环境，如果没有则选择第一个
	for _, env := range envResp.Data.Contents {
		if env.Name == "默认" {
			return env.ID, nil
		}
	}

	// 如果没有找到"默认"环境，返回第一个环境的ID
	return envResp.Data.Contents[0].ID, nil
}

// syncDBServicesToSqlWorkbench 同步数据源到SqlWorkbench
func (sqlWorkbenchService *SqlWorkbenchService) syncDBServicesToSqlWorkbench(ctx context.Context, dbServices []*biz.DBService, sqlWorkbenchUser *biz.SqlWorkbenchUser, userCookie string, organizationID int64) error {
	// 获取公钥
	publicKey, err := sqlWorkbenchService.client.GetPublicKey()
	if err != nil {
		return fmt.Errorf("failed to get public key: %v", err)
	}

	// 获取环境ID
	environmentID, err := sqlWorkbenchService.getEnvironmentID(organizationID, userCookie)
	if err != nil {
		return fmt.Errorf("failed to get environment id: %v", err)
	}

	// 获取用户现有的数据源缓存
	existingDatasources, err := sqlWorkbenchService.sqlWorkbenchDatasourceRepo.GetSqlWorkbenchDatasourcesByUserID(ctx, sqlWorkbenchUser.DMSUserID)
	if err != nil {
		return fmt.Errorf("failed to get existing datasources: %v", err)
	}

	// 创建数据源映射
	existingDatasourceMap := make(map[string]*biz.SqlWorkbenchDatasource)
	for _, ds := range existingDatasources {
		key := sqlWorkbenchService.getDatasourceKey(ds.DMSDBServiceID, ds.Purpose)
		existingDatasourceMap[key] = ds
	}

	if len(dbServices) == 0 {
		sqlWorkbenchService.log.Infof("No accessible db services for user, cleaning up all existing datasources")
		return sqlWorkbenchService.cleanupObsoleteDatasources(ctx, dbServices, existingDatasourceMap, userCookie, organizationID)
	}

	// 处理每个数据源
	for _, dbService := range dbServices {
		key := sqlWorkbenchService.getDatasourceKey(dbService.UID, dbService.AccountPurpose)

		if existingDatasource, exists := existingDatasourceMap[key]; exists {
			// 检查是否需要更新
			if sqlWorkbenchService.shouldUpdateDatasource(dbService, existingDatasource) {
				err = sqlWorkbenchService.updateDatasourceInSqlWorkbench(ctx, dbService, existingDatasource, publicKey, userCookie, organizationID, environmentID)
				if err != nil {
					sqlWorkbenchService.log.Errorf("Failed to update datasource %s: %v", dbService.Name, err)
				}
			}
		} else {
			// 创建新数据源
			err = sqlWorkbenchService.createDatasourceInSqlWorkbench(ctx, dbService, sqlWorkbenchUser, publicKey, userCookie, organizationID, environmentID)
			if err != nil {
				sqlWorkbenchService.log.Errorf("Failed to create datasource %s: %v", dbService.Name, err)
			}
		}
	}

	// 删除不再需要的数据源
	return sqlWorkbenchService.cleanupObsoleteDatasources(ctx, dbServices, existingDatasourceMap, userCookie, organizationID)
}

// getDatasourceKey 获取数据源唯一键
func (sqlWorkbenchService *SqlWorkbenchService) getDatasourceKey(dmsDBServiceID, purpose string) string {
	return fmt.Sprintf("%s:%s", dmsDBServiceID, purpose)
}

// shouldUpdateDatasource 判断是否需要更新数据源
func (sqlWorkbenchService *SqlWorkbenchService) shouldUpdateDatasource(dbService *biz.DBService, existingDatasource *biz.SqlWorkbenchDatasource) bool {
	// 比较数据源指纹，如果指纹不同则需要更新
	currentFingerprint := sqlWorkbenchService.dbServiceUsecase.GetDBServiceFingerprint(dbService)
	return existingDatasource.DMSDBServiceFingerprint != currentFingerprint
}

// createDatasourceInSqlWorkbench 在SqlWorkbench中创建数据源
func (sqlWorkbenchService *SqlWorkbenchService) createDatasourceInSqlWorkbench(ctx context.Context, dbService *biz.DBService, sqlWorkbenchUser *biz.SqlWorkbenchUser, publicKey, userCookie string, organizationID, environmentID int64) error {
	// 构建创建数据源请求
	createReq, err := sqlWorkbenchService.buildCreateDatasourceRequest(ctx, dbService, sqlWorkbenchUser, environmentID)
	if err != nil {
		return fmt.Errorf("failed to build create datasource request: %v", err)
	}

	// 调用创建接口
	createResp, err := sqlWorkbenchService.client.CreateDatasources(createReq, publicKey, userCookie, organizationID)
	if err != nil {
		if client.IsCreateDatasourceConflict(err) {
			return sqlWorkbenchService.bindExistingDatasourceAfterConflict(ctx, dbService, sqlWorkbenchUser, publicKey, userCookie, organizationID, environmentID, createReq.Name)
		}
		return fmt.Errorf("failed to create datasource: %v", err)
	}

	// 保存缓存
	datasourceCache := &biz.SqlWorkbenchDatasource{
		DMSDBServiceID:           dbService.UID,
		DMSUserID:                sqlWorkbenchUser.DMSUserID,
		DMSDBServiceFingerprint:  sqlWorkbenchService.dbServiceUsecase.GetDBServiceFingerprint(dbService),
		SqlWorkbenchDatasourceID: createResp.Data.ID,
		Purpose:                  dbService.AccountPurpose,
	}

	err = sqlWorkbenchService.saveSqlWorkbenchDatasourceCache(ctx, datasourceCache)
	if err != nil {
		return fmt.Errorf("failed to save datasource cache: %v", err)
	}

	sqlWorkbenchService.log.Infof("Successfully created datasource %s (ID: %d)", dbService.Name, createResp.Data.ID)
	return nil
}

// bindExistingDatasourceAfterConflict 创建冲突后按精确名称反查；仅唯一命中时绑定映射
func (sqlWorkbenchService *SqlWorkbenchService) bindExistingDatasourceAfterConflict(ctx context.Context, dbService *biz.DBService, sqlWorkbenchUser *biz.SqlWorkbenchUser, publicKey, userCookie string, organizationID, environmentID int64, datasourceName string) error {
	odcDatasource, err := sqlWorkbenchService.findExactSqlWorkbenchDatasource(datasourceName, userCookie, organizationID)
	if err != nil {
		return err
	}

	updateReq, err := sqlWorkbenchService.buildUpdateDatasourceRequest(ctx, dbService, environmentID)
	if err != nil {
		return fmt.Errorf("failed to build update datasource request after conflict: %v", err)
	}
	if _, err = sqlWorkbenchService.client.UpdateDatasource(odcDatasource.ID, updateReq, publicKey, userCookie, organizationID); err != nil {
		return fmt.Errorf("failed to update existing datasource %d after conflict: %v", odcDatasource.ID, err)
	}

	datasourceCache := &biz.SqlWorkbenchDatasource{
		DMSDBServiceID:           dbService.UID,
		DMSUserID:                sqlWorkbenchUser.DMSUserID,
		DMSDBServiceFingerprint:  sqlWorkbenchService.dbServiceUsecase.GetDBServiceFingerprint(dbService),
		SqlWorkbenchDatasourceID: odcDatasource.ID,
		Purpose:                  dbService.AccountPurpose,
	}
	if err = sqlWorkbenchService.saveSqlWorkbenchDatasourceCache(ctx, datasourceCache); err != nil {
		return fmt.Errorf("failed to save datasource cache after conflict bind: %v", err)
	}

	sqlWorkbenchService.log.Infof("冲突反查并自动绑定 datasource %s to ODC ID %d for DMS dbService %s user %s",
		datasourceName, odcDatasource.ID, dbService.UID, sqlWorkbenchUser.DMSUserID)
	return nil
}

// findExactSqlWorkbenchDatasource 按数据源名精确匹配；0 条或多条均硬失败，禁止误绑
func (sqlWorkbenchService *SqlWorkbenchService) findExactSqlWorkbenchDatasource(datasourceName, cookie string, organizationID int64) (*client.DataSource, error) {
	listResp, err := sqlWorkbenchService.client.ListDatasources(datasourceName, cookie, organizationID)
	if err != nil {
		return nil, fmt.Errorf("failed to list sql workbench datasources for reverse lookup: %v", err)
	}

	matches := make([]client.DataSource, 0)
	for _, ds := range listResp.Data.Contents {
		if ds.Name == datasourceName {
			matches = append(matches, ds)
		}
	}
	switch len(matches) {
	case 1:
		matched := matches[0]
		return &matched, nil
	case 0:
		return nil, fmt.Errorf("sql workbench datasource conflict for %s: exact name match found 0", datasourceName)
	default:
		return nil, fmt.Errorf("sql workbench datasource conflict for %s: exact name match found %d, refuse bind", datasourceName, len(matches))
	}
}

// updateDatasourceInSqlWorkbench 在SqlWorkbench中更新数据源
func (sqlWorkbenchService *SqlWorkbenchService) updateDatasourceInSqlWorkbench(ctx context.Context, dbService *biz.DBService, existingDatasource *biz.SqlWorkbenchDatasource, publicKey, userCookie string, organizationID, environmentID int64) error {
	// 构建更新数据源请求
	updateReq, err := sqlWorkbenchService.buildUpdateDatasourceRequest(ctx, dbService, environmentID)
	if err != nil {
		return fmt.Errorf("failed to build update datasource request: %v", err)
	}

	// 调用更新接口
	_, err = sqlWorkbenchService.client.UpdateDatasource(existingDatasource.SqlWorkbenchDatasourceID, updateReq, publicKey, userCookie, organizationID)
	if err != nil {
		return fmt.Errorf("failed to update datasource: %v", err)
	}

	// 更新缓存中的指纹
	updatedDatasourceCache := &biz.SqlWorkbenchDatasource{
		DMSDBServiceID:           dbService.UID,
		DMSUserID:                existingDatasource.DMSUserID,
		DMSDBServiceFingerprint:  sqlWorkbenchService.dbServiceUsecase.GetDBServiceFingerprint(dbService),
		SqlWorkbenchDatasourceID: existingDatasource.SqlWorkbenchDatasourceID,
		Purpose:                  dbService.AccountPurpose,
	}

	err = sqlWorkbenchService.saveSqlWorkbenchDatasourceCache(ctx, updatedDatasourceCache)
	if err != nil {
		return fmt.Errorf("failed to update datasource cache: %v", err)
	}

	sqlWorkbenchService.log.Infof("Successfully updated datasource %s (ID: %d)", dbService.Name, existingDatasource.SqlWorkbenchDatasourceID)
	return nil
}

// isODCDatasourceAlreadyGone 判断 ODC 删除结果是否表示数据源已不存在（404 / NotFound）。
func isODCDatasourceAlreadyGone(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "status code: 404") {
		return true
	}
	lower := strings.ToLower(msg)
	return strings.Contains(msg, "NotFound") || strings.Contains(lower, "not found")
}

func (sqlWorkbenchService *SqlWorkbenchService) deleteSqlWorkbenchDatasourceCache(ctx context.Context, existingDatasource *biz.SqlWorkbenchDatasource) {
	persistCtx, cancel := datasourceCachePersistContext(ctx)
	defer cancel()
	err := sqlWorkbenchService.sqlWorkbenchDatasourceRepo.DeleteSqlWorkbenchDatasourceCache(persistCtx, existingDatasource.DMSDBServiceID, existingDatasource.DMSUserID, existingDatasource.Purpose)
	if err != nil {
		sqlWorkbenchService.log.Errorf("Failed to delete datasource cache: %v", err)
	}
}

// cleanupObsoleteDatasources 清理过时的数据源
func (sqlWorkbenchService *SqlWorkbenchService) cleanupObsoleteDatasources(ctx context.Context, currentDBServices []*biz.DBService, existingDatasourceMap map[string]*biz.SqlWorkbenchDatasource, userCookie string, organizationID int64) error {
	currentKeys := make(map[string]bool)
	for _, dbService := range currentDBServices {
		key := sqlWorkbenchService.getDatasourceKey(dbService.UID, dbService.AccountPurpose)
		currentKeys[key] = true
	}

	for key, existingDatasource := range existingDatasourceMap {
		if !currentKeys[key] {
			// 删除数据源
			_, err := sqlWorkbenchService.client.DeleteDatasource(existingDatasource.SqlWorkbenchDatasourceID, userCookie, organizationID)
			if err != nil {
				if isODCDatasourceAlreadyGone(err) {
					sqlWorkbenchService.log.Infof("ODC datasource %d already absent, removed DMS sql_workbench mapping dbService=%s user=%s purpose=%s: %v",
						existingDatasource.SqlWorkbenchDatasourceID, existingDatasource.DMSDBServiceID, existingDatasource.DMSUserID, existingDatasource.Purpose, err)
					sqlWorkbenchService.deleteSqlWorkbenchDatasourceCache(ctx, existingDatasource)
					continue
				}
				sqlWorkbenchService.log.Errorf("Failed to delete datasource %d: %v", existingDatasource.SqlWorkbenchDatasourceID, err)
				continue
			}

			sqlWorkbenchService.deleteSqlWorkbenchDatasourceCache(ctx, existingDatasource)
			sqlWorkbenchService.log.Infof("Successfully deleted obsolete datasource %d", existingDatasource.SqlWorkbenchDatasourceID)
		}
	}

	return nil
}

// getProjectName 获取项目名称
func (sqlWorkbenchService *SqlWorkbenchService) getProjectName(ctx context.Context, projectUID string) (string, error) {
	project, err := sqlWorkbenchService.projectUsecase.GetProject(ctx, projectUID)
	if err != nil {
		return "", fmt.Errorf("failed to get project: %v", err)
	}
	return project.Name, nil
}

// buildDatasourceName 构建数据源名称，格式为项目名:数据源名
func (sqlWorkbenchService *SqlWorkbenchService) buildDatasourceName(ctx context.Context, dbService *biz.DBService) (string, error) {
	projectName, err := sqlWorkbenchService.getProjectName(ctx, dbService.ProjectUID)
	if err != nil {
		return "", fmt.Errorf("failed to get project name: %v", err)
	}
	return fmt.Sprintf("%s:%s", projectName, dbService.Name), nil
}

// datasourceBaseInfo 数据源基础信息
type datasourceBaseInfo struct {
	Name          string
	Type          string
	Username      string
	Password      string
	Host          string
	Port          string
	ServiceName   *string
	EnvironmentID int64
	DefaultSchema *string
	Properties    interface{}
	JDBCParams    map[string]interface{}
}

const sqlWorkbenchDatasourceCachePersistTimeout = 30 * time.Second
const sqlWorkbenchDatasourceSyncTimeout = 5 * time.Minute

// datasourceCachePersistContext 将单次映射落库与请求取消解耦，叠加 30s 独立超时。
func datasourceCachePersistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), sqlWorkbenchDatasourceCachePersistTimeout)
}

// sqlWorkbenchDatasourceSyncContext 将整轮数据源同步与请求取消解耦，叠加更宽松的整轮超时。
func sqlWorkbenchDatasourceSyncContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), sqlWorkbenchDatasourceSyncTimeout)
}

func (sqlWorkbenchService *SqlWorkbenchService) saveSqlWorkbenchDatasourceCache(ctx context.Context, datasource *biz.SqlWorkbenchDatasource) error {
	persistCtx, cancel := datasourceCachePersistContext(ctx)
	defer cancel()
	return sqlWorkbenchService.sqlWorkbenchDatasourceRepo.SaveSqlWorkbenchDatasourceCache(persistCtx, datasource)
}

const (
	mongoDefaultDatabaseParam = "default_database"
	mongoAuthDatabaseParam    = "auth_source"
	mongoReplicaSetParam      = "replica_set"
	redisDefaultDatabaseParam = "default_database"

	// GBase-8a：DMS 附加参数 → ODC 字段
	gbase8aDatabaseParam     = "database"
	gbase8aVcNameParam       = "vc_name"
	gbase8aVcNameParamAlias  = "vcName"
	gbase8aJdbcVcNameKey     = "vcName"
	gbase8aDefaultSessionVC  = "vc1" // 与 DSN / session_vc 对齐；表单暂未暴露 VC 时的会话硬门槛缺省
)

// buildDatasourceBaseInfo 构建数据源基础信息
func (sqlWorkbenchService *SqlWorkbenchService) buildDatasourceBaseInfo(ctx context.Context, dbService *biz.DBService, environmentID int64) (*datasourceBaseInfo, error) {
	datasourceName, err := sqlWorkbenchService.buildDatasourceName(ctx, dbService)
	if err != nil {
		return nil, err
	}

	return sqlWorkbenchService.fillDatasourceBaseInfo(datasourceName, dbService, environmentID)
}

// fillDatasourceBaseInfo 根据 dbService 字段填充 datasourceBaseInfo，
// 不包含外部 IO（不查 project / 不连 DB），便于单元测试覆盖 DBType 分支逻辑。
func (sqlWorkbenchService *SqlWorkbenchService) fillDatasourceBaseInfo(datasourceName string, dbService *biz.DBService, environmentID int64) (*datasourceBaseInfo, error) {
	baseInfo := &datasourceBaseInfo{
		Name:          datasourceName,
		Type:          sqlWorkbenchService.convertDBType(dbService.DBType),
		Username:      dbService.User,
		Password:      dbService.Password,
		Host:          dbService.Host,
		Port:          dbService.Port,
		EnvironmentID: environmentID,
	}

	// Oracle 特殊处理
	if dbService.DBType == "Oracle" {
		serviceName := dbService.AdditionalParams.GetParam("service_name").Value
		baseInfo.ServiceName = &serviceName
	}

	if dbService.DBType == string(pkgConst.DBTypeMongoDB) {
		baseInfo.DefaultSchema, baseInfo.Properties, baseInfo.JDBCParams = buildMongoDatasourceOptions(dbService)
	}

	if dbService.DBType == string(pkgConst.DBTypeRedis) {
		baseInfo.DefaultSchema, baseInfo.Properties, baseInfo.JDBCParams = buildRedisDatasourceOptions(dbService)
	}

	// DB2 特殊处理：从 AdditionalParams.database_name 取默认 schema 透传到 ODC
	if dbService.DBType == "DB2" {
		databaseNameParam := dbService.AdditionalParams.GetParam("database_name")
		if databaseNameParam == nil || databaseNameParam.Value == "" {
			return nil, fmt.Errorf("DB2 数据源 %s 缺少 AdditionalParam database_name，请在数据源 AdditionalParams 中补充", dbService.Name)
		}
		databaseName := databaseNameParam.Value
		baseInfo.DefaultSchema = &databaseName
	}

	// KingBase：database_name → ODC defaultSchema；缺失则失败，禁止静默空默认库
	if dbService.DBType == string(pkgConst.DBTypeKingBase) {
		databaseNameParam := dbService.AdditionalParams.GetParam("database_name")
		if databaseNameParam == nil || databaseNameParam.Value == "" {
			return nil, fmt.Errorf("KingBase 数据源 %s 缺少 AdditionalParam database_name，请在数据源 AdditionalParams 中补充", dbService.Name)
		}
		databaseName := databaseNameParam.Value
		baseInfo.DefaultSchema = &databaseName
	}

	// GBase-8a：AdditionalParams.database → DefaultSchema；VC → jdbcUrlParameters.vcName
	if dbService.DBType == string(pkgConst.DBTypeGBase8a) {
		databaseParam := dbService.AdditionalParams.GetParam(gbase8aDatabaseParam)
		if databaseParam == nil || databaseParam.Value == "" {
			return nil, fmt.Errorf("GBase-8a 数据源 %s 缺少 AdditionalParam database，请在数据源 AdditionalParams 中补充", dbService.Name)
		}
		database := databaseParam.Value
		baseInfo.DefaultSchema = &database
		baseInfo.JDBCParams = buildGBase8aJdbcUrlParameters(dbService)
	}

	return baseInfo, nil
}

// buildGBase8aJdbcUrlParameters 将会话 VC 写入 ODC jdbcUrlParameters（键 vcName）。
// 优先 AdditionalParams.vc_name / vcName；缺省注入 vc1（S2 会话硬门槛；插件 metas 暂仅暴露 database）。
func buildGBase8aJdbcUrlParameters(dbService *biz.DBService) map[string]interface{} {
	vcName := gbase8aDefaultSessionVC
	if p := dbService.AdditionalParams.GetParam(gbase8aVcNameParam); p != nil && p.Value != "" {
		vcName = p.Value
	} else if p := dbService.AdditionalParams.GetParam(gbase8aVcNameParamAlias); p != nil && p.Value != "" {
		vcName = p.Value
	}
	return map[string]interface{}{
		gbase8aJdbcVcNameKey: vcName,
	}
}

// buildCreateDatasourceRequest 构建创建数据源请求
func (sqlWorkbenchService *SqlWorkbenchService) buildCreateDatasourceRequest(ctx context.Context, dbService *biz.DBService, sqlWorkbenchUser *biz.SqlWorkbenchUser, environmentID int64) (client.CreateDatasourceRequest, error) {
	baseInfo, err := sqlWorkbenchService.buildDatasourceBaseInfo(ctx, dbService, environmentID)
	if err != nil {
		return client.CreateDatasourceRequest{}, err
	}

	return client.CreateDatasourceRequest{
		CreatorID:         sqlWorkbenchUser.SqlWorkbenchUserId,
		Type:              baseInfo.Type,
		Name:              baseInfo.Name,
		Username:          baseInfo.Username,
		Password:          baseInfo.Password,
		Host:              baseInfo.Host,
		Port:              baseInfo.Port,
		ServiceName:       baseInfo.ServiceName,
		SSLConfig:         client.SSLConfig{Enabled: false},
		Properties:        baseInfo.Properties,
		EnvironmentID:     baseInfo.EnvironmentID,
		JdbcURLParameters: baseInfo.JDBCParams,
		DefaultSchema:     baseInfo.DefaultSchema,
		PasswordSaved:     true,
	}, nil
}

// buildUpdateDatasourceRequest 构建更新数据源请求
func (sqlWorkbenchService *SqlWorkbenchService) buildUpdateDatasourceRequest(ctx context.Context, dbService *biz.DBService, environmentID int64) (client.UpdateDatasourceRequest, error) {
	baseInfo, err := sqlWorkbenchService.buildDatasourceBaseInfo(ctx, dbService, environmentID)
	if err != nil {
		return client.UpdateDatasourceRequest{}, err
	}

	return client.UpdateDatasourceRequest{
		Type:              baseInfo.Type,
		Name:              &baseInfo.Name,
		Username:          baseInfo.Username,
		Password:          &baseInfo.Password,
		Host:              baseInfo.Host,
		Port:              baseInfo.Port,
		ServiceName:       baseInfo.ServiceName,
		SSLConfig:         client.SSLConfig{Enabled: false},
		Properties:        interfacePtr(baseInfo.Properties),
		EnvironmentID:     baseInfo.EnvironmentID,
		JdbcURLParameters: mapPtr(baseInfo.JDBCParams),
		DefaultSchema:     baseInfo.DefaultSchema,
		PasswordSaved:     true,
	}, nil
}

// convertDBType 转换数据库类型
func (sqlWorkbenchService *SqlWorkbenchService) convertDBType(dmsDBType string) string {
	// 这里需要根据实际的数据库类型映射关系进行转换
	// ODC ConnectType 枚举值: OB_MYSQL, OB_ORACLE, ORACLE, MYSQL, ODP_SHARDING_OB_MYSQL,
	// DORIS, POSTGRESQL, HIVE, DM, TIDB, SQL_SERVER, MONGODB, GAUSSDB, DB2 等
	// 其余调用创建数据源接口会直接失败
	switch dmsDBType {
	case "MySQL":
		return "MYSQL"
	case "PostgreSQL":
		return "POSTGRESQL"
	case "GaussDB":
		return "GAUSSDB"
	case "Oracle":
		return "ORACLE"
	case "SQL Server":
		return "SQL_SERVER"
	case "OceanBase For Oracle":
		return "OB_ORACLE"
	case "OceanBase For MySQL":
		return "OB_MYSQL"
	case "达梦(DM)":
		return "DM"
	case "TiDB":
		return "TIDB"
	case "Hive":
		return "HIVE"
	case "TDSQL For InnoDB":
		return "MYSQL"
	case "GoldenDB":
		return "MYSQL"
	case "PolarDB For MySQL":
		return "MYSQL"
	case "MongoDB":
		return "MONGODB"
	case "Redis":
		return "REDIS"
	case "DB2":
		return "DB2"
	case "KingBase":
		return "KINGBASE"
	case "GBase-8a":
		return "GBASE_8A"
	case "ClickHouse":
		return "CLICKHOUSE"
	default:
		return dmsDBType
	}
}

func (sqlWorkbenchService *SqlWorkbenchService) SupportDBType(dbType pkgConst.DBType) bool {
	return dbType == pkgConst.DBTypeMySQL ||
		dbType == pkgConst.DBTypeOracle ||
		dbType == pkgConst.DBTypeOceanBaseMySQL ||
		dbType == pkgConst.DBTypeDM ||
		dbType == pkgConst.DBTypeTiDB ||
		dbType == pkgConst.DBTypeTDSQLForInnoDB ||
		dbType == pkgConst.DBTypeGoldenDB ||
		dbType == pkgConst.DBTypePolarDBForMySQL ||
		dbType == pkgConst.DBTypeGaussDB ||
		dbType == pkgConst.DBTypePostgreSQL ||
		dbType == pkgConst.DBTypeRedis ||
		dbType == pkgConst.DBTypeKingBase ||
		dbType == pkgConst.DBTypeGBase8a ||
		dbType == pkgConst.DBTypeClickHouse
}

func buildMongoDatasourceOptions(dbService *biz.DBService) (*string, interface{}, map[string]interface{}) {
	defaultDatabase := dbService.AdditionalParams.GetParam(mongoDefaultDatabaseParam).String()
	var defaultSchema *string
	if defaultDatabase != "" {
		defaultSchema = &defaultDatabase
	}

	jdbcParams := map[string]interface{}{}
	if authDB := dbService.AdditionalParams.GetParam(mongoAuthDatabaseParam).String(); authDB != "" {
		jdbcParams["authSource"] = authDB
	}
	if replicaSet := dbService.AdditionalParams.GetParam(mongoReplicaSetParam).String(); replicaSet != "" {
		jdbcParams["replicaSet"] = replicaSet
	}

	if len(jdbcParams) == 0 {
		return defaultSchema, nil, nil
	}
	return defaultSchema, nil, jdbcParams
}

func buildRedisDatasourceOptions(dbService *biz.DBService) (*string, interface{}, map[string]interface{}) {
	defaultDatabase := dbService.AdditionalParams.GetParam(redisDefaultDatabaseParam).String()
	if defaultDatabase == "" {
		return nil, nil, nil
	}
	defaultSchema := &defaultDatabase
	jdbcParams := map[string]interface{}{
		"defaultDatabase": defaultDatabase,
	}
	return defaultSchema, nil, jdbcParams
}

func interfacePtr(v interface{}) *interface{} {
	if v == nil {
		return nil
	}
	return &v
}

func mapPtr(v map[string]interface{}) *map[string]interface{} {
	if len(v) == 0 {
		return nil
	}
	return &v
}

// buildDatabaseUser 当是ob-mysql时需要给账号管理的账号附加租户名集群名等字符: root@oms_mysql#oms_resource_4250
func buildDatabaseUser(account string, dbServiceUser string, dbType string) string {
	if dbType == string(pkgConst.DBTypeOceanBaseMySQL) {
		index := strings.Index(dbServiceUser, "@")
		if index == -1 {
			return account
		}
		return account + dbServiceUser[index:]
	}
	return account
}

func ListAuthDbAccount(ctx context.Context, baseURL, projectUid, userId string) ([]*TempDBAccount, error) {
	// Generate token
	token, err := generateAuthToken(userId)
	if err != nil {
		return nil, fmt.Errorf("failed to generate auth token for user %s: %w", userId, err)
	}

	// Prepare request headers
	header := map[string]string{
		"Authorization": fmt.Sprintf("Bearer %s", token),
	}

	// Build request URL
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base URL: %w", err)
	}

	// Set the path for the endpoint
	u.Path = fmt.Sprintf("/provision/v1/auth/projects/%s/db_accounts", projectUid)

	// Add query parameters
	query := u.Query()
	query.Set("page_size", "999")
	query.Set("page_index", "1")
	query.Set("filter_by_password_managed", "true")
	query.Set("filter_by_status", "unlock")
	query.Set("filter_by_users", userId)
	u.RawQuery = query.Encode()
	requestURL := u.String()

	// Execute request
	reply := &ListDBAccountReply{}
	if err := makeHttpRequest(ctx, requestURL, header, reply); err != nil {
		return nil, err
	}

	// Validate response
	if reply.Code != 0 {
		return nil, fmt.Errorf("unexpected HTTP reply code (%v): %v", reply.Code, reply.Message)
	}

	return reply.Data, nil
}

// Helper function: Generate JWT token
func generateAuthToken(userId string) (string, error) {
	token, err := jwt.GenJwtToken(jwt.WithUserId(userId))
	if err != nil {
		return "", fmt.Errorf("failed to generate JWT token: %w", err)
	}
	return token, nil
}

// Helper function: Make HTTP GET request
func makeHttpRequest(ctx context.Context, url string, headers map[string]string, reply interface{}) error {
	err := pkgHttp.Get(ctx, url, headers, nil, reply)
	if err != nil {
		return fmt.Errorf("HTTP request to %s failed: %w", url, err)
	}
	return nil
}

// AuditMiddleware 拦截工作台odc请求进行加工
func (sqlWorkbenchService *SqlWorkbenchService) AuditMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			// 只拦截包含 /streamExecute 的请求
			if !strings.Contains(c.Request().URL.Path, "/streamExecute") {
				return next(c)
			}

			// 读取请求体
			bodyBytes, err := io.ReadAll(c.Request().Body)
			if err != nil {
				sqlWorkbenchService.log.Errorf("failed to read request body: %v", err)
				return errors.New(locale.Bundle.LocalizeMsgByCtx(c.Request().Context(), locale.SqlWorkbenchAuditReadReqBodyErr))
			}
			// 恢复请求体，供后续处理使用
			c.Request().Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

			// 解析请求体获取 SQL 和 datasource ID
			// 注意：解析仅服务于审核辅助路径，解析失败不应直接阻塞用户的 SQL 执行；
			// 否则一旦中间件辅助能力出错（如 sid 解码失败），用户连查询都跑不了。
			// 真正的「未启用审核 / 审核失败」等强策略仍由后续分支按既有 fail-closed 处理。
			sql, sidInfo, isExecuteAnyway, err := sqlWorkbenchService.parseStreamExecuteRequest(bodyBytes)
			if err != nil {
				sqlWorkbenchService.log.Warnf("failed to parse streamExecute request, skipping audit: %v", err)
				return next(c)
			}

			if sql == "" || sidInfo == nil || sidInfo.datasourceID == "" {
				sqlWorkbenchService.log.Warnf("SQL or datasource ID is empty, skipping audit")
				return next(c)
			}
			datasourceID := sidInfo.datasourceID

			// 获取当前用户 ID
			dmsUserId, err := sqlWorkbenchService.getDMSUserIdFromRequest(c)
			if err != nil {
				sqlWorkbenchService.log.Errorf("failed to get DMS user ID: %v", err)
				return errors.New(locale.Bundle.LocalizeMsgByCtx(c.Request().Context(), locale.SqlWorkbenchAuditGetDMSUserErr))
			}

			// 从缓存表获取 dms_db_service_id
			dmsDBServiceID, err := sqlWorkbenchService.getDMSDBServiceIDFromCache(c.Request().Context(), datasourceID, dmsUserId)
			if err != nil {
				sqlWorkbenchService.log.Errorf("failed to get dms_db_service_id from cache: %v", err)
				return errors.New(locale.Bundle.LocalizeMsgByCtx(c.Request().Context(), locale.SqlWorkbenchAuditGetDBServiceMappingErr))
			}

			if dmsDBServiceID == "" {
				sqlWorkbenchService.log.Debugf("dms_db_service_id not found in cache for datasource: %s", datasourceID)
				return errors.New(locale.Bundle.LocalizeMsgByCtx(c.Request().Context(), locale.SqlWorkbenchAuditDBServiceMappingNotFoundErr))
			}

			// 获取 DBService 信息
			dbService, err := sqlWorkbenchService.dbServiceUsecase.GetDBService(c.Request().Context(), dmsDBServiceID)
			if err != nil {
				sqlWorkbenchService.log.Errorf("failed to get DBService: %v", err)
				return errors.New(locale.Bundle.LocalizeMsgByCtx(c.Request().Context(), locale.SqlWorkbenchAuditGetDBServiceErr))
			}

			// 未开启 SQL 审核时直接放行，由 ODC 执行 SQL
			if !sqlWorkbenchService.isEnableSQLAudit(dbService) {
				sqlWorkbenchService.log.Debugf("SQL audit is not enabled for DBService: %s", dmsDBServiceID)
				return next(c)
			}

			schemaName := sidInfo.schemaName
			if schemaName == "" && sidInfo.dbID > 0 {
				resolved, resolveErr := sqlWorkbenchService.getODCDatabaseName(c.Request().Context(), c, sidInfo.dbID)
				if resolveErr != nil {
					sqlWorkbenchService.log.Warnf("failed to resolve schema from ODC database id %d: %v", sidInfo.dbID, resolveErr)
				} else {
					schemaName = resolved
				}
			}

			// 调用 SQLE 审核接口
			auditResult, err := sqlWorkbenchService.callSQLEAudit(c.Request().Context(), sql, dbService, schemaName)
			if err != nil {
				sqlWorkbenchService.log.Errorf("call SQLE audit failed: %v", err)
				return errors.New(locale.Bundle.LocalizeMsgByCtx(c.Request().Context(), locale.SqlWorkbenchAuditCallSQLEErr))
			}

			// 拦截响应并添加审核结果
			execCtx := &streamExecuteRequestContext{
				sql:             sql,
				datasourceID:    datasourceID,
				schemaName:      schemaName,
				isExecuteAnyway: isExecuteAnyway,
			}
			return sqlWorkbenchService.interceptAndAddAuditResult(c, next, dmsUserId, auditResult, dbService, execCtx)
		}
	}
}

// streamExecuteSidInfo 从 ODC streamExecute 请求的 sid 中解析出的会话上下文
type streamExecuteSidInfo struct {
	datasourceID string
	schemaName   string
	dbID         int
}

// parseStreamExecuteRequest 解析 streamExecute 请求体，提取 SQL、会话 sid 与 isExecuteAnyway
func (sqlWorkbenchService *SqlWorkbenchService) parseStreamExecuteRequest(bodyBytes []byte) (sql string, sidInfo *streamExecuteSidInfo, isExecuteAnyway bool, err error) {
	var requestBody map[string]interface{}
	if err := json.Unmarshal(bodyBytes, &requestBody); err != nil {
		return "", nil, false, fmt.Errorf("failed to unmarshal request body: %v", err)
	}

	if sqlVal, ok := requestBody["sql"]; ok {
		if sqlStr, ok := sqlVal.(string); ok {
			sql = sqlStr
		}
	}

	isExecuteAnyway = parseIsExecuteAnywayFromRequest(requestBody)

	if sidVal, ok := requestBody["sid"]; ok {
		if sidStr, ok := sidVal.(string); ok {
			sidInfo, err = sqlWorkbenchService.parseStreamExecuteSid(sidStr)
			if err != nil {
				sqlWorkbenchService.log.Debugf("failed to parse streamExecute sid: %v", err)
			}
		}
	}

	return sql, sidInfo, isExecuteAnyway, nil
}

func parseIsExecuteAnywayFromRequest(requestBody map[string]interface{}) bool {
	isExecuteAnywayVal, ok := requestBody["isExecuteAnyway"]
	if !ok || isExecuteAnywayVal == nil {
		return false
	}

	switch val := isExecuteAnywayVal.(type) {
	case bool:
		return val
	case string:
		parsed, err := strconv.ParseBool(val)
		if err == nil {
			return parsed
		}
	}

	return false
}

// parseStreamExecuteSid 解析 ODC sid（与 pathUtil.generateDatabaseSid 对齐）：
// - sid:{sessionId}:d:{dbName} — 选库后执行 SQL，dbName 为 encodeURIComponent 编码
// - sid:{sessionId}:did:{databaseId} — 按库 ID 建会话
// - sid:{base64SessionJSON} — 无库后缀，JSON 含 dsId/dbId
// 其中 sessionId 常为 ODC DefaultConnectSessionIdGenerator 生成的 base64 JSON。
func (sqlWorkbenchService *SqlWorkbenchService) parseStreamExecuteSid(sid string) (*streamExecuteSidInfo, error) {
	if !strings.HasPrefix(sid, "sid:") {
		return nil, fmt.Errorf("invalid sid format, missing 'sid:' prefix")
	}
	rest := strings.TrimPrefix(sid, "sid:")
	info := &streamExecuteSidInfo{}

	// 必须先匹配 :did:，因其包含 :d: 子串
	if didMarker := strings.LastIndex(rest, ":did:"); didMarker != -1 {
		dbPart := rest[didMarker+5:]
		prefix := rest[:didMarker]
		dbID, err := strconv.Atoi(dbPart)
		if err != nil {
			return nil, fmt.Errorf("invalid database id in sibd: %v", err)
		}
		info.dbID = dbID
		if err := sqlWorkbenchService.fillStreamExecuteSidFromBase64(prefix, info); err != nil {
			sqlWorkbenchService.log.Debugf("sid prefix is not base64 session JSON, skip: %v", err)
		}
		return info, nil
	}
	if dMarker := strings.LastIndex(rest, ":d:"); dMarker != -1 {
		dbPart := rest[dMarker+3:]
		prefix := rest[:dMarker]
		schemaName, err := url.QueryUnescape(dbPart)
		if err != nil {
			return nil, fmt.Errorf("failed to decode database name from sid: %v", err)
		}
		info.schemaName = schemaName
		if err := sqlWorkbenchService.fillStreamExecuteSidFromBase64(prefix, info); err != nil {
			sqlWorkbenchService.log.Debugf("sid prefix is not base64 session JSON, skip: %v", err)
		}
		return info, nil
	}

	if err := sqlWorkbenchService.fillStreamExecuteSidFromBase64(rest, info); err != nil {
		return nil, err
	}
	return info, nil
}

func (sqlWorkbenchService *SqlWorkbenchService) fillStreamExecuteSidFromBase64(encoded string, info *streamExecuteSidInfo) error {
	decodedBytes, err := base64.URLEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("failed to decode base64 sid: %v", err)
	}
	var sidData struct {
		DbId int `json:"dbId"`
		DsId int `json:"dsId"`
	}
	if err := json.Unmarshal(decodedBytes, &sidData); err != nil {
		return fmt.Errorf("failed to unmarshal sid JSON: %v", err)
	}
	info.datasourceID = fmt.Sprintf("%d", sidData.DsId)
	info.dbID = sidData.DbId
	return nil
}

// getODCDatabaseName 通过 ODC MetaDB 中的 databaseId 查询库名，作为 SQLE 审核的 schema 上下文
func (sqlWorkbenchService *SqlWorkbenchService) getODCDatabaseName(ctx context.Context, c echo.Context, dbID int) (string, error) {
	if dbID <= 0 {
		return "", nil
	}
	if sqlWorkbenchService.cfg == nil || sqlWorkbenchService.cfg.Host == "" || sqlWorkbenchService.cfg.Port == "" {
		return "", fmt.Errorf("sql workbench is not configured")
	}
	odcURL := fmt.Sprintf("http://%s:%s/api/v2/database/databases/%d", sqlWorkbenchService.cfg.Host, sqlWorkbenchService.cfg.Port, dbID)
	header := map[string]string{}
	var cookieParts []string
	for _, cookie := range c.Request().Cookies() {
		if cookie.Name == ODCSessionCookieName || cookie.Name == ODCXsrfTokenCookieName {
			cookieParts = append(cookieParts, fmt.Sprintf("%s=%s", cookie.Name, cookie.Value))
		}
	}
	if len(cookieParts) > 0 {
		header["Cookie"] = strings.Join(cookieParts, "; ")
	}
	reply := struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}{}
	if err := pkgHttp.Get(ctx, odcURL, header, nil, &reply); err != nil {
		return "", err
	}
	return reply.Data.Name, nil
}

// getDMSUserIdFromRequest 从请求中获取 DMS 用户 ID
func (sqlWorkbenchService *SqlWorkbenchService) getDMSUserIdFromRequest(c echo.Context) (string, error) {
	var dmsToken string
	for _, cookie := range c.Cookies() {
		if cookie.Name == pkgConst.DMSToken {
			dmsToken = cookie.Value
			break
		}
	}

	if dmsToken == "" {
		return "", fmt.Errorf("dms token is empty")
	}

	dmsUserId, err := jwt.ParseUidFromJwtTokenStr(dmsToken)
	if err != nil {
		return "", fmt.Errorf("failed to parse dms user id from token: %v", err)
	}

	return dmsUserId, nil
}

// getDMSDBServiceIDFromCache 从 sql_workbench_datasource_caches 表获取 dms_db_service_id
func (sqlWorkbenchService *SqlWorkbenchService) getDMSDBServiceIDFromCache(ctx context.Context, datasourceID, dmsUserID string) (string, error) {
	// 尝试将 datasourceID 转换为 int64（ODC 的 datasource ID 通常是数字）
	var sqlWorkbenchDatasourceID int64
	if _, err := fmt.Sscanf(datasourceID, "%d", &sqlWorkbenchDatasourceID); err != nil {
		// 如果转换失败，尝试直接使用字符串作为 datasource ID
		sqlWorkbenchService.log.Debugf("Failed to convert datasourceID to int64, trying to find by string: %s", datasourceID)
	}

	// 从缓存表中查找，需要根据 sql_workbench_datasource_id 和 dms_user_id 查找
	// 由于缓存表可能没有直接存储 sql_workbench_datasource_id，我们需要通过其他方式查找
	// 这里先尝试通过用户 ID 获取所有数据源，然后匹配
	datasources, err := sqlWorkbenchService.sqlWorkbenchDatasourceRepo.GetSqlWorkbenchDatasourcesByUserID(ctx, dmsUserID)
	if err != nil {
		return "", fmt.Errorf("failed to get datasources by user id: %v", err)
	}

	// 如果 datasourceID 是数字，尝试匹配 SqlWorkbenchDatasourceID
	if sqlWorkbenchDatasourceID > 0 {
		for _, ds := range datasources {
			if ds.SqlWorkbenchDatasourceID == sqlWorkbenchDatasourceID {
				return ds.DMSDBServiceID, nil
			}
		}
	}

	// 如果找不到，返回第一个匹配的数据源（临时方案，后续可能需要更精确的匹配逻辑）
	if len(datasources) > 0 {
		// 这里可以根据实际业务逻辑选择合适的数据源
		// 暂时返回第一个数据源的 dms_db_service_id
		return datasources[0].DMSDBServiceID, nil
	}

	return "", fmt.Errorf("no datasource found for datasourceID: %s, userID: %s", datasourceID, dmsUserID)
}

// isEnableSQLAudit 检查是否启用 SQL 审核
func (sqlWorkbenchService *SqlWorkbenchService) isEnableSQLAudit(dbService *biz.DBService) bool {
	if dbService.SQLEConfig == nil || dbService.SQLEConfig.SQLQueryConfig == nil {
		return false
	}
	return dbService.SQLEConfig.AuditEnabled && dbService.SQLEConfig.SQLQueryConfig.AuditEnabled
}

// normalizeSQLEAuditSchemaName 将 ODC SQL Server / PostgreSQL 的 database.schema 组合归一化为 SQLE 连接库名。
// ODC 将 SQL Server 与 PostgreSQL 的 database.schema 平铺为 schema 名（如 TestDB.dbo、testdb.public），
// 而 SQLE 直连审核会把 schema_name 当作连接的数据库名。
func normalizeSQLEAuditSchemaName(dbType, schemaName string) string {
	if dbType != string(pkgConst.DBTypeSQLServer) && dbType != string(pkgConst.DBTypePostgreSQL) {
		return schemaName
	}
	if idx := strings.Index(schemaName, "."); idx > 0 {
		return schemaName[:idx]
	}
	return schemaName
}

// callSQLEAudit 调用 SQLE 直接审核接口
func (sqlWorkbenchService *SqlWorkbenchService) callSQLEAudit(ctx context.Context, sql string, dbService *biz.DBService, schemaName string) (*cloudbeaver.AuditSQLReply, error) {
	// 获取 SQLE 服务地址
	target, err := sqlWorkbenchService.proxyTargetRepo.GetProxyTargetByName(ctx, _const.SqleComponentName)
	if err != nil {
		return nil, fmt.Errorf("failed to get SQLE proxy target: %v", err)
	}

	sqleAddr := fmt.Sprintf("%s/v2/sql_audit", target.URL.String())
	schemaName = normalizeSQLEAuditSchemaName(dbService.DBType, schemaName)

	auditReq := cloudbeaver.AuditSQLReq{
		InstanceType:     dbService.DBType,
		SQLContent:       sql,
		SQLType:          "sql",
		ProjectId:        dbService.ProjectUID,
		InstanceName:     dbService.Name,
		RuleTemplateName: dbService.SQLEConfig.SQLQueryConfig.RuleTemplateName,
		SchemaName:       schemaName,
	}

	// 设置请求头
	header := map[string]string{
		"Authorization": pkgHttp.DefaultDMSToken,
	}

	// 调用 SQLE 审核接口
	reply := &cloudbeaver.AuditSQLReply{}
	if err := pkgHttp.POST(ctx, sqleAddr, header, auditReq, reply); err != nil {
		return nil, fmt.Errorf("failed to call SQLE audit API: %v", err)
	}

	if reply.Code != 0 {
		return nil, fmt.Errorf("SQLE audit API returned error code %v: %v", reply.Code, reply.Message)
	}

	return reply, nil
}

// interceptAndAddAuditResult 拦截响应并添加审核结果
func (sqlWorkbenchService *SqlWorkbenchService) interceptAndAddAuditResult(c echo.Context, next echo.HandlerFunc, userId string, auditResult *cloudbeaver.AuditSQLReply, dbService *biz.DBService, execCtx *streamExecuteRequestContext) error {
	allowQueryWhenLessThanAuditLevel := dbService.GetAllowQueryWhenLessThanAuditLevel()
	auditPassed := isAuditSuccessful(auditResult, allowQueryWhenLessThanAuditLevel)

	if !auditPassed && !execCtx.isExecuteAnyway {
		return sqlWorkbenchService.buildAuditResponseWithoutExecution(c, userId, auditResult, dbService)
	}

	if blocked, err := sqlWorkbenchService.checkMaintenanceTime(c, userId, auditResult.Data.SQLResults, dbService); blocked || err != nil {
		return err
	}

	if sqlWorkbenchService.shouldExecuteByWorkflow(dbService, auditResult.Data.SQLResults) {
		return sqlWorkbenchService.executeNonDQLByWorkflow(c, userId, execCtx, auditResult, dbService)
	}

	return sqlWorkbenchService.executeAndAddAuditResult(c, next, auditResult, dbService)
}

// buildAuditResponseWithoutExecution 构造审核响应，不执行真实的 SQL
func (sqlWorkbenchService *SqlWorkbenchService) buildAuditResponseWithoutExecution(c echo.Context, userId string, auditResult *cloudbeaver.AuditSQLReply, dbService *biz.DBService) error {
	// 构造 SQL 条目列表
	sqlItems := make([]StreamExecuteSQLItem, 0, len(auditResult.Data.SQLResults))
	for _, sqlResult := range auditResult.Data.SQLResults {
		// 转换审核结果为 violatedRules 格式
		violatedRules := sqlWorkbenchService.convertSQLEAuditToViolatedRules(&sqlResult)

		sqlItem := StreamExecuteSQLItem{
			SQLTuple: StreamExecuteSQLTuple{
				ExecutedSQL: sqlResult.ExecSQL,
				Offset:      int(sqlResult.Number),
				OriginalSQL: sqlResult.ExecSQL,
				SQLID:       fmt.Sprintf("sqle-audit-%d", sqlResult.Number),
			},
			ViolatedRules: violatedRules,
		}
		sqlItems = append(sqlItems, sqlItem)
	}

	// 构造响应数据
	responseData := StreamExecuteData{
		ApprovalRequired:        true, // 需要审批
		LogicalSQL:              false,
		RequestID:               nil,
		SQLs:                    sqlItems,
		UnauthorizedDBResources: nil,
		ViolatedRules:           []interface{}{},
	}

	// 构造完整响应
	response := StreamExecuteResponse{
		Data:           responseData,
		DurationMillis: 0,
		HTTPStatus:     "OK",
		RequestID:      fmt.Sprintf("dms-audit-%d", time.Now().UnixNano()),
		Server:         "DMS",
		Successful:     true,
		Timestamp:      float64(time.Now().Unix()),
		TraceID:        c.Response().Header().Get("X-Trace-ID"),
	}

	// 记录审核拦截的操作日志
	if err := sqlWorkbenchService.saveAuditBlockedLog(c, userId, auditResult, dbService); err != nil {
		sqlWorkbenchService.log.Errorf("failed to save audit blocked log: %v", err)
		// 日志记录失败不影响响应返回
	}

	// 返回 JSON 响应
	return c.JSON(http.StatusOK, response)
}

// saveAuditBlockedLog 记录审核拦截的操作日志
func (sqlWorkbenchService *SqlWorkbenchService) saveAuditBlockedLog(c echo.Context, userId string, auditResult *cloudbeaver.AuditSQLReply, dbService *biz.DBService) error {
	ctx := context.Background()

	// 提取 session ID
	sessionID := extractSessionID(c.Request().URL.Path)

	// 对每个被拦截的 SQL 记录日志
	for _, sqlResult := range auditResult.Data.SQLResults {
		// 生成 UID
		uid, err := pkgRand.GenStrUid()
		if err != nil {
			sqlWorkbenchService.log.Errorf("failed to generate UID: %v", err)
			continue
		}

		// 获取 SQL 内容
		sql := sqlResult.ExecSQL

		// 构建操作详情
		opDetail := i18nPkg.ConvertStr2I18nAsDefaultLang(sql)

		// 转换审核结果
		auditResults := sqlWorkbenchService.convertToAuditResults(&sqlResult)

		// 判断是否审核通过
		isAuditPass := false // 被拦截的 SQL 默认未通过审核

		// 创建操作日志 - 标记为审核失败（被拦截）
		now := time.Now()
		cbOperationLog := biz.CbOperationLog{
			UID:               uid,
			OpPersonUID:       userId,
			OpTime:            &now,
			DBServiceUID:      dbService.UID,
			OpType:            biz.CbOperationLogTypeSql,
			I18nOpDetail:      opDetail,
			OpSessionID:       &sessionID,
			ProjectID:         dbService.ProjectUID,
			OpHost:            c.RealIP(),
			AuditResults:      auditResults,
			IsAuditPass:       &isAuditPass,
			ExecResult:        "",
			ExecTotalSec:      0,
			ResultSetRowCount: 0,
		}

		// 保存操作日志
		if err := sqlWorkbenchService.cbOperationLogUsecase.SaveCbOperationLog(ctx, &cbOperationLog); err != nil {
			sqlWorkbenchService.log.Errorf("failed to save operation log: %v", err)
			// 继续处理其他 SQL
		}
	}

	return nil
}

// convertToAuditResults 将审核结果转换为 model.AuditResults 格式
func (sqlWorkbenchService *SqlWorkbenchService) convertToAuditResults(sqlResult *cloudbeaver.AuditSQLResV2) dbmodel.AuditResults {
	var auditResults dbmodel.AuditResults
	for _, result := range sqlResult.AuditResult {
		auditResult := dbmodel.AuditResult{
			Level:           result.Level,
			RuleName:        "", // SQLE 返回的审核结果中没有 RuleName，如果需要可以从 Message 中提取
			ExecutionFailed: result.ExecutionFailed,
			I18nAuditResultInfo: dbmodel.I18nAuditResultInfo{
				language.Chinese: dbmodel.AuditResultInfo{
					Message:   result.Message,
					ErrorInfo: "",
				},
			},
		}
		auditResults = append(auditResults, auditResult)
	}
	return auditResults
}

// extractSessionID 从路径中提取 session ID
func extractSessionID(path string) string {
	// 匹配类似: /api/v2/datasource/sessions/sid:{sessionId}/sqls/getMoreResults
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, "sid:") {
			return part
		}
		if i < len(parts)-1 && part == "sessions" && strings.HasPrefix(parts[i+1], "sid:") {
			return parts[i+1]
		}
	}
	return ""
}

// executeAndAddAuditResult 执行真实请求并添加审核结果
func (sqlWorkbenchService *SqlWorkbenchService) executeAndAddAuditResult(c echo.Context, next echo.HandlerFunc, auditResult *cloudbeaver.AuditSQLReply, dbService *biz.DBService) error {
	// 创建响应拦截器
	srw := NewStreamExecuteResponseWriter(c)
	cloudbeaverResBuf := srw.Buffer
	c.Response().Writer = srw

	defer func() {
		// 在 defer 中处理响应
		if srw.Status != 0 {
			srw.Original.WriteHeader(srw.Status)
		}

		// 读取响应内容
		responseBytes := cloudbeaverResBuf.Bytes()
		if len(responseBytes) == 0 {
			return
		}

		// 如果是 gzip 压缩响应，先解压
		responseBytes, wasGzip, err := sqlWorkbenchService.decodeResponseBody(cloudbeaverResBuf.Bytes(), srw.Header().Get("Content-Encoding"))
		if err != nil {
			sqlWorkbenchService.log.Debugf("Failed to decode response body, returning original response: %v", err)
			srw.Original.Write(cloudbeaverResBuf.Bytes())
			return
		}

		// 如果解压过，先移除 Content-Encoding，后续根据需要重新设置
		if wasGzip {
			srw.Original.Header().Del("Content-Encoding")
		}

		// 解析响应 JSON
		var responseBody StreamExecuteResponse
		if err := json.Unmarshal(responseBytes, &responseBody); err != nil {
			sqlWorkbenchService.log.Debugf("Failed to unmarshal response, returning original response: %v", err)
			// 如果解析失败，直接返回原始响应
			srw.Original.Write(cloudbeaverResBuf.Bytes())
			return
		}

		// 添加审核结果到响应的 data 字段中
		if auditResult != nil && auditResult.Data != nil && auditResult.Data.PassRate != 1 {
			// 将 SQLE 审核结果整合到每个 SQL 条目中
			sqlWorkbenchService.mergeSQLEAuditResults(&responseBody.Data, auditResult.Data, dbService)
		}

		// 重新序列化响应
		modifiedResponse, err := json.Marshal(responseBody)
		if err != nil {
			sqlWorkbenchService.log.Errorf("Failed to marshal modified response: %v", err)
			srw.Original.Write(cloudbeaverResBuf.Bytes())
			return
		}

		finalResponse := modifiedResponse
		if wasGzip {
			encoded, err := sqlWorkbenchService.encodeResponseBody(modifiedResponse)
			if err != nil {
				sqlWorkbenchService.log.Errorf("Failed to re-encode gzip response: %v", err)
				srw.Original.Write(cloudbeaverResBuf.Bytes())
				return
			}
			finalResponse = encoded
			srw.Original.Header().Set("Content-Encoding", "gzip")
		}

		// 更新 Content-Length
		header := srw.Original.Header()
		header.Set("Content-Length", fmt.Sprintf("%d", len(finalResponse)))

		// 如果拦截过程中未显式写入状态码，默认使用 200
		statusCode := srw.Status
		if statusCode == 0 {
			statusCode = http.StatusOK
		}
		srw.Original.WriteHeader(statusCode)

		// 写入修改后的响应
		if _, err := srw.Original.Write(finalResponse); err != nil {
			sqlWorkbenchService.log.Errorf("Failed to write modified response: %v", err)
		}
	}()

	// 执行下一个处理器
	return next(c)
}

// decodeResponseBody 根据 Content-Encoding 判断是否需要解压
func (sqlWorkbenchService *SqlWorkbenchService) decodeResponseBody(body []byte, contentEncoding string) ([]byte, bool, error) {
	if len(body) == 0 {
		return body, false, nil
	}
	isGzip := utils.IsGzip(body)
	if !isGzip {
		return body, false, nil
	}
	gzipBytes, err := utils.DecodeGzipBytes(body)
	if err != nil {
		return nil, true, fmt.Errorf("Gzip decode error: %v", err)
	}
	return gzipBytes, true, nil
}

// encodeResponseBody 将响应体按照 gzip 编码
func (sqlWorkbenchService *SqlWorkbenchService) encodeResponseBody(body []byte) ([]byte, error) {
	var buf bytes.Buffer
	gzipWriter := gzip.NewWriter(&buf)
	if _, err := gzipWriter.Write(body); err != nil {
		gzipWriter.Close()
		return nil, fmt.Errorf("failed to gzip response body: %w", err)
	}
	if err := gzipWriter.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize gzip response body: %w", err)
	}
	return buf.Bytes(), nil
}

// mergeSQLEAuditResults 将 SQLE 审核结果整合到 sqls 数组中
func (sqlWorkbenchService *SqlWorkbenchService) mergeSQLEAuditResults(data *StreamExecuteData, auditData *cloudbeaver.AuditResDataV2, dbService *biz.DBService) {
	// 创建 SQL 到审核结果的映射
	sqlAuditMap := make(map[string]*cloudbeaver.AuditSQLResV2)
	for i := range auditData.SQLResults {
		sqlResult := &auditData.SQLResults[i]
		// 使用 exec_sql 作为 key，去除首尾空格和分号
		normalizedSQL := strings.TrimSpace(strings.TrimSuffix(sqlResult.ExecSQL, ";"))
		sqlAuditMap[normalizedSQL] = sqlResult
	}

	// 设置 ApprovalRequired 为 false，表示已通过审核可以执行
	// 注意：如果需要审批，在 interceptAndAddAuditResult 中已经拦截，不会执行到这里
	data.ApprovalRequired = false

	// 遍历 sqls 数组，为每个 SQL 条目添加 SQLE 审核结果
	for i := range data.SQLs {
		sqlItem := &data.SQLs[i]

		// 尝试从 originalSql 或 executedSql 匹配审核结果
		var matchedAuditResult *cloudbeaver.AuditSQLResV2
		normalizedSQL := strings.TrimSpace(strings.TrimSuffix(sqlItem.SQLTuple.OriginalSQL, ";"))
		if auditResult, found := sqlAuditMap[normalizedSQL]; found {
			matchedAuditResult = auditResult
		}

		if matchedAuditResult == nil {
			normalizedSQL = strings.TrimSpace(strings.TrimSuffix(sqlItem.SQLTuple.ExecutedSQL, ";"))
			if auditResult, found := sqlAuditMap[normalizedSQL]; found {
				matchedAuditResult = auditResult
			}
		}

		// 如果找到匹配的审核结果，将其转换为 violatedRules 格式并添加
		if matchedAuditResult != nil {
			sqleViolatedRules := sqlWorkbenchService.convertSQLEAuditToViolatedRules(matchedAuditResult)
			if len(sqleViolatedRules) > 0 {
				sqlItem.ViolatedRules = sqleViolatedRules
			}
		}
	}
}

// isAuditSuccessful 判断审核是否放行，语义对齐 CloudBeaver AuditSQL / IsSuccess
func isAuditSuccessful(auditResult *cloudbeaver.AuditSQLReply, allowQueryWhenLessThanAuditLevel string) bool {
	if auditResult == nil || auditResult.Data == nil {
		return false
	}

	for _, sqlResult := range auditResult.Data.SQLResults {
		for _, res := range sqlResult.AuditResult {
			if res.ExecutionFailed {
				return false
			}
		}
	}

	if auditResult.Data.PassRate == 0 {
		return cloudbeaver.AllowQuery(allowQueryWhenLessThanAuditLevel, auditResult.Data.SQLResults)
	}

	return true
}

// shouldRequireApproval 根据审核放行语义判断是否需要审批
func (sqlWorkbenchService *SqlWorkbenchService) shouldRequireApproval(auditResult *cloudbeaver.AuditSQLReply, allowQueryWhenLessThanAuditLevel string) bool {
	return !isAuditSuccessful(auditResult, allowQueryWhenLessThanAuditLevel)
}

// checkMaintenanceTime 检查运维时间管控（ODC 工作台）
// 返回 blocked=true 表示已构造拦截响应，调用方应立即返回
func (sqlWorkbenchService *SqlWorkbenchService) checkMaintenanceTime(c echo.Context, userID string, auditResults []cloudbeaver.AuditSQLResV2, dbService *biz.DBService) (blocked bool, err error) {
	if sqlWorkbenchService.maintenanceTimeUsecase == nil {
		return false, fmt.Errorf("maintenance time usecase is nil")
	}

	if userID == "" {
		return false, fmt.Errorf("current user uid is empty")
	}

	sqlTypes := make([]string, 0, len(auditResults))
	for _, r := range auditResults {
		sqlTypes = append(sqlTypes, r.SQLType)
	}

	var sqlQueryConfig *biz.SQLQueryConfig
	if dbService != nil && dbService.SQLEConfig != nil {
		sqlQueryConfig = dbService.SQLEConfig.SQLQueryConfig
	}

	allowed, message, checkErr := sqlWorkbenchService.maintenanceTimeUsecase.CheckSQLExecutionAllowed(
		c.Request().Context(),
		userID,
		sqlTypes,
		time.Now(),
		sqlQueryConfig,
	)
	if checkErr != nil {
		sqlWorkbenchService.log.Errorf("check maintenance time failed: %v", checkErr)
		return false, checkErr
	}
	if !allowed {
		return true, sqlWorkbenchService.buildWorkflowErrorResponse(c, message)
	}
	return false, nil
}

// convertSQLEAuditToViolatedRules 将 SQLE 审核结果转换为 violatedRules 格式
func (sqlWorkbenchService *SqlWorkbenchService) convertSQLEAuditToViolatedRules(auditResult *cloudbeaver.AuditSQLResV2) []StreamExecuteRule {
	var violatedRules []StreamExecuteRule

	// 将 SQLE 的 audit_result 转换为 violatedRules 格式
	for _, auditItem := range auditResult.AuditResult {
		// 映射 level 字符串到数字
		levelNum := sqlWorkbenchService.mapAuditLevelToNumber(auditItem.Level)

		violatedRule := StreamExecuteRule{
			AppliedDialectTypes: nil,
			CreateTime:          nil,
			Enabled:             nil,
			ID:                  nil,
			Level:               levelNum,
			Metadata:            nil,
			OrganizationID:      nil,
			Properties:          nil,
			RulesetID:           nil,
			UpdateTime:          nil,
			Violation: StreamExecuteViolation{
				Level:            levelNum,
				LocalizedMessage: auditItem.Message,
				Offset:           0, // SQLE 审核结果可能没有 offset 信息
				Start:            0,
				Stop:             0,
				Text:             auditResult.ExecSQL,
			},
		}
		violatedRules = append(violatedRules, violatedRule)
	}

	return violatedRules
}

// mapAuditLevelToNumber 将审核级别字符串映射到数字
// normal=0, notice=3, warn=1, error=2
func (sqlWorkbenchService *SqlWorkbenchService) mapAuditLevelToNumber(level string) int {
	switch strings.ToLower(level) {
	case "normal":
		return 0
	case "notice":
		return 3
	case "warn":
		return 1
	case "error":
		return 2
	default:
		return 0 // 默认为 normal
	}
}

// StreamExecuteResponse streamExecute 接口响应结构
type StreamExecuteResponse struct {
	Data           StreamExecuteData `json:"data"`
	DurationMillis int64             `json:"durationMillis"`
	HTTPStatus     string            `json:"httpStatus"`
	RequestID      string            `json:"requestId"`
	Server         string            `json:"server"`
	Successful     bool              `json:"successful"`
	Timestamp      float64           `json:"timestamp"`
	TraceID        string            `json:"traceId"`
}

// StreamExecuteData streamExecute 响应中的 data 字段
type StreamExecuteData struct {
	ApprovalRequired        bool                       `json:"approvalRequired"`
	LogicalSQL              bool                       `json:"logicalSql"`
	RequestID               *string                    `json:"requestId"`
	SQLs                    []StreamExecuteSQLItem     `json:"sqls"`
	UnauthorizedDBResources interface{}                `json:"unauthorizedDBResources"`
	ViolatedRules           []interface{}              `json:"violatedRules"`
	WorkflowInfo            *StreamExecuteWorkflowInfo `json:"workflowInfo,omitempty"`
	ErrorMessage            string                     `json:"errorMessage,omitempty"`
}

// StreamExecuteSQLItem SQL 条目
type StreamExecuteSQLItem struct {
	SQLTuple      StreamExecuteSQLTuple `json:"sqlTuple"`
	ViolatedRules []StreamExecuteRule   `json:"violatedRules"`
}

// StreamExecuteSQLTuple SQL 元组
type StreamExecuteSQLTuple struct {
	ExecutedSQL string `json:"executedSql"`
	Offset      int    `json:"offset"`
	OriginalSQL string `json:"originalSql"`
	SQLID       string `json:"sqlId"`
}

// StreamExecuteRule 违反的规则
type StreamExecuteRule struct {
	AppliedDialectTypes interface{}            `json:"appliedDialectTypes"`
	CreateTime          interface{}            `json:"createTime"`
	Enabled             interface{}            `json:"enabled"`
	ID                  interface{}            `json:"id"`
	Level               int                    `json:"level"`
	Metadata            interface{}            `json:"metadata"`
	OrganizationID      interface{}            `json:"organizationId"`
	Properties          interface{}            `json:"properties"`
	RulesetID           interface{}            `json:"rulesetId"`
	UpdateTime          interface{}            `json:"updateTime"`
	Violation           StreamExecuteViolation `json:"violation"`
}

// StreamExecuteViolation 违反详情
type StreamExecuteViolation struct {
	Level            int    `json:"level"`
	LocalizedMessage string `json:"localizedMessage"`
	Offset           int    `json:"offset"`
	Start            int    `json:"start"`
	Stop             int    `json:"stop"`
	Text             string `json:"text"`
}

// SQLEAuditResultSummary SQLE 审核结果汇总
type SQLEAuditResultSummary struct {
	AuditLevel string  `json:"audit_level"`
	Score      int32   `json:"score"`
	PassRate   float64 `json:"pass_rate"`
}

// StreamExecuteResponseWriter 响应拦截器，用于捕获响应内容
type StreamExecuteResponseWriter struct {
	echo.Response
	Buffer   *bytes.Buffer
	Original http.ResponseWriter
	Status   int
}

func NewStreamExecuteResponseWriter(c echo.Context) *StreamExecuteResponseWriter {
	buf := new(bytes.Buffer)
	return &StreamExecuteResponseWriter{
		Response: *c.Response(),
		Buffer:   buf,
		Original: c.Response().Writer,
	}
}

func (w *StreamExecuteResponseWriter) Write(b []byte) (int, error) {
	// 如果未设置状态码，则补默认值
	if w.Status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	// 写入 buffer，不立即写给客户端
	return w.Buffer.Write(b)
}

func (w *StreamExecuteResponseWriter) WriteHeader(code int) {
	w.Status = code
}
