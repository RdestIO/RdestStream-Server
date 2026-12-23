// Package zitadel implements a user directory backed by the
// Zitadel User Service v2 API (POST {issuer}/v2/users, ListUsers), authorized
// with a service-user PAT, plus the account and grant writes of the panel.
package zitadel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrNotConfigured is returned by ListUsers when no PAT (or no issuer) is
// configured; the API layer maps it to 503 zitadel_pat_missing.
var ErrNotConfigured = errors.New("zitadel user directory not configured (ZITADEL_PAT missing)")

// Sentinel errors returned by the write operations (account lifecycle and
// admin grants). Callers should use errors.Is/errors.As to detect them.
var (
	// ErrWriteForbidden means the PAT's service user lacks permission for a
	// write operation (Zitadel returned 401/403).
	ErrWriteForbidden = errors.New("zitadel: not authorized for this operation")
	// ErrEmailTaken means CreateHumanUser's email/username already exists
	// (Zitadel returned 409 on user creation).
	ErrEmailTaken = errors.New("zitadel: email already in use")
	// ErrUserNotFound means the target user id does not exist (Zitadel
	// returned 404).
	ErrUserNotFound = errors.New("zitadel: user not found")
	// ErrProjectNotConfigured means GrantAdmin/RevokeAdmin were called
	// without a project id configured on the client.
	ErrProjectNotConfigured = errors.New("zitadel: project id not configured")
)

// statusError is writeReq's error for an answer it has no sentinel for.
type statusError struct {
	method, path string
	status       int
	body         string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("zitadel %s %s: status %d: %s", e.method, e.path, e.status, e.body)
}

// NotLockedError is UnlockUser's answer for an account that Zitadel refused
// to unlock because it is not locked and not active either. State is
// "inactive" (deactivated) or "initial" (no first sign-in yet).
type NotLockedError struct{ State string }

func (e *NotLockedError) Error() string { return "zitadel: account not locked; state " + e.State }

// PolicyError wraps a Zitadel policy violation (e.g. password complexity)
// reported as HTTP 400 on user creation, carrying the upstream message.
type PolicyError struct{ Msg string }

func (e *PolicyError) Error() string { return "zitadel: policy violation: " + e.Msg }

