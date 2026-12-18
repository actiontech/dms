package biz

import (
	"context"
	"sync/atomic"
	"testing"

	pkgConst "github.com/actiontech/dms/internal/dms/pkg/constant"
	dmsCommonV1 "github.com/actiontech/dms/pkg/dms-common/api/dms/v1"
)

type countingSqlWorkbenchDatasourceSync struct {
	calls atomic.Int32
}

func (c *countingSqlWorkbenchDatasourceSync) InvalidateODCSessionsOnDatasourceChange() {
	c.calls.Add(1)
}

type fakeDBServiceRepoForSync struct {
	svc     *DBService
	saved   []*DBService
	deleted string
	updated *DBService
}

func (f *fakeDBServiceRepoForSync) SaveDBServices(_ context.Context, dbService []*DBService) error {
	f.saved = append(f.saved, dbService...)
	if len(dbService) > 0 {
		f.svc = dbService[0]
	}
	return nil
}
func (f *fakeDBServiceRepoForSync) GetDBServicesByIds(context.Context, []string) ([]*DBService, error) {
	return nil, nil
}
func (f *fakeDBServiceRepoForSync) ListDBServices(context.Context, *ListDBServicesOption) ([]*DBService, int64, error) {
	return nil, 0, nil
}
func (f *fakeDBServiceRepoForSync) DelDBService(_ context.Context, dbServiceUid string) error {
	f.deleted = dbServiceUid
	f.svc = nil
	return nil
}
func (f *fakeDBServiceRepoForSync) GetDBService(_ context.Context, _ string) (*DBService, error) {
	return f.svc, nil
}
func (f *fakeDBServiceRepoForSync) GetDBServices(context.Context, []pkgConst.FilterCondition) ([]*DBService, error) {
	return nil, nil
}
func (f *fakeDBServiceRepoForSync) CheckDBServiceExist(context.Context, []string) (bool, error) {
	return true, nil
}
func (f *fakeDBServiceRepoForSync) UpdateDBService(_ context.Context, dbService *DBService) error {
	f.updated = dbService
	f.svc = dbService
	return nil
}
func (f *fakeDBServiceRepoForSync) CountDBService(context.Context) ([]DBTypeCount, error) {
	return nil, nil
}
func (f *fakeDBServiceRepoForSync) GetBusinessByProjectUID(context.Context, string) ([]string, error) {
	return nil, nil
}
func (f *fakeDBServiceRepoForSync) GetFieldDistinctValue(context.Context, DBServiceField, interface{}) error {
	return nil
}

func newDBServiceUsecaseForSyncTest(repo *fakeDBServiceRepoForSync, sync SqlWorkbenchDatasourceSync) *DBServiceUsecase {
	uc := newDBServiceUsecaseForEmptyPasswordTest(&fakeDBServiceRepoForPassword{svc: repo.svc})
	uc.repo = repo
	uc.SetSqlWorkbenchDatasourceSync(sync)
	return uc
}

func TestCreateDBService_invalidatesODCSessions(t *testing.T) {
	repo := &fakeDBServiceRepoForSync{}
	sync := &countingSqlWorkbenchDatasourceSync{}
	uc := newDBServiceUsecaseForSyncTest(repo, sync)

	desc := "s2 create"
	password := "Test@123"
	_, err := uc.CreateDBService(context.Background(), &BizDBServiceArgs{
		Name:              "s2tmpcreate",
		Desc:              &desc,
		DBType:            "MySQL",
		Host:              "10.186.16.126",
		Port:              "3307",
		User:              "testuser",
		Password:          &password,
		EnvironmentTagUID: "env-1",
		ProjectUID:        "700300",
	}, pkgConst.UIDOfUserAdmin)
	if err != nil {
		t.Fatalf("CreateDBService: %v", err)
	}
	if sync.calls.Load() != 1 {
		t.Fatalf("expected session invalidate once after create, got %d", sync.calls.Load())
	}
}

func TestDelDBService_invalidatesODCSessions(t *testing.T) {
	repo := &fakeDBServiceRepoForSync{
		svc: &DBService{
			UID:        "ds-del-1",
			Name:       "s2tmpdel",
			DBType:     "MySQL",
			Host:       "10.186.16.126",
			Port:       "3307",
			User:       "testuser",
			ProjectUID: "700300",
		},
	}
	sync := &countingSqlWorkbenchDatasourceSync{}
	uc := newDBServiceUsecaseForSyncTest(repo, sync)

	if err := uc.DelDBService(context.Background(), "ds-del-1", pkgConst.UIDOfUserAdmin); err != nil {
		t.Fatalf("DelDBService: %v", err)
	}
	if repo.deleted != "ds-del-1" {
		t.Fatalf("expected repo delete ds-del-1, got %q", repo.deleted)
	}
	if sync.calls.Load() != 1 {
		t.Fatalf("expected session invalidate once after delete, got %d", sync.calls.Load())
	}
}

func TestUpdateDBServiceByArgs_invalidatesODCSessions(t *testing.T) {
	repo := &fakeDBServiceRepoForSync{
		svc: &DBService{
			UID:        "ds-upd-1",
			Name:       "s2tmpupd",
			DBType:     "MySQL",
			Host:       "10.186.16.126",
			Port:       "3307",
			User:       "testuser",
			Password:   "old-secret",
			ProjectUID: "700300",
			EnvironmentTag: &dmsCommonV1.EnvironmentTag{
				UID: "env-1",
			},
		},
	}
	sync := &countingSqlWorkbenchDatasourceSync{}
	uc := newDBServiceUsecaseForSyncTest(repo, sync)

	desc := "s2 update"
	err := uc.UpdateDBServiceByArgs(context.Background(), "ds-upd-1", &BizDBServiceArgs{
		DBType:            "MySQL",
		Desc:              &desc,
		Host:              "10.186.16.126",
		Port:              "3308",
		User:              "testuser",
		EnvironmentTagUID: "env-1",
	}, pkgConst.UIDOfUserAdmin)
	if err != nil {
		t.Fatalf("UpdateDBServiceByArgs: %v", err)
	}
	if repo.updated == nil || repo.updated.Port != "3308" {
		t.Fatalf("expected updated port 3308, got %#v", repo.updated)
	}
	if sync.calls.Load() != 1 {
		t.Fatalf("expected session invalidate once after update, got %d", sync.calls.Load())
	}
}

func TestUpdateDBService_connectionStatusPath_doesNotInvalidateODCSessions(t *testing.T) {
	repo := &fakeDBServiceRepoForSync{
		svc: &DBService{
			UID:        "ds-conn-1",
			Name:       "s2tmpconn",
			DBType:     "MySQL",
			Host:       "10.186.16.126",
			Port:       "3307",
			User:       "testuser",
			ProjectUID: "700300",
		},
	}
	sync := &countingSqlWorkbenchDatasourceSync{}
	uc := newDBServiceUsecaseForSyncTest(repo, sync)

	if err := uc.UpdateDBService(context.Background(), repo.svc, pkgConst.UIDOfUserAdmin); err != nil {
		t.Fatalf("UpdateDBService: %v", err)
	}
	if sync.calls.Load() != 0 {
		t.Fatalf("connection-status UpdateDBService must not invalidate ODC sessions, got %d", sync.calls.Load())
	}
}
