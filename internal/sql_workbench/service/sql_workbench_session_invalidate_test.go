package sql_workbench

import "testing"

func resetODCSessionMapForTest() {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()
	dmsUserIdODCSessionMap = make(map[string]odcSession)
}

func Test_InvalidateODCSessionsOnDatasourceChange_clearsCachedSession(t *testing.T) {
	resetODCSessionMapForTest()
	t.Cleanup(resetODCSessionMapForTest)

	svc := &SqlWorkbenchService{}
	svc.setODCSession("user-1", "token-1", "jsession-1", "xsrf-1")
	if got := svc.getODCSession("user-1", "token-1"); got == nil {
		t.Fatal("expected cached ODC session before datasource change")
	}

	svc.InvalidateODCSessionsOnDatasourceChange()

	if got := svc.getODCSession("user-1", "token-1"); got != nil {
		t.Fatalf("expected session cache miss after invalidate, got %+v", got)
	}
}

func Test_InvalidateODCSessionsOnDatasourceChange_clearsAllUsers(t *testing.T) {
	resetODCSessionMapForTest()
	t.Cleanup(resetODCSessionMapForTest)

	svc := &SqlWorkbenchService{}
	svc.setODCSession("user-1", "token-1", "jsession-1", "xsrf-1")
	svc.setODCSession("user-2", "token-2", "jsession-2", "xsrf-2")

	svc.InvalidateODCSessionsOnDatasourceChange()

	if svc.getODCSession("user-1", "token-1") != nil || svc.getODCSession("user-2", "token-2") != nil {
		t.Fatal("expected all cached ODC sessions to be cleared")
	}
}

func Test_cachedODCSessionWouldSkipDatasourceSyncUntilInvalidated(t *testing.T) {
	resetODCSessionMapForTest()
	t.Cleanup(resetODCSessionMapForTest)

	svc := &SqlWorkbenchService{}
	svc.setODCSession("user-1", "token-1", "jsession-1", "xsrf-1")

	// Login 在 getODCSession 命中且会话有效时直接放行，跳过 syncDatasources。
	if svc.getODCSession("user-1", "token-1") == nil {
		t.Fatal("cached session should be present so Login would skip sync")
	}

	svc.InvalidateODCSessionsOnDatasourceChange()
	if svc.getODCSession("user-1", "token-1") != nil {
		t.Fatal("after invalidate Login must miss cache and re-run datasource sync")
	}
}