// User is one entry of the user directory.
type User struct {
	Sub         string `json:"sub"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Username    string `json:"username"`
	State       string `json:"state"` // 'active' | 'inactive' | 'deleted'
	// Locked: Zitadel locked the account after too many wrong passwords or
	// one-time codes (USER_STATE_LOCKED). State stays "active".
	Locked bool `json:"locked"`
}

// Client lists the instance's human users. Safe for concurrent use.
type Client struct {
	base      string // issuer URL without trailing slash, e.g. https://auth.example.com
	pat       string
	projectID string
	hc        *http.Client
}

// New builds a client for the given issuer. pat may be empty: the client then
// returns ErrNotConfigured from ListUsers (degraded mode).
func New(issuer, pat, projectID string) *Client {
	return &Client{
		base:      strings.TrimSuffix(issuer, "/"),
		pat:       pat,
		projectID: projectID,
		hc:        &http.Client{Timeout: 10 * time.Second},
	}
}

// pageSize is the ListUsers page size; maxPages bounds one listing.
const (
	pageSize = 1000
	maxPages = 1000
)

// Listing is one ListUsers result. Complete is true only when every page
// reported the same total, the rows read add up to it and no row came
// twice; offset pages shift when an account is created or deleted between
// page fetches, so an incomplete listing may lack existing accounts.
type Listing struct {
	Users    []User
	Complete bool
	Total    uint64 // totalResult of the first page
	Read     int    // rows read, machine users included
}

// ListUsers fetches all human users of the Zitadel instance. Every call
// queries Zitadel; there is no cache.
func (c *Client) ListUsers(ctx context.Context) (Listing, error) {
	if c == nil || c.pat == "" || c.base == "" {
		return Listing{}, ErrNotConfigured
	}
	l := Listing{Users: []User{}, Complete: true}
	seen := map[string]bool{}
	for p := 0; ; p++ {
		if p == maxPages {
			l.Complete = false
			return l, nil
		}
		page, err := c.fetchPage(ctx, l.Read)
		if err != nil {
			return Listing{}, err
		}
		if p == 0 {
			l.Total = page.total
		}
		if !page.hasTotal || page.total != l.Total {
			l.Complete = false
		}
		for _, id := range page.ids {
			if seen[id] {
				l.Complete = false
			}
			seen[id] = true
		}
		l.Read += len(page.ids)
		l.Users = append(l.Users, page.users...)
		// A page shorter than pageSize before the total is reached is read
		// past: the next offset then shows whether rows are missing.
		done := len(page.ids) == 0 ||
			(page.hasTotal && uint64(l.Read) >= page.total) || // #nosec G115 -- l.Read counts rows, never negative
			(!page.hasTotal && len(page.ids) < pageSize)
		if done {
			if uint64(l.Read) != l.Total { // #nosec G115 -- l.Read counts rows, never negative
				l.Complete = false
			}
			return l, nil
		}
	}
}

// usersPage is one page of ListUsers: ids of every row read (machine users
// included), the human users among them and the reported total.
type usersPage struct {
	ids      []string
	users    []User
	total    uint64
	hasTotal bool
}

// listUsersResponse is the subset of the Zitadel v2 ListUsers response we
// consume. Machine users carry a "machine" object instead of "human".
// details.totalResult is a uint64, which proto3 JSON encodes as a string and
// omits when 0.
type listUsersResponse struct {
	Details struct {
		TotalResult *string `json:"totalResult"`
	} `json:"details"`
	Result []struct {
		UserID             string `json:"userId"`
		Username           string `json:"username"`
		PreferredLoginName string `json:"preferredLoginName"`
		State              string `json:"state"`
		Human              *struct {
			Profile struct {
				GivenName   string `json:"givenName"`
				FamilyName  string `json:"familyName"`
				DisplayName string `json:"displayName"`
			} `json:"profile"`
			Email struct {
				Email string `json:"email"`
			} `json:"email"`
		} `json:"human"`
	} `json:"result"`
}

// mapUserState converts Zitadel's USER_STATE_* enum to our compact form.
func mapUserState(s string) string {
	switch s {
	case "USER_STATE_INACTIVE":
		return "inactive"
	case "USER_STATE_DELETED":
		return "deleted"
	default: // ACTIVE, INITIAL, LOCKED, unspecified → treat as active
		return "active"
	}
}

func (c *Client) fetchPage(ctx context.Context, offset int) (usersPage, error) {
	// Proto3 JSON: uint64 fields are encoded as strings.
	body := fmt.Sprintf(
		`{"query":{"offset":"%d","limit":%d,"asc":true},"queries":[{"typeQuery":{"type":"TYPE_HUMAN"}}]}`,
		offset, pageSize)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v2/users",
		bytes.NewReader([]byte(body)))
	if err != nil {
		return usersPage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.pat)

	resp, err := c.hc.Do(req)
	if err != nil {
		return usersPage{}, fmt.Errorf("zitadel list users: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
		// fall through to decode
	case resp.StatusCode == http.StatusNotFound:
		return usersPage{}, fmt.Errorf("zitadel list users: POST /v2/users returned 404 — "+
			"this Zitadel version may not expose the v2 User Service "+
			"(try upgrading Zitadel or check /v2/users vs /v2/users/search): %s",
			snippet(resp.Body))
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return usersPage{}, fmt.Errorf("zitadel list users: status %d — PAT invalid, expired, or the "+
			"service user lacks a role that can read users: %s", resp.StatusCode, snippet(resp.Body))
	default:
		return usersPage{}, fmt.Errorf("zitadel list users: status %d: %s", resp.StatusCode, snippet(resp.Body))
	}

	var parsed listUsersResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return usersPage{}, fmt.Errorf("zitadel list users: decode: %w", err)
	}

	page := usersPage{ids: make([]string, 0, len(parsed.Result)), users: make([]User, 0, len(parsed.Result))}
	if t := parsed.Details.TotalResult; t != nil {
		n, err := strconv.ParseUint(*t, 10, 64)
		if err != nil {
			return usersPage{}, fmt.Errorf("zitadel list users: totalResult %q: %w", *t, err)
		}
		page.total, page.hasTotal = n, true
	}
	for _, r := range parsed.Result {
		page.ids = append(page.ids, r.UserID)
		if r.Human == nil { // machine users: never listed (defense in depth
			continue // beyond the TYPE_HUMAN server-side filter)
		}
		u := User{
			Sub:      r.UserID,
			Email:    r.Human.Email.Email,
			Username: r.Username,
		}
		u.State = mapUserState(r.State)
		u.Locked = r.State == "USER_STATE_LOCKED"
		u.DisplayName = strings.TrimSpace(r.Human.Profile.DisplayName)
		if u.DisplayName == "" {
			u.DisplayName = strings.TrimSpace(r.Human.Profile.GivenName + " " + r.Human.Profile.FamilyName)
		}
		if u.DisplayName == "" {
			u.DisplayName = r.Username
		}
		page.users = append(page.users, u)
	}
	return page, nil
}

// snippet reads a short prefix of a response body for error messages.
func snippet(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 512))
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "(empty body)"
	}
	return strconv.Quote(s)
}

// ListAdminSubs returns the subs holding the project role "admin", via the
// Management API user-grant search. Returns (nil, nil) when no project id is
// configured (the is_admin mirror is then simply not updated). Callers treat
// errors as best-effort: log and keep the previous mirror.
func (c *Client) ListAdminSubs(ctx context.Context) ([]string, error) {
	if c == nil || c.pat == "" || c.base == "" {
		return nil, ErrNotConfigured
	}
	if c.projectID == "" {
		return nil, nil
	}
	body := fmt.Sprintf(
		`{"query":{"offset":"0","limit":1000,"asc":true},"queries":[{"projectIdQuery":{"projectId":%q}},{"roleKeyQuery":{"roleKey":"admin"}}]}`,
		c.projectID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/management/v1/users/grants/_search",
		bytes.NewReader([]byte(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.pat)

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("zitadel user grants: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("zitadel user grants: status %d: %s", resp.StatusCode, snippet(resp.Body))
	}
	var parsed struct {
		Result []struct {
			UserID   string   `json:"userId"`
			RoleKeys []string `json:"roleKeys"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("zitadel user grants: decode: %w", err)
	}
	out := []string{}
	for _, g := range parsed.Result {
		for _, rk := range g.RoleKeys {
			if rk == "admin" {
				out = append(out, g.UserID)
				break
			}
		}
	}
	return out, nil
}

