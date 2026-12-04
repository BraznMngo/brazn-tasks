// Vikunja is a to-do list application to facilitate your life.
// Copyright 2018-present Vikunja and contributors. All rights reserved.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package webtests

// BRA-914 acceptance suite, written from the ticket before the implementation
// existed. The ticket's requirement, verbatim:
//
//	Disable API-token creation, CalDAV tokens, bots, webhooks and migration
//	routes for managed cloud users, with one exception for Teams and
//	Collaboration users: such a user may create bot users that the user owns,
//	create API tokens owned by those bots, delete them, and share a sub-project
//	with those bots. A Personal user may do none of it. A token owned by a bot
//	cannot create a bot or a token.
//
// Every request goes through the real route table of a managed instance
// (newManagedEnv), with a session token minted through the production path, so
// the answer is the one ONE, a browser or a raw API client would get.
//
// Fixtures and helpers that set state up directly (bra914Bot, bra914Token,
// bra914Share) exist for the tests whose subject is NOT creation - deletion, a
// bot token's limits, the unchanged refusals - so those tests measure their own
// property and not whether creation happens to be open.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bra914AgentScopes is the scope set the ticket names for the bot's token:
// tasks read_one and update, tasks_comments create. Written out as the literal
// JSON ONE sends rather than built from a Go map, so the wire form is what is
// tested.
const bra914AgentScopes = `{"tasks":["read_one","update"],"tasks_comments":["create"]}`

// bra914Expiry is a fixed, far-future expiry so no test is about a token that
// lapsed while it ran.
const bra914Expiry = "2099-01-01T00:00:00Z"

// bra914Env is a managed instance with one entitled user (testuser1) on the
// edition under test, a Teams colleague (testuser6) on the same edition, and
// the provisioned topology a Teams or Collaboration organization has: the
// member's Inbox and one Team root.
type bra914Env struct {
	*managedEnv
	edition  string
	teamRoot int64
}

func newBRA914Env(t *testing.T, edition string) *bra914Env {
	t.Helper()

	env := newManagedEnv(t)
	switch edition {
	case entitlement.EditionTeams:
		env.grant(testuser1.ID, entitlement.EditionTeams, true)
		env.grant(testuser6.ID, entitlement.EditionTeams, false)
	case entitlement.EditionCollaboration:
		ceiling := 10
		env.grantCollaboration(testuser1.ID, true, &ceiling)
		env.grantCollaboration(testuser6.ID, false, nil)
	case entitlement.EditionPersonal:
		env.grant(testuser1.ID, entitlement.EditionPersonal, false)
		env.grant(testuser6.ID, entitlement.EditionPersonal, false)
	default:
		t.Fatalf("unknown edition %q", edition)
	}

	env.protect(models.ProtectedKindInbox, fixtureInboxProjectID, 0)

	b := &bra914Env{managedEnv: env, edition: edition}
	if edition != entitlement.EditionPersonal {
		b.teamRoot = env.newProject(&testuser1, "Delivery", 0)
		env.protect(models.ProtectedKindTeamRoot, b.teamRoot, teamsFixtureTeamID)
	}
	return b
}

// call makes one request with an explicit bearer token and content type. The
// shared managedEnv.requestWith always sends application/json, and the
// consumer's task update is a merge-patch, so the content type is the
// caller's to choose here.
func (env *bra914Env) call(method, path, body, token, contentType string) *httptest.ResponseRecorder {
	env.t.Helper()

	if contentType == "" {
		contentType = echo.MIMEApplicationJSON
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, contentType)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	env.e.ServeHTTP(rec, req)
	return rec
}

