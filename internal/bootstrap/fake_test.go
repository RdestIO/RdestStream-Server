package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// errInjected is the failure fakeZitadel injects.
var errInjected = errors.New("injected failure")

type fakeApp struct {
	App
}

type fakeAuthz struct {
	Authorization
}

type fakeSMTP struct {
	SMTPProvider
	password string
}

type fakePAT struct {
	id, userID string
}

// fakeZitadel is an in-memory Zitadel that records the names of the
// operations called. Ready is not counted as a call. Its Find and List
// operations answer like a Zitadel that applies no organization scoping:
// they list every candidate of the instance (FindUsers every user, whatever
// the IDs; FindHumansByEmail every human with the address;
// ListProjectAuthorizations every authorization), so the steps' own
// filtering is what the tests exercise.
type fakeZitadel struct {
	orgID string

	notReady   int // Ready fails this many times first
	readyCalls int
	// readyHangsAfter, when positive, makes every Ready call after that many
	// block until the context ends, as a probe cut short by the deadline.
	readyHangsAfter int
	// orgUnavailable makes OrgID answer ErrUnavailable this many times
	// first, as Zitadel's gateway does right after startup.
	orgUnavailable int

	failAt    int  // 1-based index of the call that fails; 0 = none
	failAfter bool // the failing call takes effect, then fails
	n         int
	calls     []string

	// patOwnerErr, when set, is PATOwner's error.
	patOwnerErr error
	// blind makes the named Find operation miss this many times, as if a
	// concurrent run created the object after the lookup.
	blind map[string]int
	// extra holds additional candidates a Find operation lists, by
	// operation name: []Project, []Role, []App, []MachineUser, []OrgMember,
	// []Human, []User or []Authorization.
	extra map[string]any
	// onRevoke, when set, runs before each revocation takes effect.
	onRevoke func(patID string)

	nextID   int
	projects []*Project
	grants   map[string][]string   // project ID → organizations it is granted to
	roles    map[string][]*Role    // by project ID
	apps     map[string][]*fakeApp // by project ID
	machines []*MachineUser
	humans   []Human
	pats     map[string]fakePAT  // token → PAT
	members  map[string][]string // user ID → org roles on orgID
	authz    []*fakeAuthz
	smtp     []*fakeSMTP

	instanceLockout LockoutPolicy
	// orgLockout is the organization's own lockout policy; nil while it
	// follows the instance's.
	orgLockout *LockoutPolicy
	// lockoutNoChanges makes every lockout policy update answer
	// ErrNoChanges, as Zitadel does for an update that changes nothing.
	lockoutNoChanges bool
	unlocked         []string // user IDs UnlockUser was called with

	factors  map[string][]AuthFactor // user ID → second factors
	passkeys map[string][]string     // user ID → passkey IDs
	// removeNotFound makes every factor and passkey removal answer
	// ErrNotFound after taking effect, as for one removed concurrently.
	removeNotFound bool
	// removeIgnored, "factor" or "passkey", makes those removals answer
	// ErrNotFound and remove nothing.
	removeIgnored string

	instanceLogin LoginPolicy
	// orgLogin is the organization's own login policy; nil while it
	// follows the instance's.
	orgLogin *LoginPolicy
	// loginNoChanges makes every login policy write answer as Zitadel does
	// when it changes nothing: ErrNoChanges for an update, ErrAlreadyExists
	// for a second factor.
	loginNoChanges bool
}

// defaultSecondFactors are the second factors of Zitadel v4.22.1's default
// login policy.
func defaultSecondFactors() []string {
	return []string{SecondFactorOTP, "SECOND_FACTOR_TYPE_U2F"}
}

// defaultAdmin is the first admin as Zitadel creates it from the compose
// environment.
func defaultAdmin() Human {
	return Human{ID: "human-admin", Username: testAdminEmail, OrgID: "org-1", State: UserStateActive, Email: testAdminEmail, EmailVerified: true}
}

