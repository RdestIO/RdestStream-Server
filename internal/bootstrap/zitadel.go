package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	requestTimeout = 30 * time.Second
	readyTimeout   = 5 * time.Second
	maxResponse    = 1 << 20
	// maxExcerpt bounds the part of an error response quoted in an error.
	maxExcerpt = 300
	redacted   = "[redacted]"
)

// API paths of the Connect v2 services.
const (
	projectSvc = "/zitadel.project.v2.ProjectService/"
	appSvc     = "/zitadel.application.v2.ApplicationService/"
	permSvc    = "/zitadel.internal_permission.v2.InternalPermissionService/"
	authzSvc   = "/zitadel.authorization.v2.AuthorizationService/"
)

type obj = map[string]any

// Paging of the list calls that read every page.
const (
	pageSize = 100
	maxPages = 100
)

// total is a protobuf uint64 count, which JSON carries as a string.
type total uint64

func (n *total) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return fmt.Errorf("total %s: %w", b, err)
	}
	*n = total(v)
	return nil
}

// page is the paging part of a list request.
func page(offset int) obj { return obj{"offset": offset, "limit": pageSize} }

// allPages calls fetch with the offset of the next row until it has read the
// total Zitadel reports, gets an empty page or, without a total, a page
// shorter than pageSize. It fails after maxPages pages instead of looping
// without end.
func allPages[T any](fetch func(offset int) ([]T, total, error)) ([]T, error) {
	var all []T
	for range maxPages {
		rows, n, err := fetch(len(all))
		if err != nil {
			return nil, err
		}
		all = append(all, rows...)
		if len(rows) == 0 || (n > 0 && uint64(len(all)) >= uint64(n)) || (n == 0 && len(rows) < pageSize) {
			return all, nil
		}
	}
	return nil, fmt.Errorf("more than %d pages of %d results", maxPages, pageSize)
}

// Client calls the Zitadel APIs the bootstrap needs (tested against Zitadel
// v4.22.1). Requests go to the internal URL; Zitadel finds its instance by
// the Host header, which carries the external domain. The admin PAT is read
// from its file by the first call that needs it, after Zitadel is ready,
// because Zitadel writes the file during its first initialisation. Not safe
// for concurrent use.
type Client struct {
	base    string // scheme://host[:port]
	host    string
	patFile string
	hc      *http.Client

	pat string
	// secrets are scrubbed from error messages: the admin PAT and every PAT
	// or password a call carried or returned.
	secrets []string
}

// NewClient returns a client for the Zitadel at baseURL (ZITADEL_INTERNAL_URL;
// only its scheme and host are used) whose external domain is authDomain
// (AUTH_DOMAIN, the port is dropped), authenticated by the PAT in patFile.
// Redirects are not followed: a 3xx answer is an error, so no request body,
// such as an SMTP password, is sent anywhere else.
func NewClient(baseURL, authDomain, patFile string) *Client {
	host := authDomain
	if h, _, err := net.SplitHostPort(authDomain); err == nil {
		host = h
	}
	base := strings.TrimSuffix(baseURL, "/")
	if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
		base = u.Scheme + "://" + u.Host
	}
	return &Client{
		base:    base,
		host:    host,
		patFile: patFile,
		hc: &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *Client) addSecret(s string) {
	for _, x := range c.secrets {
		if x == s {
			return
		}
	}
	if s != "" {
		c.secrets = append(c.secrets, s)
	}
}

func (c *Client) adminPAT() (string, error) {
	if c.pat != "" {
		return c.pat, nil
	}
	b, err := os.ReadFile(c.patFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read the admin PAT: %w", err)
	}
	pat := strings.TrimSpace(string(b))
	if pat == "" {
		return "", fmt.Errorf("admin PAT file %s is missing or empty. Zitadel writes it only during its very first initialisation (ZITADEL_FIRSTINSTANCE_PATPATH); if this Zitadel database was initialised without writing it, initialise Zitadel again from an empty database (this deletes all Zitadel users)", c.patFile)
	}
	c.pat = pat
	c.addSecret(pat)
	return pat, nil
}

// apiError is a non-2xx answer. Its excerpt is one line, at most maxExcerpt
// bytes, with every known secret replaced.
type apiError struct {
	method, path string
	status       int
	excerpt      string
	noChanges    bool
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.method, e.path, e.status, e.excerpt)
}

func (e *apiError) Is(target error) bool {
	switch target {
	case ErrAlreadyExists:
		return e.status == http.StatusConflict
	case ErrNoChanges:
		return e.noChanges
	case ErrNotFound:
		return e.status == http.StatusNotFound
	case ErrUnavailable:
		return e.status == http.StatusBadGateway || e.status == http.StatusServiceUnavailable || e.status == http.StatusGatewayTimeout
	}
	return false
}

// unreachable is a request that got no answer.
type unreachable struct{ err error }

func (e unreachable) Error() string        { return e.err.Error() }
func (e unreachable) Unwrap() error        { return e.err }
func (e unreachable) Is(target error) bool { return target == ErrUnavailable }