// bra914ID reads the numeric id from a create response.
func bra914ID(t *testing.T, rec *httptest.ResponseRecorder) int64 {
	t.Helper()

	var body struct {
		ID int64 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	require.NotZero(t, body.ID, rec.Body.String())
	return body.ID
}

// bra914Bot creates a bot owned by `owner` directly through the model, for
// tests whose subject is not bot creation.
func (env *bra914Env) bra914Bot(owner *user.User, username string) *user.User {
	env.t.Helper()

	s := db.NewSession()
	defer s.Close()

	bot, err := user.CreateBotUser(s, &user.User{Username: username, Name: username}, owner)
	require.NoError(env.t, err)
	require.NoError(env.t, s.Commit())
	return bot
}

// bra914Token mints a token for a bot directly through the model, with the
// ticket's scope set, and returns its id and cleartext.
func (env *bra914Env) bra914Token(owner *user.User, botID int64) (int64, string) {
	env.t.Helper()

	s := db.NewSession()
	defer s.Close()

	token := &models.APIToken{
		Title: "agent token",
		APIPermissions: models.APIPermissions{
			"tasks":          {"read_one", "update"},
			"tasks_comments": {"create"},
		},
		ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
		OwnerID:   botID,
	}
	require.NoError(env.t, token.Create(s, owner))
	require.NoError(env.t, s.Commit())
	require.True(env.t, strings.HasPrefix(token.Token, "tk_"), token.Token)
	return token.ID, token.Token
}

// bra914Share gives a user read & write access to a project directly through
// the model.
func (env *bra914Env) bra914Share(projectID, userID int64) {
	env.t.Helper()

	s := db.NewSession()
	defer s.Close()

	_, err := s.Insert(&models.ProjectUser{ProjectID: projectID, UserID: userID, Permission: models.PermissionWrite})
	require.NoError(env.t, err)
	require.NoError(env.t, s.Commit())
}

// bra914Store counts every row the operations under test could write, over
// the WHOLE table rather than keyed on the id a test expects. A refused
// request that still wrote a bot, a token, a project or a share under some
// other id is caught here (CLAUDE.md §4, "the evidence moves").
type bra914Store struct {
	Users    int64
	Bots     int64
	Tokens   int64
	Projects int64
	Shares   int64
	Webhooks int64
}

func bra914Snapshot(t *testing.T) bra914Store {
	t.Helper()

	s := db.NewSession()
	defer s.Close()

	count := func(table string, where string) int64 {
		q := s.Table(table)
		if where != "" {
			q = q.Where(where)
		}
		n, err := q.Count()
		require.NoError(t, err)
		return n
	}
	return bra914Store{
		Users:    count("users", ""),
		Bots:     count("users", "bot_owner_id > 0"),
		Tokens:   count("api_tokens", ""),
		Projects: count("projects", ""),
		Shares:   count("users_projects", ""),
		Webhooks: count("webhooks", ""),
	}
}

func bra914Exists(t *testing.T, table, where string, args ...interface{}) bool {
	t.Helper()

	s := db.NewSession()
	defer s.Close()

	n, err := s.Table(table).Where(where, args...).Count()
	require.NoError(t, err)
	return n > 0
}

func bra914TaskTitle(t *testing.T, taskID int64) string {
	t.Helper()

	s := db.NewSession()
	defer s.Close()

	task := &models.Task{}
	has, err := s.Where("id = ?", taskID).Get(task)
	require.NoError(t, err)
	require.True(t, has, "task %d must exist", taskID)
	return task.Title
}

// bra914Refused asserts the server refused a request: a status from the
// literal set the ticket's "refused" can mean here, and no row written
// anywhere. 404 is what the managed edition answers for a feature it does not
// offer; 403 is a policy refusal; 401 is a token whose scope does not cover
// the route. Which one a refusal uses is the implementation's choice - that it
// is a refusal and nothing was written is the requirement.
func bra914Refused(t *testing.T, rec *httptest.ResponseRecorder, before bra914Store, allowed ...int) {
	t.Helper()

	assert.Containsf(t, allowed, rec.Code, "must be refused with one of %v, got %d: %s",
		allowed, rec.Code, rec.Body.String())
	assert.Equal(t, before, bra914Snapshot(t),
		"a refused request must not have written a user, bot, token, project, share or webhook anywhere")
}

// bra914Flow is everything the consumer sequence produced.
type bra914Flow struct {
	botID       int64
	botUsername string
	agentsID    int64
	subID       int64
	tokenID     int64
	botToken    string
	taskID      int64
	otherTaskID int64
}

// runBRA914Flow drives the sequence ONE's desktop code sends (API prefix
// /api/v2), with the user's own session credential, then the bot's token, then
// the take-out.
//
// agentsParent is the root "Agents" is created beneath (decision 1, 5 Dec
// 2026). 0 would send the top-level placement, which stays refused - see
// TestBRA914TopLevelAgentsStaysRefused.
func runBRA914Flow(t *testing.T, env *bra914Env, agentsParent int64) bra914Flow {
	t.Helper()

	userToken := env.tokenFor(&testuser1)
	f := bra914Flow{botUsername: "bot-agent-7f3a"}

	step := func(name string, rec *httptest.ResponseRecorder, want int) {
		t.Helper()
		require.Equalf(t, want, rec.Code, "%s: want %d, got %d: %s", name, want, rec.Code, rec.Body.String())
	}

	// 1. List the user's bots, then create one.
	step("GET /user/bots", env.call(http.MethodGet, "/api/v2/user/bots", "", userToken, ""), http.StatusOK)
	rec := env.call(http.MethodPost, "/api/v2/user/bots",
		fmt.Sprintf(`{"username":%q,"name":"Writer"}`, f.botUsername), userToken, "")
	step("POST /user/bots", rec, http.StatusCreated)
	f.botID = bra914ID(t, rec)
	require.True(t, bra914Exists(t, "users", "id = ? AND bot_owner_id = ?", f.botID, testuser1.ID),
		"the bot must be owned by the user who created it")

	// 2. Find or create "Agents", then the agent's sub-project beneath it.
	step("GET /projects", env.call(http.MethodGet, "/api/v2/projects", "", userToken, ""), http.StatusOK)
	agentsBody := `{"title":"Agents"}`
	if agentsParent > 0 {
		agentsBody = fmt.Sprintf(`{"title":"Agents","parent_project_id":%d}`, agentsParent)
	}
	rec = env.call(http.MethodPost, "/api/v2/projects", agentsBody, userToken, "")
	step(fmt.Sprintf("POST /projects %s", agentsBody), rec, http.StatusCreated)
	f.agentsID = bra914ID(t, rec)

	rec = env.call(http.MethodPost, "/api/v2/projects",
		fmt.Sprintf(`{"title":"Writer (agent-7f3a)","parent_project_id":%d}`, f.agentsID), userToken, "")
	step("POST /projects (sub-project)", rec, http.StatusCreated)
	f.subID = bra914ID(t, rec)

	// 3. A token owned by the bot, with exactly the ticket's scopes.
	rec = env.call(http.MethodPost, "/api/v2/tokens",
		fmt.Sprintf(`{"title":"ONE agent agent-7f3a","owner_id":%d,"expires_at":%q,"permissions":%s}`,
			f.botID, bra914Expiry, bra914AgentScopes), userToken, "")
	step("POST /tokens", rec, http.StatusCreated)
	f.tokenID = bra914ID(t, rec)
	var created struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.True(t, strings.HasPrefix(created.Token, "tk_"), "cleartext token: %q", created.Token)
	f.botToken = created.Token
	require.True(t, bra914Exists(t, "api_tokens", "id = ? AND owner_id = ?", f.tokenID, f.botID),
		"the token must be owned by the bot, not by the user who asked for it")

	// 4. Share the sub-project with the bot, and only with the bot.
	step("GET /projects/{sub}/users",
		env.call(http.MethodGet, fmt.Sprintf("/api/v2/projects/%d/users", f.subID), "", userToken, ""), http.StatusOK)
	step("POST /projects/{sub}/users",
		env.call(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", f.subID),
			fmt.Sprintf(`{"username":%q,"permission":1}`, f.botUsername), userToken, ""), http.StatusCreated)
	require.True(t, bra914Exists(t, "users_projects", "project_id = ? AND user_id = ?", f.subID, f.botID))
	s := db.NewSession()
	shares, err := s.Table("users_projects").Where("project_id = ?", f.subID).Count()
	s.Close()
	require.NoError(t, err)
	require.Equal(t, int64(1), shares, "the sub-project must be shared with the bot and nobody else")

	// 5. A task in the sub-project, assigned to the bot, and one elsewhere.
	rec = env.call(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", f.subID),
		`{"title":"Draft the brief"}`, userToken, "")
	step("POST /projects/{sub}/tasks", rec, http.StatusCreated)
	f.taskID = bra914ID(t, rec)
	step("POST /tasks/{id}/assignees",
		env.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", f.taskID),
			fmt.Sprintf(`{"user_id":%d}`, f.botID), userToken, ""), http.StatusCreated)
	require.True(t, bra914Exists(t, "task_assignees", "task_id = ? AND user_id = ?", f.taskID, f.botID))

	rec = env.call(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", f.agentsID),
		`{"title":"Not for the bot"}`, userToken, "")
	step("POST /projects/{agents}/tasks (a task outside the sub-project)", rec, http.StatusCreated)
	f.otherTaskID = bra914ID(t, rec)

	// 6. The bot's token: read, update, comment - inside the sub-project.
	rec = env.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", f.taskID), "", f.botToken, "")
	step("bot GET /tasks/{id}", rec, http.StatusOK)
	assert.Contains(t, rec.Body.String(), `"title":"Draft the brief"`)

	step("bot PATCH /tasks/{id}",
		env.call(http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", f.taskID),
			`{"title":"Brief drafted"}`, f.botToken, "application/merge-patch+json"), http.StatusOK)
	assert.Equal(t, "Brief drafted", bra914TaskTitle(t, f.taskID), "the bot's update must have been applied")

	step("bot POST /tasks/{id}/comments",
		env.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/comments", f.taskID),
			`{"comment":"Done, see the description."}`, f.botToken, ""), http.StatusCreated)
	assert.True(t, bra914Exists(t, "task_comments", "task_id = ? AND author_id = ?", f.taskID, f.botID),
		"the comment must be authored by the bot")

	// 7. ...and 403 on a task outside it. The 200s above are the control: the
	// same token on the same routes, so this 403 is the task's permission and
	// not a broken or out-of-scope token (that would be 401).
	for _, other := range []int64{f.otherTaskID, 1} {
		step(fmt.Sprintf("bot GET /tasks/%d (outside the sub-project)", other),
			env.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", other), "", f.botToken, ""),
			http.StatusForbidden)
	}
	before := bra914TaskTitle(t, f.otherTaskID)
	step("bot PATCH /tasks/{other} (outside the sub-project)",
		env.call(http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", f.otherTaskID),
			`{"title":"hijacked"}`, f.botToken, "application/merge-patch+json"), http.StatusForbidden)
	assert.Equal(t, before, bra914TaskTitle(t, f.otherTaskID), "a task outside the sub-project must be untouched")

	// 8. Take-out, in ONE's order.
	step("DELETE /tokens/{id}",
		env.call(http.MethodDelete, fmt.Sprintf("/api/v2/tokens/%d", f.tokenID), "", userToken, ""),
		http.StatusNoContent)
	assert.False(t, bra914Exists(t, "api_tokens", "id = ?", f.tokenID))
	step("bot GET /tasks/{id} after its token was deleted",
		env.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", f.taskID), "", f.botToken, ""),
		http.StatusUnauthorized)

	step("DELETE /projects/{sub}/users/{bot}",
		env.call(http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/users/%s", f.subID, f.botUsername),
			"", userToken, ""), http.StatusNoContent)
	assert.False(t, bra914Exists(t, "users_projects", "project_id = ? AND user_id = ?", f.subID, f.botID))

	step("DELETE /user/bots/{bot}",
		env.call(http.MethodDelete, fmt.Sprintf("/api/v2/user/bots/%d", f.botID), "", userToken, ""),
		http.StatusNoContent)
	assert.False(t, bra914Exists(t, "users", "id = ?", f.botID))

	return f
}

