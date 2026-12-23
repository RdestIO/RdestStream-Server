package zitadel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// fakeZitadel serves POST /v2/users like a Zitadel v2 User Service.
func fakeZitadel(t *testing.T, wantPAT string, hits *int, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v2/users" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantPAT {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":16,"message":"auth header missing"}`))
			return
		}
		var req struct {
			Query struct {
				Offset string `json:"offset"`
				Limit  int    `json:"limit"`
			} `json:"query"`
			Queries []map[string]any `json:"queries"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request body not valid JSON: %v", err)
		}
		if len(req.Queries) != 1 {
			t.Errorf("expected a TYPE_HUMAN typeQuery, got %v", req.Queries)
		}
		*hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
}

const listBody = `{
  "details": {"totalResult": "3"},
  "result": [
    {
      "userId": "100000000000000001",
      "username": "jdoe",
      "preferredLoginName": "jdoe@org.auth.example.com",
      "human": {
        "profile": {"givenName": "John", "familyName": "Doe", "displayName": "John Doe"},
        "email": {"email": "john@example.com", "isVerified": true}
      }
    },
    {
      "userId": "100000000000000002",
      "username": "rdeststream-sync",
      "machine": {"name": "rdeststream-sync"}
    },
    {
      "userId": "100000000000000003",
      "username": "nodisplay",
      "human": {
        "profile": {"givenName": "Ann", "familyName": "Norris"},
        "email": {"email": "ann@example.com"}
      }
    }
  ]
}`

func TestListUsers(t *testing.T) {
	hits := 0
	srv := fakeZitadel(t, "pat-123", &hits, listBody)
	defer srv.Close()

	c := New(srv.URL, "pat-123", "")
	l, err := c.ListUsers(context.Background())
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	users := l.Users
	if len(users) != 2 {
		t.Fatalf("users = %d, want 2 (machine user filtered out): %+v", len(users), users)
	}
	if !l.Complete || l.Total != 3 || l.Read != 3 {
		t.Fatalf("listing = complete %v total %d read %d, want complete 3/3 (machine rows count)", l.Complete, l.Total, l.Read)
	}
	if users[0].Sub != "100000000000000001" || users[0].Email != "john@example.com" ||
		users[0].DisplayName != "John Doe" || users[0].Username != "jdoe" {
		t.Fatalf("user[0] = %+v", users[0])
	}
	// displayName absent → falls back to "Given Family".
	if users[1].DisplayName != "Ann Norris" {
		t.Fatalf("user[1].DisplayName = %q, want %q", users[1].DisplayName, "Ann Norris")
	}
}

// TestListUsersEveryCallFetches: the directory sync counts a missed account
// only per listing, so no call may answer from an earlier fetch.
func TestListUsersEveryCallFetches(t *testing.T) {
	hits := 0
	srv := fakeZitadel(t, "pat-123", &hits, listBody)
	defer srv.Close()

	c := New(srv.URL, "pat-123", "")
	for i := 0; i < 3; i++ {
		if _, err := c.ListUsers(context.Background()); err != nil {
			t.Fatalf("ListUsers #%d: %v", i, err)
		}
	}
	if hits != 3 {
		t.Fatalf("upstream hits = %d, want 3", hits)
	}
}

