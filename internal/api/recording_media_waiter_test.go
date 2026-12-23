package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Builder request A waits for a build slot (slots saturated), waiter B on the
// same key; A's client disconnects. Does B get the muxed MP4?
func TestRecordingMediaWaiterRetriesWhenBuilderLeaves(t *testing.T) {
	e := newRecMediaEnv(t, true)
	for i := 0; i < recLayoutBuilds; i++ {
		e.srv.recLayouts.sem <- struct{}{} // two other builds in progress
	}
	ctxA, cancelA := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		req := httptest.NewRequest(http.MethodGet, e.url, nil).WithContext(ctxA)
		e.h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	for e.srv.recLayouts.buildCount() == 0 {
		time.Sleep(time.Millisecond)
	}
	var recB *httptest.ResponseRecorder
	go func() {
		defer wg.Done()
		recB = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, e.url, nil)
		req.Header.Set("Range", "bytes=0-99")
		e.h.ServeHTTP(recB, req)
	}()
	time.Sleep(50 * time.Millisecond) // B is now waiting on A's entry
	cancelA()
	time.Sleep(50 * time.Millisecond)
	for i := 0; i < recLayoutBuilds; i++ {
		<-e.srv.recLayouts.sem // other builds finish
	}
	wg.Wait()
	t.Logf("B: status=%d accept-ranges=%q body-len=%d proxied=%d builds=%d",
		recB.Code, recB.Header().Get("Accept-Ranges"), recB.Body.Len(), e.proxied.Load(), e.srv.recLayouts.buildCount())
	if recB.Code != http.StatusPartialContent || e.proxied.Load() != 0 {
		t.Fatalf("B degraded: status=%d body=%q", recB.Code, recB.Body.String())
	}
}
