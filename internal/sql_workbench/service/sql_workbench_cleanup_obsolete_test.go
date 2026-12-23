package sql_workbench

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/actiontech/dms/internal/dms/biz"
	"github.com/actiontech/dms/internal/sql_workbench/client"
	wbconfig "github.com/actiontech/dms/internal/sql_workbench/config"
	utilLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
)

const cleanupTestCookie = "JSESSIONID=session; XSRF-TOKEN=xsrf"

type fakeSqlWorkbenchDatasourceRepo struct {
	deleted []string
}

func (f *fakeSqlWorkbenchDatasourceRepo) GetSqlWorkbenchDatasourceByDMSDBServiceID(context.Context, string, string, string) (*biz.SqlWorkbenchDatasource, bool, error) {
	return nil, false, nil
}

func (f *fakeSqlWorkbenchDatasourceRepo) SaveSqlWorkbenchDatasourceCache(context.Context, *biz.SqlWorkbenchDatasource) error {
	return nil
}

func (f *fakeSqlWorkbenchDatasourceRepo) DeleteSqlWorkbenchDatasourceCache(_ context.Context, dmsDBServiceID, dmsUserID, purpose string) error {
	f.deleted = append(f.deleted, fmt.Sprintf("%s:%s:%s", dmsDBServiceID, dmsUserID, purpose))
	return nil
}

func (f *fakeSqlWorkbenchDatasourceRepo) DeleteSqlWorkbenchDatasourceCachesByUserID(context.Context, string) error {
	return nil
}

func (f *fakeSqlWorkbenchDatasourceRepo) GetSqlWorkbenchDatasourcesByUserID(context.Context, string) ([]*biz.SqlWorkbenchDatasource, error) {
	return nil, nil
}

func newCleanupTestService(t *testing.T, handler http.HandlerFunc, repo biz.SqlWorkbenchDatasourceRepo, logBuf *bytes.Buffer) *SqlWorkbenchService {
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
	return &SqlWorkbenchService{
		log:                        utilLog.NewHelper(logger, utilLog.WithMessageKey("sql_workbench.service")),
		client:                     client.NewSqlWorkbenchClient(&wbconfig.SqlWorkbenchOpts{Host: host, Port: port}, logger),
		sqlWorkbenchDatasourceRepo: repo,
	}
}

func obsoleteMapping() map[string]*biz.SqlWorkbenchDatasource {
	return map[string]*biz.SqlWorkbenchDatasource{
		"ds-gone:default": {
			DMSDBServiceID:           "ds-gone",
			DMSUserID:                "user-1",
			SqlWorkbenchDatasourceID: 42,
			Purpose:                  "default",
		},
	}
}

func Test_isODCDatasourceAlreadyGone(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "http 404", err: fmt.Errorf("delete datasource failed with status code: 404"), want: true},
		{name: "NotFound token", err: fmt.Errorf("delete datasource failed: NotFound"), want: true},
		{name: "not found message", err: fmt.Errorf("delete datasource failed: ODC_CONNECTION not found by id=42"), want: true},
		{name: "http 500", err: fmt.Errorf("delete datasource failed with status code: 500"), want: false},
		{name: "timeout", err: fmt.Errorf("failed to send delete datasource request: timeout"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isODCDatasourceAlreadyGone(tc.err); got != tc.want {
				t.Fatalf("isODCDatasourceAlreadyGone(%v)=%v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func Test_cleanupObsoleteDatasources_notFoundDeletesMappingAndLogs(t *testing.T) {
	repo := &fakeSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newCleanupTestService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("unexpected method %s", r.Method)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"successful":false,"code":"NotFound","message":"ODC_CONNECTION not found by id=42"}`)
	}, repo, logBuf)

	err := svc.cleanupObsoleteDatasources(context.Background(), nil, obsoleteMapping(), cleanupTestCookie, 10001)
	if err != nil {
		t.Fatalf("cleanup returned error: %v", err)
	}
	if len(repo.deleted) != 1 || repo.deleted[0] != "ds-gone:user-1:default" {
		t.Fatalf("expected mapping deleted after 404, got %#v", repo.deleted)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "already absent") || !strings.Contains(logs, "ds-gone") {
		t.Fatalf("expected absent-mapping log, got %q", logs)
	}
}

func Test_cleanupObsoleteDatasources_notFoundMessageDeletesMapping(t *testing.T) {
	repo := &fakeSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newCleanupTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"successful":false,"message":"ODC_CONNECTION not found by id=42"}`)
	}, repo, logBuf)

	if err := svc.cleanupObsoleteDatasources(context.Background(), nil, obsoleteMapping(), cleanupTestCookie, 10001); err != nil {
		t.Fatalf("cleanup returned error: %v", err)
	}
	if len(repo.deleted) != 1 {
		t.Fatalf("expected mapping deleted after NotFound message, got %#v", repo.deleted)
	}
	if !strings.Contains(logBuf.String(), "already absent") {
		t.Fatalf("expected absent-mapping log, got %q", logBuf.String())
	}
}

func Test_cleanupObsoleteDatasources_otherErrorKeepsMapping(t *testing.T) {
	repo := &fakeSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newCleanupTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"successful":false,"message":"internal error"}`)
	}, repo, logBuf)

	if err := svc.cleanupObsoleteDatasources(context.Background(), nil, obsoleteMapping(), cleanupTestCookie, 10001); err != nil {
		t.Fatalf("cleanup returned error: %v", err)
	}
	if len(repo.deleted) != 0 {
		t.Fatalf("other delete error must keep mapping, got %#v", repo.deleted)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "Failed to delete datasource 42") {
		t.Fatalf("expected original delete-failure log, got %q", logs)
	}
	if strings.Contains(logs, "already absent") {
		t.Fatalf("real error must not be treated as absent, got %q", logs)
	}
}

func Test_cleanupObsoleteDatasources_successDeletesMapping(t *testing.T) {
	repo := &fakeSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newCleanupTestService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"successful":true,"data":{"id":42,"name":"default:gone"}}`)
	}, repo, logBuf)

	if err := svc.cleanupObsoleteDatasources(context.Background(), nil, obsoleteMapping(), cleanupTestCookie, 10001); err != nil {
		t.Fatalf("cleanup returned error: %v", err)
	}
	if len(repo.deleted) != 1 || repo.deleted[0] != "ds-gone:user-1:default" {
		t.Fatalf("expected mapping deleted after successful ODC delete, got %#v", repo.deleted)
	}
}

func Test_cleanupObsoleteDatasources_keepsCurrentDatasourceMapping(t *testing.T) {
	repo := &fakeSqlWorkbenchDatasourceRepo{}
	logBuf := &bytes.Buffer{}
	svc := newCleanupTestService(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("current datasource must not call ODC delete")
		w.WriteHeader(http.StatusInternalServerError)
	}, repo, logBuf)

	current := []*biz.DBService{{UID: "ds-gone", AccountPurpose: "default"}}
	if err := svc.cleanupObsoleteDatasources(context.Background(), current, obsoleteMapping(), cleanupTestCookie, 10001); err != nil {
		t.Fatalf("cleanup returned error: %v", err)
	}
	if len(repo.deleted) != 0 {
		t.Fatalf("current datasource mapping must stay, got %#v", repo.deleted)
	}
}