// pagedZitadel serves POST /v2/users from pages[offset/pageSize]; a missing
// page answers an empty result with the first page's details.
func pagedZitadel(t *testing.T, pages map[int]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query struct {
				Offset string `json:"offset"`
			} `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request body: %v", err)
		}
		off, _ := strconv.Atoi(req.Query.Offset)
		body, ok := pages[off]
		if !ok {
			body = `{"details":{"totalResult":"` + strconv.Itoa(len(pages)*pageSize) + `"}}`
		}
		_, _ = w.Write([]byte(body))
	}))
}

// humans renders n human rows with ids prefix-0 .. prefix-(n-1).
func humans(prefix string, n int) string {
	rows := make([]string, n)
	for i := range rows {
		rows[i] = `{"userId":"` + prefix + strconv.Itoa(i) + `","username":"u","human":{"profile":{"displayName":"U"},"email":{"email":"u@x"}}}`
	}
	return strings.Join(rows, ",")
}

func TestListUsersPaging(t *testing.T) {
	cases := []struct {
		name     string
		pages    map[int]string
		complete bool
		read     int
	}{
		{"two full pages", map[int]string{
			0:        `{"details":{"totalResult":"1500"},"result":[` + humans("a", pageSize) + `]}`,
			pageSize: `{"details":{"totalResult":"1500"},"result":[` + humans("b", 500) + `]}`,
		}, true, 1500},
		{"truncated first page", map[int]string{
			0: `{"details":{"totalResult":"1500"},"result":[` + humans("a", 200) + `]}`,
		}, false, 200},
		{"truncated last page", map[int]string{
			0:        `{"details":{"totalResult":"1500"},"result":[` + humans("a", pageSize) + `]}`,
			pageSize: `{"details":{"totalResult":"1500"},"result":[` + humans("b", 499) + `]}`,
		}, false, 1499},
		{"total changed between pages", map[int]string{
			0:        `{"details":{"totalResult":"1500"},"result":[` + humans("a", pageSize) + `]}`,
			pageSize: `{"details":{"totalResult":"1499"},"result":[` + humans("b", 499) + `]}`,
		}, false, 1499},
		{"row repeated across pages", map[int]string{
			0:        `{"details":{"totalResult":"1002"},"result":[` + humans("a", pageSize) + `]}`,
			pageSize: `{"details":{"totalResult":"1002"},"result":[` + humans("a", 1) + `,` + humans("c", 1) + `]}`,
		}, false, 1002},
		{"no total", map[int]string{
			0: `{"result":[` + humans("a", 3) + `]}`,
		}, false, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := pagedZitadel(t, tc.pages)
			defer srv.Close()
			l, err := New(srv.URL, "pat", "").ListUsers(context.Background())
			if err != nil {
				t.Fatalf("ListUsers: %v", err)
			}
			if l.Complete != tc.complete || l.Read != tc.read {
				t.Fatalf("complete %v read %d, want complete %v read %d", l.Complete, l.Read, tc.complete, tc.read)
			}
		})
	}
}

// A failing page fails the whole listing; no partial result comes back.
func TestListUsersPageErrorFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"offset":"0"`) {
			_, _ = w.Write([]byte(`{"details":{"totalResult":"1500"},"result":[` + humans("a", pageSize) + `]}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	l, err := New(srv.URL, "pat", "").ListUsers(context.Background())
	if err == nil || len(l.Users) != 0 {
		t.Fatalf("listing %d users, err %v; want an error and no users", len(l.Users), err)
	}
}

func TestListUsersNoPAT(t *testing.T) {
	c := New("https://auth.example.com", "", "")
	if _, err := c.ListUsers(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
	var nilClient *Client
	if _, err := nilClient.ListUsers(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nil client err = %v, want ErrNotConfigured", err)
	}
}

func TestListUsersUnauthorized(t *testing.T) {
	hits := 0
	srv := fakeZitadel(t, "correct-pat", &hits, listBody)
	defer srv.Close()

	c := New(srv.URL, "wrong-pat", "")
	_, err := c.ListUsers(context.Background())
	if err == nil || errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want an upstream auth error", err)
	}
}

func TestListUsersNotFoundHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := New(srv.URL, "pat-123", "")
	_, err := c.ListUsers(context.Background())
	if err == nil {
		t.Fatal("expected an error for 404")
	}
	if !strings.Contains(err.Error(), "Zitadel version") {
		t.Fatalf("404 error %q must hint at the Zitadel version", err)
	}
}

func TestListUsersState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":[
			{"userId":"u-1","username":"a","state":"USER_STATE_ACTIVE","human":{"profile":{"displayName":"A"},"email":{"email":"a@x"}}},
			{"userId":"u-2","username":"b","state":"USER_STATE_INACTIVE","human":{"profile":{"displayName":"B"},"email":{"email":"b@x"}}},
			{"userId":"u-3","username":"c","human":{"profile":{"displayName":"C"},"email":{"email":"c@x"}}}]}`))
	}))
	defer srv.Close()

	l, err := New(srv.URL, "pat", "").ListUsers(context.Background())
	users := l.Users
	if err != nil || len(users) != 3 {
		t.Fatalf("users = %+v err %v", users, err)
	}
	if users[0].State != "active" || users[1].State != "inactive" || users[2].State != "active" {
		t.Fatalf("states = %q %q %q", users[0].State, users[1].State, users[2].State)
	}
}

