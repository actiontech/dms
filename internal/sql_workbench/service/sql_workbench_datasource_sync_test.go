package sql_workbench

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/actiontech/dms/internal/dms/biz"
	"github.com/actiontech/dms/internal/sql_workbench/client"
	wbconfig "github.com/actiontech/dms/internal/sql_workbench/config"
	utilLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
)

const datasourceSyncTestCookie = "JSESSIONID=session; XSRF-TOKEN=xsrf"
const datasourceSyncTestName = "default:mysql57-test"

type fakeProjectRepoForDatasourceSync struct{}

func (f *fakeProjectRepoForDatasourceSync) SaveProject(context.Context, *biz.Project) error {
	return nil
}
func (f *fakeProjectRepoForDatasourceSync) BatchSaveProjects(context.Context, []*biz.Project) error {
	return nil
}
func (f *fakeProjectRepoForDatasourceSync) ListProjects(context.Context, *biz.ListProjectsOption, string) ([]*biz.Project, int64, error) {
	return nil, 0, nil
}
func (f *fakeProjectRepoForDatasourceSync) GetProject(_ context.Context, projectUid string) (*biz.Project, error) {
	return &biz.Project{UID: projectUid, Name: "default"}, nil
}
func (f *fakeProjectRepoForDatasourceSync) GetProjectByName(context.Context, string) (*biz.Project, error) {
	return nil, nil
}
func (f *fakeProjectRepoForDatasourceSync) GetProjectByNames(context.Context, []string) ([]*biz.Project, error) {
	return nil, nil
}
func (f *fakeProjectRepoForDatasourceSync) UpdateProject(context.Context, *biz.Project) error {
	return nil
}
func (f *fakeProjectRepoForDatasourceSync) DelProject(context.Context, string) error { return nil }
func (f *fakeProjectRepoForDatasourceSync) UpdateDBServiceBusiness(context.Context, string, string, string) error {
	return nil
}

type recordingSqlWorkbenchDatasourceRepo struct {
	saved          []*biz.SqlWorkbenchDatasource
	failIfCanceled bool
}

func (r *recordingSqlWorkbenchDatasourceRepo) GetSqlWorkbenchDatasourceByDMSDBServiceID(context.Context, string, string, string) (*biz.SqlWorkbenchDatasource, bool, error) {
	return nil, false, nil
}

func (r *recordingSqlWorkbenchDatasourceRepo) SaveSqlWorkbenchDatasourceCache(ctx context.Context, datasource *biz.SqlWorkbenchDatasource) error {
	if r.failIfCanceled {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	copied := *datasource
	r.saved = append(r.saved, &copied)
	return nil
}

func (r *recordingSqlWorkbenchDatasourceRepo) DeleteSqlWorkbenchDatasourceCache(context.Context, string, string, string) error {
	return nil
}

func (r *recordingSqlWorkbenchDatasourceRepo) DeleteSqlWorkbenchDatasourceCachesByUserID(context.Context, string) error {
	return nil
}

func (r *recordingSqlWorkbenchDatasourceRepo) GetSqlWorkbenchDatasourcesByUserID(context.Context, string) ([]*biz.SqlWorkbenchDatasource, error) {
	return nil, nil
}

func testDatasourceSyncPublicKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	pubBytes, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(pubBytes)
}

func newDatasourceSyncTestService(t *testing.T, handler http.HandlerFunc, repo biz.SqlWorkbenchDatasourceRepo, logBuf *bytes.Buffer) *SqlWorkbenchService {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse httptest url: %v", err)
	}
	host, port, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("split httptest host: %v", err)
	}

	logger := utilLog.NewMyLogger(logBuf)
	helper := utilLog.NewHelper(logger, utilLog.WithMessageKey("sql_workbench.service"))
	return &SqlWorkbenchService{
		log:                        helper,
		client:                     client.NewSqlWorkbenchClient(&wbconfig.SqlWorkbenchOpts{Host: host, Port: port}, logger),
		dbServiceUsecase:           &biz.DBServiceUsecase{},
		projectUsecase:             biz.NewProjectUsecase(logger, nil, &fakeProjectRepoForDatasourceSync{}, nil, nil, nil, nil, nil, nil),
		sqlWorkbenchDatasourceRepo: repo,
	}
}

func testSyncDBService() *biz.DBService {
	return &biz.DBService{
		UID:            "2138467883334766592",
		Name:           "mysql57-test",
		DBType:         "MySQL",
		Host:           "10.186.16.126",
		Port:           "3307",
		User:           "testuser",
		Password:       "pwd",
		ProjectUID:     "default",
		AccountPurpose: "default",
	}
}

func testSyncWorkbenchUser() *biz.SqlWorkbenchUser {
	return &biz.SqlWorkbenchUser{
		DMSUserID:          "700200",
		SqlWorkbenchUserId: 2,
	}
}

func writeJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func Test_createDatasourceInSqlWorkbench_conflictExactOneBindsCache(t *testing.T) {
	repo := &recordingSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newDatasourceSyncTestService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/datasources"):
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"successful": false,
				"code":       "DuplicatedExists",
				"message":    "ODC_CONNECTION already exists",
			})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/datasources"):
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": []map[string]interface{}{
						{"id": 1, "name": datasourceSyncTestName},
						{"id": 9, "name": "default:other"},
					},
				},
			})
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/datasources/"):
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"successful": true,
				"data":       map[string]interface{}{"id": 1, "name": datasourceSyncTestName},
			})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}, repo, logBuf)

	err := svc.createDatasourceInSqlWorkbench(context.Background(), testSyncDBService(), testSyncWorkbenchUser(), testDatasourceSyncPublicKey(t), datasourceSyncTestCookie, 10001, 1)
	if err != nil {
		t.Fatalf("expected bind success, got %v", err)
	}
	if len(repo.saved) != 1 {
		t.Fatalf("expected 1 cache row, got %#v", repo.saved)
	}
	got := repo.saved[0]
	if got.SqlWorkbenchDatasourceID != 1 || got.DMSDBServiceID != "2138467883334766592" || got.DMSUserID != "700200" {
		t.Fatalf("unexpected cache row: %#v", got)
	}
	if got.DMSDBServiceFingerprint == "" {
		t.Fatal("cache must include current fingerprint")
	}
	if !strings.Contains(logBuf.String(), "冲突反查并自动绑定") || !strings.Contains(logBuf.String(), "ODC ID 1") {
		t.Fatalf("expected reverse-lookup bind log, got %q", logBuf.String())
	}
}

func Test_createDatasourceInSqlWorkbench_conflictZeroExactMatchDoesNotWriteCache(t *testing.T) {
	repo := &recordingSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newDatasourceSyncTestService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"successful": false,
				"code":       "DuplicatedExists",
				"message":    "already exists",
			})
		case r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": []map[string]interface{}{
						{"id": 9, "name": "default:other"},
					},
				},
			})
		default:
			t.Errorf("zero match must not update datasource, got %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}, repo, logBuf)

	err := svc.createDatasourceInSqlWorkbench(context.Background(), testSyncDBService(), testSyncWorkbenchUser(), testDatasourceSyncPublicKey(t), datasourceSyncTestCookie, 10001, 1)
	if err == nil {
		t.Fatal("expected error when exact match count is 0")
	}
	if !strings.Contains(err.Error(), "exact name match found 0") {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(repo.saved) != 0 {
		t.Fatalf("must not write cache on 0 match, got %#v", repo.saved)
	}
}

func Test_createDatasourceInSqlWorkbench_conflictMultipleExactMatchDoesNotWriteCache(t *testing.T) {
	repo := &recordingSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newDatasourceSyncTestService(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"successful": false,
				"code":       "DuplicatedExists",
				"message":    "already exists",
			})
		case r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": []map[string]interface{}{
						{"id": 1, "name": datasourceSyncTestName},
						{"id": 2, "name": datasourceSyncTestName},
					},
				},
			})
		default:
			t.Errorf("multiple match must not update datasource, got %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}, repo, logBuf)

	err := svc.createDatasourceInSqlWorkbench(context.Background(), testSyncDBService(), testSyncWorkbenchUser(), testDatasourceSyncPublicKey(t), datasourceSyncTestCookie, 10001, 1)
	if err == nil {
		t.Fatal("expected error when exact match count is greater than 1")
	}
	if !strings.Contains(err.Error(), "exact name match found 2") {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(repo.saved) != 0 {
		t.Fatalf("must not write cache on multiple match, got %#v", repo.saved)
	}
}

func Test_createDatasourceInSqlWorkbench_canceledRequestContextStillSavesCache(t *testing.T) {
	repo := &recordingSqlWorkbenchDatasourceRepo{failIfCanceled: true}
	logBuf := &bytes.Buffer{}
	svc := newDatasourceSyncTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"successful": true,
			"data":       map[string]interface{}{"id": 1, "name": datasourceSyncTestName},
		})
	}, repo, logBuf)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := svc.createDatasourceInSqlWorkbench(ctx, testSyncDBService(), testSyncWorkbenchUser(), testDatasourceSyncPublicKey(t), datasourceSyncTestCookie, 10001, 1)
	if err != nil {
		t.Fatalf("canceled request ctx must still persist cache, got %v", err)
	}
	if len(repo.saved) != 1 || repo.saved[0].SqlWorkbenchDatasourceID != 1 {
		t.Fatalf("expected cache saved under detached ctx, got %#v", repo.saved)
	}
}