// TestBRA914BotExceptionWorksOnTeamsAndCollaboration is acceptance 6: on Teams
// and on Collaboration a user creates a bot, a token for it with the ticket's
// scopes, and a sub-project shared only with that bot; the bot's token reads
// and updates a task there and answers 403 on a task elsewhere; then the user
// deletes the token, the share and the bot.
//
// "Agents" is placed under the organization's Team root here, which is the
// legal home for a customer project on these editions. The consumer's
// top-level placement is TestBRA914ConsumerSequenceAsOneSendsIt.
//
// MUTATION CLAIM: deleting the exception (restoring "disabled" on
// POST /api/v2/user/bots or POST /api/v2/tokens, or sending a bot target back
// through requireEntitledAccount in decideTeamsProjectShare) makes this fail
// at that step - those are the three refusals the base build gives (observed
// on bfde30613). Removing the Collaboration access-revoke registration in
// managed_rules_bots.go fails the Collaboration take-out (observed on the dev
// head by mutation).
func TestBRA914BotExceptionWorksOnTeamsAndCollaboration(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914Env(t, edition)
			runBRA914Flow(t, env, env.teamRoot)
		})
	}
}

// TestBRA914ConsumerSequenceAsOneSendsIt is ONE's sequence under Sebastian's
// decision 1 (5 Dec 2026): "Agents can live beneath the authorized Team root
// or, in Collaboration, the user's own project root. Keep the existing
// topology rules."
//
// The topology is built by the real provisioning operation
// (models.ProvisionTeamRoots, create_team_roots), not by hand. This fork has
// no Collaboration-specific provisioning: Collaboration is provisioned through
// the same operation as Teams, so the user's own project root on Collaboration
// is the Team root provisioned for the user's own subject and organization -
// the root of the primary team the user administers. On both editions
// "Agents" is therefore created beneath that root.
//
// The earlier top-level placement is pinned as still refused in
// TestBRA914TopLevelAgentsStaysRefused.
func TestBRA914ConsumerSequenceAsOneSendsIt(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			org := newBRA914OrgEnv(t, edition)
			runBRA914Flow(t, org.bra914Env, org.discoverRoot(t))
		})
	}
}