func (c *Client) apiError(method, path string, status int, raw []byte) error {
	return &apiError{
		method:    method,
		path:      path,
		status:    status,
		excerpt:   c.excerpt(raw),
		noChanges: status == http.StatusBadRequest && isNoChanges(raw),
	}
}

// noChangesIDs are the error IDs with which Zitadel v4.22.1 refuses an
// update that changes nothing: the generic one, those of the lockout policy
// and those of the login policy, each of the instance and of an
// organization.
var noChangesIDs = []string{"(COMMAND-1m88i)", "(INSTANCE-0psjF)", "(ORG-0JFSr)", "(INSTANCE-5M9vdd)", "(Org-5M9vdd)"}

func isNoChanges(raw []byte) bool {
	for _, id := range noChangesIDs {
		if bytes.Contains(raw, []byte(id)) {
			return true
		}
	}
	return false
}

// excerpt scrubs the secrets from raw, then flattens and truncates it;
// scrubbing first, so a secret cut by the truncation still goes.
func (c *Client) excerpt(raw []byte) string {
	s := string(raw)
	for _, sec := range c.secrets {
		s = strings.ReplaceAll(s, sec, redacted)
		if q, err := json.Marshal(sec); err == nil {
			s = strings.ReplaceAll(s, string(q[1:len(q)-1]), redacted)
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxExcerpt {
		cut := maxExcerpt - len("…")
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

// send sends a request authenticated by bearer, on behalf of organization
// orgID when it is set, and returns the status and the body. body nil
// sends none.
func (c *Client) send(ctx context.Context, method, path, bearer string, body any, orgID string) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("%s %s: encode the request: %w", method, path, err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.Host = c.host
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if orgID != "" {
		req.Header.Set("x-zitadel-orgid", orgID)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, unreachable{err} // *url.Error names the method and the URL, never a header
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: read the response: %w", method, path, err)
	}
	return resp.StatusCode, raw, nil
}

// call sends a request authenticated by the admin PAT and decodes a 2xx
// answer into out (nil ignores it).
func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	return c.callOrg(ctx, method, path, "", body, out)
}

// callOrg is call on behalf of organization orgID (header x-zitadel-orgid,
// read by the management API); "" sends no header.
func (c *Client) callOrg(ctx context.Context, method, path, orgID string, body, out any) error {
	pat, err := c.adminPAT()
	if err != nil {
		return err
	}
	status, raw, err := c.send(ctx, method, path, pat, body, orgID)
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized {
		return fmt.Errorf("%s %s: HTTP 401: Zitadel rejects the admin PAT read from %s (revoked, expired or from another Zitadel database)", method, path, c.patFile)
	}
	if status/100 != 2 {
		return c.apiError(method, path, status, raw)
	}
	return decode(method, path, raw, out)
}

// decode decodes raw into out. encoding/json errors quote at most one
// character of the input, never a token.
func decode(method, path string, raw []byte, out any) error {
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: decode the response: %w", method, path, err)
	}
	return nil
}

func missing(method, path, field string) error {
	return fmt.Errorf("%s %s: the response has no %s", method, path, field)
}

// Ready probes GET /debug/ready, which needs neither a PAT nor the Host
// header.
func (c *Client) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/debug/ready", nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s/debug/ready: HTTP %d", c.base, resp.StatusCode)
	}
	return nil
}

func (c *Client) OrgID(ctx context.Context) (string, error) {
	const path = "/management/v1/orgs/me"
	var out struct {
		Org struct {
			ID string `json:"id"`
		} `json:"org"`
	}
	if err := c.call(ctx, http.MethodGet, path, nil, &out); err != nil {
		return "", err
	}
	if out.Org.ID == "" {
		return "", missing(http.MethodGet, path, "org.id")
	}
	return out.Org.ID, nil
}

// FindProjects lists the projects named name that orgID owns, including
// the extra rows of their grants to other organizations.
func (c *Client) FindProjects(ctx context.Context, orgID, name string) ([]Project, error) {
	var out struct {
		Projects []struct {
			ID            string `json:"projectId"`
			Name          string `json:"name"`
			OrgID         string `json:"organizationId"`
			GrantedOrgID  string `json:"grantedOrganizationId"`
			RoleAssertion bool   `json:"projectRoleAssertion"`
		} `json:"projects"`
	}
	body := obj{"filters": []obj{
		{"projectNameFilter": obj{"projectName": name, "method": "TEXT_FILTER_METHOD_EQUALS"}},
		{"organizationIdFilter": obj{"organizationId": orgID, "type": "OWNED"}},
	}}
	if err := c.call(ctx, http.MethodPost, projectSvc+"ListProjects", body, &out); err != nil {
		return nil, err
	}
	var ps []Project
	for _, p := range out.Projects {
		ps = append(ps, Project{ID: p.ID, Name: p.Name, OrgID: p.OrgID, GrantedOrgID: p.GrantedOrgID, RoleAssertion: p.RoleAssertion})
	}
	return ps, nil
}