func TestListAdminSubs(t *testing.T) {
	var gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"result":[
			{"userId":"u-1","roleKeys":["admin"]},
			{"userId":"u-2","roleKeys":["viewer"]}]}`))
	}))
	defer srv.Close()

	subs, err := New(srv.URL, "pat", "proj-1").ListAdminSubs(context.Background())
	if err != nil || len(subs) != 1 || subs[0] != "u-1" {
		t.Fatalf("subs = %v err %v", subs, err)
	}
	if gotPath != "/management/v1/users/grants/_search" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotBody, `"projectId":"proj-1"`) || !strings.Contains(gotBody, `"roleKey":"admin"`) {
		t.Fatalf("body = %s", gotBody)
	}

	// No project id: feature off, no error.
	subs, err = New(srv.URL, "pat", "").ListAdminSubs(context.Background())
	if err != nil || subs != nil {
		t.Fatalf("no project: %v %v", subs, err)
	}
	// Unconfigured client.
	if _, err := New("", "", "p").ListAdminSubs(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}

func TestCreateHumanUserPasswordMode(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/users/human" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"userId":"u-new-1"}`))
	}))
	defer srv.Close()

	sub, sent, err := New(srv.URL, "pat", "proj-1").CreateHumanUser(context.Background(),
		"newman@example.com", "John Newman", "Secret123!", false)
	if err != nil || sub != "u-new-1" || sent {
		t.Fatalf("create = %q sent=%v err=%v", sub, sent, err)
	}
	for _, want := range []string{`"username":"newman@example.com"`, `"givenName":"John"`, `"familyName":"Newman"`,
		`"displayName":"John Newman"`, `"email":"newman@example.com"`, `"changeRequired":true`} {
		if !strings.Contains(gotBody, want) {
			t.Fatalf("body missing %s: %s", want, gotBody)
		}
	}
}

func TestCreateHumanUserInviteMode(t *testing.T) {
	var invitePath, inviteBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/users/human":
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"password"`) {
				t.Error("invite mode must not send a password")
			}
			_, _ = w.Write([]byte(`{"userId":"u-new-2"}`))
		case strings.HasSuffix(r.URL.Path, "/invite_code"):
			invitePath = r.URL.Path
			b, _ := io.ReadAll(r.Body)
			inviteBody = string(b)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sub, sent, err := New(srv.URL, "pat", "proj-1").CreateHumanUser(context.Background(),
		"x@example.com", "", "", true)
	if err != nil || sub != "u-new-2" || !sent {
		t.Fatalf("invite = %q sent=%v err=%v", sub, sent, err)
	}
	if invitePath != "/v2/users/u-new-2/invite_code" || !strings.Contains(inviteBody, "sendCode") {
		t.Fatalf("invite call = %s %s", invitePath, inviteBody)
	}
}

func TestWriteErrorMapping(t *testing.T) {
	status := 403
	body := `{}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := New(srv.URL, "pat", "proj-1")

	if _, _, err := c.CreateHumanUser(context.Background(), "a@x", "A", "", true); !errors.Is(err, ErrWriteForbidden) {
		t.Fatalf("403 -> %v", err)
	}
	status = 409
	if _, _, err := c.CreateHumanUser(context.Background(), "a@x", "A", "", true); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("409 -> %v", err)
	}
	status = 400
	body = `{"message":"Password is too weak"}`
	_, _, err := c.CreateHumanUser(context.Background(), "a@x", "A", "weak", false)
	var pe *PolicyError
	if !errors.As(err, &pe) || !strings.Contains(pe.Msg, "too weak") {
		t.Fatalf("400 -> %v", err)
	}
	status = 404
	if err := c.DeactivateUser(context.Background(), "nope"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("404 -> %v", err)
	}
}

