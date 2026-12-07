package backend

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func poolTestServer(t *testing.T, count int) (*Server, []*upstream, []Account) {
	t.Helper()
	s, _ := testServer(t)
	upstreams := make([]*upstream, count)
	accounts := make([]Account, count)
	for i := range count {
		upstreams[i] = newUpstream(t)
		a := testAccount()
		a.CreatedAt = time.Unix(int64(i), 0).UTC()
		a.Email = "pool-" + strconv.Itoa(i) + "@example.com"
		a.Session.AccessToken = "pool-token-" + strconv.Itoa(i)
		accounts[i] = a
	}
	if err := s.store.Update(func(state *State) error {
		for _, a := range accounts {
			state.Accounts[a.ID] = a
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.newClient = func(cfg Config) (*Client, error) {
		client, err := upstreams[0].client(cfg)
		if err != nil {
			return nil, err
		}
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			index := 0
			credential := r.Header.Get("Authorization")
			if cookie, err := r.Cookie("fofa_token"); credential == "" && err == nil {
				credential = cookie.Value
			}
			if credential != "" {
				var err error
				index, err = strconv.Atoi(strings.TrimPrefix(credential, "pool-token-"))
				if err != nil || index < 0 || index >= count {
					t.Error("unexpected account credential")
					return mockResponse(401, "{}"), nil
				}
			}
			copy := r.Clone(r.Context())
			if credential != "" {
				if r.Header.Get("Authorization") != "" {
					copy.Header.Set("Authorization", "test-access-token")
				}
				copy.Header.Set("Cookie", strings.ReplaceAll(copy.Header.Get("Cookie"), credential, "test-access-token"))
			}
			return upstreams[index].handle(copy)
		})
		return client, nil
	}
	return s, upstreams, accounts
}

func TestPoolRotatesAccountsAndPinsManualSelection(t *testing.T) {
	s, upstreams, accounts := poolTestServer(t, 2)
	for i := range 3 {
		request := SearchRequest{Query: "query-" + strconv.Itoa(i), Size: 2}
		if i == 2 {
			request.AccountID = accounts[1].ID
		}
		job, _, err := s.submitSearch(request, "")
		if err != nil {
			t.Fatal(err)
		}
		job = waitTestJob(t, s, job.ID)
		want := accounts[min(i, 1)].ID
		if job.AccountID != want {
			t.Fatal("wrong selected account", i, job.AccountID, want)
		}
	}
	if upstreams[0].searches != 1 || upstreams[1].searches != 2 {
		t.Fatal("unexpected request distribution")
	}
}

func TestPoolFailoverBeforeBillableWorkPersistsSelectedAccount(t *testing.T) {
	s, upstreams, accounts := poolTestServer(t, 2)
	upstreams[0].remaining = 0
	job, _, err := s.submitSearch(SearchRequest{Query: "x", Size: 50}, "")
	if err != nil {
		t.Fatal(err)
	}
	job = waitTestJob(t, s, job.ID)
	if job.AccountID != accounts[1].ID || upstreams[0].searches != 0 || upstreams[1].searches != 1 {
		t.Fatal("quota exhaustion did not safely select the second account")
	}
	result, err := s.store.ReadResult(job.ID)
	if err != nil || result.AccountID != accounts[1].ID || result.Returned != 50 {
		t.Fatal("result does not identify the actual account", err)
	}
	var persisted string
	if err = s.store.db.QueryRow("SELECT account_id FROM jobs WHERE id=?", job.ID).Scan(&persisted); err != nil || persisted != accounts[1].ID {
		t.Fatal("selected account was not persisted", err)
	}
}

func TestPoolSkipsExpiredSessionAndForbiddenFieldsBeforeCharging(t *testing.T) {
	for _, scenario := range []struct {
		name string
		path string
		size int
	}{
		{"expired-session", "/v1/m/profile", 50},
		{"forbidden-download-field", "/v1/m/downloads/fields", 51},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			s, upstreams, accounts := poolTestServer(t, 2)
			factory := s.newClient
			s.newClient = func(cfg Config) (*Client, error) {
				client, err := factory(cfg)
				if err != nil {
					return nil, err
				}
				transport := client.http.Transport
				client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Header.Get("Authorization") == accounts[0].Session.AccessToken && r.URL.Path == scenario.path {
						if scenario.size == 50 {
							return mockJSON(map[string]any{"code": 401, "message": "登录已失效"}), nil
						}
						return mockData(map[string]any{"free_num": 3000, "fields": []any{map[string]any{"field": "host", "have_perm": false}}}), nil
					}
					return transport.RoundTrip(r)
				})
				return client, nil
			}
			job, _, err := s.submitSearch(SearchRequest{Query: "x", Fields: []string{"host"}, Size: scenario.size}, "")
			if err != nil {
				t.Fatal(err)
			}
			job = waitTestJob(t, s, job.ID)
			wantSearches := 0
			if scenario.size <= QueryThreshold {
				wantSearches = 1
			}
			if job.AccountID != accounts[1].ID || upstreams[0].searches != 0 || upstreams[0].creates != 0 || upstreams[1].searches != wantSearches {
				t.Fatal("preflight rejection did not safely select the second account")
			}
			if scenario.size == 50 && s.store.Snapshot().Accounts[accounts[0].ID].Session.AccessToken != "" {
				t.Fatal("expired session was kept in the pool")
			}
			if scenario.size == 51 && upstreams[1].creates != 1 {
				t.Fatal("download was not created on the permitted account")
			}
		})
	}
}