func (c *Client) CreateProject(ctx context.Context, orgID, name string, roleAssertion bool) (string, error) {
	const path = projectSvc + "CreateProject"
	var out struct {
		ID string `json:"projectId"`
	}
	body := obj{"organizationId": orgID, "name": name, "projectRoleAssertion": roleAssertion}
	if err := c.call(ctx, http.MethodPost, path, body, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", missing(http.MethodPost, path, "projectId")
	}
	return out.ID, nil
}

func (c *Client) UpdateProject(ctx context.Context, projectID string, roleAssertion bool) error {
	body := obj{"projectId": projectID, "projectRoleAssertion": roleAssertion}
	return c.call(ctx, http.MethodPost, projectSvc+"UpdateProject", body, nil)
}

func (c *Client) FindRoles(ctx context.Context, projectID, key string) ([]Role, error) {
	var out struct {
		Roles []struct {
			Key         string `json:"key"`
			DisplayName string `json:"displayName"`
		} `json:"projectRoles"`
	}
	body := obj{"projectId": projectID, "filters": []obj{{"roleKeyFilter": obj{"key": key, "method": "TEXT_FILTER_METHOD_EQUALS"}}}}
	if err := c.call(ctx, http.MethodPost, projectSvc+"ListProjectRoles", body, &out); err != nil {
		return nil, err
	}
	var rs []Role
	for _, r := range out.Roles {
		rs = append(rs, Role{Key: r.Key, DisplayName: r.DisplayName})
	}
	return rs, nil
}

func (c *Client) AddRole(ctx context.Context, projectID string, r Role) error {
	body := obj{"projectId": projectID, "roleKey": r.Key, "displayName": r.DisplayName}
	return c.call(ctx, http.MethodPost, projectSvc+"AddProjectRole", body, nil)
}

func (c *Client) UpdateRole(ctx context.Context, projectID string, r Role) error {
	body := obj{"projectId": projectID, "roleKey": r.Key, "displayName": r.DisplayName}
	return c.call(ctx, http.MethodPost, projectSvc+"UpdateProjectRole", body, nil)
}