func TestGrantAndRevokeAdmin(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/grants") && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/grants/_search"):
			_, _ = w.Write([]byte(`{"result":[{"id":"g-1","userId":"u-1","roleKeys":["admin"]}]}`))
		case r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "pat", "proj-1")

	if err := c.GrantAdmin(context.Background(), "u-1"); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if err := c.RevokeAdmin(context.Background(), "u-1"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	joined := strings.Join(calls, ";")
	if !strings.Contains(joined, "POST /management/v1/users/u-1/grants") ||
		!strings.Contains(joined, "DELETE /management/v1/users/u-1/grants/g-1") {
		t.Fatalf("calls = %v", calls)
	}
	// No project id configured → ErrProjectNotConfigured.
	if err := New(srv.URL, "pat", "").GrantAdmin(context.Background(), "u-1"); !errors.Is(err, ErrProjectNotConfigured) {
		t.Fatalf("no project: %v", err)
	}
}

func TestRegisterHumanUser(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/users/human" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`{"userId":"u-reg-1"}`))
	}))
	defer srv.Close()

	sub, err := New(srv.URL, "pat", "proj-1").RegisterHumanUser(context.Background(),
		"lead@example.com", "Anna Lead", "Secret123!")
	if err != nil || sub != "u-reg-1" {
		t.Fatalf("register = %q err=%v", sub, err)
	}
	for _, want := range []string{`"username":"lead@example.com"`, `"givenName":"Anna"`, `"familyName":"Lead"`,
		`"displayName":"Anna Lead"`, `"email":"lead@example.com"`, `"sendCode":{}`,
		`"password":"Secret123!"`, `"changeRequired":false`} {
		if !strings.Contains(gotBody, want) {
			t.Fatalf("body missing %s: %s", want, gotBody)
		}
	}
	if strings.Contains(gotBody, "isVerified") {
		t.Fatalf("must not pre-verify the e-mail: %s", gotBody)
	}

	if _, err := New(srv.URL, "", "proj-1").RegisterHumanUser(context.Background(), "a@example.com", "A", "pw"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("no PAT → %v", err)
	}
}

func TestRegisterHumanUserErrorMapping(t *testing.T) {
	status := 409
	body := `{}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := New(srv.URL, "pat", "proj-1")

	if _, err := c.RegisterHumanUser(context.Background(), "a@example.com", "A", "pw"); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("409 -> %v", err)
	}
	status, body = 400, `{"message":"Password is too weak"}`
	_, err := c.RegisterHumanUser(context.Background(), "a@example.com", "A", "pw")
	var pe *PolicyError
	if !errors.As(err, &pe) || !strings.Contains(pe.Msg, "too weak") {
		t.Fatalf("400 -> %v", err)
	}
	status, body = 403, `{}`
	if _, err := c.RegisterHumanUser(context.Background(), "a@example.com", "A", "pw"); !errors.Is(err, ErrWriteForbidden) {
		t.Fatalf("403 -> %v", err)
	}
}

func TestRegisterHumanUserEmptyUserID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	sub, err := New(srv.URL, "pat", "proj-1").RegisterHumanUser(context.Background(), "a@example.com", "A", "pw")
	if err == nil || sub != "" {
		t.Fatalf("empty userId: sub=%q err=%v, want non-nil error and empty sub", sub, err)
	}
}

// A locked account stays "active" (a lockout ends no running session) and
// is flagged Locked.
func TestListUsersLocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":[
			{"userId":"u-1","username":"a","state":"USER_STATE_LOCKED","human":{"profile":{"displayName":"A"},"email":{"email":"a@x"}}},
			{"userId":"u-2","username":"b","state":"USER_STATE_ACTIVE","human":{"profile":{"displayName":"B"},"email":{"email":"b@x"}}}]}`))
	}))
	defer srv.Close()
	l, err := New(srv.URL, "pat", "").ListUsers(context.Background())
	if err != nil || len(l.Users) != 2 {
		t.Fatalf("users = %+v err %v", l.Users, err)
	}
	if u := l.Users[0]; u.State != "active" || !u.Locked {
		t.Fatalf("locked user = %+v, want state active and Locked", u)
	}
	if u := l.Users[1]; u.Locked {
		t.Fatalf("active user = %+v, want not Locked", u)
	}
}