// TestBRA914TopLevelAgentsStaysRefused pins decision 1's "keep the existing
// topology rules": the top-level "Agents" project ONE used to send is still
// refused on Teams and Collaboration, by the managed gate (code 20002), and
// nothing is written.
//
// MUTATION CLAIM: deleting the parent <= 0 refusal in requireManagedParent
// (managed_rules_teams.go) makes this fail - upstream creates a top-level
// project for any user (201, one more projects row).
func TestBRA914TopLevelAgentsStaysRefused(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			org := newBRA914OrgEnv(t, edition)
			before := bra914Snapshot(t)
			rec := org.request(http.MethodPost, "/api/v2/projects", `{"title":"Agents"}`, &testuser1)
			bra914Refused(t, rec, before, http.StatusForbidden)
			assert.JSONEq(t, `{"title":"Forbidden","status":403,"code":20002,`+
				`"detail":"This operation is managed by Brazn and is not available for this account."}`,
				rec.Body.String())
		})
	}
}

// TestBRA914PersonalIsRefusedBotsTokensSubProjectsAndShares is acceptance 7:
// on Personal, the calls that create a bot, a token, a sub-project or a share
// are refused by the server, on both API versions.
//
// The bot the token and share requests name is created up front through the
// model and is owned by the caller, so every request names a target that
// exists and that the caller owns: the refusal can only be the edition's.
//
// MUTATION CLAIM: extending the exception to Personal (registering the new
// rule's allow for entitlement.EditionPersonal) makes the bot and token cases
// fail - upstream's handlers would create both (201), and the whole-store
// count would move. The sub-project and share cases are refused by the
// existing Personal rules (project-create, project-share); deleting those
// denyPersonal registrations makes them fail. The control that a 201 is
// reachable at all is TestBRA914BotExceptionWorksOnTeamsAndCollaboration.
func TestBRA914PersonalIsRefusedBotsTokensSubProjectsAndShares(t *testing.T) {
	env := newBRA914Env(t, entitlement.EditionPersonal)
	bot := env.bra914Bot(&testuser1, "bot-personal-own")
	inbox := int64(fixtureInboxProjectID)

	cases := []struct {
		name    string
		method  string
		path    string
		body    string
		allowed []int
	}{
		{"create a bot (v2)", http.MethodPost, "/api/v2/user/bots",
			`{"username":"bot-personal-new","name":"Writer"}`, []int{http.StatusForbidden, http.StatusNotFound}},
		{"create a bot (v1)", http.MethodPut, "/api/v1/user/bots",
			`{"username":"bot-personal-new","name":"Writer"}`, []int{http.StatusForbidden, http.StatusNotFound}},
		{"create a token for the user's own bot (v2)", http.MethodPost, "/api/v2/tokens",
			fmt.Sprintf(`{"title":"t","owner_id":%d,"expires_at":%q,"permissions":%s}`, bot.ID, bra914Expiry, bra914AgentScopes),
			[]int{http.StatusForbidden, http.StatusNotFound}},
		{"create a token for the user's own bot (v1)", http.MethodPut, "/api/v1/tokens",
			fmt.Sprintf(`{"title":"t","owner_id":%d,"expires_at":%q,"permissions":%s}`, bot.ID, bra914Expiry, bra914AgentScopes),
			[]int{http.StatusForbidden, http.StatusNotFound}},
		{"create a token for the user (v2)", http.MethodPost, "/api/v2/tokens",
			fmt.Sprintf(`{"title":"t","expires_at":%q,"permissions":%s}`, bra914Expiry, bra914AgentScopes),
			[]int{http.StatusForbidden, http.StatusNotFound}},
		{"create a top-level Agents project (v2)", http.MethodPost, "/api/v2/projects",
			`{"title":"Agents"}`, []int{http.StatusForbidden}},
		{"create a sub-project under the Inbox (v2)", http.MethodPost, "/api/v2/projects",
			fmt.Sprintf(`{"title":"Writer (agent-7f3a)","parent_project_id":%d}`, inbox), []int{http.StatusForbidden}},
		{"share the Inbox with the user's own bot (v2)", http.MethodPost,
			fmt.Sprintf("/api/v2/projects/%d/users", inbox),
			fmt.Sprintf(`{"username":%q,"permission":1}`, bot.Username), []int{http.StatusForbidden}},
		{"share the Inbox with the user's own bot (v1)", http.MethodPut,
			fmt.Sprintf("/api/v1/projects/%d/users", inbox),
			fmt.Sprintf(`{"username":%q,"permission":1}`, bot.Username), []int{http.StatusForbidden}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := bra914Snapshot(t)
			rec := env.request(c.method, c.path, c.body, &testuser1)
			bra914Refused(t, rec, before, c.allowed...)
		})
	}
}