func TestPoolDoesNotFailoverAfterAChargedQueryReturnsSessionError(t *testing.T) {
	s, upstreams, accounts := poolTestServer(t, 2)
	factory := s.newClient
	s.newClient = func(cfg Config) (*Client, error) {
		client, err := factory(cfg)
		if err != nil {
			return nil, err
		}
		transport := client.http.Transport
		client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			response, err := transport.RoundTrip(r)
			if err == nil && r.Header.Get("Authorization") == accounts[0].Session.AccessToken && r.URL.Path == "/v1/search" {
				response.Body.Close()
				return mockJSON(map[string]any{"code": 401, "message": "登录已失效"}), nil
			}
			return response, err
		})
		return client, nil
	}
	job, _, err := s.submitSearch(SearchRequest{Query: "x", Size: 50}, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	job, err = s.jobs.wait(ctx, job.ID)
	if err == nil || job.Status != "failed" || publicError(err).Code != "session_expired" || job.AccountID != accounts[0].ID {
		t.Fatal("charged query failure was not preserved", job, err)
	}
	if upstreams[0].searches != 1 || upstreams[0].remaining != 2950 || upstreams[1].searches != 0 {
		t.Fatal("potentially charged query was repeated on another account")
	}
}

func TestPoolDoesNotFailoverAfterUncertainExportAndReusesReservation(t *testing.T) {
	s, upstreams, accounts := poolTestServer(t, 2)
	upstreams[0].ambiguous = true
	request := SearchRequest{Query: "x", Size: 51}
	job, _, err := s.submitSearch(request, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	job, err = s.jobs.wait(ctx, job.ID)
	if err == nil || job.Status != "failed" || upstreams[0].creates != 1 || upstreams[1].creates != 0 || upstreams[1].searches != 0 {
		t.Fatal("uncertain export was silently repeated on another account", err)
	}
	resumed, _, err := s.submitSearch(request, "")
	if err != nil {
		t.Fatal(err)
	}
	resumed = waitTestJob(t, s, resumed.ID)
	result, err := s.store.ReadResult(resumed.ID)
	if err != nil || resumed.AccountID != accounts[0].ID || !result.Reused || result.Returned != 51 || upstreams[0].creates != 1 || upstreams[1].creates != 0 {
		t.Fatal("original reservation was not resumed", err)
	}
}

func TestPoolPrefersReadyDownloadAndExcludesDisabledOrLoggedOut(t *testing.T) {
	s, upstreams, accounts := poolTestServer(t, 3)
	_ = s.store.Update(func(state *State) error {
		a, b := state.Accounts[accounts[1].ID], state.Accounts[accounts[2].ID]
		a.Enabled, b.Session.AccessToken = false, ""
		state.Accounts[a.ID], state.Accounts[b.ID] = a, b
		return nil
	})
	request := SearchRequest{Query: "x", Size: 51}
	var original *SearchResult
	for i := range 2 {
		job, _, err := s.submitSearch(request, "")
		if err != nil {
			t.Fatal(err)
		}
		job = waitTestJob(t, s, job.ID)
		result, err := s.store.ReadResult(job.ID)
		if err != nil || job.AccountID != accounts[0].ID {
			t.Fatal("disabled/logged-out account used", err)
		}
		if i == 0 {
			original = result
			_ = s.store.Update(func(state *State) error {
				a := state.Accounts[accounts[1].ID]
				a.Enabled = true
				state.Accounts[a.ID] = a
				return nil
			})
		} else if !result.Reused || !slices.Equal(result.Results[0], original.Results[0]) {
			t.Fatal("reusable download lost priority")
		}
	}
	if upstreams[0].creates != 1 || upstreams[1].searches != 0 || upstreams[2].searches != 0 {
		t.Fatal("unexpected extra upstream requests")
	}
	_ = s.store.Update(func(state *State) error {
		a := state.Accounts[accounts[0].ID]
		a.Session.AccessToken = ""
		state.Accounts[a.ID] = a
		return nil
	})
	if _, _, err := s.submitSearch(request, ""); err == nil || publicError(err).Code != "not_logged_in" {
		t.Fatal("offline download owner was silently replaced by another account", err)
	}
}

func TestPoolBusyDownloadOwnerPreventsDuplicateExportElsewhere(t *testing.T) {
	s, upstreams, accounts := poolTestServer(t, 2)
	request := SearchRequest{Query: "x", Size: 51}
	job, _, err := s.submitSearch(request, "")
	if err != nil {
		t.Fatal(err)
	}
	waitTestJob(t, s, job.ID)
	release := make(chan struct{})
	defer close(release)
	_, _, err = s.jobs.start("quota", accounts[0].ID, "busy-owner", "", func(ctx context.Context, _ func(string, string)) (*SearchResult, map[string]any, error) {
		select {
		case <-release:
			return nil, nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.submitSearch(request, ""); err == nil || publicError(err).Code != "account_busy" {
		t.Fatal("busy download owner should block creating the same download on another account", err)
	}
	if upstreams[0].creates != 1 || upstreams[1].searches != 0 || upstreams[1].creates != 0 {
		t.Fatal("unexpected upstream work while the download owner was busy")
	}
}

func TestPoolLimitsConcurrencyAndJoinsSameWork(t *testing.T) {
	s, _, accounts := poolTestServer(t, 6)
	if s.store.Snapshot().Settings.MaxConcurrentTasks != 5 {
		t.Fatal("default concurrency must be five")
	}
	release := make(chan struct{})
	defer close(release)
	entered := make(chan struct{}, 6)
	work := func(ctx context.Context, _ func(string, string)) (*SearchResult, map[string]any, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return nil, nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	var first Job
	for i := range 5 {
		job, reused, err := s.jobs.start("quota", accounts[i].ID, "quota-"+strconv.Itoa(i), "", work)
		if err != nil || reused {
			t.Fatal(err)
		}
		if i == 0 {
			first = job
		}
	}
	for range 5 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("default slots did not start")
		}
	}
	joined, reused, err := s.jobs.start("quota", accounts[0].ID, "quota-0", "", work)
	if err != nil || !reused || joined.ID != first.ID {
		t.Fatal("identical active task did not join")
	}
	queued, _, err := s.jobs.start("quota", accounts[5].ID, "quota-5", "", work)
	if err != nil || s.store.Snapshot().Jobs[queued.ID].Status != "queued" {
		t.Fatal("sixth task should queue", err)
	}
	select {
	case <-entered:
		t.Fatal("sixth task started above the default limit")
	default:
	}
}
