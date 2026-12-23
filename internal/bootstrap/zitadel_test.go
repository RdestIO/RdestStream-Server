package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Fake credentials; real ones never appear in tests.
const (
	testPAT      = "admin-pat-fake-0123456789abcdefghijklmnopqrstuvwxyz"
	testSyncPAT  = "sync-pat-fake-0123456789abcdefghijklmnopqrstuvwxyz"
	testSMTPPass = "smtp-password-fake-0123456789"
	testDomain   = "auth.example.test"
)

type recorded struct {
	method, path, host, auth, contentType string
	org                                   string // x-zitadel-orgid
	body                                  string
}

// zitadelServer answers every request with status and body and records the
// requests.
func zitadelServer(t *testing.T, status int, body string) (*httptest.Server, *[]recorded) {
	t.Helper()
	var reqs []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqs = append(reqs, recorded{r.Method, r.URL.Path, r.Host, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("X-Zitadel-Orgid"), string(b)})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func writePATFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "admin.pat")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func testClient(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	return NewClient(srv.URL, testDomain, writePATFile(t, testPAT+"\n"))
}

// sameJSON reports whether a and b decode to the same value.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("request body is not JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("expected body is not JSON: %v", err)
	}
	return reflect.DeepEqual(x, y)
}

const webOIDCJSON = `{"redirectUris":["https://panel.example.test/auth/callback"],"postLogoutRedirectUris":["https://panel.example.test/"],
	"responseTypes":["OIDC_RESPONSE_TYPE_CODE"],"grantTypes":["OIDC_GRANT_TYPE_AUTHORIZATION_CODE","OIDC_GRANT_TYPE_REFRESH_TOKEN"],
	"applicationType":"OIDC_APP_TYPE_WEB","authMethodType":"OIDC_AUTH_METHOD_TYPE_NONE","accessTokenType":"OIDC_TOKEN_TYPE_JWT",
	"accessTokenRoleAssertion":true,"developmentMode":false}`

const nativeOIDCJSON = `{"redirectUris":["pl.rdest.screenstream.dev:/auth/callback/panel.example.test","pl.rdest.screenstream:/auth/callback/panel.example.test"],
	"postLogoutRedirectUris":["pl.rdest.screenstream.dev:/auth/logout","pl.rdest.screenstream:/auth/logout"],
	"responseTypes":["OIDC_RESPONSE_TYPE_CODE"],"grantTypes":["OIDC_GRANT_TYPE_AUTHORIZATION_CODE","OIDC_GRANT_TYPE_REFRESH_TOKEN"],
	"applicationType":"OIDC_APP_TYPE_NATIVE","authMethodType":"OIDC_AUTH_METHOD_TYPE_NONE","accessTokenType":"OIDC_TOKEN_TYPE_JWT",
	"accessTokenRoleAssertion":true,"developmentMode":false}`

var testSMTPConfig = SMTPConfig{SenderAddress: "noreply@example.test", SenderName: "RdestStream", Host: "smtp.example.test:587", User: "mailer", TLS: true}