// TestBRA914TeamsStillCannotMintATokenForAHuman pins the edge of the token
// exception: on Teams and Collaboration a token may be created only when it is
// owned by a bot the caller owns. API-token creation for the user themself
// stays disabled, as does a token for a colleague.
//
// MUTATION CLAIM: an exception that allowed POST /api/v2/tokens on these
// editions without checking that owner_id names a bot the caller owns makes
// the two v2 owner-omitted / owner-is-caller cases fail: upstream's
// APIToken.Create accepts both (201, one more api_tokens row). The v1 case
// fails the same way if the exception is also applied to PUT /api/v1/tokens
// without that check. The human-colleague case is ALSO refused by upstream
// (ErrBotNotOwned, 403), so deleting only the managed check does not make
// that one fail.
func TestBRA914TeamsStillCannotMintATokenForAHuman(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914Env(t, edition)

			for _, c := range []struct{ name, method, path, body string }{
				{"owner omitted (v2)", http.MethodPost, "/api/v2/tokens",
					fmt.Sprintf(`{"title":"t","expires_at":%q,"permissions":%s}`, bra914Expiry, bra914AgentScopes)},
				{"owner is the caller (v2)", http.MethodPost, "/api/v2/tokens",
					fmt.Sprintf(`{"title":"t","owner_id":%d,"expires_at":%q,"permissions":%s}`,
						testuser1.ID, bra914Expiry, bra914AgentScopes)},
				{"owner omitted (v1)", http.MethodPut, "/api/v1/tokens",
					fmt.Sprintf(`{"title":"t","expires_at":%q,"permissions":%s}`, bra914Expiry, bra914AgentScopes)},
				{"owner is a human colleague (v2)", http.MethodPost, "/api/v2/tokens",
					fmt.Sprintf(`{"title":"t","owner_id":%d,"expires_at":%q,"permissions":%s}`,
						testuser6.ID, bra914Expiry, bra914AgentScopes)},
			} {
				t.Run(c.name, func(t *testing.T) {
					before := bra914Snapshot(t)
					rec := env.request(c.method, c.path, c.body, &testuser1)
					bra914Refused(t, rec, before, http.StatusForbidden, http.StatusNotFound)
				})
			}
		})
	}
}