func newFake() *fakeZitadel {
	return &fakeZitadel{
		orgID:   "org-1",
		grants:  map[string][]string{},
		roles:   map[string][]*Role{},
		apps:    map[string][]*fakeApp{},
		pats:    map[string]fakePAT{},
		members: map[string][]string{},
		blind:   map[string]int{},
		extra:   map[string]any{},
		humans:  []Human{defaultAdmin()},
		// Zitadel's built-in default: nobody is ever locked out.
		instanceLockout: LockoutPolicy{Default: true},
		instanceLogin:   LoginPolicy{SecondFactors: defaultSecondFactors(), Default: true},
	}
}

func (f *fakeZitadel) id(kind string) string {
	f.nextID++
	return fmt.Sprintf("%s-%d", kind, f.nextID)
}

func (f *fakeZitadel) enter(name string) (int, error) {
	f.n++
	f.calls = append(f.calls, name)
	if f.n == f.failAt && !f.failAfter {
		return f.n, errInjected
	}
	return f.n, nil
}

// missed reports whether the Find operation name misses this time.
func (f *fakeZitadel) missed(name string) bool {
	if f.blind[name] > 0 {
		f.blind[name]--
		return true
	}
	return false
}

func (f *fakeZitadel) leave(i int) error {
	if i == f.failAt && f.failAfter {
		return errInjected
	}
	return nil
}

// extraOf returns the additional candidates of the Find operation name.
func extraOf[T any](f *fakeZitadel, name string) []T {
	x, _ := f.extra[name].([]T)
	return slices.Clone(x)
}

// count returns how often the operation name was called.
func (f *fakeZitadel) count(name string) int {
	n := 0
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}
	return n
}

// writes returns the calls that change something in Zitadel.
func (f *fakeZitadel) writes() []string {
	var w []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "Find") && !strings.HasPrefix(c, "List") && !strings.HasPrefix(c, "Get") && c != "OrgID" && c != "PATOwner" {
			w = append(w, c)
		}
	}
	return w
}

func (f *fakeZitadel) resetCalls() {
	f.n, f.calls = 0, nil
}

// patsOf returns the IDs of userID's PATs, sorted.
func (f *fakeZitadel) patsOf(userID string) []string {
	var ids []string
	for _, p := range f.pats {
		if p.userID == userID {
			ids = append(ids, p.id)
		}
	}
	slices.Sort(ids)
	return ids
}

// addPAT gives userID a PAT outside the bootstrap, as a lost IssuePAT
// answer or an operator would, and returns its token.
func (f *fakeZitadel) addPAT(userID string) string {
	tok := f.id("pat-token")
	f.pats[tok] = fakePAT{f.id("pat"), userID}
	return tok
}