func TestUnlockUser(t *testing.T) {
	var gotMethod, gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAuth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"details":{}}`))
	}))
	defer srv.Close()
	if err := New(srv.URL, "pat", "").UnlockUser(context.Background(), "u-1"); err != nil {
		t.Fatalf("UnlockUser: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/users/u-1/unlock" || gotAuth != "Bearer pat" {
		t.Fatalf("request = %s %s (%q)", gotMethod, gotPath, gotAuth)
	}
	if err := New(srv.URL, "", "").UnlockUser(context.Background(), "u-1"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("without a PAT: %v, want ErrNotConfigured", err)
	}
}

// An account that is no longer locked (unlocked in Zitadel's console, or the
// panel's mirror predates the unlock) is refused by Zitadel with a
// precondition error; the unlock has then reached its goal, but only for an
// active account. A deactivated account or one without a first sign-in is
// answered NotLockedError, a deleted one ErrUserNotFound; any other state,
// a refusal that is not a 4xx, or a state that cannot be read keeps the
// refusal.
func TestUnlockUserAlreadyUnlocked(t *testing.T) {
	for _, tc := range []struct {
		state     string
		status    int    // of the unlock refusal
		stateRead bool   // GET /v2/users/{id} answers
		want      string // "nil", "not_locked:<state>", "not_found", "error"
	}{
		{"USER_STATE_ACTIVE", http.StatusBadRequest, true, "nil"},
		{"USER_STATE_LOCKED", http.StatusBadRequest, true, "error"},
		{"USER_STATE_INACTIVE", http.StatusBadRequest, true, "not_locked:inactive"},
		{"USER_STATE_INITIAL", http.StatusBadRequest, true, "not_locked:initial"},
		{"USER_STATE_INITIAL", http.StatusPreconditionFailed, true, "not_locked:initial"},
		{"USER_STATE_DELETED", http.StatusBadRequest, true, "not_found"},
		{"", http.StatusBadRequest, true, "error"},
		// Not a refusal of this account: Zitadel failed.
		{"USER_STATE_INACTIVE", http.StatusInternalServerError, true, "error"},
		{"USER_STATE_INACTIVE", http.StatusBadRequest, false, "error"},
	} {
		name := fmt.Sprintf("%s/%d/read=%v", tc.state, tc.status, tc.stateRead)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v2/users/u-1/unlock":
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"code":9,"message":"User is not locked"}`))
			case r.Method == http.MethodGet && r.URL.Path == "/v2/users/u-1" && tc.stateRead:
				_, _ = w.Write([]byte(`{"user":{"userId":"u-1","state":"` + tc.state + `"}}`))
			case r.Method == http.MethodGet:
				w.WriteHeader(http.StatusInternalServerError)
			default:
				http.NotFound(w, r)
			}
		}))
		err := New(srv.URL, "pat", "").UnlockUser(context.Background(), "u-1")
		srv.Close()
		var nle *NotLockedError
		got := "error"
		switch {
		case err == nil:
			got = "nil"
		case errors.As(err, &nle):
			got = "not_locked:" + nle.State
		case errors.Is(err, ErrUserNotFound):
			got = "not_found"
		}
		if got != tc.want {
			t.Errorf("%s: UnlockUser = %v (%s), want %s", name, err, got, tc.want)
		}
	}
}