// TestBRA914CannotUseSomeoneElsesBot: a user cannot mint a token for a bot
// they do not own, and cannot share a project with one.
//
// The other bot belongs to a colleague on the same edition and organization
// (testuser6), which is the case that matters - a stranger's bot is the easy
// one. Fixture bot 24 (owned by user 22, who holds no entitlement) is the
// second target.
//
// MUTATION CLAIM, token: refused twice over - by whatever ownership check the
// exception makes and by upstream's APIToken.Create (ErrBotNotOwned, 403).
// Deleting only one of them does NOT make this fail; deleting both does.
// MUTATION CLAIM, share: an exception that admits ANY bot as a share target
// (dropping the "owned by the caller" check) makes the share cases fail -
// upstream's share handler admits an existing user on a project the caller
// administers (201, one more users_projects row).
func TestBRA914CannotUseSomeoneElsesBot(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914Env(t, edition)
			colleaguesBot := env.bra914Bot(&testuser6, "bot-colleague-agent")
			sub := env.newProject(&testuser1, "Writer (agent-7f3a)", env.teamRoot)

			for _, target := range []struct {
				name     string
				id       int64
				username string
			}{
				{"a colleague's bot", colleaguesBot.ID, colleaguesBot.Username},
				{"fixture bot 24 of user 22", 24, "bot-owner-b-assistant"},
			} {
				t.Run("token for "+target.name, func(t *testing.T) {
					before := bra914Snapshot(t)
					rec := env.request(http.MethodPost, "/api/v2/tokens",
						fmt.Sprintf(`{"title":"t","owner_id":%d,"expires_at":%q,"permissions":%s}`,
							target.id, bra914Expiry, bra914AgentScopes), &testuser1)
					bra914Refused(t, rec, before, http.StatusForbidden, http.StatusNotFound)
				})
				t.Run("share with "+target.name, func(t *testing.T) {
					before := bra914Snapshot(t)
					rec := env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", sub),
						fmt.Sprintf(`{"username":%q,"permission":1}`, target.username), &testuser1)
					bra914Refused(t, rec, before, http.StatusForbidden)
				})
			}
		})
	}
}

// TestBRA914OwnBotCannotBeSharedIntoAnInbox: the share exception is for a
// sub-project, and the topology rules still decide where. The user's own bot
// cannot be given the user's Inbox.
//
// MUTATION CLAIM: an exception that short-circuits project-share for bot
// targets before requireManagedRoot runs makes this fail - upstream admits the
// share (the caller owns the Inbox).
func TestBRA914OwnBotCannotBeSharedIntoAnInbox(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914Env(t, edition)
			bot := env.bra914Bot(&testuser1, "bot-own-agent")

			before := bra914Snapshot(t)
			rec := env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", fixtureInboxProjectID),
				fmt.Sprintf(`{"username":%q,"permission":1}`, bot.Username), &testuser1)
			bra914Refused(t, rec, before, http.StatusForbidden)
		})
	}
}

