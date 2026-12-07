package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func batchCall(t *testing.T, s *Server, input batchLoginInput, key string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/admin/accounts/batch-login", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	r.AddCookie(testSessionCookie(t, s))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func terminalTestJob(t *testing.T, s *Server, id string) Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	j, err := s.jobs.wait(ctx, id)
	if !j.Terminal() {
		t.Fatal("task did not finish", err)
	}
	return j
}

func TestTaskLimitChangesDispatchWithoutCancelling(t *testing.T) {
	s, _ := testServer(t)
	revision := s.store.Snapshot().SettingsRevision
	patch := func(limit any, status int) {
		t.Helper()
		res := callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"max_concurrent_tasks": limit})
		if res.Code != status {
			t.Fatal(res.Code, res.Body.String())
		}
		if s.store.Snapshot().SettingsRevision != revision {
			t.Fatal("task limit update invalidated upstream configuration")
		}
	}
	patch(1, 200)
	for _, invalid := range []any{-1, 1.5, "2", maxTokenLimit + 1} {
		patch(invalid, 400)
	}
	entered := make(chan string, 3)
	release := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	defer func() {
		for _, ch := range release {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	}()
	jobs := make([]Job, 3)
	for index := range 3 {
		id := strconv.Itoa(index)
		var err error
		jobs[index], _, err = s.jobs.start("quota", id, id, "", func(ctx context.Context, _ func(string, string)) (*SearchResult, map[string]any, error) {
			entered <- id
			select {
			case <-release[index]:
				return nil, nil, nil
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	waitStarted := func(id string) {
		t.Helper()
		select {
		case got := <-entered:
			if got != id {
				t.Fatal("queue order changed", got, id)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("queued task never started")
		}
	}
	waitStarted("0")
	patch(2, 200)
	waitStarted("1")
	patch(1, 200)
	close(release[0])
	if terminalTestJob(t, s, jobs[0].ID).Status != "succeeded" {
		t.Fatal("limit change cancelled active work")
	}
	if s.store.Snapshot().Jobs[jobs[1].ID].Terminal() || s.store.Snapshot().Jobs[jobs[2].ID].Status != "queued" {
		t.Fatal("lowering limit cancelled active work or started a queued task")
	}
	patch(0, 200)
	waitStarted("2")
	for _, index := range []int{1, 2} {
		close(release[index])
		if terminalTestJob(t, s, jobs[index].ID).Status != "succeeded" {
			t.Fatal("unlimited dispatch failed")
		}
	}
}

func TestQueuedTaskCancelAndAccountReservation(t *testing.T) {
	s, _ := testServer(t)
	callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"max_concurrent_tasks": 1})
	entered := make(chan struct{})
	first, _, err := s.jobs.start("quota", "a", "a", "", func(ctx context.Context, _ func(string, string)) (*SearchResult, map[string]any, error) {
		close(entered)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	var ran atomic.Bool
	work := func(context.Context, func(string, string)) (*SearchResult, map[string]any, error) {
		ran.Store(true)
		return nil, nil, nil
	}
	queued, _, err := s.jobs.start("login", "b", "b", "", work)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.jobs.start("quota", "b", "other", "", work); err == nil || publicError(err).Code != "account_busy" {
		t.Fatal("queued account was used by concurrent work")
	}
	if res := callTest(t, s, "POST", "/api/admin/jobs/"+queued.ID+"/cancel", map[string]any{}); res.Code != 200 {
		t.Fatal(res.Body.String())
	}
	if terminalTestJob(t, s, queued.ID).Status != "cancelled" || ran.Load() {
		t.Fatal("queued cancellation started upstream work")
	}
	s.jobs.cancelJob(first.ID)
	terminalTestJob(t, s, first.ID)
}

func TestTaskLimitDefaultsAndPersistsUnlimited(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	if s.taskLimit() != 5 {
		t.Fatal("new database default must be 5")
	}
	for _, limit := range []int{0, 7} {
		if err = s.Update(func(state *State) error { state.Settings.MaxConcurrentTasks = limit; return nil }); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		s, err = OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if s.taskLimit() != limit {
			t.Fatal("saved task limit lost on restart")
		}
	}
}

func TestCancelManyDoesNotDispatchWaitingAccounts(t *testing.T) {
	s, _ := testServer(t)
	callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"max_concurrent_tasks": 1})
	var started atomic.Int32
	entered := make(chan struct{}, 8)
	ids := []string{}
	for index := range 8 {
		id := strconv.Itoa(index)
		job, _, err := s.jobs.start("login", id, id, "", func(ctx context.Context, _ func(string, string)) (*SearchResult, map[string]any, error) {
			started.Add(1)
			entered <- struct{}{}
			<-ctx.Done()
			return nil, nil, ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, job.ID)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first task did not start")
	}
	if res := callTest(t, s, "POST", "/api/admin/jobs/cancel", map[string]any{"ids": ids}); res.Code != 200 {
		t.Fatal(res.Body.String())
	}
	for _, id := range ids {
		if terminalTestJob(t, s, id).Status != "cancelled" {
			t.Fatal("batch cancellation lost a task")
		}
	}
	if started.Load() != 1 {
		t.Fatal("cancelling a batch started a waiting account", started.Load())
	}
}

func TestBatchLoginPerAccountResultsAndDedup(t *testing.T) {
	s, u := testServer(t)
	input := batchLoginInput{OnlyMissing: true}
	if err := s.store.Update(func(state *State) error {
		state.Settings.YesCaptchaKey = "mock-captcha-key"
		state.Settings.MaxConcurrentTasks = 2
		for index := range 8 {
			a := testAccount()
			a.ID = strings.Repeat("0", 31) + strconv.Itoa(index)
			a.Email = "batch" + strconv.Itoa(index) + "@example.com"
			if index != 6 {
				a.Session = Session{}
			}
			if index == 7 {
				a.Enabled = false
			}
			state.Accounts[a.ID] = a
			input.AccountIDs = append(input.AccountIDs, a.ID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var loginRequests atomic.Int32
	s.newClient = func(cfg Config) (*Client, error) {
		client, err := u.client(cfg)
		if err != nil {
			return nil, err
		}
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "i.nosec.org" && r.URL.Path == "/login" && r.Method == "POST" {
				loginRequests.Add(1)
				if err := r.ParseForm(); err != nil {
					return nil, err
				}
				if r.Form.Get("username") == "batch0@example.com" {
					return mockResponse(200, "login rejected"), nil
				}
				form := r.PostForm
				form.Set("username", "test@example.com")
				copy := r.Clone(r.Context())
				copy.Form, copy.PostForm = nil, nil
				copy.Body = io.NopCloser(strings.NewReader(form.Encode()))
				return u.handle(copy)
			}
			return u.handle(r)
		})
		return client, nil
	}
	// Same account repeated in one payload must still get only one login task.
	input.AccountIDs = append(input.AccountIDs, input.AccountIDs[0])
	res := batchCall(t, s, input, "batch-one")
	if res.Code != 202 {
		t.Fatal(res.Body.String())
	}
	body := responseObject(t, res)
	jobs := body["jobs"].([]any)
	if len(jobs) != 6 || len(body["skipped"].([]any)) != 2 {
		t.Fatal("incorrect batch selection", body)
	}
	success, failed := 0, 0
	for _, item := range jobs {
		job := terminalTestJob(t, s, text(object(item)["id"]))
		if job.Status == "succeeded" {
			success++
			a := s.store.Snapshot().Accounts[job.AccountID]
			if a.Session.AccessToken == "" || a.Quota == nil {
				t.Fatal("successful batch login did not save session and quota")
			}
		} else if job.Status == "failed" && job.Error.Code == "login_rejected" {
			failed++
		} else {
			t.Fatal("unexpected batch task result", job.Status)
		}
	}
	if success != 5 || failed != 1 || loginRequests.Load() != 6 {
		t.Fatal("one failure stopped the batch or a login was duplicated", success, failed, loginRequests.Load())
	}
	slices.Reverse(input.AccountIDs)
	replay := batchCall(t, s, input, "batch-one")
	replayed := responseObject(t, replay)
	if replay.Code != 202 || replayed["id"] != body["id"] || replayed["reused"] != true || len(s.store.Snapshot().Jobs) != 6 {
		t.Fatal("idempotent replay recreated the batch")
	}
	if len(responseObject(t, callTest(t, s, "GET", "/api/admin/jobs?ids="+text(object(jobs[0])["id"])+","+text(object(jobs[1])["id"]), nil))["jobs"].([]any)) != 2 {
		t.Fatal("batched job polling returned other tasks")
	}
	if loginRequests.Load() != 6 {
		t.Fatal("replay reached upstream")
	}
	conflict := batchCall(t, s, batchLoginInput{AccountIDs: input.AccountIDs, OnlyMissing: false}, "batch-one")
	if conflict.Code != 409 {
		t.Fatal("conflicting idempotency key accepted")
	}
}

func TestBatchLoginValidationAndRestart(t *testing.T) {
	s, u := testServer(t)
	a := testAccount()
	a.Session = Session{}
	if err := s.store.Update(func(state *State) error { state.Accounts[a.ID] = a; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, input := range []batchLoginInput{{}, {AccountIDs: []string{"bad"}}, {AccountIDs: make([]string, 1001)}} {
		if res := batchCall(t, s, input, NewID()); res.Code != 400 {
			t.Fatal("invalid batch accepted", res.Code)
		}
	}
	input := batchLoginInput{AccountIDs: []string{a.ID}, OnlyMissing: true}
	if res := batchCall(t, s, input, "restart"); res.Code != 400 || len(s.store.Snapshot().Jobs) != 0 || u.loginPosts != 0 {
		t.Fatal("batch without captcha provider started work")
	}
	callTest(t, s, "PATCH", "/api/admin/settings", map[string]any{"yescaptcha_key": "mock-key", "max_concurrent_tasks": 1})
	entered := make(chan struct{})
	_, _, err := s.jobs.start("quota", "busy", "busy", "", func(ctx context.Context, _ func(string, string)) (*SearchResult, map[string]any, error) {
		close(entered)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	accepted := batchCall(t, s, input, "restart")
	if accepted.Code != 202 {
		t.Fatal(accepted.Body.String())
	}
	acceptedBody := responseObject(t, accepted)
	if err = s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := s.store.dir
	s.store.Close()
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	app, err := NewServer(reopened, ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(context.Background())
	app.newClient = u.client
	replayed := responseObject(t, batchCall(t, app, input, "restart"))
	if replayed["id"] != acceptedBody["id"] || replayed["reused"] != true || u.loginPosts != 0 || u.captchaCreates != 0 {
		t.Fatal("restart repeated a saved batch")
	}
}