// splitName derives non-empty given/family names Zitadel requires.
func splitName(displayName, email string) (given, family string) {
	dn := strings.TrimSpace(displayName)
	if dn == "" {
		if at := strings.IndexByte(email, '@'); at > 0 {
			dn = email[:at]
		} else {
			dn = email
		}
	}
	parts := strings.Fields(dn)
	given = parts[0]
	if len(parts) > 1 {
		family = strings.Join(parts[1:], " ")
	} else {
		family = "-"
	}
	return given, family
}

// policyMessage extracts the Zitadel error "message" field from a response
// body, falling back to a short snippet of the raw body when absent.
func policyMessage(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 512))
	var parsed struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &parsed) == nil && parsed.Message != "" {
		return parsed.Message
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "(empty body)"
	}
	return strconv.Quote(s)
}

// writeReq performs an authorized JSON request and maps error statuses to
// the client's sentinel errors. wantCreate enables the 409→ErrEmailTaken and
// 400→PolicyError mappings (create-specific). conflictOK treats a 409 as
// success instead of an error (used for the idempotent admin grant).
func (c *Client) writeReq(ctx context.Context, method, path string, body, out any, wantCreate, conflictOK bool) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("zitadel %s %s: encode body: %w", method, path, err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.pat)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("zitadel %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		// success — decode below
	case conflictOK && resp.StatusCode == http.StatusConflict:
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("zitadel %s %s: %w", method, path, ErrWriteForbidden)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("zitadel %s %s: %w", method, path, ErrUserNotFound)
	case wantCreate && resp.StatusCode == http.StatusConflict:
		return fmt.Errorf("zitadel %s %s: %w", method, path, ErrEmailTaken)
	case wantCreate && resp.StatusCode == http.StatusBadRequest:
		return &PolicyError{Msg: policyMessage(resp.Body)}
	default:
		return &statusError{method: method, path: path, status: resp.StatusCode, body: snippet(resp.Body)}
	}

	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("zitadel %s %s: decode: %w", method, path, err)
		}
	}
	return nil
}