// TestBRA914BotTokenCannotCreateABotOrAToken: a token owned by a bot cannot
// create a bot or a token, on either API version.
//
// The control comes first: the same token reads a task it was given access to
// (200), so the refusals below are not a broken or expired token.
//
// MUTATION CLAIM, stated honestly: on the base build the refusal is upstream's
// token scoping, not the exception. CollectRoutesForAPITokenUsage never
// registers the "tokens" group or any "user_*" group, so no API token can be
// scoped for these routes and CanDoAPIRoute refuses with 401 before the
// managed gate runs. Deleting a bot-caller check inside the exception would
// therefore NOT make this fail. It fails if token scoping is widened to cover
// /tokens or /user/bots without the exception refusing bots - which is the
// regression the ticket's sentence guards against.
func TestBRA914BotTokenCannotCreateABotOrAToken(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914Env(t, edition)
			bot := env.bra914Bot(&testuser1, "bot-own-agent")
			_, botToken := env.bra914Token(&testuser1, bot.ID)
			sub := env.newProject(&testuser1, "Writer (agent-7f3a)", env.teamRoot)
			env.bra914Share(sub, bot.ID)
			rec := env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", sub),
				`{"title":"Draft the brief"}`, &testuser1)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			taskID := bra914ID(t, rec)

			control := env.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", taskID), "", botToken, "")
			require.Equal(t, http.StatusOK, control.Code, "control: the bot's token must work: %s", control.Body.String())

			for _, c := range []struct{ name, method, path, body string }{
				{"create a bot (v2)", http.MethodPost, "/api/v2/user/bots", `{"username":"bot-by-a-bot","name":"x"}`},
				{"create a bot (v1)", http.MethodPut, "/api/v1/user/bots", `{"username":"bot-by-a-bot","name":"x"}`},
				{"create a token for itself (v2)", http.MethodPost, "/api/v2/tokens",
					fmt.Sprintf(`{"title":"t","expires_at":%q,"permissions":%s}`, bra914Expiry, bra914AgentScopes)},
				{"create a token for itself (v1)", http.MethodPut, "/api/v1/tokens",
					fmt.Sprintf(`{"title":"t","expires_at":%q,"permissions":%s}`, bra914Expiry, bra914AgentScopes)},
				{"create a token naming itself as owner (v2)", http.MethodPost, "/api/v2/tokens",
					fmt.Sprintf(`{"title":"t","owner_id":%d,"expires_at":%q,"permissions":%s}`,
						bot.ID, bra914Expiry, bra914AgentScopes)},
			} {
				t.Run(c.name, func(t *testing.T) {
					before := bra914Snapshot(t)
					rec := env.call(c.method, c.path, c.body, botToken, "")
					bra914Refused(t, rec, before, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound)
				})
			}
		})
	}
}

// TestBRA914OwnerCanDeleteTheBotItsTokenAndTheShare covers "delete them" on
// its own, with the bot, token and share set up through the model, so it
// measures deletion and not creation.
//
// A colleague on the same edition is refused each deletion first, and the
// rows are checked still present: that is the control that the owner's 204 is
// a decision about ownership and not a route that deletes for anyone.
//
// MUTATION CLAIM: classifying DELETE /api/v2/tokens/:id,
// DELETE /api/v2/projects/:project/users/:user or DELETE /api/v2/user/bots/:bot
// as "disabled" (or any rule that refuses on these editions) makes the owner's
// case fail with 404/403. The colleague's refusals come from upstream
// (CanDelete / isOwner / project admin), so removing the exception does not
// affect them. On Collaboration the colleague's share removal is refused by
// the gate first (decideCollaborationAccessRevoke: the bot is not theirs), and
// by upstream behind it. On the base build (bfde30613) ruleAccessRevoke had no
// Collaboration registration at all, so the OWNER's share removal was refused
// too; removing that registration again fails this test (observed by
// mutation).
func TestBRA914OwnerCanDeleteTheBotItsTokenAndTheShare(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914Env(t, edition)
			bot := env.bra914Bot(&testuser1, "bot-own-agent")
			tokenID, botToken := env.bra914Token(&testuser1, bot.ID)
			sub := env.newProject(&testuser1, "Writer (agent-7f3a)", env.teamRoot)
			env.bra914Share(sub, bot.ID)
			rec := env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", sub),
				`{"title":"Draft the brief"}`, &testuser1)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			taskPath := fmt.Sprintf("/api/v2/tasks/%d", bra914ID(t, rec))

			tokenPath := fmt.Sprintf("/api/v2/tokens/%d", tokenID)
			sharePath := fmt.Sprintf("/api/v2/projects/%d/users/%s", sub, bot.Username)
			botPath := fmt.Sprintf("/api/v2/user/bots/%d", bot.ID)

			t.Run("a colleague cannot delete them", func(t *testing.T) {
				for _, path := range []string{tokenPath, sharePath, botPath} {
					rec := env.request(http.MethodDelete, path, "", &testuser6)
					assert.Equalf(t, http.StatusForbidden, rec.Code, "%s: %s", path, rec.Body.String())
				}
				assert.True(t, bra914Exists(t, "api_tokens", "id = ?", tokenID))
				assert.True(t, bra914Exists(t, "users_projects", "project_id = ? AND user_id = ?", sub, bot.ID))
				assert.True(t, bra914Exists(t, "users", "id = ?", bot.ID))
			})

			t.Run("the owner deletes the token, and it stops working", func(t *testing.T) {
				// Control: the token reads the task before it is deleted, so the
				// 401 afterwards is the deletion and not the token's scope.
				rec := env.call(http.MethodGet, taskPath, "", botToken, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

				rec = env.request(http.MethodDelete, tokenPath, "", &testuser1)
				require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
				assert.False(t, bra914Exists(t, "api_tokens", "id = ?", tokenID))
				rec = env.call(http.MethodGet, taskPath, "", botToken, "")
				assert.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
			})

			t.Run("the owner removes the share", func(t *testing.T) {
				rec := env.request(http.MethodDelete, sharePath, "", &testuser1)
				require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
				assert.False(t, bra914Exists(t, "users_projects", "project_id = ? AND user_id = ?", sub, bot.ID))
			})

			t.Run("the owner deletes the bot", func(t *testing.T) {
				rec := env.request(http.MethodDelete, botPath, "", &testuser1)
				require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
				assert.False(t, bra914Exists(t, "users", "id = ?", bot.ID))
			})
		})
	}
}