func (f *fakeZitadel) Ready(ctx context.Context) error {
	f.readyCalls++
	if f.readyHangsAfter > 0 && f.readyCalls > f.readyHangsAfter {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.readyCalls <= f.notReady {
		return errors.New("connection refused")
	}
	return nil
}

func (f *fakeZitadel) OrgID(context.Context) (string, error) {
	i, err := f.enter("OrgID")
	if err != nil {
		return "", err
	}
	if f.orgUnavailable > 0 {
		f.orgUnavailable--
		return "", fmt.Errorf("HTTP 503: %w", ErrUnavailable)
	}
	return f.orgID, f.leave(i)
}

func (f *fakeZitadel) project(id string) *Project {
	for _, p := range f.projects {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (f *fakeZitadel) FindProjects(_ context.Context, _, name string) ([]Project, error) {
	i, err := f.enter("FindProjects")
	if err != nil {
		return nil, err
	}
	ps := extraOf[Project](f, "FindProjects")
	if f.missed("FindProjects") {
		return ps, f.leave(i)
	}
	for _, p := range f.projects {
		if p.Name == name {
			ps = append(ps, *p)
			for _, g := range f.grants[p.ID] {
				row := *p
				row.GrantedOrgID = g
				ps = append(ps, row)
			}
		}
	}
	return ps, f.leave(i)
}

func (f *fakeZitadel) CreateProject(_ context.Context, orgID, name string, ra bool) (string, error) {
	i, err := f.enter("CreateProject")
	if err != nil {
		return "", err
	}
	for _, p := range f.projects {
		if p.Name == name && p.OrgID == orgID {
			return "", ErrAlreadyExists
		}
	}
	p := &Project{ID: f.id("project"), Name: name, OrgID: orgID, RoleAssertion: ra}
	f.projects = append(f.projects, p)
	return p.ID, f.leave(i)
}

func (f *fakeZitadel) UpdateProject(_ context.Context, id string, ra bool) error {
	i, err := f.enter("UpdateProject")
	if err != nil {
		return err
	}
	if p := f.project(id); p != nil {
		p.RoleAssertion = ra
		return f.leave(i)
	}
	return errors.New("project not found")
}

func (f *fakeZitadel) FindRoles(_ context.Context, projectID, key string) ([]Role, error) {
	i, err := f.enter("FindRoles")
	if err != nil {
		return nil, err
	}
	rs := extraOf[Role](f, "FindRoles")
	if f.missed("FindRoles") {
		return rs, f.leave(i)
	}
	for _, r := range f.roles[projectID] {
		if r.Key == key {
			rs = append(rs, *r)
		}
	}
	return rs, f.leave(i)
}

func (f *fakeZitadel) AddRole(_ context.Context, projectID string, r Role) error {
	i, err := f.enter("AddRole")
	if err != nil {
		return err
	}
	for _, x := range f.roles[projectID] {
		if x.Key == r.Key {
			return ErrAlreadyExists
		}
	}
	f.roles[projectID] = append(f.roles[projectID], &r)
	return f.leave(i)
}

func (f *fakeZitadel) UpdateRole(_ context.Context, projectID string, r Role) error {
	i, err := f.enter("UpdateRole")
	if err != nil {
		return err
	}
	for _, x := range f.roles[projectID] {
		if x.Key == r.Key {
			x.DisplayName = r.DisplayName
			return f.leave(i)
		}
	}
	return errors.New("role not found")
}

func cloneOIDC(c OIDCConfig) OIDCConfig {
	c.RedirectURIs = slices.Clone(c.RedirectURIs)
	c.PostLogoutRedirectURIs = slices.Clone(c.PostLogoutRedirectURIs)
	c.ResponseTypes = slices.Clone(c.ResponseTypes)
	c.GrantTypes = slices.Clone(c.GrantTypes)
	return c
}

func (f *fakeZitadel) app(projectID, name string) *fakeApp {
	for _, a := range f.apps[projectID] {
		if a.Name == name {
			return a
		}
	}
	return nil
}

func (f *fakeZitadel) FindApps(_ context.Context, projectID, name string) ([]App, error) {
	i, err := f.enter("FindApps")
	if err != nil {
		return nil, err
	}
	as := extraOf[App](f, "FindApps")
	if f.missed("FindApps") {
		return as, f.leave(i)
	}
	if a := f.app(projectID, name); a != nil {
		cp := a.App
		cp.OIDC = cloneOIDC(cp.OIDC)
		as = append(as, cp)
	}
	return as, f.leave(i)
}

func (f *fakeZitadel) CreateApp(_ context.Context, projectID, name string, c OIDCConfig) (App, error) {
	i, err := f.enter("CreateApp")
	if err != nil {
		return App{}, err
	}
	if f.app(projectID, name) != nil {
		return App{}, ErrAlreadyExists
	}
	a := &fakeApp{App{ID: f.id("app"), ClientID: f.id("client"), Name: name, ProjectID: projectID, OIDC: cloneOIDC(c)}}
	f.apps[projectID] = append(f.apps[projectID], a)
	return App{ID: a.ID, ClientID: a.ClientID}, f.leave(i)
}

func (f *fakeZitadel) UpdateApp(_ context.Context, projectID, appID string, c OIDCConfig) error {
	i, err := f.enter("UpdateApp")
	if err != nil {
		return err
	}
	for _, a := range f.apps[projectID] {
		if a.ID == appID {
			next := cloneOIDC(c)
			// Zitadel v4.22.1 (v2 UpdateApplication and v1 PUT oidc_config
			// alike) reads an empty redirect URI list as "unchanged": it keeps
			// the stored list, and an update that changes nothing else is
			// answered with "No changes (COMMAND-1m88i)".
			if len(next.RedirectURIs) == 0 {
				next.RedirectURIs = slices.Clone(a.OIDC.RedirectURIs)
			}
			if oidcEqual(next, a.OIDC) {
				return fmt.Errorf("HTTP 400: %w", ErrNoChanges)
			}
			a.OIDC = next
			return f.leave(i)
		}
	}
	return errors.New("app not found")
}

// machine returns the machine user username of the bootstrap organization.
func (f *fakeZitadel) machine(username string) *MachineUser {
	for _, u := range f.machines {
		if u.Username == username && u.OrgID == f.orgID {
			return u
		}
	}
	return nil
}

func (f *fakeZitadel) FindMachineUsers(_ context.Context, username string) ([]MachineUser, error) {
	i, err := f.enter("FindMachineUsers")
	if err != nil {
		return nil, err
	}
	us := extraOf[MachineUser](f, "FindMachineUsers")
	if f.missed("FindMachineUsers") {
		return us, f.leave(i)
	}
	for _, u := range f.machines {
		if u.Username == username {
			us = append(us, *u)
		}
	}
	return us, f.leave(i)
}

func (f *fakeZitadel) CreateMachineUser(_ context.Context, orgID, username, name string) (string, error) {
	i, err := f.enter("CreateMachineUser")
	if err != nil {
		return "", err
	}
	// User names are unique in the instance (Zitadel v4.22.1).
	for _, u := range f.machines {
		if u.Username == username {
			return "", ErrAlreadyExists
		}
	}
	u := &MachineUser{ID: f.id("machine"), Username: username, Name: name, OrgID: orgID}
	f.machines = append(f.machines, u)
	return u.ID, f.leave(i)
}

func (f *fakeZitadel) UpdateMachineUser(_ context.Context, userID, name string) error {
	i, err := f.enter("UpdateMachineUser")
	if err != nil {
		return err
	}
	for _, u := range f.machines {
		if u.ID == userID {
			u.Name = name
			return f.leave(i)
		}
	}
	return errors.New("user not found")
}

func (f *fakeZitadel) PATOwner(_ context.Context, pat string) (string, error) {
	i, err := f.enter("PATOwner")
	if err != nil {
		return "", err
	}
	if f.patOwnerErr != nil {
		return "", f.patOwnerErr
	}
	return f.pats[pat].userID, f.leave(i)
}

func (f *fakeZitadel) ListPATs(_ context.Context, userID string) ([]PAT, error) {
	i, err := f.enter("ListPATs")
	if err != nil {
		return nil, err
	}
	var ps []PAT
	for _, id := range f.patsOf(userID) {
		ps = append(ps, PAT{ID: id, UserID: userID})
	}
	return ps, f.leave(i)
}

func (f *fakeZitadel) IssuePAT(_ context.Context, userID string, _ time.Time) (IssuedPAT, error) {
	i, err := f.enter("IssuePAT")
	if err != nil {
		return IssuedPAT{}, err
	}
	p := IssuedPAT{ID: f.id("pat"), Token: f.id("pat-token")}
	f.pats[p.Token] = fakePAT{p.ID, userID}
	return p, f.leave(i)
}

func (f *fakeZitadel) RevokePAT(_ context.Context, userID, patID string) error {
	i, err := f.enter("RevokePAT")
	if err != nil {
		return err
	}
	if f.onRevoke != nil {
		f.onRevoke(patID)
	}
	for tok, p := range f.pats {
		if p.id == patID && p.userID == userID {
			delete(f.pats, tok)
			return f.leave(i)
		}
	}
	return errors.New("PAT not found")
}

func (f *fakeZitadel) FindOrgMembers(_ context.Context, orgID, userID string) ([]OrgMember, error) {
	i, err := f.enter("FindOrgMembers")
	if err != nil {
		return nil, err
	}
	ms := extraOf[OrgMember](f, "FindOrgMembers")
	if f.missed("FindOrgMembers") {
		return ms, f.leave(i)
	}
	if roles, ok := f.members[userID]; ok {
		ms = append(ms, OrgMember{UserID: userID, OrgID: f.orgID, Roles: slices.Clone(roles)})
	}
	return ms, f.leave(i)
}

func (f *fakeZitadel) CreateOrgMember(_ context.Context, orgID, userID string, roles []string) error {
	i, err := f.enter("CreateOrgMember")
	if err != nil {
		return err
	}
	if _, ok := f.members[userID]; ok {
		return ErrAlreadyExists
	}
	f.members[userID] = slices.Clone(roles)
	return f.leave(i)
}

func (f *fakeZitadel) UpdateOrgMember(_ context.Context, orgID, userID string, roles []string) error {
	i, err := f.enter("UpdateOrgMember")
	if err != nil {
		return err
	}
	if _, ok := f.members[userID]; !ok {
		return errors.New("member not found")
	}
	f.members[userID] = slices.Clone(roles)
	return f.leave(i)
}

func (f *fakeZitadel) FindHumansByEmail(_ context.Context, _, email string) ([]Human, error) {
	i, err := f.enter("FindHumansByEmail")
	if err != nil {
		return nil, err
	}
	hs := extraOf[Human](f, "FindHumansByEmail")
	for _, h := range f.humans {
		if strings.EqualFold(h.Email, email) {
			hs = append(hs, h)
		}
	}
	return hs, f.leave(i)
}

func (f *fakeZitadel) FindUsers(_ context.Context, _ string, _ []string) ([]User, error) {
	i, err := f.enter("FindUsers")
	if err != nil {
		return nil, err
	}
	us := extraOf[User](f, "FindUsers")
	for _, h := range f.humans {
		us = append(us, User{ID: h.ID, OrgID: h.OrgID, State: h.State, Human: true})
	}
	for _, m := range f.machines {
		us = append(us, User{ID: m.ID, OrgID: m.OrgID, State: UserStateActive})
	}
	return us, f.leave(i)
}

func (f *fakeZitadel) ListProjectAuthorizations(_ context.Context, _, _ string) ([]Authorization, error) {
	i, err := f.enter("ListProjectAuthorizations")
	if err != nil {
		return nil, err
	}
	as := extraOf[Authorization](f, "ListProjectAuthorizations")
	for _, a := range f.authz {
		cp := a.Authorization
		cp.RoleKeys = slices.Clone(cp.RoleKeys)
		as = append(as, cp)
	}
	return as, f.leave(i)
}

// authorization returns the authorization of userID on projectID in the
// bootstrap organization.
func (f *fakeZitadel) authorization(userID, projectID string) *fakeAuthz {
	for _, a := range f.authz {
		if a.UserID == userID && a.ProjectID == projectID && a.OrgID == f.orgID {
			return a
		}
	}
	return nil
}

func (f *fakeZitadel) FindAuthorizations(_ context.Context, userID, projectID string) ([]Authorization, error) {
	i, err := f.enter("FindAuthorizations")
	if err != nil {
		return nil, err
	}
	as := extraOf[Authorization](f, "FindAuthorizations")
	if f.missed("FindAuthorizations") {
		return as, f.leave(i)
	}
	for _, a := range f.authz {
		if a.UserID == userID && a.ProjectID == projectID {
			cp := a.Authorization
			cp.RoleKeys = slices.Clone(cp.RoleKeys)
			as = append(as, cp)
		}
	}
	return as, f.leave(i)
}

func (f *fakeZitadel) CreateAuthorization(_ context.Context, orgID, projectID, userID string, keys []string) error {
	i, err := f.enter("CreateAuthorization")
	if err != nil {
		return err
	}
	for _, a := range f.authz {
		if a.UserID == userID && a.ProjectID == projectID && a.OrgID == orgID {
			return ErrAlreadyExists
		}
	}
	f.authz = append(f.authz, &fakeAuthz{Authorization{ID: f.id("authz"), UserID: userID, ProjectID: projectID, OrgID: orgID, RoleKeys: slices.Clone(keys), Active: true}})
	return f.leave(i)
}

func (f *fakeZitadel) authzByID(id string) *fakeAuthz {
	for _, a := range f.authz {
		if a.ID == id {
			return a
		}
	}
	return nil
}

func (f *fakeZitadel) UpdateAuthorization(_ context.Context, id string, keys []string) error {
	i, err := f.enter("UpdateAuthorization")
	if err != nil {
		return err
	}
	if a := f.authzByID(id); a != nil {
		a.RoleKeys = slices.Clone(keys)
		return f.leave(i)
	}
	return errors.New("authorization not found")
}

func (f *fakeZitadel) ActivateAuthorization(_ context.Context, id string) error {
	i, err := f.enter("ActivateAuthorization")
	if err != nil {
		return err
	}
	if a := f.authzByID(id); a != nil {
		a.Active = true
		return f.leave(i)
	}
	return errors.New("authorization not found")
}

func (f *fakeZitadel) ListSMTPProviders(context.Context) ([]SMTPProvider, error) {
	i, err := f.enter("ListSMTPProviders")
	if err != nil {
		return nil, err
	}
	var ps []SMTPProvider
	for _, p := range f.smtp {
		ps = append(ps, p.SMTPProvider)
	}
	return ps, f.leave(i)
}

func (f *fakeZitadel) smtpProvider(id string) *fakeSMTP {
	for _, p := range f.smtp {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (f *fakeZitadel) CreateSMTPProvider(_ context.Context, description string, c SMTPConfig, password string) (string, error) {
	i, err := f.enter("CreateSMTPProvider")
	if err != nil {
		return "", err
	}
	auth := AuthNone
	if c.User != "" {
		auth = AuthPlain
	} else {
		password = ""
	}
	p := &fakeSMTP{SMTPProvider{ID: f.id("smtp"), Description: description, Auth: auth, Config: c}, password}
	f.smtp = append(f.smtp, p)
	return p.ID, f.leave(i)
}

func (f *fakeZitadel) UpdateSMTPProvider(_ context.Context, id, description string, c SMTPConfig) error {
	i, err := f.enter("UpdateSMTPProvider")
	if err != nil {
		return err
	}
	p := f.smtpProvider(id)
	if p == nil {
		return errors.New("smtp provider not found")
	}
	p.Description, p.Config = description, c
	return f.leave(i)
}

func (f *fakeZitadel) SetSMTPPassword(_ context.Context, id, password string) error {
	i, err := f.enter("SetSMTPPassword")
	if err != nil {
		return err
	}
	p := f.smtpProvider(id)
	if p == nil {
		return errors.New("smtp provider not found")
	}
	p.password = password
	return f.leave(i)
}

func (f *fakeZitadel) ActivateSMTPProvider(_ context.Context, id string) error {
	i, err := f.enter("ActivateSMTPProvider")
	if err != nil {
		return err
	}
	p := f.smtpProvider(id)
	if p == nil {
		return errors.New("smtp provider not found")
	}
	if p.Active {
		return errors.New("Errors.SMTPConfig.AlreadyActive")
	}
	for _, q := range f.smtp {
		q.Active = false
	}
	p.Active = true
	return f.leave(i)
}

func (f *fakeZitadel) DeleteSMTPProvider(_ context.Context, id string) error {
	i, err := f.enter("DeleteSMTPProvider")
	if err != nil {
		return err
	}
	for k, p := range f.smtp {
		if p.ID == id {
			f.smtp = slices.Delete(f.smtp, k, k+1)
			return f.leave(i)
		}
	}
	return errors.New("smtp provider not found")
}

func (f *fakeZitadel) GetInstanceLockoutPolicy(context.Context) (LockoutPolicy, error) {
	i, err := f.enter("GetInstanceLockoutPolicy")
	if err != nil {
		return LockoutPolicy{}, err
	}
	return f.instanceLockout, f.leave(i)
}

func (f *fakeZitadel) UpdateInstanceLockoutPolicy(_ context.Context, p LockoutPolicy) error {
	i, err := f.enter("UpdateInstanceLockoutPolicy")
	if err != nil {
		return err
	}
	if f.lockoutNoChanges {
		return fmt.Errorf("HTTP 400: %w", ErrNoChanges)
	}
	f.instanceLockout = LockoutPolicy{MaxPasswordAttempts: p.MaxPasswordAttempts, MaxOTPAttempts: p.MaxOTPAttempts, Default: true}
	return f.leave(i)
}

func (f *fakeZitadel) GetOrgLockoutPolicy(_ context.Context, orgID string) (LockoutPolicy, error) {
	i, err := f.enter("GetOrgLockoutPolicy")
	if err != nil {
		return LockoutPolicy{}, err
	}
	if orgID != f.orgID {
		return LockoutPolicy{}, errors.New("organization not found")
	}
	if f.orgLockout == nil {
		return f.instanceLockout, f.leave(i)
	}
	return *f.orgLockout, f.leave(i)
}

func (f *fakeZitadel) UpdateOrgLockoutPolicy(_ context.Context, orgID string, p LockoutPolicy) error {
	i, err := f.enter("UpdateOrgLockoutPolicy")
	if err != nil {
		return err
	}
	if orgID != f.orgID || f.orgLockout == nil {
		return errors.New("the organization has no policy of its own")
	}
	if f.lockoutNoChanges {
		return fmt.Errorf("HTTP 400: %w", ErrNoChanges)
	}
	*f.orgLockout = LockoutPolicy{MaxPasswordAttempts: p.MaxPasswordAttempts, MaxOTPAttempts: p.MaxOTPAttempts}
	return f.leave(i)
}

func (f *fakeZitadel) ListAuthFactors(_ context.Context, orgID, userID string) ([]AuthFactor, error) {
	i, err := f.enter("ListAuthFactors")
	if err != nil {
		return nil, err
	}
	if orgID != f.orgID {
		return nil, errors.New("user of another organization")
	}
	return slices.Clone(f.factors[userID]), f.leave(i)
}

func (f *fakeZitadel) ListPasskeys(_ context.Context, userID string) ([]string, error) {
	i, err := f.enter("ListPasskeys")
	if err != nil {
		return nil, err
	}
	return slices.Clone(f.passkeys[userID]), f.leave(i)
}

func (f *fakeZitadel) RemoveAuthFactor(_ context.Context, orgID, userID string, a AuthFactor) error {
	i, err := f.enter(strings.TrimSpace("RemoveAuthFactor " + a.Kind + " " + a.ID))
	if err != nil {
		return err
	}
	if !knownAuthFactor(a.Kind) {
		return fmt.Errorf("remove second factor: unknown kind %q", a.Kind)
	}
	j := slices.Index(f.factors[userID], a)
	if orgID != f.orgID || j < 0 || f.removeIgnored == "factor" {
		return fmt.Errorf("HTTP 404: %w", ErrNotFound)
	}
	f.factors[userID] = slices.Delete(f.factors[userID], j, j+1)
	if f.removeNotFound {
		return fmt.Errorf("HTTP 404: %w", ErrNotFound)
	}
	return f.leave(i)
}

func (f *fakeZitadel) RemovePasskey(_ context.Context, userID, passkeyID string) error {
	i, err := f.enter("RemovePasskey " + passkeyID)
	if err != nil {
		return err
	}
	j := slices.Index(f.passkeys[userID], passkeyID)
	if j < 0 || f.removeIgnored == "passkey" {
		return fmt.Errorf("HTTP 404: %w", ErrNotFound)
	}
	f.passkeys[userID] = slices.Delete(f.passkeys[userID], j, j+1)
	if f.removeNotFound {
		return fmt.Errorf("HTTP 404: %w", ErrNotFound)
	}
	return f.leave(i)
}

func (f *fakeZitadel) UnlockUser(_ context.Context, userID string) error {
	i, err := f.enter("UnlockUser")
	if err != nil {
		return err
	}
	f.unlocked = append(f.unlocked, userID)
	for j := range f.humans {
		if f.humans[j].ID == userID && f.humans[j].State == "USER_STATE_LOCKED" {
			f.humans[j].State = UserStateActive
		}
	}
	return f.leave(i)
}

func (f *fakeZitadel) GetInstanceLoginPolicy(context.Context) (LoginPolicy, error) {
	i, err := f.enter("GetInstanceLoginPolicy")
	if err != nil {
		return LoginPolicy{}, err
	}
	p := f.instanceLogin
	p.SecondFactors = slices.Clone(p.SecondFactors)
	return p, f.leave(i)
}

func (f *fakeZitadel) UpdateInstanceLoginPolicy(_ context.Context, p LoginPolicy) error {
	i, err := f.enter("UpdateInstanceLoginPolicy")
	if err != nil {
		return err
	}
	if f.loginNoChanges {
		return fmt.Errorf("HTTP 400: %w", ErrNoChanges)
	}
	f.instanceLogin.ForceMFA, f.instanceLogin.DefaultRedirectURI = p.ForceMFA, p.DefaultRedirectURI
	return f.leave(i)
}

func (f *fakeZitadel) AddInstanceSecondFactor(_ context.Context, factor string) error {
	i, err := f.enter("AddInstanceSecondFactor")
	if err != nil {
		return err
	}
	if f.loginNoChanges || slices.Contains(f.instanceLogin.SecondFactors, factor) {
		return fmt.Errorf("HTTP 409: %w", ErrAlreadyExists)
	}
	f.instanceLogin.SecondFactors = append(f.instanceLogin.SecondFactors, factor)
	return f.leave(i)
}

func (f *fakeZitadel) GetOrgLoginPolicy(_ context.Context, orgID string) (LoginPolicy, error) {
	i, err := f.enter("GetOrgLoginPolicy")
	if err != nil {
		return LoginPolicy{}, err
	}
	if orgID != f.orgID {
		return LoginPolicy{}, errors.New("organization not found")
	}
	p := f.instanceLogin
	if f.orgLogin != nil {
		p = *f.orgLogin
	}
	p.SecondFactors = slices.Clone(p.SecondFactors)
	return p, f.leave(i)
}

func (f *fakeZitadel) UpdateOrgLoginPolicy(_ context.Context, orgID string, p LoginPolicy) error {
	i, err := f.enter("UpdateOrgLoginPolicy")
	if err != nil {
		return err
	}
	if orgID != f.orgID || f.orgLogin == nil {
		return errors.New("the organization has no policy of its own")
	}
	if f.loginNoChanges {
		return fmt.Errorf("HTTP 400: %w", ErrNoChanges)
	}
	f.orgLogin.ForceMFA, f.orgLogin.DefaultRedirectURI = p.ForceMFA, p.DefaultRedirectURI
	return f.leave(i)
}

func (f *fakeZitadel) AddOrgSecondFactor(_ context.Context, orgID, factor string) error {
	i, err := f.enter("AddOrgSecondFactor")
	if err != nil {
		return err
	}
	if orgID != f.orgID || f.orgLogin == nil {
		return errors.New("the organization has no policy of its own")
	}
	if f.loginNoChanges || slices.Contains(f.orgLogin.SecondFactors, factor) {
		return fmt.Errorf("HTTP 409: %w", ErrAlreadyExists)
	}
	f.orgLogin.SecondFactors = append(f.orgLogin.SecondFactors, factor)
	return f.leave(i)
}