// CreateHumanUser creates a Zitadel human user. When password is empty and
// invite is true, the user is created without credentials and a best-effort
// invite code e-mail is triggered (a failure there is not fatal: the caller
// gets back inviteSent=false with a nil error and should log a warning).
// When password is non-empty, the user is created with that password and
// changeRequired=true; no invite e-mail is sent regardless of invite.
func (c *Client) CreateHumanUser(ctx context.Context, email, displayName, password string, invite bool) (string, bool, error) {
	if c == nil || c.pat == "" || c.base == "" {
		return "", false, ErrNotConfigured
	}
	given, family := splitName(displayName, email)
	body := map[string]any{
		"username": email,
		"profile":  map[string]any{"givenName": given, "familyName": family, "displayName": strings.TrimSpace(displayName)},
		"email":    map[string]any{"email": email},
	}
	if password != "" {
		body["password"] = map[string]any{"password": password, "changeRequired": true}
	}
	var resp struct {
		UserID string `json:"userId"`
	}
	if err := c.writeReq(ctx, http.MethodPost, "/v2/users/human", body, &resp, true, false); err != nil {
		return "", false, err
	}
	if !invite || password != "" {
		return resp.UserID, false, nil
	}
	// Invite e-mail: best-effort — the account already exists either way.
	if err := c.writeReq(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(resp.UserID)+"/invite_code",
		map[string]any{"sendCode": map[string]any{}}, nil, false, false); err != nil {
		return resp.UserID, false, nil
	}
	return resp.UserID, true, nil
}

// RegisterHumanUser creates a self-service account redeemed from an
// organization invite: the password is the user's own choice
// (changeRequired=false) and the e-mail is left unverified with an explicit
// sendCode, so Zitadel mails the verification code and asks for it at the
// first login. Error mapping is CreateHumanUser's (ErrEmailTaken on 409,
// *PolicyError on 400, ErrWriteForbidden on 401/403).
func (c *Client) RegisterHumanUser(ctx context.Context, email, displayName, password string) (string, error) {
	if c == nil || c.pat == "" || c.base == "" {
		return "", ErrNotConfigured
	}
	given, family := splitName(displayName, email)
	body := map[string]any{
		"username": email,
		"profile":  map[string]any{"givenName": given, "familyName": family, "displayName": strings.TrimSpace(displayName)},
		"email":    map[string]any{"email": email, "sendCode": map[string]any{}},
		"password": map[string]any{"password": password, "changeRequired": false},
	}
	var resp struct {
		UserID string `json:"userId"`
	}
	if err := c.writeReq(ctx, http.MethodPost, "/v2/users/human", body, &resp, true, false); err != nil {
		return "", err
	}
	if resp.UserID == "" {
		return "", fmt.Errorf("zitadel POST /v2/users/human: response has no userId")
	}
	return resp.UserID, nil
}

// DeactivateUser sets the user's state to inactive.
func (c *Client) DeactivateUser(ctx context.Context, sub string) error {
	if c == nil || c.pat == "" || c.base == "" {
		return ErrNotConfigured
	}
	return c.writeReq(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(sub)+"/deactivate", map[string]any{}, nil, false, false)
}

// ReactivateUser sets the user's state back to active.
func (c *Client) ReactivateUser(ctx context.Context, sub string) error {
	if c == nil || c.pat == "" || c.base == "" {
		return ErrNotConfigured
	}
	return c.writeReq(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(sub)+"/reactivate", map[string]any{}, nil, false, false)
}