// TestBRA914WebhooksCaldavTokensAndMigrationStayDisabledOnEveryEdition: the
// exception is for bots, their tokens and their shares only. Webhooks, CalDAV
// tokens and migration answer 404 - the managed edition's "not offered" - on
// Teams, Collaboration and Personal alike, on both API versions.
//
// Each route is first checked to be REGISTERED in this route table, so a 404
// cannot come from a route that was simply never mounted (CLAUDE.md §4, "an
// unrelated guard masking the bug").
//
// MUTATION CLAIM: removing "managed": "disabled" from any of these entries in
// route-classification.json (or letting the exception's rule cover them)
// makes that case fail - the handler answers something other than 404, and
// for the webhook cases the whole-store count moves.
func TestBRA914WebhooksCaldavTokensAndMigrationStayDisabledOnEveryEdition(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration, entitlement.EditionPersonal} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914Env(t, edition)

			registered := make(map[string]bool)
			for _, route := range env.e.Router().Routes() {
				registered[route.Method+" "+route.Path] = true
			}

			project := int64(fixtureInboxProjectID)
			if env.teamRoot > 0 {
				project = env.newProject(&testuser1, "Writer (agent-7f3a)", env.teamRoot)
			}
			webhook := `{"target_url":"https://example.com/hook","events":["task.created"]}`

			for _, c := range []struct{ route, method, path, body string }{
				{"/api/v2/user/settings/webhooks", http.MethodPost, "/api/v2/user/settings/webhooks", webhook},
				{"/api/v1/user/settings/webhooks", http.MethodPut, "/api/v1/user/settings/webhooks", webhook},
				{"/api/v2/projects/:project/webhooks", http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/webhooks", project), webhook},
				{"/api/v1/projects/:project/webhooks", http.MethodPut, fmt.Sprintf("/api/v1/projects/%d/webhooks", project), webhook},
				{"/api/v2/user/settings/token/caldav", http.MethodPost, "/api/v2/user/settings/token/caldav", ``},
				{"/api/v1/user/settings/token/caldav", http.MethodPut, "/api/v1/user/settings/token/caldav", ``},
				{"/api/v2/migration/todoist/migrate", http.MethodPost, "/api/v2/migration/todoist/migrate", `{"code":"x"}`},
				{"/api/v1/migration/todoist/migrate", http.MethodPost, "/api/v1/migration/todoist/migrate", `{"code":"x"}`},
				{"/api/v2/migration/csv/migrate", http.MethodPost, "/api/v2/migration/csv/migrate", `{}`},
				{"/api/v2/migration/vikunja-file/migrate", http.MethodPost, "/api/v2/migration/vikunja-file/migrate", `{}`},
			} {
				t.Run(c.method+" "+c.route, func(t *testing.T) {
					require.True(t, registered[c.method+" "+c.route],
						"the route must be registered, or a 404 proves nothing")
					before := bra914Snapshot(t)
					rec := env.request(c.method, c.path, c.body, &testuser1)
					bra914Refused(t, rec, before, http.StatusNotFound)
				})
			}
		})
	}
}