// TestClientOperations covers one request per operation: method, path,
// headers and the JSON the spike found working against Zitadel v4.22.1.
func TestClientOperations(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		call   func(c *Client) (any, error)
		method string
		path   string
		body   string // expected request JSON; "" = none
		bearer string // "" = the admin PAT
		org    string // expected x-zitadel-orgid header; "" = none
		resp   string // 200 response body
		want   any
	}{
		{
			name:   "OrgID",
			call:   func(c *Client) (any, error) { return c.OrgID(ctx) },
			method: "GET", path: "/management/v1/orgs/me",
			resp: `{"org":{"id":"org-1","name":"RdestStream"}}`,
			want: "org-1",
		},
		{
			// A foreign organization's project comes first; a grant of ours
			// adds a row. FindProjects lists them all; the step picks.
			name:   "FindProjects",
			call:   func(c *Client) (any, error) { return c.FindProjects(ctx, "org-1", "RdestStream") },
			method: "POST", path: "/zitadel.project.v2.ProjectService/ListProjects",
			body: `{"filters":[{"projectNameFilter":{"projectName":"RdestStream","method":"TEXT_FILTER_METHOD_EQUALS"}},{"organizationIdFilter":{"organizationId":"org-1","type":"OWNED"}}]}`,
			resp: `{"pagination":{"totalResult":"3","appliedLimit":"100"},"projects":[
				{"projectId":"p9","name":"RdestStream","organizationId":"org-9","state":"PROJECT_STATE_ACTIVE"},
				{"projectId":"p1","name":"RdestStream","organizationId":"org-1","projectRoleAssertion":true,"grantedOrganizationId":"org-9","grantedOrganizationName":"Foreign"},
				{"projectId":"p1","name":"RdestStream","organizationId":"org-1","projectRoleAssertion":true}]}`,
			want: []Project{
				{ID: "p9", Name: "RdestStream", OrgID: "org-9"},
				{ID: "p1", Name: "RdestStream", OrgID: "org-1", GrantedOrgID: "org-9", RoleAssertion: true},
				{ID: "p1", Name: "RdestStream", OrgID: "org-1", RoleAssertion: true},
			},
		},
		{
			name:   "FindProjects absent",
			call:   func(c *Client) (any, error) { return c.FindProjects(ctx, "org-1", "RdestStream") },
			method: "POST", path: "/zitadel.project.v2.ProjectService/ListProjects",
			body: `{"filters":[{"projectNameFilter":{"projectName":"RdestStream","method":"TEXT_FILTER_METHOD_EQUALS"}},{"organizationIdFilter":{"organizationId":"org-1","type":"OWNED"}}]}`,
			resp: `{"pagination":{"totalResult":"0","appliedLimit":"100"}}`,
			want: []Project(nil),
		},
		{
			name:   "CreateProject",
			call:   func(c *Client) (any, error) { return c.CreateProject(ctx, "org-1", "RdestStream", true) },
			method: "POST", path: "/zitadel.project.v2.ProjectService/CreateProject",
			body: `{"organizationId":"org-1","name":"RdestStream","projectRoleAssertion":true}`,
			resp: `{"projectId":"p1","creationDate":"2026-12-20T00:00:00Z"}`,
			want: "p1",
		},
		{
			name:   "UpdateProject",
			call:   func(c *Client) (any, error) { return nil, c.UpdateProject(ctx, "p1", true) },
			method: "POST", path: "/zitadel.project.v2.ProjectService/UpdateProject",
			body: `{"projectId":"p1","projectRoleAssertion":true}`,
			resp: `{"changeDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name:   "FindRoles",
			call:   func(c *Client) (any, error) { return c.FindRoles(ctx, "p1", "admin") },
			method: "POST", path: "/zitadel.project.v2.ProjectService/ListProjectRoles",
			body: `{"projectId":"p1","filters":[{"roleKeyFilter":{"key":"admin","method":"TEXT_FILTER_METHOD_EQUALS"}}]}`,
			resp: `{"projectRoles":[{"projectId":"p1","key":"admin","displayName":"Administrator"}]}`,
			want: []Role{{Key: "admin", DisplayName: "Administrator"}},
		},
		{
			name:   "FindRoles absent",
			call:   func(c *Client) (any, error) { return c.FindRoles(ctx, "p1", "admin") },
			method: "POST", path: "/zitadel.project.v2.ProjectService/ListProjectRoles",
			body: `{"projectId":"p1","filters":[{"roleKeyFilter":{"key":"admin","method":"TEXT_FILTER_METHOD_EQUALS"}}]}`,
			resp: `{}`,
			want: []Role(nil),
		},
		{
			name: "AddRole",
			call: func(c *Client) (any, error) {
				return nil, c.AddRole(ctx, "p1", Role{Key: "admin", DisplayName: "Administrator"})
			},
			method: "POST", path: "/zitadel.project.v2.ProjectService/AddProjectRole",
			body: `{"projectId":"p1","roleKey":"admin","displayName":"Administrator"}`,
			resp: `{"creationDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name: "UpdateRole",
			call: func(c *Client) (any, error) {
				return nil, c.UpdateRole(ctx, "p1", Role{Key: "admin", DisplayName: "Administrator"})
			},
			method: "POST", path: "/zitadel.project.v2.ProjectService/UpdateProjectRole",
			body: `{"projectId":"p1","roleKey":"admin","displayName":"Administrator"}`,
			resp: `{"changeDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			// Read-back omits zero values (applicationType WEB, developmentMode
			// false) and adds allowedOrigins and clockSkew.
			name:   "FindApps",
			call:   func(c *Client) (any, error) { return c.FindApps(ctx, "p1", "RdestStream Web") },
			method: "POST", path: "/zitadel.application.v2.ApplicationService/ListApplications",
			body: `{"filters":[{"projectIdFilter":{"projectId":"p1"}},{"nameFilter":{"name":"RdestStream Web","method":"TEXT_FILTER_METHOD_EQUALS"}}]}`,
			resp: `{"applications":[{"applicationId":"a1","name":"RdestStream Web","projectId":"p1","state":"APP_STATE_ACTIVE","oidcConfiguration":{"clientId":"c1",
				"redirectUris":["https://panel.example.test/auth/callback"],"postLogoutRedirectUris":["https://panel.example.test/"],
				"responseTypes":["OIDC_RESPONSE_TYPE_CODE"],"grantTypes":["OIDC_GRANT_TYPE_AUTHORIZATION_CODE","OIDC_GRANT_TYPE_REFRESH_TOKEN"],
				"authMethodType":"OIDC_AUTH_METHOD_TYPE_NONE","accessTokenType":"OIDC_TOKEN_TYPE_JWT","accessTokenRoleAssertion":true,
				"clockSkew":"0s","allowedOrigins":["https://panel.example.test"]}}]}`,
			want: []App{{ID: "a1", ClientID: "c1", Name: "RdestStream Web", ProjectID: "p1", OIDC: webAppConfig("https://panel.example.test")}},
		},
		{
			name:   "FindApps zero values",
			call:   func(c *Client) (any, error) { return c.FindApps(ctx, "p1", "RdestStream Web") },
			method: "POST", path: "/zitadel.application.v2.ApplicationService/ListApplications",
			body: `{"filters":[{"projectIdFilter":{"projectId":"p1"}},{"nameFilter":{"name":"RdestStream Web","method":"TEXT_FILTER_METHOD_EQUALS"}}]}`,
			resp: `{"applications":[{"applicationId":"a1","oidcConfiguration":{"clientId":"c1","responseTypes":["OIDC_RESPONSE_TYPE_CODE"]}}]}`,
			want: []App{{ID: "a1", ClientID: "c1", OIDC: OIDCConfig{
				ResponseTypes: []string{"OIDC_RESPONSE_TYPE_CODE"},
				AppType:       "OIDC_APP_TYPE_WEB", AuthMethod: "OIDC_AUTH_METHOD_TYPE_BASIC", AccessTokenType: "OIDC_TOKEN_TYPE_BEARER",
			}}},
		},
		{
			name:   "FindApps absent",
			call:   func(c *Client) (any, error) { return c.FindApps(ctx, "p1", "RdestStream Web") },
			method: "POST", path: "/zitadel.application.v2.ApplicationService/ListApplications",
			body: `{"filters":[{"projectIdFilter":{"projectId":"p1"}},{"nameFilter":{"name":"RdestStream Web","method":"TEXT_FILTER_METHOD_EQUALS"}}]}`,
			resp: `{}`,
			want: []App(nil),
		},
		{
			name: "CreateApp",
			call: func(c *Client) (any, error) {
				return c.CreateApp(ctx, "p1", "RdestStream Android", nativeAppConfig("https://panel.example.test"))
			},
			method: "POST", path: "/zitadel.application.v2.ApplicationService/CreateApplication",
			body: `{"projectId":"p1","name":"RdestStream Android","oidcConfiguration":` + nativeOIDCJSON + `}`,
			resp: `{"applicationId":"a2","creationDate":"2026-12-20T00:00:00Z","oidcConfiguration":{"clientId":"c2"}}`,
			want: App{ID: "a2", ClientID: "c2"},
		},
		{
			name: "UpdateApp",
			call: func(c *Client) (any, error) {
				return nil, c.UpdateApp(ctx, "p1", "a1", webAppConfig("https://panel.example.test"))
			},
			method: "POST", path: "/zitadel.application.v2.ApplicationService/UpdateApplication",
			body: `{"applicationId":"a1","projectId":"p1","oidcConfiguration":` + webOIDCJSON + `}`,
			resp: `{"changeDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name:   "FindMachineUsers",
			call:   func(c *Client) (any, error) { return c.FindMachineUsers(ctx, "rdeststream-sync") },
			method: "POST", path: "/v2/users",
			body: `{"queries":[{"userNameQuery":{"userName":"rdeststream-sync","method":"TEXT_QUERY_METHOD_EQUALS"}},{"typeQuery":{"type":"TYPE_MACHINE"}}]}`,
			resp: `{"details":{"totalResult":"1"},"result":[{"userId":"u1","details":{"sequence":"3","resourceOwner":"org-1"},"username":"rdeststream-sync","state":"USER_STATE_ACTIVE","machine":{"name":"RdestStream user sync"}}]}`,
			want: []MachineUser{{ID: "u1", Username: "rdeststream-sync", Name: "RdestStream user sync", OrgID: "org-1"}},
		},
		{
			name:   "FindMachineUsers absent",
			call:   func(c *Client) (any, error) { return c.FindMachineUsers(ctx, "rdeststream-sync") },
			method: "POST", path: "/v2/users",
			body: `{"queries":[{"userNameQuery":{"userName":"rdeststream-sync","method":"TEXT_QUERY_METHOD_EQUALS"}},{"typeQuery":{"type":"TYPE_MACHINE"}}]}`,
			resp: `{"details":{"totalResult":"0"}}`,
			want: []MachineUser(nil),
		},
		{
			// The response field is id, not userId.
			name: "CreateMachineUser",
			call: func(c *Client) (any, error) {
				return c.CreateMachineUser(ctx, "org-1", "rdeststream-sync", "RdestStream user sync")
			},
			method: "POST", path: "/v2/users/new",
			body: `{"organizationId":"org-1","username":"rdeststream-sync","machine":{"name":"RdestStream user sync"}}`,
			resp: `{"id":"u1","creationDate":"2026-12-20T00:00:00Z"}`,
			want: "u1",
		},
		{
			name:   "UpdateMachineUser",
			call:   func(c *Client) (any, error) { return nil, c.UpdateMachineUser(ctx, "u1", "RdestStream user sync") },
			method: "PATCH", path: "/v2/users/u1",
			body: `{"machine":{"name":"RdestStream user sync"}}`,
			resp: `{"changeDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name:   "PATOwner",
			call:   func(c *Client) (any, error) { return c.PATOwner(ctx, testSyncPAT) },
			method: "GET", path: "/auth/v1/users/me",
			bearer: testSyncPAT,
			resp:   `{"user":{"id":"u1","userName":"rdeststream-sync"}}`,
			want:   "u1",
		},
		{
			name:   "IssuePAT",
			call:   func(c *Client) (any, error) { return c.IssuePAT(ctx, "u1", syncPATExpiry) },
			method: "POST", path: "/v2/users/u1/pats",
			body: `{"expirationDate":"2099-01-01T00:00:00Z"}`,
			resp: `{"creationDate":"2026-12-20T00:00:00Z","tokenId":"t1","token":"issued-token-fake"}`,
			want: IssuedPAT{ID: "t1", Token: "issued-token-fake"},
		},
		{
			name:   "ListPATs",
			call:   func(c *Client) (any, error) { return c.ListPATs(ctx, "u1") },
			method: "POST", path: "/v2/users/pats/search",
			body: `{"pagination":{"offset":0,"limit":100},"filters":[{"userIdFilter":{"id":"u1"}}]}`,
			resp: `{"pagination":{"totalResult":"2"},"result":[{"id":"t1","userId":"u1","organizationId":"org-1","expirationDate":"2099-01-01T00:00:00Z"},{"id":"t2","userId":"u1"}]}`,
			want: []PAT{{ID: "t1", UserID: "u1"}, {ID: "t2", UserID: "u1"}},
		},
		{
			name:   "RevokePAT",
			call:   func(c *Client) (any, error) { return nil, c.RevokePAT(ctx, "u1", "t1") },
			method: "DELETE", path: "/v2/users/u1/pats/t1",
			resp: `{"details":{}}`,
		},
		{
			name:   "FindOrgMembers",
			call:   func(c *Client) (any, error) { return c.FindOrgMembers(ctx, "org-1", "u1") },
			method: "POST", path: "/zitadel.internal_permission.v2.InternalPermissionService/ListAdministrators",
			body: `{"filters":[{"inUserIdsFilter":{"ids":["u1"]}},{"resource":{"organizationId":"org-1"}}]}`,
			resp: `{"administrators":[{"user":{"id":"u1"},"organization":{"id":"org-1","name":"RdestStream"},"roles":["ORG_USER_MANAGER"]}]}`,
			want: []OrgMember{{UserID: "u1", OrgID: "org-1", Roles: []string{"ORG_USER_MANAGER"}}},
		},
		{
			name:   "FindOrgMembers on another resource",
			call:   func(c *Client) (any, error) { return c.FindOrgMembers(ctx, "org-1", "u1") },
			method: "POST", path: "/zitadel.internal_permission.v2.InternalPermissionService/ListAdministrators",
			body: `{"filters":[{"inUserIdsFilter":{"ids":["u1"]}},{"resource":{"organizationId":"org-1"}}]}`,
			resp: `{"administrators":[{"user":{"id":"u1"},"project":{"id":"p1"},"roles":["PROJECT_OWNER"]}]}`,
			want: []OrgMember{{UserID: "u1", Roles: []string{"PROJECT_OWNER"}}},
		},
		{
			name: "CreateOrgMember",
			call: func(c *Client) (any, error) {
				return nil, c.CreateOrgMember(ctx, "org-1", "u1", []string{"ORG_USER_MANAGER"})
			},
			method: "POST", path: "/zitadel.internal_permission.v2.InternalPermissionService/CreateAdministrator",
			body: `{"userId":"u1","resource":{"organizationId":"org-1"},"roles":["ORG_USER_MANAGER"]}`,
			resp: `{"creationDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name: "UpdateOrgMember",
			call: func(c *Client) (any, error) {
				return nil, c.UpdateOrgMember(ctx, "org-1", "u1", []string{"ORG_USER_MANAGER"})
			},
			method: "POST", path: "/zitadel.internal_permission.v2.InternalPermissionService/UpdateAdministrator",
			body: `{"userId":"u1","resource":{"organizationId":"org-1"},"roles":["ORG_USER_MANAGER"]}`,
			resp: `{"changeDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name:   "FindHumansByEmail",
			call:   func(c *Client) (any, error) { return c.FindHumansByEmail(ctx, "org-1", "admin@example.test") },
			method: "POST", path: "/v2/users",
			body: `{"query":{"offset":0,"limit":100},"queries":[
				{"userNameQuery":{"userName":"admin@example.test","method":"TEXT_QUERY_METHOD_EQUALS_IGNORE_CASE"}},
				{"emailQuery":{"emailAddress":"admin@example.test","method":"TEXT_QUERY_METHOD_EQUALS_IGNORE_CASE"}},
				{"organizationIdQuery":{"organizationId":"org-1"}},
				{"typeQuery":{"type":"TYPE_HUMAN"}}]}`,
			resp: `{"details":{"totalResult":"2"},"result":[
				{"userId":"h1","details":{"resourceOwner":"org-1"},"username":"admin@example.test","state":"USER_STATE_ACTIVE","human":{"email":{"email":"admin@example.test","isVerified":true},"passwordChangeRequired":true}},
				{"userId":"h2","details":{"resourceOwner":"org-9"},"username":"other","state":"USER_STATE_INITIAL","human":{"email":{"email":"Admin@example.test"}}}]}`,
			want: []Human{
				{ID: "h1", Username: "admin@example.test", OrgID: "org-1", State: "USER_STATE_ACTIVE", Email: "admin@example.test", EmailVerified: true},
				{ID: "h2", Username: "other", OrgID: "org-9", State: "USER_STATE_INITIAL", Email: "Admin@example.test"},
			},
		},
		{
			// The second authorization came through a grant of the project to
			// another organization (verified on v4.22.1).
			name:   "FindAuthorizations",
			call:   func(c *Client) (any, error) { return c.FindAuthorizations(ctx, "h1", "p1") },
			method: "POST", path: "/zitadel.authorization.v2.AuthorizationService/ListAuthorizations",
			body: `{"pagination":{"offset":0,"limit":100},"filters":[{"inUserIds":{"ids":["h1"]}},{"projectId":{"id":"p1"}}]}`,
			resp: `{"pagination":{"totalResult":"2"},"authorizations":[
				{"id":"z1","project":{"id":"p1","name":"RdestStream","organizationId":"org-1"},"organization":{"id":"org-1","name":"RdestStream"},"user":{"id":"h1","organizationId":"org-1"},"state":"STATE_ACTIVE","roles":[{"key":"admin","displayName":"Administrator"}]},
				{"id":"z2","project":{"id":"p1"},"organization":{"id":"org-9"},"user":{"id":"h1"},"state":"STATE_INACTIVE","roles":[{"key":"admin"}]}]}`,
			want: []Authorization{
				{ID: "z1", UserID: "h1", ProjectID: "p1", OrgID: "org-1", RoleKeys: []string{"admin"}, Active: true},
				{ID: "z2", UserID: "h1", ProjectID: "p1", OrgID: "org-9", RoleKeys: []string{"admin"}},
			},
		},
		{
			name:   "FindAuthorizations absent",
			call:   func(c *Client) (any, error) { return c.FindAuthorizations(ctx, "h1", "p1") },
			method: "POST", path: "/zitadel.authorization.v2.AuthorizationService/ListAuthorizations",
			body: `{"pagination":{"offset":0,"limit":100},"filters":[{"inUserIds":{"ids":["h1"]}},{"projectId":{"id":"p1"}}]}`,
			resp: `{"pagination":{"totalResult":"0"}}`,
			want: []Authorization(nil),
		},
		{
			name:   "ListProjectAuthorizations",
			call:   func(c *Client) (any, error) { return c.ListProjectAuthorizations(ctx, "org-1", "p1") },
			method: "POST", path: "/zitadel.authorization.v2.AuthorizationService/ListAuthorizations",
			body: `{"pagination":{"offset":0,"limit":100},"filters":[{"projectId":{"id":"p1"}},{"organizationId":{"id":"org-1"}}]}`,
			resp: `{"pagination":{"totalResult":"2","appliedLimit":"100"},"authorizations":[
				{"id":"z1","project":{"id":"p1"},"organization":{"id":"org-1"},"user":{"id":"h1"},"state":"STATE_ACTIVE","roles":[{"key":"viewer"},{"key":"admin"}]},
				{"id":"z3","project":{"id":"p1"},"organization":{"id":"org-1"},"user":{"id":"m1"},"state":"STATE_INACTIVE"}]}`,
			want: []Authorization{
				{ID: "z1", UserID: "h1", ProjectID: "p1", OrgID: "org-1", RoleKeys: []string{"viewer", "admin"}, Active: true},
				{ID: "z3", UserID: "m1", ProjectID: "p1", OrgID: "org-1"},
			},
		},
		{
			name:   "FindUsers",
			call:   func(c *Client) (any, error) { return c.FindUsers(ctx, "org-1", []string{"h1", "m1"}) },
			method: "POST", path: "/v2/users",
			body: `{"query":{"offset":0,"limit":100},"queries":[{"inUserIdsQuery":{"userIds":["h1","m1"]}},{"organizationIdQuery":{"organizationId":"org-1"}}]}`,
			resp: `{"details":{"totalResult":"2"},"result":[
				{"userId":"h1","details":{"resourceOwner":"org-1"},"username":"admin2","state":"USER_STATE_ACTIVE","human":{"email":{"email":"admin2@example.test"}}},
				{"userId":"m1","details":{"resourceOwner":"org-1"},"username":"ci","state":"USER_STATE_ACTIVE","machine":{"name":"CI"}}]}`,
			want: []User{
				{ID: "h1", OrgID: "org-1", State: "USER_STATE_ACTIVE", Human: true},
				{ID: "m1", OrgID: "org-1", State: "USER_STATE_ACTIVE"},
			},
		},
		{
			name: "CreateAuthorization",
			call: func(c *Client) (any, error) {
				return nil, c.CreateAuthorization(ctx, "org-1", "p1", "h1", []string{"admin"})
			},
			method: "POST", path: "/zitadel.authorization.v2.AuthorizationService/CreateAuthorization",
			body: `{"userId":"h1","projectId":"p1","organizationId":"org-1","roleKeys":["admin"]}`,
			resp: `{"id":"z1","creationDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name: "UpdateAuthorization",
			call: func(c *Client) (any, error) {
				return nil, c.UpdateAuthorization(ctx, "z1", []string{"viewer", "admin"})
			},
			method: "POST", path: "/zitadel.authorization.v2.AuthorizationService/UpdateAuthorization",
			body: `{"id":"z1","roleKeys":["viewer","admin"]}`,
			resp: `{"changeDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name:   "ActivateAuthorization",
			call:   func(c *Client) (any, error) { return nil, c.ActivateAuthorization(ctx, "z1") },
			method: "POST", path: "/zitadel.authorization.v2.AuthorizationService/ActivateAuthorization",
			body: `{"id":"z1"}`,
			resp: `{"changeDate":"2026-12-20T00:00:00Z"}`,
		},
		{
			name:   "ListSMTPProviders",
			call:   func(c *Client) (any, error) { return c.ListSMTPProviders(ctx) },
			method: "POST", path: "/admin/v1/email/_search",
			body: `{}`,
			resp: `{"result":[
				{"id":"s1","state":"EMAIL_PROVIDER_ACTIVE","description":"rdeststream","smtp":{"senderAddress":"noreply@example.test","senderName":"RdestStream","tls":true,"host":"smtp.example.test:587","user":"mailer","plain":{}}},
				{"id":"s2","state":"EMAIL_PROVIDER_INACTIVE","description":"console","smtp":{"senderAddress":"a@example.test","senderName":"A","host":"mail.example.test:25","replyToAddress":"r@example.test","none":{}}}]}`,
			want: []SMTPProvider{
				{ID: "s1", Description: "rdeststream", Active: true, Auth: AuthPlain, Config: testSMTPConfig},
				{ID: "s2", Description: "console", Auth: AuthNone, Config: SMTPConfig{SenderAddress: "a@example.test", SenderName: "A", Host: "mail.example.test:25", ReplyTo: "r@example.test"}},
			},
		},
		{
			name: "CreateSMTPProvider with user",
			call: func(c *Client) (any, error) {
				return c.CreateSMTPProvider(ctx, "rdeststream", testSMTPConfig, testSMTPPass)
			},
			method: "POST", path: "/admin/v1/email/smtp",
			body: `{"senderAddress":"noreply@example.test","senderName":"RdestStream","tls":true,"host":"smtp.example.test:587","user":"mailer","password":"` + testSMTPPass + `","replyToAddress":"","description":"rdeststream"}`,
			resp: `{"details":{"sequence":"1"},"id":"s1"}`,
			want: "s1",
		},
		{
			name: "CreateSMTPProvider without user",
			call: func(c *Client) (any, error) {
				cfg := testSMTPConfig
				cfg.User, cfg.TLS = "", false
				return c.CreateSMTPProvider(ctx, "rdeststream", cfg, testSMTPPass)
			},
			method: "POST", path: "/admin/v1/email/smtp",
			body: `{"senderAddress":"noreply@example.test","senderName":"RdestStream","tls":false,"host":"smtp.example.test:587","user":"","replyToAddress":"","description":"rdeststream"}`,
			resp: `{"id":"s1"}`,
			want: "s1",
		},
		{
			// No password and no auth object: Zitadel v4.22.1 loses an update
			// carrying a password.
			name: "UpdateSMTPProvider",
			call: func(c *Client) (any, error) {
				return nil, c.UpdateSMTPProvider(ctx, "s1", "rdeststream", testSMTPConfig)
			},
			method: "PUT", path: "/admin/v1/email/smtp/s1",
			body: `{"senderAddress":"noreply@example.test","senderName":"RdestStream","tls":true,"host":"smtp.example.test:587","user":"mailer","replyToAddress":"","description":"rdeststream"}`,
			resp: `{"details":{}}`,
		},
		{
			name:   "SetSMTPPassword",
			call:   func(c *Client) (any, error) { return nil, c.SetSMTPPassword(ctx, "s1", testSMTPPass) },
			method: "PUT", path: "/admin/v1/email/smtp/s1/password",
			body: `{"password":"` + testSMTPPass + `"}`,
			resp: `{"details":{}}`,
		},
		{
			name:   "ActivateSMTPProvider",
			call:   func(c *Client) (any, error) { return nil, c.ActivateSMTPProvider(ctx, "s1") },
			method: "POST", path: "/admin/v1/email/s1/_activate",
			body: `{}`,
			resp: `{"details":{}}`,
		},
		{
			name:   "GetInstanceLockoutPolicy",
			call:   func(c *Client) (any, error) { return c.GetInstanceLockoutPolicy(ctx) },
			method: "GET", path: "/admin/v1/policies/lockout",
			resp: `{"policy":{"details":{"sequence":"109","resourceOwner":"i1"},"maxPasswordAttempts":"10","maxOtpAttempts":"5","isDefault":true}}`,
			want: LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5, Default: true},
		},
		{
			// Zitadel's built-in default: both counts zero, so omitted.
			name:   "GetInstanceLockoutPolicy off",
			call:   func(c *Client) (any, error) { return c.GetInstanceLockoutPolicy(ctx) },
			method: "GET", path: "/admin/v1/policies/lockout",
			resp: `{"policy":{"details":{"sequence":"22","resourceOwner":"i1"},"isDefault":true}}`,
			want: LockoutPolicy{Default: true},
		},
		{
			name: "UpdateInstanceLockoutPolicy",
			call: func(c *Client) (any, error) {
				return nil, c.UpdateInstanceLockoutPolicy(ctx, LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5})
			},
			method: "PUT", path: "/admin/v1/policies/password/lockout",
			body: `{"maxPasswordAttempts":10,"maxOtpAttempts":5}`,
			resp: `{"details":{"sequence":"110"}}`,
		},
		{
			// The organization follows the instance's policy.
			name:   "GetOrgLockoutPolicy default",
			call:   func(c *Client) (any, error) { return c.GetOrgLockoutPolicy(ctx, "org-1") },
			method: "GET", path: "/management/v1/policies/lockout", org: "org-1",
			resp: `{"policy":{"details":{"sequence":"109"},"maxPasswordAttempts":"10","maxOtpAttempts":"5","isDefault":true},"isDefault":true}`,
			want: LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5, Default: true},
		},
		{
			// A policy of the organization's own: isDefault is omitted.
			name:   "GetOrgLockoutPolicy custom",
			call:   func(c *Client) (any, error) { return c.GetOrgLockoutPolicy(ctx, "org-1") },
			method: "GET", path: "/management/v1/policies/lockout", org: "org-1",
			resp: `{"policy":{"details":{"sequence":"7","resourceOwner":"org-1"},"maxPasswordAttempts":"3"}}`,
			want: LockoutPolicy{MaxPasswordAttempts: 3},
		},
		{
			name: "UpdateOrgLockoutPolicy",
			call: func(c *Client) (any, error) {
				return nil, c.UpdateOrgLockoutPolicy(ctx, "org-1", LockoutPolicy{MaxPasswordAttempts: 3, MaxOTPAttempts: 5})
			},
			method: "PUT", path: "/management/v1/policies/lockout", org: "org-1",
			body: `{"maxPasswordAttempts":3,"maxOtpAttempts":5}`,
			resp: `{"details":{"sequence":"8"}}`,
		},
		{
			name:   "UnlockUser",
			call:   func(c *Client) (any, error) { return nil, c.UnlockUser(ctx, "u1") },
			method: "POST", path: "/v2/users/u1/unlock",
			body: `{}`,
			resp: `{"details":{"sequence":"8"}}`,
		},
		{
			name:   "DeleteSMTPProvider",
			call:   func(c *Client) (any, error) { return nil, c.DeleteSMTPProvider(ctx, "s1") },
			method: "DELETE", path: "/admin/v1/email/s1",
			resp: `{"details":{}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, reqs := zitadelServer(t, http.StatusOK, tc.resp)
			got, err := tc.call(testClient(t, srv))
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			if len(*reqs) != 1 {
				t.Fatalf("%d requests, want 1", len(*reqs))
			}
			r := (*reqs)[0]
			if r.method != tc.method || r.path != tc.path {
				t.Errorf("request %s %s, want %s %s", r.method, r.path, tc.method, tc.path)
			}
			if r.host != testDomain {
				t.Errorf("Host %q, want %q", r.host, testDomain)
			}
			if r.org != tc.org {
				t.Errorf("x-zitadel-orgid %q, want %q", r.org, tc.org)
			}
			bearer := testPAT
			if tc.bearer != "" {
				bearer = tc.bearer
			}
			if r.auth != "Bearer "+bearer {
				t.Error("Authorization header is not the expected bearer")
			}
			if tc.body == "" {
				if r.body != "" {
					t.Errorf("request body %s, want none", r.body)
				}
			} else {
				if r.contentType != "application/json" {
					t.Errorf("Content-Type %q", r.contentType)
				}
				if !sameJSON(t, r.body, tc.body) {
					t.Errorf("request body\n  %s\nwant\n  %s", r.body, tc.body)
				}
			}
			if tc.want != nil && !reflect.DeepEqual(got, tc.want) {
				t.Errorf("result %#v, want %#v", got, tc.want)
			}
		})
	}
}

// pagedServer serves rows, two per answer from the requested offset, with
// the total, and records the offsets requested. The offset sits in
// pagination (filter.v2) or in query (user v2).
func pagedServer(t *testing.T, rowsKey, totalKey string, rows []string) (*httptest.Server, *[]int) {
	t.Helper()
	var offsets []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Pagination *struct {
				Offset int `json:"offset"`
				Limit  int `json:"limit"`
			} `json:"pagination"`
			Query *struct {
				Offset int `json:"offset"`
				Limit  int `json:"limit"`
			} `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request body: %v", err)
		}
		p := req.Pagination
		if p == nil {
			p = req.Query
		}
		if p == nil || p.Limit != pageSize {
			t.Errorf("request without paging or limit %d", pageSize)
			p = &struct {
				Offset int `json:"offset"`
				Limit  int `json:"limit"`
			}{}
		}
		offsets = append(offsets, p.Offset)
		end := min(p.Offset+2, len(rows))
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"`+totalKey+`":{"totalResult":"`+strconv.Itoa(len(rows))+`"},"`+rowsKey+`":[`+strings.Join(rows[min(p.Offset, end):end], ",")+`]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &offsets
}

// The lists that must be complete read every page: the PAT cleanup must
// see every PAT, the admin fallback every authorization and user.
func TestListsReadEveryPage(t *testing.T) {
	ctx := context.Background()
	pats := []string{`{"id":"t1","userId":"u1"}`, `{"id":"t2","userId":"u1"}`, `{"id":"t3","userId":"u1"}`, `{"id":"t4","userId":"u1"}`, `{"id":"t5","userId":"u1"}`}
	authz := []string{
		`{"id":"z1","project":{"id":"p1"},"organization":{"id":"org-1"},"user":{"id":"h1"},"state":"STATE_ACTIVE"}`,
		`{"id":"z2","project":{"id":"p1"},"organization":{"id":"org-1"},"user":{"id":"h2"},"state":"STATE_ACTIVE"}`,
		`{"id":"z3","project":{"id":"p1"},"organization":{"id":"org-1"},"user":{"id":"h3"},"state":"STATE_ACTIVE","roles":[{"key":"admin"}]}`,
	}
	users := []string{
		`{"userId":"h1","details":{"resourceOwner":"org-1"},"username":"admin@example.test","state":"USER_STATE_INACTIVE","human":{"email":{"email":"admin@example.test"}}}`,
		`{"userId":"h2","details":{"resourceOwner":"org-1"},"username":"Admin@example.test","state":"USER_STATE_LOCKED","human":{"email":{"email":"admin@example.test"}}}`,
		`{"userId":"h3","details":{"resourceOwner":"org-1"},"username":"admin@example.test","state":"USER_STATE_ACTIVE","human":{"email":{"email":"admin@example.test","isVerified":true}}}`,
	}
	cases := []struct {
		name, rowsKey, totalKey string
		rows                    []string
		call                    func(c *Client) ([]string, error)
		wantIDs                 []string
		wantOffsets             []int
	}{
		{"ListPATs", "result", "pagination", pats, func(c *Client) ([]string, error) {
			ps, err := c.ListPATs(ctx, "u1")
			return idsOf(ps, func(p PAT) string { return p.ID }), err
		}, []string{"t1", "t2", "t3", "t4", "t5"}, []int{0, 2, 4}},
		{"ListProjectAuthorizations", "authorizations", "pagination", authz, func(c *Client) ([]string, error) {
			as, err := c.ListProjectAuthorizations(ctx, "org-1", "p1")
			return idsOf(as, func(a Authorization) string { return a.ID }), err
		}, []string{"z1", "z2", "z3"}, []int{0, 2}},
		{"FindAuthorizations", "authorizations", "pagination", authz, func(c *Client) ([]string, error) {
			as, err := c.FindAuthorizations(ctx, "h1", "p1")
			return idsOf(as, func(a Authorization) string { return a.ID }), err
		}, []string{"z1", "z2", "z3"}, []int{0, 2}},
		{"FindHumansByEmail", "result", "details", users, func(c *Client) ([]string, error) {
			hs, err := c.FindHumansByEmail(ctx, "org-1", "admin@example.test")
			return idsOf(hs, func(h Human) string { return h.ID }), err
		}, []string{"h1", "h2", "h3"}, []int{0, 2}},
		{"FindUsers", "result", "details", users, func(c *Client) ([]string, error) {
			us, err := c.FindUsers(ctx, "org-1", []string{"h1", "h2", "h3"})
			return idsOf(us, func(u User) string { return u.ID }), err
		}, []string{"h1", "h2", "h3"}, []int{0, 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, offsets := pagedServer(t, tc.rowsKey, tc.totalKey, tc.rows)
			ids, err := tc.call(testClient(t, srv))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ids, tc.wantIDs) || !reflect.DeepEqual(*offsets, tc.wantOffsets) {
				t.Fatalf("IDs %v after offsets %v, want %v after %v", ids, *offsets, tc.wantIDs, tc.wantOffsets)
			}
		})
	}
}

func idsOf[T any](xs []T, id func(T) string) []string {
	var ids []string
	for _, x := range xs {
		ids = append(ids, id(x))
	}
	return ids
}

// A server that keeps answering full pages below its total is not read
// without end.
func TestPagingStopsAfterMaxPages(t *testing.T) {
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		io.WriteString(w, `{"pagination":{"totalResult":"1000000"},"result":[{"id":"t1","userId":"u1"}]}`)
	}))
	t.Cleanup(srv.Close)
	_, err := testClient(t, srv).ListPATs(context.Background(), "u1")
	if err == nil || n != maxPages {
		t.Fatalf("error %v after %d requests; want an error after %d", err, n, maxPages)
	}
}

// An answer without a total is read on while its pages are full.
func TestPagingWithoutTotalReadsWhilePagesAreFull(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rows        int
		wantOffsets []int
	}{
		{"short last page", 2*pageSize + 5, []int{0, pageSize, 2 * pageSize}},
		{"empty last page", 2 * pageSize, []int{0, pageSize, 2 * pageSize}},
		{"one short page", 3, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var offsets []int
			got, err := allPages(func(offset int) ([]int, total, error) {
				offsets = append(offsets, offset)
				var rows []int
				for i := offset; i < min(offset+pageSize, tc.rows); i++ {
					rows = append(rows, i)
				}
				return rows, 0, nil
			})
			if err != nil || len(got) != tc.rows || !reflect.DeepEqual(offsets, tc.wantOffsets) {
				t.Fatalf("%d rows, error %v after offsets %v; want %d after %v", len(got), err, offsets, tc.rows, tc.wantOffsets)
			}
		})
	}
}

func TestFindUsersWithoutIDsSendsNoRequest(t *testing.T) {
	srv, reqs := zitadelServer(t, http.StatusOK, `{"result":[{"userId":"h1","human":{}}]}`)
	us, err := testClient(t, srv).FindUsers(context.Background(), "org-1", nil)
	if err != nil || us != nil || len(*reqs) != 0 {
		t.Fatalf("users %v, error %v, %d requests; want none, nil, 0", us, err, len(*reqs))
	}
}

func TestReady(t *testing.T) {
	srv, reqs := zitadelServer(t, http.StatusOK, `"ok"`)
	c := NewClient(srv.URL+"/", testDomain, filepath.Join(t.TempDir(), "absent.pat"))
	if err := c.Ready(context.Background()); err != nil {
		t.Fatalf("Ready: %v", err)
	}
	if r := (*reqs)[0]; r.method != "GET" || r.path != "/debug/ready" || r.auth != "" {
		t.Fatalf("request %s %s with Authorization %v; want GET /debug/ready without it", r.method, r.path, r.auth != "")
	}

	down, _ := zitadelServer(t, http.StatusServiceUnavailable, `"not ready"`)
	err := NewClient(down.URL, testDomain, "").Ready(context.Background())
	if err == nil || !strings.Contains(err.Error(), down.URL) {
		t.Fatalf("Ready error %v, want one naming %s", err, down.URL)
	}
}

func TestHostHeaderOmitsThePortOfTheAuthDomain(t *testing.T) {
	srv, reqs := zitadelServer(t, http.StatusOK, `{"org":{"id":"org-1"}}`)
	c := NewClient(srv.URL, testDomain+":18443", writePATFile(t, testPAT))
	if _, err := c.OrgID(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h := (*reqs)[0].host; h != testDomain {
		t.Fatalf("Host %q, want %q", h, testDomain)
	}
}

func TestPATOwnerRejected(t *testing.T) {
	srv, _ := zitadelServer(t, http.StatusUnauthorized, `{"code":16,"message":"Errors.Token.Invalid (AUTH-7fs1e)"}`)
	owner, err := testClient(t, srv).PATOwner(context.Background(), testSyncPAT)
	if owner != "" || err != nil {
		t.Fatalf("PATOwner = %q, %v; want \"\" and no error", owner, err)
	}
}

func TestMissingPATFileNamesThePath(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.pat")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "absent.pat"), empty} {
		srv, reqs := zitadelServer(t, http.StatusOK, `{"org":{"id":"org-1"}}`)
		_, err := NewClient(srv.URL, testDomain, path).OrgID(context.Background())
		if err == nil {
			t.Fatalf("%s: OrgID succeeded", path)
		}
		for _, want := range []string{path, "very first initialisation", "empty database"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
		}
		if len(*reqs) != 0 {
			t.Errorf("%s: %d requests sent without a PAT", path, len(*reqs))
		}
	}
}

func TestUnauthorized401SaysThePATIsRejected(t *testing.T) {
	srv, _ := zitadelServer(t, http.StatusUnauthorized, `{"code":16,"message":"Errors.Token.Invalid (AUTH-7fs1e)"}`)
	c := testClient(t, srv)
	_, err := c.FindProjects(context.Background(), "org-1", "RdestStream")
	if err == nil {
		t.Fatal("FindProjects succeeded on 401")
	}
	msg := err.Error()
	if !strings.Contains(msg, "rejects the admin PAT") || !strings.Contains(msg, c.patFile) || strings.Contains(msg, testPAT) {
		t.Fatalf("error %q; want it to say the PAT from %s is rejected, without the PAT", msg, c.patFile)
	}
}

func TestConflictIsErrAlreadyExists(t *testing.T) {
	srv, _ := zitadelServer(t, http.StatusConflict, `{"code":"already_exists","message":"Project already exists on organization (V3-DKcYh)"}`)
	_, err := testClient(t, srv).CreateProject(context.Background(), "org-1", "RdestStream", true)
	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("error %v, want ErrAlreadyExists", err)
	}
}

func TestUnavailableIsErrUnavailable(t *testing.T) {
	srv, _ := zitadelServer(t, http.StatusServiceUnavailable, `{"code":14,"message":"connection error: desc = \"transport: Error while dialing: dial tcp [::1]:8080: connect: connection refused\""}`)
	c := testClient(t, srv)
	if _, err := c.OrgID(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("503: error %v, want ErrUnavailable", err)
	}
	srv.Close()
	if _, err := c.OrgID(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("connection refused: error %v, want ErrUnavailable", err)
	}
	other, _ := zitadelServer(t, http.StatusForbidden, `{"code":7,"message":"No matching permissions found (AUTH-5mWD2)"}`)
	if _, err := testClient(t, other).OrgID(context.Background()); errors.Is(err, ErrUnavailable) {
		t.Fatal("403 reported as unavailable")
	}
}

func TestNoChangesIsErrNoChanges(t *testing.T) {
	srv, _ := zitadelServer(t, http.StatusBadRequest, `{"code":"failed_precondition","message":"No changes (COMMAND-1m88i)"}`)
	err := testClient(t, srv).UpdateApp(context.Background(), "p1", "a1", webAppConfig("https://panel.example.test"))
	if !errors.Is(err, ErrNoChanges) {
		t.Fatalf("error %v, want ErrNoChanges", err)
	}
}

// The answers of Zitadel v4.22.1 to a lockout policy update that changes
// nothing, for the instance and for an organization.
func TestLockoutNotChangedIsErrNoChanges(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, body string
		call       func(c *Client) error
	}{
		{"instance", `{"code":9, "message":"Errors.Instance.LockoutPolicy.NotChanged (INSTANCE-0psjF)", "details":[{"@type":"type.googleapis.com/zitadel.v1.ErrorDetail", "id":"INSTANCE-0psjF", "message":"Errors.Instance.LockoutPolicy.NotChanged"}]}`,
			func(c *Client) error {
				return c.UpdateInstanceLockoutPolicy(ctx, LockoutPolicy{MaxPasswordAttempts: 10})
			}},
		{"organization", `{"code":9, "message":"Errors.Org.LockoutPolicy.NotChanged (ORG-0JFSr)", "details":[{"@type":"type.googleapis.com/zitadel.v1.ErrorDetail", "id":"ORG-0JFSr", "message":"Errors.Org.LockoutPolicy.NotChanged"}]}`,
			func(c *Client) error {
				return c.UpdateOrgLockoutPolicy(ctx, "org-1", LockoutPolicy{MaxPasswordAttempts: 10})
			}},
	} {
		srv, _ := zitadelServer(t, http.StatusBadRequest, tc.body)
		if err := tc.call(testClient(t, srv)); !errors.Is(err, ErrNoChanges) {
			t.Errorf("%s: error %v, want ErrNoChanges", tc.name, err)
		}
	}
}

// echoServer answers 500 with a body that repeats the request's
// Authorization header and body after padding, so a secret straddles the
// 300-byte excerpt limit.
func echoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"message":"`+strings.Repeat("x", 280)+r.Header.Get("Authorization")+"\n"+string(b)+`"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestErrorsDoNotContainThePAT(t *testing.T) {
	srv := echoServer(t)
	c := testClient(t, srv)
	ctx := context.Background()
	calls := map[string]func() error{
		"OrgID":    func() error { _, err := c.OrgID(ctx); return err },
		"PATOwner": func() error { _, err := c.PATOwner(ctx, testSyncPAT); return err },
		"CreateSMTPProvider": func() error {
			_, err := c.CreateSMTPProvider(ctx, "rdeststream", testSMTPConfig, testSMTPPass)
			return err
		},
		"SetSMTPPassword": func() error { return c.SetSMTPPassword(ctx, "s1", testSMTPPass) },
	}
	// The password at the start of the excerpt, where nothing truncates it.
	short := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusBadRequest)
		w.Write(b)
	}))
	t.Cleanup(short.Close)
	cs := NewClient(short.URL, testDomain, c.patFile)
	calls["SetSMTPPassword echoed whole"] = func() error { return cs.SetSMTPPassword(ctx, "s1", testSMTPPass) }

	for name, call := range calls {
		err := call()
		if err == nil {
			t.Fatalf("%s succeeded", name)
		}
		msg := err.Error()
		for _, secret := range []string{testPAT, testSyncPAT, testSMTPPass} {
			if strings.Contains(msg, secret[:12]) {
				t.Errorf("%s: error contains a secret prefix (%d bytes)", name, len(msg))
			}
		}
		if strings.Contains(msg, "\n") {
			t.Errorf("%s: error spans lines", name)
		}
		if _, excerpt, ok := strings.Cut(msg, "HTTP 500: "); ok && len(excerpt) > 300 {
			t.Errorf("%s: body excerpt %d bytes, want at most 300", name, len(excerpt))
		}
	}
	if err := calls["SetSMTPPassword echoed whole"](); !strings.Contains(err.Error(), `{"password":"[redacted]"}`) {
		t.Errorf("error %q; want the echoed password redacted", err)
	}
}

func TestIssuedPATIsScrubbedFromLaterErrors(t *testing.T) {
	issued := "issued-token-fake-0123456789abcdef"
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			io.WriteString(w, `{"tokenId":"t1","token":"`+issued+`"}`)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "upstream said "+issued)
	}))
	t.Cleanup(srv.Close)
	c := testClient(t, srv)
	if _, err := c.IssuePAT(context.Background(), "u1", syncPATExpiry); err != nil {
		t.Fatal(err)
	}
	_, err := c.OrgID(context.Background())
	if err == nil || strings.Contains(err.Error(), issued) {
		t.Fatal("later error missing or contains the issued PAT")
	}
}

func TestRequestsHonourTheContext(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	t.Cleanup(func() { close(block); srv.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := testClient(t, srv).OrgID(ctx); err == nil {
		t.Fatal("OrgID succeeded")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("OrgID returned after %v", d)
	}
}

// A 307 or 308 would make net/http replay the request, body included (an
// SMTP password), to the Location. The client follows no redirect.
func TestRedirectIsNotFollowed(t *testing.T) {
	var elsewhere int
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, r *http.Request) { elsewhere++ })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := testClient(t, srv)
	err := c.SetSMTPPassword(context.Background(), "s1", testSMTPPass)
	if err == nil || !strings.Contains(err.Error(), "HTTP 307") || strings.Contains(err.Error(), testSMTPPass) {
		t.Fatalf("SetSMTPPassword error %v; want an HTTP 307 error without the password", err)
	}
	if err := c.Ready(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("Ready error %v, want HTTP 307", err)
	}
	if _, err := c.PATOwner(context.Background(), testSyncPAT); err == nil {
		t.Fatal("PATOwner accepted a redirect")
	}
	if elsewhere != 0 {
		t.Fatalf("the redirect target got %d requests, want 0", elsewhere)
	}
}

func TestClientUsesOnlySchemeAndHostOfTheBaseURL(t *testing.T) {
	srv, reqs := zitadelServer(t, http.StatusServiceUnavailable, `"not ready"`)
	withUserinfo := strings.Replace(srv.URL, "http://", "http://operator:hunter2-secret@", 1) + "/prefix"
	err := NewClient(withUserinfo, testDomain, "").Ready(context.Background())
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "operator") || !strings.Contains(err.Error(), srv.URL+"/debug/ready") {
		t.Fatalf("Ready error %v; want one naming %s/debug/ready and nothing more of the base URL", err, srv.URL)
	}
	if p := (*reqs)[0].path; p != "/debug/ready" {
		t.Fatalf("request path %q", p)
	}
}