// UnlockUser lifts Zitadel's lockout of the user. Zitadel refuses to unlock
// an account that is not locked; when the account is active, the unlock has
// reached its goal and UnlockUser returns nil. When Zitadel refused this
// account (an answer of 4xx) and its state reads as deactivated or not yet
// signed in, it returns *NotLockedError; as deleted, ErrUserNotFound. Any
// other refusal, or one whose state cannot be read, is returned as is.
func (c *Client) UnlockUser(ctx context.Context, sub string) error {
	if c == nil || c.pat == "" || c.base == "" {
		return ErrNotConfigured
	}
	err := c.writeReq(ctx, http.MethodPost, "/v2/users/"+url.PathEscape(sub)+"/unlock", map[string]any{}, nil, false, false)
	if err == nil || errors.Is(err, ErrWriteForbidden) || errors.Is(err, ErrUserNotFound) {
		return err
	}
	state, serr := c.userState(ctx, sub)
	if serr != nil {
		return err
	}
	if state == "USER_STATE_ACTIVE" {
		return nil
	}
	var se *statusError
	if !errors.As(err, &se) || se.status < 400 || se.status > 499 {
		return err
	}
	switch state {
	case "USER_STATE_INACTIVE":
		return &NotLockedError{State: "inactive"}
	case "USER_STATE_INITIAL":
		return &NotLockedError{State: "initial"}
	case "USER_STATE_DELETED":
		return fmt.Errorf("zitadel unlock: user deleted: %w", ErrUserNotFound)
	}
	return err
}

// userState returns the Zitadel state of one user (GET /v2/users/{id}).
func (c *Client) userState(ctx context.Context, sub string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v2/users/"+url.PathEscape(sub), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.pat)
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("zitadel GET user: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("zitadel GET user: status %d", resp.StatusCode)
	}
	var out struct {
		User struct {
			State string `json:"state"`
		} `json:"user"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("zitadel GET user: decode: %w", err)
	}
	return out.User.State, nil
}

// DeleteUser permanently deletes the user.
func (c *Client) DeleteUser(ctx context.Context, sub string) error {
	if c == nil || c.pat == "" || c.base == "" {
		return ErrNotConfigured
	}
	return c.writeReq(ctx, http.MethodDelete, "/v2/users/"+url.PathEscape(sub), nil, nil, false, false)
}

// GrantAdmin grants the "admin" project role to the user. Idempotent: if the
// grant already exists Zitadel returns 409, which is treated as success.
func (c *Client) GrantAdmin(ctx context.Context, sub string) error {
	if c == nil || c.pat == "" || c.base == "" {
		return ErrNotConfigured
	}
	if c.projectID == "" {
		return ErrProjectNotConfigured
	}
	body := map[string]any{"projectId": c.projectID, "roleKeys": []string{"admin"}}
	return c.writeReq(ctx, http.MethodPost, "/management/v1/users/"+url.PathEscape(sub)+"/grants", body, nil, false, true)
}

// RevokeAdmin removes the "admin" project role from the user. Idempotent: if
// no such grant exists this is a no-op. If the grant also carries other
// roles, only "admin" is removed (the grant is updated, not deleted).
func (c *Client) RevokeAdmin(ctx context.Context, sub string) error {
	if c == nil || c.pat == "" || c.base == "" {
		return ErrNotConfigured
	}
	if c.projectID == "" {
		return ErrProjectNotConfigured
	}
	searchBody := map[string]any{
		"query": map[string]any{"offset": "0", "limit": 100, "asc": true},
		"queries": []map[string]any{
			{"userIdQuery": map[string]any{"userId": sub}},
			{"projectIdQuery": map[string]any{"projectId": c.projectID}},
		},
	}
	var resp struct {
		Result []struct {
			ID       string   `json:"id"`
			RoleKeys []string `json:"roleKeys"`
		} `json:"result"`
	}
	if err := c.writeReq(ctx, http.MethodPost, "/management/v1/users/grants/_search", searchBody, &resp, false, false); err != nil {
		return err
	}
	for _, g := range resp.Result {
		hasAdmin := false
		for _, rk := range g.RoleKeys {
			if rk == "admin" {
				hasAdmin = true
				break
			}
		}
		if !hasAdmin {
			continue
		}
		if len(g.RoleKeys) == 1 {
			return c.writeReq(ctx, http.MethodDelete, "/management/v1/users/"+url.PathEscape(sub)+"/grants/"+url.PathEscape(g.ID), nil, nil, false, false)
		}
		remaining := make([]string, 0, len(g.RoleKeys)-1)
		for _, rk := range g.RoleKeys {
			if rk != "admin" {
				remaining = append(remaining, rk)
			}
		}
		return c.writeReq(ctx, http.MethodPut, "/management/v1/users/"+url.PathEscape(sub)+"/grants/"+url.PathEscape(g.ID),
			map[string]any{"roleKeys": remaining}, nil, false, false)
	}
	// No admin grant found: already revoked (or never granted) — no-op.
	return nil
}
