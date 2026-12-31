package client

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	wbconfig "github.com/actiontech/dms/internal/sql_workbench/config"
	utilLog "github.com/actiontech/dms/pkg/dms-common/pkg/log"
)

func newTestSqlWorkbenchClient(t *testing.T, handler http.HandlerFunc) *SqlWorkbenchClient {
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
	logger := utilLog.NewMyLogger(io.Discard)
	return NewSqlWorkbenchClient(&wbconfig.SqlWorkbenchOpts{Host: host, Port: port}, logger)
}

func testRSAPublicKeyBase64(t *testing.T) string {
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

func TestIsCreateDatasourceConflict(t *testing.T) {
	if IsCreateDatasourceConflict(nil) {
		t.Fatal("nil error must not be conflict")
	}
	if IsCreateDatasourceConflict(fmt.Errorf("create datasource failed with status code: 500")) {
		t.Fatal("unrelated error must not be conflict")
	}
	conflict := &CreateDatasourceConflictError{StatusCode: 400, Code: "DuplicatedExists", Message: "already exists"}
	if !IsCreateDatasourceConflict(conflict) {
		t.Fatal("typed conflict error must match")
	}
	wrapped := fmt.Errorf("failed to create datasource: %w", conflict)
	if !IsCreateDatasourceConflict(wrapped) {
		t.Fatal("wrapped typed conflict must match")
	}
	if !IsCreateDatasourceConflict(fmt.Errorf("create datasource failed: DuplicatedExists")) {
		t.Fatal("error text containing DuplicatedExists must match")
	}
}

func TestCreateDatasources_DuplicatedExistsReturnsConflict(t *testing.T) {
	cli := newTestSqlWorkbenchClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s", r.Method)
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"successful":false,"code":"DuplicatedExists","message":"ODC_CONNECTION already exists"}`)
	})

	_, err := cli.CreateDatasources(CreateDatasourceRequest{
		Name:     "default:mysql57-test",
		Password: "pwd",
		Type:     "MYSQL",
		Host:     "127.0.0.1",
		Port:     "3307",
	}, testRSAPublicKeyBase64(t), "JSESSIONID=s; XSRF-TOKEN=x", 10001)
	if err == nil {
		t.Fatal("expected conflict error")
	}
	if !IsCreateDatasourceConflict(err) {
		t.Fatalf("expected DuplicatedExists conflict, got %v", err)
	}
}

func TestListDatasources_sendsPagingAndKeyword(t *testing.T) {
	var gotQuery url.Values
	cli := newTestSqlWorkbenchClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
		}
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"successful": true,
			"data": map[string]interface{}{
				"contents": []map[string]interface{}{
					{"id": 1, "name": "default:mysql57-test"},
				},
			},
		})
	})

	resp, err := cli.ListDatasources("default:mysql57-test", "JSESSIONID=s; XSRF-TOKEN=x", 10001)
	if err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	if gotQuery.Get("currentOrganizationId") != "10001" {
		t.Fatalf("currentOrganizationId=%q", gotQuery.Get("currentOrganizationId"))
	}
	if gotQuery.Get("fuzzySearchKeyword") != "default:mysql57-test" {
		t.Fatalf("fuzzySearchKeyword=%q", gotQuery.Get("fuzzySearchKeyword"))
	}
	if gotQuery.Get("size") != "100" {
		t.Fatalf("size=%q, want 100", gotQuery.Get("size"))
	}
	if len(resp.Data.Contents) != 1 || resp.Data.Contents[0].ID != 1 {
		t.Fatalf("unexpected list contents: %#v", resp.Data.Contents)
	}
	if !strings.Contains(gotQuery.Encode(), "fuzzySearchKeyword") {
		t.Fatal("expected fuzzySearchKeyword in query")
	}
}
