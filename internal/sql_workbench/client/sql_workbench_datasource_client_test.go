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
	if gotQuery.Get("page") != "1" {
		t.Fatalf("page=%q, want 1", gotQuery.Get("page"))
	}
	if len(resp.Data.Contents) != 1 || resp.Data.Contents[0].ID != 1 {
		t.Fatalf("unexpected list contents: %#v", resp.Data.Contents)
	}
	if !strings.Contains(gotQuery.Encode(), "fuzzySearchKeyword") {
		t.Fatal("expected fuzzySearchKeyword in query")
	}
}

func makeDatasourceContents(prefix string, count int, startID int) []map[string]interface{} {
	contents := make([]map[string]interface{}, 0, count)
	for i := 0; i < count; i++ {
		contents = append(contents, map[string]interface{}{
			"id":   startID + i,
			"name": fmt.Sprintf("%s-%d", prefix, startID+i),
		})
	}
	return contents
}

func TestListDatasources_mergesTwoPagesAndSecondPageExactMatchIsUnique(t *testing.T) {
	const exactName = "default:mysql57-test"
	seenPages := make([]string, 0, 2)
	cli := newTestSqlWorkbenchClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
		}
		page := r.URL.Query().Get("page")
		seenPages = append(seenPages, page)
		w.Header().Set("Content-Type", "application/json")
		switch page {
		case "1":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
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
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": []map[string]interface{}{
						{"id": 1, "name": exactName},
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
	})

	resp, err := cli.ListDatasources(exactName, "JSESSIONID=s; XSRF-TOKEN=x", 10001)
	if err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	if len(seenPages) != 2 || seenPages[0] != "1" || seenPages[1] != "2" {
		t.Fatalf("expected fetch page 1 then 2, got %#v", seenPages)
	}
	if len(resp.Data.Contents) != 2 {
		t.Fatalf("expected merged 2 contents, got %#v", resp.Data.Contents)
	}
	if resp.Data.Page.TotalPages != 2 || resp.Data.Page.TotalElements != 2 {
		t.Fatalf("expected page metadata parsed, got %#v", resp.Data.Page)
	}

	matches := 0
	var matchedID int64
	for _, ds := range resp.Data.Contents {
		if ds.Name == exactName {
			matches++
			matchedID = ds.ID
		}
	}
	if matches != 1 || matchedID != 1 {
		t.Fatalf("page 2 exact match must be uniquely hit, matches=%d id=%d contents=%#v", matches, matchedID, resp.Data.Contents)
	}
}

func TestListDatasources_stopsWhenNoPageMetadataAndLastPageShorterThanSize(t *testing.T) {
	seenPages := make([]string, 0, 3)
	cli := newTestSqlWorkbenchClient(t, func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		seenPages = append(seenPages, page)
		w.Header().Set("Content-Type", "application/json")
		switch page {
		case "1":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": makeDatasourceContents("ds", listDatasourcesPageSize, 1),
				},
			})
		case "2":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"successful": true,
				"data": map[string]interface{}{
					"contents": []map[string]interface{}{
						{"id": 200, "name": "ds-200"},
					},
				},
			})
		default:
			t.Errorf("must stop after short last page, got page %s", page)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})

	resp, err := cli.ListDatasources("ds", "JSESSIONID=s; XSRF-TOKEN=x", 10001)
	if err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	if len(seenPages) != 2 {
		t.Fatalf("expected 2 pages without page metadata, got %#v", seenPages)
	}
	if len(resp.Data.Contents) != listDatasourcesPageSize+1 {
		t.Fatalf("expected merged %d contents, got %d", listDatasourcesPageSize+1, len(resp.Data.Contents))
	}
}

func TestListDatasources_exceedMaxPagesReturnsError(t *testing.T) {
	requestCount := 0
	cli := newTestSqlWorkbenchClient(t, func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"successful": true,
			"data": map[string]interface{}{
				"contents": makeDatasourceContents("ds", listDatasourcesPageSize, 1),
			},
		})
	})

	resp, err := cli.ListDatasources("ds", "JSESSIONID=s; XSRF-TOKEN=x", 10001)
	if err == nil {
		t.Fatalf("expected max pages error, got truncated list %#v", resp)
	}
	if !strings.Contains(err.Error(), "exceeded max pages") {
		t.Fatalf("expected explicit max pages error, got %v", err)
	}
	if requestCount != listDatasourcesMaxPages {
		t.Fatalf("expected %d page requests before error, got %d", listDatasourcesMaxPages, requestCount)
	}
}
