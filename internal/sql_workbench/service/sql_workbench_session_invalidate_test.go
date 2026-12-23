package sql_workbench

import (
	"sync"
	"testing"
)

func resetODCSessionMapForTest() {
	odcSessionMutex.Lock()
	defer odcSessionMutex.Unlock()
	dmsUserIdODCSessionMap = make(map[string]odcSession)
	odcSessionGeneration = 0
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

func Test_setODCSessionIfGeneration_acceptsWhenUnchanged(t *testing.T) {
	resetODCSessionMapForTest()
	t.Cleanup(resetODCSessionMapForTest)

	svc := &SqlWorkbenchService{}
	gen := svc.currentODCSessionGeneration()
	if !svc.setODCSessionIfGeneration(gen, "user-1", "token-1", "jsession-1", "xsrf-1") {
		t.Fatal("expected session write when generation is unchanged")
	}
	if got := svc.getODCSession("user-1", "token-1"); got == nil || got.jsessionID != "jsession-1" {
		t.Fatalf("expected cached session after matching generation write, got %+v", got)
	}
}

func Test_inFlightLoginMustNotWriteBackSessionAfterInvalidate(t *testing.T) {
	resetODCSessionMapForTest()
	t.Cleanup(resetODCSessionMapForTest)

	svc := &SqlWorkbenchService{}
	svc.setODCSession("user-1", "token-1", "pre-delete-jsession", "pre-delete-xsrf")

	loginStarted := make(chan struct{})
	allowLoginFinish := make(chan struct{})
	var writeAccepted bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		// 模拟 Login 缓存未命中后快照世代，随后 sync / 登录仍在进行
		gen := svc.currentODCSessionGeneration()
		close(loginStarted)
		<-allowLoginFinish
		writeAccepted = svc.setODCSessionIfGeneration(gen, "user-1", "token-1", "stale-jsession", "stale-xsrf")
	}()

	<-loginStarted
	svc.InvalidateODCSessionsOnDatasourceChange()
	close(allowLoginFinish)
	wg.Wait()

	if writeAccepted {
		t.Fatal("in-flight Login must not write back session after datasource invalidate")
	}
	if got := svc.getODCSession("user-1", "token-1"); got != nil {
		t.Fatalf("expected cache miss after stale Login write, got %+v", got)
	}

	freshGen := svc.currentODCSessionGeneration()
	if !svc.setODCSessionIfGeneration(freshGen, "user-1", "token-1", "fresh-jsession", "fresh-xsrf") {
		t.Fatal("expected post-invalidate Login with current generation to cache session")
	}
	if got := svc.getODCSession("user-1", "token-1"); got == nil || got.jsessionID != "fresh-jsession" {
		t.Fatalf("expected fresh session after generation-matched Login, got %+v", got)
	}
}