// oidcJSON is an application's oidcConfiguration. Zitadel omits zero
// values from answers: enum value 0 and false.
type oidcJSON struct {
	ClientID                 string   `json:"clientId,omitempty"`
	RedirectURIs             []string `json:"redirectUris"`
	PostLogoutRedirectURIs   []string `json:"postLogoutRedirectUris"`
	ResponseTypes            []string `json:"responseTypes"`
	GrantTypes               []string `json:"grantTypes"`
	ApplicationType          string   `json:"applicationType"`
	AuthMethodType           string   `json:"authMethodType"`
	AccessTokenType          string   `json:"accessTokenType"`
	AccessTokenRoleAssertion bool     `json:"accessTokenRoleAssertion"`
	DevelopmentMode          bool     `json:"developmentMode"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func toOIDCJSON(c OIDCConfig) oidcJSON {
	return oidcJSON{
		RedirectURIs:             nonNil(c.RedirectURIs),
		PostLogoutRedirectURIs:   nonNil(c.PostLogoutRedirectURIs),
		ResponseTypes:            nonNil(c.ResponseTypes),
		GrantTypes:               nonNil(c.GrantTypes),
		ApplicationType:          c.AppType,
		AuthMethodType:           c.AuthMethod,
		AccessTokenType:          c.AccessTokenType,
		AccessTokenRoleAssertion: c.AccessTokenRoleAssertion,
		DevelopmentMode:          c.DevelopmentMode,
	}
}

func orDefault(s, zero string) string {
	if s == "" {
		return zero
	}
	return s
}

func (j oidcJSON) config() OIDCConfig {
	return OIDCConfig{
		RedirectURIs:             j.RedirectURIs,
		PostLogoutRedirectURIs:   j.PostLogoutRedirectURIs,
		ResponseTypes:            j.ResponseTypes,
		GrantTypes:               j.GrantTypes,
		AppType:                  orDefault(j.ApplicationType, "OIDC_APP_TYPE_WEB"),
		AuthMethod:               orDefault(j.AuthMethodType, "OIDC_AUTH_METHOD_TYPE_BASIC"),
		AccessTokenType:          orDefault(j.AccessTokenType, "OIDC_TOKEN_TYPE_BEARER"),
		AccessTokenRoleAssertion: j.AccessTokenRoleAssertion,
		DevelopmentMode:          j.DevelopmentMode,
	}
}

func (c *Client) FindApps(ctx context.Context, projectID, name string) ([]App, error) {
	var out struct {
		Apps []struct {
			ID        string   `json:"applicationId"`
			Name      string   `json:"name"`
			ProjectID string   `json:"projectId"`
			OIDC      oidcJSON `json:"oidcConfiguration"`
		} `json:"applications"`
	}
	body := obj{"filters": []obj{
		{"projectIdFilter": obj{"projectId": projectID}},
		{"nameFilter": obj{"name": name, "method": "TEXT_FILTER_METHOD_EQUALS"}},
	}}
	if err := c.call(ctx, http.MethodPost, appSvc+"ListApplications", body, &out); err != nil {
		return nil, err
	}
	var as []App
	for _, a := range out.Apps {
		as = append(as, App{ID: a.ID, ClientID: a.OIDC.ClientID, Name: a.Name, ProjectID: a.ProjectID, OIDC: a.OIDC.config()})
	}
	return as, nil
}

func (c *Client) CreateApp(ctx context.Context, projectID, name string, cfg OIDCConfig) (App, error) {
	const path = appSvc + "CreateApplication"
	var out struct {
		ID   string `json:"applicationId"`
		OIDC struct {
			ClientID string `json:"clientId"`
		} `json:"oidcConfiguration"`
	}
	body := obj{"projectId": projectID, "name": name, "oidcConfiguration": toOIDCJSON(cfg)}
	if err := c.call(ctx, http.MethodPost, path, body, &out); err != nil {
		return App{}, err
	}
	if out.ID == "" || out.OIDC.ClientID == "" {
		return App{}, missing(http.MethodPost, path, "applicationId or clientId")
	}
	return App{ID: out.ID, ClientID: out.OIDC.ClientID}, nil
}

func (c *Client) UpdateApp(ctx context.Context, projectID, appID string, cfg OIDCConfig) error {
	body := obj{"applicationId": appID, "projectId": projectID, "oidcConfiguration": toOIDCJSON(cfg)}
	return c.call(ctx, http.MethodPost, appSvc+"UpdateApplication", body, nil)
}

// userRow is a user in the answer of the user search. Human is nil for a
// machine user, Machine for a human one.
type userRow struct {
	ID       string `json:"userId"`
	Username string `json:"username"`
	State    string `json:"state"`
	Details  struct {
		ResourceOwner string `json:"resourceOwner"`
	} `json:"details"`
	Machine *struct {
		Name string `json:"name"`
	} `json:"machine"`
	Human *struct {
		Email struct {
			Email      string `json:"email"`
			IsVerified bool   `json:"isVerified"`
		} `json:"email"`
	} `json:"human"`
}

type userList struct {
	Details struct {
		Total total `json:"totalResult"`
	} `json:"details"`
	Result []userRow `json:"result"`
}

func (c *Client) FindMachineUsers(ctx context.Context, username string) ([]MachineUser, error) {
	var out userList
	body := obj{"queries": []obj{
		{"userNameQuery": obj{"userName": username, "method": "TEXT_QUERY_METHOD_EQUALS"}},
		{"typeQuery": obj{"type": "TYPE_MACHINE"}},
	}}
	if err := c.call(ctx, http.MethodPost, "/v2/users", body, &out); err != nil {
		return nil, err
	}
	var us []MachineUser
	for _, u := range out.Result {
		m := MachineUser{ID: u.ID, Username: u.Username, OrgID: u.Details.ResourceOwner}
		if u.Machine != nil {
			m.Name = u.Machine.Name
		}
		us = append(us, m)
	}
	return us, nil
}

func (c *Client) CreateMachineUser(ctx context.Context, orgID, username, name string) (string, error) {
	const path = "/v2/users/new"
	var out struct {
		ID string `json:"id"`
	}
	body := obj{"organizationId": orgID, "username": username, "machine": obj{"name": name}}
	if err := c.call(ctx, http.MethodPost, path, body, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", missing(http.MethodPost, path, "id")
	}
	return out.ID, nil
}

func (c *Client) UpdateMachineUser(ctx context.Context, userID, name string) error {
	return c.call(ctx, http.MethodPatch, "/v2/users/"+url.PathEscape(userID), obj{"machine": obj{"name": name}}, nil)
}

// PATOwner asks Zitadel who pat authenticates; 401 means nobody.
func (c *Client) PATOwner(ctx context.Context, pat string) (string, error) {
	const path = "/auth/v1/users/me"
	c.addSecret(pat)
	status, raw, err := c.send(ctx, http.MethodGet, path, pat, nil, "")
	if err != nil {
		return "", err
	}
	if status == http.StatusUnauthorized {
		return "", nil
	}
	if status/100 != 2 {
		return "", c.apiError(http.MethodGet, path, status, raw)
	}
	var out struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := decode(http.MethodGet, path, raw, &out); err != nil {
		return "", err
	}
	return out.User.ID, nil
}

// ListPATs reads every page.
func (c *Client) ListPATs(ctx context.Context, userID string) ([]PAT, error) {
	return allPages(func(offset int) ([]PAT, total, error) {
		var out struct {
			Pagination struct {
				Total total `json:"totalResult"`
			} `json:"pagination"`
			Result []struct {
				ID     string `json:"id"`
				UserID string `json:"userId"`
			} `json:"result"`
		}
		body := obj{"pagination": page(offset), "filters": []obj{{"userIdFilter": obj{"id": userID}}}}
		if err := c.call(ctx, http.MethodPost, "/v2/users/pats/search", body, &out); err != nil {
			return nil, 0, err
		}
		var ps []PAT
		for _, p := range out.Result {
			ps = append(ps, PAT{ID: p.ID, UserID: p.UserID})
		}
		return ps, out.Pagination.Total, nil
	})
}

func (c *Client) IssuePAT(ctx context.Context, userID string, expires time.Time) (IssuedPAT, error) {
	path := "/v2/users/" + url.PathEscape(userID) + "/pats"
	var out struct {
		ID    string `json:"tokenId"`
		Token string `json:"token"`
	}
	if err := c.call(ctx, http.MethodPost, path, obj{"expirationDate": expires.UTC().Format(time.RFC3339)}, &out); err != nil {
		return IssuedPAT{}, err
	}
	c.addSecret(out.Token)
	if out.Token == "" || out.ID == "" {
		return IssuedPAT{}, missing(http.MethodPost, path, "token or tokenId")
	}
	return IssuedPAT{ID: out.ID, Token: out.Token}, nil
}

func (c *Client) RevokePAT(ctx context.Context, userID, patID string) error {
	return c.call(ctx, http.MethodDelete, "/v2/users/"+url.PathEscape(userID)+"/pats/"+url.PathEscape(patID), nil, nil)
}

// FindOrgMembers lists the user's administrator entries; an entry on
// another resource than an organization has no OrgID.
func (c *Client) FindOrgMembers(ctx context.Context, orgID, userID string) ([]OrgMember, error) {
	var out struct {
		Admins []struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
			Organization *struct {
				ID string `json:"id"`
			} `json:"organization"`
			Roles []string `json:"roles"`
		} `json:"administrators"`
	}
	body := obj{"filters": []obj{
		{"inUserIdsFilter": obj{"ids": []string{userID}}},
		{"resource": obj{"organizationId": orgID}},
	}}
	if err := c.call(ctx, http.MethodPost, permSvc+"ListAdministrators", body, &out); err != nil {
		return nil, err
	}
	var ms []OrgMember
	for _, a := range out.Admins {
		m := OrgMember{UserID: a.User.ID, Roles: a.Roles}
		if a.Organization != nil {
			m.OrgID = a.Organization.ID
		}
		ms = append(ms, m)
	}
	return ms, nil
}

func (c *Client) CreateOrgMember(ctx context.Context, orgID, userID string, roles []string) error {
	body := obj{"userId": userID, "resource": obj{"organizationId": orgID}, "roles": nonNil(roles)}
	return c.call(ctx, http.MethodPost, permSvc+"CreateAdministrator", body, nil)
}

func (c *Client) UpdateOrgMember(ctx context.Context, orgID, userID string, roles []string) error {
	body := obj{"userId": userID, "resource": obj{"organizationId": orgID}, "roles": nonNil(roles)}
	return c.call(ctx, http.MethodPost, permSvc+"UpdateAdministrator", body, nil)
}

// searchUsers reads every page of the user search with queries.
func (c *Client) searchUsers(ctx context.Context, queries []obj) ([]userRow, error) {
	return allPages(func(offset int) ([]userRow, total, error) {
		var out userList
		if err := c.call(ctx, http.MethodPost, "/v2/users", obj{"query": page(offset), "queries": queries}, &out); err != nil {
			return nil, 0, err
		}
		return out.Result, out.Details.Total, nil
	})
}

// FindHumansByEmail reads every page.
func (c *Client) FindHumansByEmail(ctx context.Context, orgID, email string) ([]Human, error) {
	rows, err := c.searchUsers(ctx, []obj{
		{"userNameQuery": obj{"userName": email, "method": "TEXT_QUERY_METHOD_EQUALS_IGNORE_CASE"}},
		{"emailQuery": obj{"emailAddress": email, "method": "TEXT_QUERY_METHOD_EQUALS_IGNORE_CASE"}},
		{"organizationIdQuery": obj{"organizationId": orgID}},
		{"typeQuery": obj{"type": "TYPE_HUMAN"}},
	})
	if err != nil {
		return nil, err
	}
	var hs []Human
	for _, u := range rows {
		h := Human{ID: u.ID, Username: u.Username, OrgID: u.Details.ResourceOwner, State: u.State}
		if u.Human != nil {
			h.Email, h.EmailVerified = u.Human.Email.Email, u.Human.Email.IsVerified
		}
		hs = append(hs, h)
	}
	return hs, nil
}

// FindUsers reads every page; without ids it sends no request.
func (c *Client) FindUsers(ctx context.Context, orgID string, ids []string) ([]User, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := c.searchUsers(ctx, []obj{
		{"inUserIdsQuery": obj{"userIds": ids}},
		{"organizationIdQuery": obj{"organizationId": orgID}},
	})
	if err != nil {
		return nil, err
	}
	var us []User
	for _, u := range rows {
		us = append(us, User{ID: u.ID, OrgID: u.Details.ResourceOwner, State: u.State, Human: u.Human != nil})
	}
	return us, nil
}

// listAuthorizations reads every page of the authorization search.
func (c *Client) listAuthorizations(ctx context.Context, filters []obj) ([]Authorization, error) {
	type ref struct {
		ID string `json:"id"`
	}
	return allPages(func(offset int) ([]Authorization, total, error) {
		var out struct {
			Pagination struct {
				Total total `json:"totalResult"`
			} `json:"pagination"`
			Authorizations []struct {
				ID           string `json:"id"`
				User         ref    `json:"user"`
				Project      ref    `json:"project"`
				Organization ref    `json:"organization"`
				State        string `json:"state"`
				Roles        []struct {
					Key string `json:"key"`
				} `json:"roles"`
			} `json:"authorizations"`
		}
		body := obj{"pagination": page(offset), "filters": filters}
		if err := c.call(ctx, http.MethodPost, authzSvc+"ListAuthorizations", body, &out); err != nil {
			return nil, 0, err
		}
		var as []Authorization
		for _, x := range out.Authorizations {
			a := Authorization{ID: x.ID, UserID: x.User.ID, ProjectID: x.Project.ID, OrgID: x.Organization.ID, Active: x.State == "STATE_ACTIVE"}
			for _, r := range x.Roles {
				a.RoleKeys = append(a.RoleKeys, r.Key)
			}
			as = append(as, a)
		}
		return as, out.Pagination.Total, nil
	})
}

func (c *Client) FindAuthorizations(ctx context.Context, userID, projectID string) ([]Authorization, error) {
	return c.listAuthorizations(ctx, []obj{
		{"inUserIds": obj{"ids": []string{userID}}},
		{"projectId": obj{"id": projectID}},
	})
}

func (c *Client) ListProjectAuthorizations(ctx context.Context, orgID, projectID string) ([]Authorization, error) {
	return c.listAuthorizations(ctx, []obj{
		{"projectId": obj{"id": projectID}},
		{"organizationId": obj{"id": orgID}},
	})
}

func (c *Client) CreateAuthorization(ctx context.Context, orgID, projectID, userID string, roleKeys []string) error {
	body := obj{"userId": userID, "projectId": projectID, "organizationId": orgID, "roleKeys": nonNil(roleKeys)}
	return c.call(ctx, http.MethodPost, authzSvc+"CreateAuthorization", body, nil)
}

func (c *Client) UpdateAuthorization(ctx context.Context, authorizationID string, roleKeys []string) error {
	body := obj{"id": authorizationID, "roleKeys": nonNil(roleKeys)}
	return c.call(ctx, http.MethodPost, authzSvc+"UpdateAuthorization", body, nil)
}

func (c *Client) ActivateAuthorization(ctx context.Context, authorizationID string) error {
	return c.call(ctx, http.MethodPost, authzSvc+"ActivateAuthorization", obj{"id": authorizationID}, nil)
}

// The SMTP provider lives in the Admin API v1; v4.22.1 has no v2
// equivalent.

func (c *Client) ListSMTPProviders(ctx context.Context) ([]SMTPProvider, error) {
	var out struct {
		Result []struct {
			ID          string `json:"id"`
			State       string `json:"state"`
			Description string `json:"description"`
			SMTP        struct {
				SenderAddress string          `json:"senderAddress"`
				SenderName    string          `json:"senderName"`
				TLS           bool            `json:"tls"`
				Host          string          `json:"host"`
				User          string          `json:"user"`
				ReplyTo       string          `json:"replyToAddress"`
				None          json.RawMessage `json:"none"`
				Plain         json.RawMessage `json:"plain"`
				XOAuth2       json.RawMessage `json:"xoauth2"`
			} `json:"smtp"`
		} `json:"result"`
	}
	if err := c.call(ctx, http.MethodPost, "/admin/v1/email/_search", obj{}, &out); err != nil {
		return nil, err
	}
	var ps []SMTPProvider
	for _, r := range out.Result {
		s := r.SMTP
		p := SMTPProvider{
			ID:          r.ID,
			Description: r.Description,
			Active:      r.State == "EMAIL_PROVIDER_ACTIVE",
			Config: SMTPConfig{
				SenderAddress: s.SenderAddress,
				SenderName:    s.SenderName,
				Host:          s.Host,
				User:          s.User,
				ReplyTo:       s.ReplyTo,
				TLS:           s.TLS,
			},
		}
		// Zitadel names the kind; the user decides when it does not.
		switch {
		case s.Plain != nil:
			p.Auth = AuthPlain
		case s.None != nil:
			p.Auth = AuthNone
		case s.XOAuth2 != nil:
			p.Auth = "xoauth2"
		case s.User != "":
			p.Auth = AuthPlain
		default:
			p.Auth = AuthNone
		}
		ps = append(ps, p)
	}
	return ps, nil
}

func smtpBody(description string, s SMTPConfig) obj {
	return obj{
		"senderAddress":  s.SenderAddress,
		"senderName":     s.SenderName,
		"tls":            s.TLS,
		"host":           s.Host,
		"user":           s.User,
		"replyToAddress": s.ReplyTo,
		"description":    description,
	}
}

func (c *Client) CreateSMTPProvider(ctx context.Context, description string, s SMTPConfig, password string) (string, error) {
	const path = "/admin/v1/email/smtp"
	body := smtpBody(description, s)
	if s.User != "" {
		c.addSecret(password)
		body["password"] = password
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := c.call(ctx, http.MethodPost, path, body, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", missing(http.MethodPost, path, "id")
	}
	return out.ID, nil
}

// UpdateSMTPProvider sends neither the password nor an auth object: with a
// password, Zitadel v4.22.1 answers 200 but its projection drops the change.
func (c *Client) UpdateSMTPProvider(ctx context.Context, providerID, description string, s SMTPConfig) error {
	return c.call(ctx, http.MethodPut, "/admin/v1/email/smtp/"+url.PathEscape(providerID), smtpBody(description, s), nil)
}

func (c *Client) SetSMTPPassword(ctx context.Context, providerID, password string) error {
	c.addSecret(password)
	return c.call(ctx, http.MethodPut, "/admin/v1/email/smtp/"+url.PathEscape(providerID)+"/password", obj{"password": password}, nil)
}

func (c *Client) ActivateSMTPProvider(ctx context.Context, providerID string) error {
	return c.call(ctx, http.MethodPost, "/admin/v1/email/"+url.PathEscape(providerID)+"/_activate", obj{}, nil)
}

func (c *Client) DeleteSMTPProvider(ctx context.Context, providerID string) error {
	return c.call(ctx, http.MethodDelete, "/admin/v1/email/"+url.PathEscape(providerID), nil, nil)
}

// lockoutPolicyJSON is a lockout policy as the admin and management APIs
// return it: the counts are uint64 strings, omitted when 0.
type lockoutPolicyJSON struct {
	Policy struct {
		MaxPasswordAttempts total `json:"maxPasswordAttempts"`
		MaxOTPAttempts      total `json:"maxOtpAttempts"`
		IsDefault           bool  `json:"isDefault"`
	} `json:"policy"`
}

func (p lockoutPolicyJSON) policy() LockoutPolicy {
	return LockoutPolicy{
		MaxPasswordAttempts: uint64(p.Policy.MaxPasswordAttempts),
		MaxOTPAttempts:      uint64(p.Policy.MaxOTPAttempts),
		Default:             p.Policy.IsDefault,
	}
}

// lockoutUpdate is the body of both update requests.
type lockoutUpdate struct {
	MaxPasswordAttempts uint64 `json:"maxPasswordAttempts"`
	MaxOTPAttempts      uint64 `json:"maxOtpAttempts"`
}

func (c *Client) GetInstanceLockoutPolicy(ctx context.Context) (LockoutPolicy, error) {
	var out lockoutPolicyJSON
	err := c.call(ctx, http.MethodGet, "/admin/v1/policies/lockout", nil, &out)
	return out.policy(), err
}

func (c *Client) UpdateInstanceLockoutPolicy(ctx context.Context, p LockoutPolicy) error {
	return c.call(ctx, http.MethodPut, "/admin/v1/policies/password/lockout",
		lockoutUpdate{p.MaxPasswordAttempts, p.MaxOTPAttempts}, nil)
}

func (c *Client) GetOrgLockoutPolicy(ctx context.Context, orgID string) (LockoutPolicy, error) {
	var out lockoutPolicyJSON
	err := c.callOrg(ctx, http.MethodGet, "/management/v1/policies/lockout", orgID, nil, &out)
	return out.policy(), err
}

func (c *Client) UpdateOrgLockoutPolicy(ctx context.Context, orgID string, p LockoutPolicy) error {
	return c.callOrg(ctx, http.MethodPut, "/management/v1/policies/lockout", orgID,
		lockoutUpdate{p.MaxPasswordAttempts, p.MaxOTPAttempts}, nil)
}

// ListAuthFactors reads the management API's list of a user's second
// factors. Each entry has a state and one kind, e.g.
// {"state":"AUTH_FACTOR_STATE_READY","u2f":{"id":"…","name":"…"}}; an entry
// of a kind not known here gets its key (or keys, joined by "+") as Kind,
// so that the caller counts it rather than losing it.
func (c *Client) ListAuthFactors(ctx context.Context, orgID, userID string) ([]AuthFactor, error) {
	var out struct {
		Result []map[string]json.RawMessage `json:"result"`
	}
	if err := c.callOrg(ctx, http.MethodPost, "/management/v1/users/"+url.PathEscape(userID)+"/auth_factors/_search", orgID, struct{}{}, &out); err != nil {
		return nil, err
	}
	fs := make([]AuthFactor, 0, len(out.Result))
	for _, r := range out.Result {
		f, err := authFactorOf(r)
		if err != nil {
			return nil, err
		}
		fs = append(fs, f)
	}
	return fs, nil
}

func authFactorOf(entry map[string]json.RawMessage) (AuthFactor, error) {
	for _, kind := range []string{AuthFactorTOTP, AuthFactorU2F, AuthFactorOTPSMS, AuthFactorOTPEmail} {
		raw, ok := entry[kind]
		if !ok || string(raw) == "null" {
			continue
		}
		f := AuthFactor{Kind: kind}
		if kind == AuthFactorU2F {
			var u struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &u); err != nil {
				return AuthFactor{}, fmt.Errorf("second factor %s: %w", kind, err)
			}
			f.ID = u.ID
		}
		return f, nil
	}
	var keys []string
	for k := range entry {
		if k != "state" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return AuthFactor{Kind: strings.Join(keys, "+")}, nil
}

func (c *Client) ListPasskeys(ctx context.Context, userID string) ([]string, error) {
	var out struct {
		Result []struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := c.call(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(userID)+"/passkeys/_search", struct{}{}, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Result))
	for _, r := range out.Result {
		ids = append(ids, r.ID)
	}
	return ids, nil
}

func (c *Client) RemoveAuthFactor(ctx context.Context, orgID, userID string, f AuthFactor) error {
	base := "/v2/users/" + url.PathEscape(userID)
	var path string
	switch f.Kind {
	case AuthFactorTOTP:
		path = base + "/totp"
	case AuthFactorU2F:
		path = base + "/u2f/" + url.PathEscape(f.ID)
	case AuthFactorOTPSMS:
		path = base + "/otp_sms"
	case AuthFactorOTPEmail:
		path = base + "/otp_email"
	default:
		return fmt.Errorf("remove second factor: unknown kind %q", f.Kind)
	}
	return c.callOrg(ctx, http.MethodDelete, path, orgID, nil, nil)
}

func (c *Client) RemovePasskey(ctx context.Context, userID, passkeyID string) error {
	return c.call(ctx, http.MethodDelete, "/v2/users/"+url.PathEscape(userID)+"/passkeys/"+url.PathEscape(passkeyID), nil, nil)
}

func (c *Client) UnlockUser(ctx context.Context, userID string) error {
	return c.call(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(userID)+"/unlock", struct{}{}, nil)
}

// loginPolicyReadOnly are the fields of a login policy as the admin and
// management APIs return it that an update does not take.
var loginPolicyReadOnly = []string{"details", "isDefault", "secondFactors", "multiFactors", "idps"}

func (c *Client) getLoginPolicy(ctx context.Context, path, orgID string) (LoginPolicy, error) {
	var out struct {
		Policy map[string]json.RawMessage `json:"policy"`
	}
	if err := c.callOrg(ctx, http.MethodGet, path, orgID, nil, &out); err != nil {
		return LoginPolicy{}, err
	}
	if out.Policy == nil {
		return LoginPolicy{}, missing(http.MethodGet, path, "policy")
	}
	p := LoginPolicy{raw: out.Policy}
	for name, dst := range map[string]any{"forceMfa": &p.ForceMFA, "defaultRedirectUri": &p.DefaultRedirectURI,
		"isDefault": &p.Default, "secondFactors": &p.SecondFactors} {
		if v, ok := out.Policy[name]; ok {
			if err := json.Unmarshal(v, dst); err != nil {
				return LoginPolicy{}, fmt.Errorf("%s %s: policy.%s: %w", http.MethodGet, path, name, err)
			}
		}
	}
	return p, nil
}

// updateLoginPolicy sends p as it was read, without the read-only fields,
// with forceMfa and defaultRedirectUri set to p.ForceMFA and
// p.DefaultRedirectURI: Zitadel resets every field an update omits. A
// policy that was not read is refused.
func (c *Client) updateLoginPolicy(ctx context.Context, path, orgID string, p LoginPolicy) error {
	if p.raw == nil {
		return fmt.Errorf("%s %s: the login policy to update was not read from Zitadel", http.MethodPut, path)
	}
	body := make(map[string]json.RawMessage, len(p.raw)+2)
	for k, v := range p.raw {
		if !slices.Contains(loginPolicyReadOnly, k) {
			body[k] = v
		}
	}
	body["forceMfa"] = json.RawMessage(strconv.FormatBool(p.ForceMFA))
	redirect, err := json.Marshal(p.DefaultRedirectURI)
	if err != nil {
		return err
	}
	body["defaultRedirectUri"] = redirect
	return c.callOrg(ctx, http.MethodPut, path, orgID, body, nil)
}

func (c *Client) GetInstanceLoginPolicy(ctx context.Context) (LoginPolicy, error) {
	return c.getLoginPolicy(ctx, "/admin/v1/policies/login", "")
}

func (c *Client) UpdateInstanceLoginPolicy(ctx context.Context, p LoginPolicy) error {
	return c.updateLoginPolicy(ctx, "/admin/v1/policies/login", "", p)
}

func (c *Client) AddInstanceSecondFactor(ctx context.Context, factor string) error {
	return c.call(ctx, http.MethodPost, "/admin/v1/policies/login/second_factors", obj{"type": factor}, nil)
}

func (c *Client) GetOrgLoginPolicy(ctx context.Context, orgID string) (LoginPolicy, error) {
	return c.getLoginPolicy(ctx, "/management/v1/policies/login", orgID)
}

func (c *Client) UpdateOrgLoginPolicy(ctx context.Context, orgID string, p LoginPolicy) error {
	return c.updateLoginPolicy(ctx, "/management/v1/policies/login", orgID, p)
}

func (c *Client) AddOrgSecondFactor(ctx context.Context, orgID, factor string) error {
	return c.callOrg(ctx, http.MethodPost, "/management/v1/policies/login/second_factors", orgID, obj{"type": factor}, nil)
}

var _ Admin = (*Client)(nil)