func Test_saveSqlWorkbenchDatasourceCache_canceledContextStillPersists(t *testing.T) {
	repo := &recordingSqlWorkbenchDatasourceRepo{failIfCanceled: true}
	svc := &SqlWorkbenchService{sqlWorkbenchDatasourceRepo: repo}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := svc.saveSqlWorkbenchDatasourceCache(ctx, &biz.SqlWorkbenchDatasource{
		DMSDBServiceID:           "2138467883334766592",
		DMSUserID:                "700200",
		DMSDBServiceFingerprint:  "fp",
		SqlWorkbenchDatasourceID: 1,
		Purpose:                  "default",
	})
	if err != nil {
		t.Fatalf("SaveSqlWorkbenchDatasourceCache must ignore canceled request ctx, got %v", err)
	}
	if len(repo.saved) != 1 {
		t.Fatalf("expected cache persisted, got %#v", repo.saved)
	}
}

func Test_datasourceCachePersistContext_withoutCancelKeepsDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	persistCtx, persistCancel := datasourceCachePersistContext(ctx)
	defer persistCancel()
	if persistCtx.Err() != nil {
		t.Fatalf("detached persist ctx must not inherit cancel, got %v", persistCtx.Err())
	}
	if _, ok := persistCtx.Deadline(); !ok {
		t.Fatal("detached persist ctx must have independent timeout")
	}
}

func Test_findExactSqlWorkbenchDatasource_secondPageExactMatchUniqueHit(t *testing.T) {
	repo := &recordingSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newDatasourceSyncTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		page := r.URL.Query().Get("page")
		switch page {
		case "1":
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": []map[string]interface{}{
						{"id": 9, "name": "default:other"},
					},
					"page": map[string]interface{}{
						"totalPages":    2,
						"totalElements": 2,
					},
				},
			})
		case "2":
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": []map[string]interface{}{
						{"id": 1, "name": datasourceSyncTestName},
					},
					"page": map[string]interface{}{
						"totalPages":    2,
						"totalElements": 2,
					},
				},
			})
		default:
			t.Errorf("unexpected page %s", page)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}, repo, logBuf)

	got, err := svc.findExactSqlWorkbenchDatasource(datasourceSyncTestName, datasourceSyncTestCookie, 10001)
	if err != nil {
		t.Fatalf("page 2 exact match must uniquely hit, got %v", err)
	}
	if got == nil || got.ID != 1 || got.Name != datasourceSyncTestName {
		t.Fatalf("unexpected exact match: %#v", got)
	}
}

func Test_Login_syncDatasourcesContextDetachedAndNotSharedWithPersistTimeout(t *testing.T) {
	src, err := os.ReadFile("sql_workbench_service.go")
	if err != nil {
		t.Fatalf("read Login source: %v", err)
	}
	text := string(src)
	if !strings.Contains(text, "syncCtx, cancelSync := sqlWorkbenchDatasourceSyncContext(c.Request().Context())") {
		t.Fatal("Login() must pass sqlWorkbenchDatasourceSyncContext to round syncDatasources")
	}
	if !strings.Contains(text, "resyncCtx, cancelResync := sqlWorkbenchDatasourceSyncContext(c.Request().Context())") {
		t.Fatal("Login() re-sync must also use sqlWorkbenchDatasourceSyncContext")
	}
	if strings.Contains(text, "syncCtx, cancelSync := datasourceCachePersistContext(c.Request().Context())") {
		t.Fatal("Login() round sync must not reuse 30s persist context")
	}

	reqCtx, cancel := context.WithCancel(context.Background())
	cancel()

	syncCtx, syncCancel := sqlWorkbenchDatasourceSyncContext(reqCtx)
	defer syncCancel()
	if syncCtx.Err() != nil {
		t.Fatalf("Login() round sync ctx must ignore canceled request, got %v", syncCtx.Err())
	}
	syncDeadline, ok := syncCtx.Deadline()
	if !ok {
		t.Fatal("Login() round sync ctx must have bounded timeout, must not hang forever")
	}
	syncRemain := time.Until(syncDeadline)
	if syncRemain <= sqlWorkbenchDatasourceCachePersistTimeout {
		t.Fatalf("Login() round sync timeout %s must not share 30s persist timeout", syncRemain)
	}
	if syncRemain > sqlWorkbenchDatasourceSyncTimeout+time.Second {
		t.Fatalf("Login() round sync timeout %s exceeds %s", syncRemain, sqlWorkbenchDatasourceSyncTimeout)
	}

	persistCtx, persistCancel := datasourceCachePersistContext(reqCtx)
	defer persistCancel()
	persistDeadline, ok := persistCtx.Deadline()
	if !ok {
		t.Fatal("single persist ctx must keep 30s timeout")
	}
	persistRemain := time.Until(persistDeadline)
	if persistRemain > sqlWorkbenchDatasourceCachePersistTimeout || persistRemain < sqlWorkbenchDatasourceCachePersistTimeout-2*time.Second {
		t.Fatalf("single persist timeout must stay 30s, got %s", persistRemain)
	}
}
