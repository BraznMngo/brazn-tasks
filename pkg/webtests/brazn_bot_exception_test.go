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

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The BRA-914 bot exception, driven the way ONE drives it: the user's own
// session for everything up to the hand-over, then the bot's token alone.

const (
	botTestUsername = "bot-agent7"
	// fixtureForeignBotID is bot 23, owned by user21 in the users fixture.
	fixtureForeignBotID = 23
	// managedUnavailableCode is the gate's own refusal code (routes
	// errCodeManagedUnavailable), written out so a refusal from the gate can be
	// told apart from a handler's 403.
	managedUnavailableCode = 20002
)

// botTokenBody is the token ONE mints for an agent, for the bot `botID`.
func botTokenBody(botID int64) string {
	return fmt.Sprintf(`{"title":"one-agent7","owner_id":%d,"expires_at":"2099-01-01T00:00:00Z",`+
		`"permissions":{"tasks":["read_one","update"],"tasks_comments":["create"]}}`, botID)
}

func createdID(t *testing.T, rec *httptest.ResponseRecorder) int64 {
	t.Helper()

	require.Lessf(t, rec.Code, http.StatusBadRequest, "refused: %s", rec.Body.String())
	var created struct {
		ID int64 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.NotZero(t, created.ID, rec.Body.String())
	return created.ID
}

// assertManagedRefusal pins that the managed gate itself refused, by its code,
// so an upstream 403 for the same request cannot stand in for it.
func assertManagedRefusal(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	var refusal struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &refusal))
	assert.Equal(t, managedUnavailableCode, refusal.Code, rec.Body.String())
}

// newBotExceptionEnv grants user1 the edition and gives them a Team root. The
// Collaboration grant carries a collaborator ceiling only because its
// projection needs one; nothing here adds a team member.
func newBotExceptionEnv(t *testing.T, edition string) (*managedEnv, int64) {
	t.Helper()

	env := newManagedEnv(t)
	if edition == entitlement.EditionCollaboration {
		ceiling := 10
		env.grantCollaboration(testuser1.ID, true, &ceiling)
	} else {
		env.grant(testuser1.ID, edition, true)
	}
	env.protect(models.ProtectedKindInbox, fixtureInboxProjectID, 0)
	teamRoot := env.newProject(&testuser1, "Delivery", 0)
	env.protect(models.ProtectedKindTeamRoot, teamRoot, teamsFixtureTeamID)
	return env, teamRoot
}

// teamRootFromList finds the Team root the way an API client must: the item of
// GET /api/v2/projects whose role is team-root and which has no parent.
// Descendants carry the role too, which is why the parent is part of the test.
func teamRootFromList(t *testing.T, env *managedEnv) int64 {
	t.Helper()

	rec := env.request(http.MethodGet, "/api/v2/projects?per_page=500", "", &testuser1)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var list struct {
		Items []struct {
			ID              int64  `json:"id"`
			ParentProjectID int64  `json:"parent_project_id"`
			Role            string `json:"role"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	var roots []int64
	for _, p := range list.Items {
		if p.Role == string(models.ProtectedKindTeamRoot) && p.ParentProjectID == 0 {
			roots = append(roots, p.ID)
		}
	}
	require.Len(t, roots, 1, rec.Body.String())
	return roots[0]
}

// TestBotExceptionHandsWorkToABot is acceptance 6 on both editions, laid out
// as Sebastian decided on 5 December (Team root > Agents > the agent's
// sub-project), with ONE's take-out at the end. Mutation claims: removing
// either bot registration in managed_rules_bots.go, or the bot branch of
// decideTeamsProjectShare, refuses a step here; removing the Collaboration
// access-revoke registration refuses the Collaboration take-out.
func TestBotExceptionHandsWorkToABot(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env, teamRoot := newBotExceptionEnv(t, edition)
			as := func(method, path, body string) *httptest.ResponseRecorder {
				return env.request(method, path, body, &testuser1)
			}
			require.Equal(t, teamRoot, teamRootFromList(t, env))

			bot := createdID(t, as(http.MethodPost, "/api/v2/user/bots",
				fmt.Sprintf(`{"username":%q,"name":"Agent 7"}`, botTestUsername)))
			agents := createdID(t, as(http.MethodPost, "/api/v2/projects",
				fmt.Sprintf(`{"title":"Agents","parent_project_id":%d}`, teamRoot)))
			sub := createdID(t, as(http.MethodPost, "/api/v2/projects",
				fmt.Sprintf(`{"title":"Agent 7 (agent7)","parent_project_id":%d}`, agents)))

			rec := as(http.MethodPost, "/api/v2/tokens", botTokenBody(bot))
			tokenID := createdID(t, rec)
			var minted struct {
				Token string `json:"token"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &minted))
			require.NotEmpty(t, minted.Token)

			createdID(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", sub),
				fmt.Sprintf(`{"username":%q,"permission":1}`, botTestUsername)))

			task := createdID(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", sub),
				`{"title":"handed over"}`))
			rec = as(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task),
				fmt.Sprintf(`{"user_id":%d}`, bot))
			require.Lessf(t, rec.Code, http.StatusBadRequest, "assigning the bot: %s", rec.Body.String())

			elsewhereProject := env.newProject(&testuser1, "Not the bot's", teamRoot)
			elsewhere := createdID(t, as(http.MethodPost,
				fmt.Sprintf("/api/v2/projects/%d/tasks", elsewhereProject), `{"title":"not shared"}`))

			asBot := func(method, path, body, contentType string) *httptest.ResponseRecorder {
				return humaRequest(t, env.e, method, path, body, minted.Token, contentType)
			}

			rec = asBot(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", task), "", "")
			assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			rec = asBot(http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", task),
				`{"title":"updated by the bot"}`, "application/merge-patch+json")
			assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			rec = asBot(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", task), "", "")
			assert.Contains(t, rec.Body.String(), "updated by the bot")

			rec = asBot(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/comments", task),
				`{"comment":"started"}`, "")
			assert.Lessf(t, rec.Code, http.StatusBadRequest, "commenting: %s", rec.Body.String())

			rec = asBot(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", elsewhere), "", "")
			assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			rec = asBot(http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", elsewhere),
				`{"title":"must not land"}`, "application/merge-patch+json")
			assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

			for _, path := range []string{
				fmt.Sprintf("/api/v2/tokens/%d", tokenID),
				fmt.Sprintf("/api/v2/projects/%d/users/%s", sub, botTestUsername),
				fmt.Sprintf("/api/v2/user/bots/%d", bot),
			} {
				rec = as(http.MethodDelete, path, "")
				assert.Lessf(t, rec.Code, http.StatusBadRequest, "take-out %s: %s", path, rec.Body.String())
			}
		})
	}
}

// TestBotExceptionKeepsToItsLetter covers what the exception does not open on
// Teams. Each refusal is pinned to the gate's code: upstream refuses some of
// these too (another user's bot is ErrBotNotOwned), and would let the others
// through.
func TestBotExceptionKeepsToItsLetter(t *testing.T) {
	env, teamRoot := newBotExceptionEnv(t, entitlement.EditionTeams)
	as := func(method, path, body string) *httptest.ResponseRecorder {
		return env.request(method, path, body, &testuser1)
	}
	bot := createdID(t, as(http.MethodPost, "/api/v2/user/bots",
		fmt.Sprintf(`{"username":%q,"name":"Agent 7"}`, botTestUsername)))
	sub := env.newProject(&testuser1, "Agent 7 (agent7)", teamRoot)

	tokens := countRows(t, "api_tokens")
	for _, c := range []struct{ name, body string }{
		// Upstream gives a token with no owner to the caller.
		{"a token for the user themself, by omission", `{"title":"mine","expires_at":"2099-01-01T00:00:00Z","permissions":{"tasks":["read_one"]}}`},
		{"a token for the user themself, by id", botTokenBody(testuser1.ID)},
		{"a token for another user's bot", botTokenBody(fixtureForeignBotID)},
	} {
		t.Run(c.name, func(t *testing.T) {
			assertManagedRefusal(t, as(http.MethodPost, "/api/v2/tokens", c.body))
		})
	}
	assert.Equal(t, tokens, countRows(t, "api_tokens"), "a refused token was stored")

	shares := countRows(t, "users_projects")
	t.Run("sharing a Team root with the user's own bot", func(t *testing.T) {
		assertManagedRefusal(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", teamRoot),
			fmt.Sprintf(`{"username":%q,"permission":1}`, botTestUsername)))
	})
	t.Run("sharing a sub-project with another user's bot", func(t *testing.T) {
		assertManagedRefusal(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", sub),
			`{"username":"bot-owner-a-assistant","permission":1}`))
	})
	assert.Equal(t, shares, countRows(t, "users_projects"), "a refused share was stored")

	t.Run("the v1 create routes stay disabled", func(t *testing.T) {
		assert.Equal(t, http.StatusNotFound, as(http.MethodPut, "/api/v1/user/bots",
			`{"username":"bot-v1","name":"v1"}`).Code)
		assert.Equal(t, http.StatusNotFound, as(http.MethodPut, "/api/v1/tokens", botTokenBody(bot)).Code)
	})
}

// TestBotExceptionLeavesTopLevelProjectsRefused records what the server
// answers ONE's top-level "Agents" project today on both editions: the
// topology rules were deliberately not widened for it.
func TestBotExceptionLeavesTopLevelProjectsRefused(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env, _ := newBotExceptionEnv(t, edition)
			rec := env.request(http.MethodPost, "/api/v2/projects", `{"title":"Agents"}`, &testuser1)
			assert.JSONEq(t, `{"title":"Forbidden","status":403,"code":20002,`+
				`"detail":"This operation is managed by Brazn and is not available for this account."}`,
				rec.Body.String())
			assert.Equal(t, http.StatusForbidden, rec.Code)
		})
	}
}

// TestBotExceptionRefusedOnPersonal is acceptance 7. Personal has no bot
// registration, so decideByEdition refuses for want of a policy. The token is
// asked for a bot the Personal user really owns (made through the model, since
// the API will not), so decideBotToken would admit it if the rule were
// registered. Mutation claim: registering bot-create or bot-token for Personal
// lets the first or second call through and moves the row counts.
func TestBotExceptionRefusedOnPersonal(t *testing.T) {
	env := newManagedEnv(t)
	env.grant(testuser1.ID, entitlement.EditionPersonal, false)
	env.protect(models.ProtectedKindInbox, fixtureInboxProjectID, 0)

	s := db.NewSession()
	ownBot, err := user.CreateBotUser(s, &user.User{Username: "bot-personal-own", Name: "P"}, &testuser1)
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	counts := func() []int {
		return []int{
			countRows(t, "users"),
			countRows(t, "api_tokens"),
			countRows(t, "projects"),
			countRows(t, "users_projects"),
		}
	}
	before := counts()

	for _, c := range []managedCase{
		{"create a bot", http.MethodPost, "/api/v2/user/bots", `{"username":"bot-personal","name":"P"}`, http.StatusForbidden},
		{"create a token for the user's own bot", http.MethodPost, "/api/v2/tokens", botTokenBody(ownBot.ID), http.StatusForbidden},
		{"create a sub-project", http.MethodPost, "/api/v2/projects",
			fmt.Sprintf(`{"title":"Agent","parent_project_id":%d}`, fixtureInboxProjectID), http.StatusForbidden},
		{"share the Inbox with the user's own bot", http.MethodPost,
			fmt.Sprintf("/api/v2/projects/%d/users", fixtureInboxProjectID),
			`{"username":"bot-personal-own","permission":1}`, http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			assertManagedRefusal(t, env.request(c.method, c.path, c.body, &testuser1))
		})
	}
	assert.Equal(t, before, counts(), "a refused call stored something")
}

// TestBotTokenCannotCreateABotOrAToken gives a bot's token every scope the
// route table holds, written straight to the row because the API grants no
// such token, and shows it is still turned away from both create routes. The
// 401 is upstream's: CollectRoutesForAPITokenUsage leaves the `tokens` and
// `user_*` groups out of that table, so no scope can name them. Mutation claim
// (run on 2026-12-05): deleting that exclusion puts both routes in the table,
// the token authenticates, and the managed gate (no edition on an API token)
// answers 403 instead, failing the status assertions.
func TestBotTokenCannotCreateABotOrAToken(t *testing.T) {
	env, _ := newBotExceptionEnv(t, entitlement.EditionTeams)
	bot := createdID(t, env.request(http.MethodPost, "/api/v2/user/bots",
		fmt.Sprintf(`{"username":%q,"name":"Agent 7"}`, botTestUsername), &testuser1))
	rec := env.request(http.MethodPost, "/api/v2/tokens", botTokenBody(bot), &testuser1)
	tokenID := createdID(t, rec)
	var minted struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &minted))

	everything := models.APIPermissions{}
	for group, routes := range models.GetAPITokenRoutes() {
		for permission := range routes {
			everything[group] = append(everything[group], permission)
		}
	}
	s := db.NewSession()
	_, err := s.ID(tokenID).Cols("permissions").Update(&models.APIToken{APIPermissions: everything})
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	users, tokens := countRows(t, "users"), countRows(t, "api_tokens")

	rec = humaRequest(t, env.e, http.MethodPost, "/api/v2/user/bots",
		`{"username":"bot-made-by-a-bot","name":"B"}`, minted.Token, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	rec = humaRequest(t, env.e, http.MethodPost, "/api/v2/tokens",
		`{"title":"self","expires_at":"2099-01-01T00:00:00Z","permissions":{"tasks":["read_one"]}}`, minted.Token, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())

	assert.Equal(t, users, countRows(t, "users"), "a bot created a bot")
	assert.Equal(t, tokens, countRows(t, "api_tokens"), "a bot created a token")
}

// mintBotToken creates a bot token for `bot` as user1 and returns it.
func mintBotToken(t *testing.T, env *managedEnv, bot int64) string {
	t.Helper()

	rec := env.request(http.MethodPost, "/api/v2/tokens", botTokenBody(bot), &testuser1)
	createdID(t, rec)
	var minted struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &minted))
	require.NotEmpty(t, minted.Token)
	return minted.Token
}

// TestBotsStayApartDespiteInheritedPermissions is Sebastian's isolation
// requirement of 5 December. Vikunja grants a share on a project to every
// descendant of it, and a moved or copied task carries its comments, so two
// agents under one "Agents" parent are one share, move or copy away from
// reaching each other - also when the second agent belongs to a colleague in
// the same team, who is an administrator of everything under the root.
//
// Mutation claims: dropping the no-children check in requireOwnBotOnSubProject
// lets "the Agents parent" through; dropping the other-bot check lets the
// sub-project shares through; dropping requireNoBot in requireManagedParent
// lets the create, duplicate-beneath and move-beneath cases through; dropping
// it in decideTeamsTaskMove lets the three task moves through; dropping it in
// decideTeamsProjectDuplicate lets "a bot's project duplicated"; and excluding
// nothing in the other-bot count refuses the control that re-grants the bot
// its own project.
func TestBotsStayApartDespiteInheritedPermissions(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env, teamRoot := newBotExceptionEnv(t, edition)
			if edition == entitlement.EditionCollaboration {
				env.grantCollaboration(testuser6.ID, false, nil)
			} else {
				env.grant(testuser6.ID, edition, false)
			}
			s := db.NewSession()
			_, err := s.Insert(&models.TeamMember{TeamID: teamsFixtureTeamID, UserID: testuser6.ID})
			require.NoError(t, err)
			_, err = s.Insert(&models.TeamProject{TeamID: teamsFixtureTeamID, ProjectID: teamRoot, Permission: models.PermissionAdmin})
			require.NoError(t, err)
			require.NoError(t, s.Commit())
			s.Close()

			as := func(u *user.User, method, path, body string) *httptest.ResponseRecorder {
				return env.request(method, path, body, u)
			}
			share := func(u *user.User, project int64, username string) *httptest.ResponseRecorder {
				return as(u, http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", project),
					fmt.Sprintf(`{"username":%q,"permission":1}`, username))
			}
			newTask := func(project int64) int64 {
				return createdID(t, as(&testuser1, http.MethodPost,
					fmt.Sprintf("/api/v2/projects/%d/tasks", project), `{"title":"work"}`))
			}
			tasksIn := func(project int64) int64 {
				s := db.NewSession()
				defer s.Close()
				n, err := s.Where("project_id = ?", project).Count(&models.Task{})
				require.NoError(t, err)
				return n
			}

			// user1 owns bots A and B; user6, a colleague in the same team, owns C.
			botA := createdID(t, as(&testuser1, http.MethodPost, "/api/v2/user/bots", `{"username":"bot-a","name":"A"}`))
			createdID(t, as(&testuser1, http.MethodPost, "/api/v2/user/bots", `{"username":"bot-b","name":"B"}`))
			createdID(t, as(&testuser6, http.MethodPost, "/api/v2/user/bots", `{"username":"bot-c","name":"C"}`))
			agents := env.newProject(&testuser1, "Agents", teamRoot)
			subA := env.newProject(&testuser1, "A (a)", agents)
			subB := env.newProject(&testuser1, "B (b)", agents)
			subC := createdID(t, as(&testuser6, http.MethodPost, "/api/v2/projects",
				fmt.Sprintf(`{"title":"C (c)","parent_project_id":%d}`, agents)))
			createdID(t, share(&testuser1, subA, "bot-a"))
			createdID(t, share(&testuser1, subB, "bot-b"))
			createdID(t, share(&testuser6, subC, "bot-c"))
			taskA, taskB := newTask(subA), newTask(subB)
			stray := env.newProject(&testuser1, "Loose", teamRoot)

			patchTask := func(u *user.User, task, project int64) *httptest.ResponseRecorder {
				return humaRequest(t, env.e, http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", task),
					fmt.Sprintf(`{"project_id":%d}`, project), env.tokenFor(u), "application/merge-patch+json")
			}

			shares, projects := countRows(t, "users_projects"), countRows(t, "projects")
			inA, inC := tasksIn(subA), tasksIn(subC)
			for _, c := range []struct {
				name string
				rec  func() *httptest.ResponseRecorder
			}{
				{"the Agents parent", func() *httptest.ResponseRecorder { return share(&testuser1, agents, "bot-a") }},
				{"the Agents parent, by the colleague", func() *httptest.ResponseRecorder {
					return share(&testuser6, agents, "bot-c")
				}},
				{"another bot's sub-project", func() *httptest.ResponseRecorder { return share(&testuser1, subB, "bot-a") }},
				{"a colleague's bot's sub-project", func() *httptest.ResponseRecorder { return share(&testuser1, subC, "bot-a") }},
				{"my bot's sub-project, to the colleague's bot", func() *httptest.ResponseRecorder {
					return share(&testuser6, subA, "bot-c")
				}},
				{"a project created beneath a bot's", func() *httptest.ResponseRecorder {
					return as(&testuser1, http.MethodPost, "/api/v2/projects",
						fmt.Sprintf(`{"title":"nested","parent_project_id":%d}`, subA))
				}},
				{"a project duplicated beneath a bot's", func() *httptest.ResponseRecorder {
					return as(&testuser1, http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", stray),
						fmt.Sprintf(`{"parent_project_id":%d}`, subA))
				}},
				{"a bot's project duplicated", func() *httptest.ResponseRecorder {
					return as(&testuser1, http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", subB),
						fmt.Sprintf(`{"parent_project_id":%d}`, teamRoot))
				}},
				{"another bot's project moved beneath a bot's", func() *httptest.ResponseRecorder {
					return as(&testuser1, http.MethodPut, fmt.Sprintf("/api/v2/projects/%d", subB),
						fmt.Sprintf(`{"title":"B (b)","parent_project_id":%d}`, subA))
				}},
				{"the colleague's bot's project moved beneath mine (v1)", func() *httptest.ResponseRecorder {
					return as(&testuser6, http.MethodPost, fmt.Sprintf("/api/v1/projects/%d", subC),
						fmt.Sprintf(`{"title":"C (c)","parent_project_id":%d}`, subA))
				}},
				{"B's task moved into A's project (v2 PATCH)", func() *httptest.ResponseRecorder {
					return patchTask(&testuser1, taskB, subA)
				}},
				{"B's task moved into A's project (v1 update)", func() *httptest.ResponseRecorder {
					return as(&testuser1, http.MethodPost, fmt.Sprintf("/api/v1/tasks/%d", taskB),
						fmt.Sprintf(`{"id":%d,"title":"work","project_id":%d}`, taskB, subA))
				}},
				{"B's task moved into A's project (v2 bulk)", func() *httptest.ResponseRecorder {
					return as(&testuser1, http.MethodPut, "/api/v2/tasks/bulk",
						fmt.Sprintf(`{"task_ids":[%d],"fields":["project_id"],"values":{"project_id":%d}}`, taskB, subA))
				}},
				{"A's task moved by the colleague into C's project", func() *httptest.ResponseRecorder {
					return patchTask(&testuser6, taskA, subC)
				}},
			} {
				t.Run(c.name, func(t *testing.T) {
					assertManagedRefusal(t, c.rec())
				})
			}
			assert.Equal(t, shares, countRows(t, "users_projects"), "a refused share was stored")
			assert.Equal(t, projects, countRows(t, "projects"), "a refused project was stored")
			assert.Equal(t, inA, tasksIn(subA), "a task was moved into bot A's project")
			assert.Equal(t, inC, tasksIn(subC), "a task was moved into bot C's project")

			t.Run("controls: own re-grant, a new agent under Agents, a task taken back out", func(t *testing.T) {
				rec := as(&testuser1, http.MethodPut, fmt.Sprintf("/api/v2/projects/%d/users/bot-a", subA), `{"permission":2}`)
				assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				rec = as(&testuser1, http.MethodPost, "/api/v2/projects",
					fmt.Sprintf(`{"title":"D (d)","parent_project_id":%d}`, agents))
				assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				rec = patchTask(&testuser1, newTask(subA), stray)
				assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
			})

			t.Run("bot A's token reaches nothing of B's", func(t *testing.T) {
				token := mintBotToken(t, env, botA)
				rec := humaRequest(t, env.e, http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", taskB), "", token, "")
				assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			})
		})
	}
}

// TestCollaborationOwnersRemoveOrdinaryShares is Sebastian's decision 2 of
// 5 December: on Collaboration an owner withdraws a person, a team and a link
// exactly as on Teams, and a protected root still keeps its team. Mutation
// claim: removing the Collaboration access-revoke registration in
// managed_rules_core.go refuses all three removals.
func TestCollaborationOwnersRemoveOrdinaryShares(t *testing.T) {
	env, teamRoot := newBotExceptionEnv(t, entitlement.EditionCollaboration)
	sub := env.newProject(&testuser1, "Shared work", teamRoot)

	s := db.NewSession()
	_, err := s.Insert(&models.ProjectUser{ProjectID: sub, UserID: testuser6.ID, Permission: models.PermissionRead})
	require.NoError(t, err)
	_, err = s.Insert(&models.TeamProject{ProjectID: sub, TeamID: teamsFixtureTeamID, Permission: models.PermissionRead})
	require.NoError(t, err)
	_, err = s.Insert(&models.TeamProject{ProjectID: teamRoot, TeamID: teamsFixtureTeamID, Permission: models.PermissionAdmin})
	require.NoError(t, err)
	link := &models.LinkSharing{ProjectID: sub, Hash: "bra914collaborationlinkshare", SharedByID: testuser1.ID}
	_, err = s.Insert(link)
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	for _, path := range []string{
		fmt.Sprintf("/api/v2/projects/%d/users/%s", sub, testuser6.Username),
		fmt.Sprintf("/api/v2/projects/%d/teams/%d", sub, teamsFixtureTeamID),
		fmt.Sprintf("/api/v2/projects/%d/shares/%d", sub, link.ID),
	} {
		rec := env.request(http.MethodDelete, path, "", &testuser1)
		assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s: %s", path, rec.Body.String())
	}

	assertManagedRefusal(t, env.request(http.MethodDelete,
		fmt.Sprintf("/api/v2/projects/%d/teams/%d", teamRoot, teamsFixtureTeamID), "", &testuser1))
}

// TestBotWorkNeverReachesAnotherBot is the re-review's B1 and N2 (5 December).
// Work leaves a bot's reach in two ordinary ways - its task is taken out of the
// bot's project, or the bot's share on the project is removed - and a share
// must not then hand that work to another bot. Mutation claims: dropping the
// holdsAnotherBotsWork call in requireOwnBotOnSubProject lets both of the
// re-review's paths through and every per-kind case; dropping one entry of its
// list lets that kind's case through; dropping the Team-root check lets "a
// leaf beneath the Public root" through; dropping requireBotsBeneathTeamRoot
// lets both Public moves through; dropping either subscription entry lets its
// case through ("a task B was unassigned from, taken out" for the task one);
// dropping the work check in decideTeamsProjectDuplicate lets
// "a project holding B's work duplicated" through.
func TestBotWorkNeverReachesAnotherBot(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env, teamRoot := newBotExceptionEnv(t, edition)
			as := func(method, path, body string) *httptest.ResponseRecorder {
				return env.request(method, path, body, &testuser1)
			}
			share := func(project int64, username string) *httptest.ResponseRecorder {
				return as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", project),
					fmt.Sprintf(`{"username":%q,"permission":1}`, username))
			}
			newTask := func(project int64) int64 {
				return createdID(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", project), `{"title":"work"}`))
			}

			botA := createdID(t, as(http.MethodPost, "/api/v2/user/bots", `{"username":"bot-a","name":"A"}`))
			botB := createdID(t, as(http.MethodPost, "/api/v2/user/bots", `{"username":"bot-b","name":"B"}`))
			agents := env.newProject(&testuser1, "Agents", teamRoot)
			subA := env.newProject(&testuser1, "A (a)", agents)
			subB := env.newProject(&testuser1, "B (b)", agents)
			createdID(t, share(subA, "bot-a"))
			createdID(t, share(subB, "bot-b"))
			tokenA, tokenB := mintBotToken(t, env, botA), mintBotToken(t, env, botB)

			// B's work, made the way ONE makes it: assigned to B, commented by B.
			taskB := newTask(subB)
			rec := as(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", taskB), fmt.Sprintf(`{"user_id":%d}`, botB))
			require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
			rec = humaRequest(t, env.e, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/comments", taskB),
				`{"comment":"B's findings"}`, tokenB, "")
			require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())

			t.Run("taken out of B's project, then shared with A", func(t *testing.T) {
				leaf := env.newProject(&testuser1, "Handed on", agents)
				rec := humaRequest(t, env.e, http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", taskB),
					fmt.Sprintf(`{"project_id":%d}`, leaf), env.tokenFor(&testuser1), "application/merge-patch+json")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assertManagedRefusal(t, share(leaf, "bot-a"))
				rec = humaRequest(t, env.e, http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", taskB), "", tokenA, "")
				assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			})

			t.Run("B's project unshared, then shared with A", func(t *testing.T) {
				reused := env.newProject(&testuser1, "B again (b)", agents)
				createdID(t, share(reused, "bot-b"))
				task := newTask(reused)
				rec := as(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task), fmt.Sprintf(`{"user_id":%d}`, botB))
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				rec = as(http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/users/bot-b", reused), "")
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				assertManagedRefusal(t, share(reused, "bot-a"))

				t.Run("control: B may have its own project back", func(t *testing.T) {
					rec := share(reused, "bot-b")
					assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				})
			})

			insert := func(bean interface{}) {
				s := db.NewSession()
				defer s.Close()
				_, err := s.Insert(bean)
				require.NoError(t, err)
				require.NoError(t, s.Commit())
			}

			// One leaf per kind of work, each holding nothing else of B's, so
			// each entry of holdsAnotherBotsWork is the only thing refusing.
			bLabel := &models.Label{Title: "B's label", CreatedByID: botB}
			for _, c := range []struct {
				name string
				mark func(leaf, task int64)
			}{
				{"a task B created", func(_, task int64) {
					s := db.NewSession()
					defer s.Close()
					_, err := s.ID(task).Cols("created_by_id").Update(&models.Task{CreatedByID: botB})
					require.NoError(t, err)
					require.NoError(t, s.Commit())
				}},
				{"a task assigned to B", func(_, task int64) {
					s := db.NewSession()
					defer s.Close()
					_, err := s.Insert(&models.TaskAssginee{TaskID: task, UserID: botB})
					require.NoError(t, err)
					require.NoError(t, s.Commit())
				}},
				{"a comment B wrote", func(_, task int64) {
					s := db.NewSession()
					defer s.Close()
					_, err := s.Insert(&models.TaskComment{TaskID: task, AuthorID: botB, Comment: "B"})
					require.NoError(t, err)
					require.NoError(t, s.Commit())
				}},
				{"an attachment B uploaded", func(_, task int64) {
					s := db.NewSession()
					defer s.Close()
					_, err := s.Insert(&models.TaskAttachment{TaskID: task, CreatedByID: botB})
					require.NoError(t, err)
					require.NoError(t, s.Commit())
				}},
				{"a label B made", func(_, task int64) {
					s := db.NewSession()
					defer s.Close()
					if bLabel.ID == 0 {
						_, err := s.Insert(bLabel)
						require.NoError(t, err)
					}
					_, err := s.Insert(&models.LabelTask{TaskID: task, LabelID: bLabel.ID})
					require.NoError(t, err)
					require.NoError(t, s.Commit())
				}},
				{"a reaction B left on the task", func(_, task int64) {
					insert(&models.Reaction{UserID: botB, EntityID: task, EntityKind: models.ReactionKindTask, Value: "B"})
				}},
				{"a reaction B left on a comment", func(_, task int64) {
					comment := &models.TaskComment{TaskID: task, AuthorID: testuser1.ID, Comment: "mine"}
					insert(comment)
					insert(&models.Reaction{UserID: botB, EntityID: comment.ID, EntityKind: models.ReactionKindComment, Value: "B"})
				}},
				{"a relation B made", func(leaf, task int64) {
					insert(&models.TaskRelation{TaskID: task, OtherTaskID: newTask(leaf),
						RelationKind: models.RelationKindRelated, CreatedByID: botB})
				}},
				{"a reminder B set", func(_, task int64) {
					insert(&models.TaskReminder{TaskID: task, Reminder: time.Now(), CreatedByID: botB})
				}},
				{"a time entry B logged", func(_, task int64) {
					insert(&models.TimeEntry{UserID: botB, TaskID: task, StartTime: time.Now()})
				}},
				{"a kanban bucket B made", func(leaf, _ int64) {
					s := db.NewSession()
					view := &models.ProjectView{}
					has, err := s.Where("project_id = ?", leaf).Get(view)
					s.Close()
					require.NoError(t, err)
					require.True(t, has, "a new project has views")
					insert(&models.Bucket{ProjectViewID: view.ID, Title: "B", CreatedByID: botB})
				}},
			} {
				t.Run("a leaf holding "+c.name, func(t *testing.T) {
					leaf := env.newProject(&testuser1, c.name, agents)
					c.mark(leaf, newTask(leaf))
					assertManagedRefusal(t, share(leaf, "bot-a"))
				})
			}

			public := env.newProject(&testuser1, "Public", 0)
			env.protect(models.ProtectedKindPublicRoot, public, 0)
			t.Run("a leaf beneath the Public root", func(t *testing.T) {
				assertManagedRefusal(t, share(env.newProject(&testuser1, "Out in the open", public), "bot-a"))
			})

			moveProject := func(project, parent int64, title string) *httptest.ResponseRecorder {
				return as(http.MethodPut, fmt.Sprintf("/api/v2/projects/%d", project),
					fmt.Sprintf(`{"title":%q,"parent_project_id":%d}`, title, parent))
			}
			t.Run("B's project moved beneath the Public root", func(t *testing.T) {
				assertManagedRefusal(t, moveProject(subB, public, "B (b)"))
			})
			t.Run("Agents moved beneath the Public root", func(t *testing.T) {
				assertManagedRefusal(t, moveProject(agents, public, "Agents"))
			})
			t.Run("control: Agents still moves within the Team root", func(t *testing.T) {
				folder := env.newProject(&testuser1, "Folder", teamRoot)
				rec := moveProject(agents, folder, "Agents")
				assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
			})

			// Attribution lost on the way: B assigned, then unassigned, and the
			// task taken out. Only B's subscription is left on it. (Duplicating
			// the task is refused outright; see TestBotWorkIsNotCopiedByTaskDuplicate.)
			t.Run("a task B was unassigned from, taken out", func(t *testing.T) {
				task := newTask(subB)
				rec := as(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task), fmt.Sprintf(`{"user_id":%d}`, botB))
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				rec = as(http.MethodDelete, fmt.Sprintf("/api/v2/tasks/%d/assignees/%d", task, botB), "")
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				leaf := env.newProject(&testuser1, "Unassigned out", agents)
				rec = humaRequest(t, env.e, http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", task),
					fmt.Sprintf(`{"project_id":%d}`, leaf), env.tokenFor(&testuser1), "application/merge-patch+json")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assertManagedRefusal(t, share(leaf, "bot-a"))
			})

			t.Run("a project holding B's work duplicated", func(t *testing.T) {
				task := newTask(subB)
				rec := as(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task), fmt.Sprintf(`{"user_id":%d}`, botB))
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				leaf := env.newProject(&testuser1, "Holding B's", agents)
				rec = humaRequest(t, env.e, http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", task),
					fmt.Sprintf(`{"project_id":%d}`, leaf), env.tokenFor(&testuser1), "application/merge-patch+json")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assertManagedRefusal(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", leaf),
					fmt.Sprintf(`{"parent_project_id":%d}`, agents)))
			})

			t.Run("a leaf B subscribed to", func(t *testing.T) {
				leaf := env.newProject(&testuser1, "Watched by B", agents)
				s := db.NewSession()
				_, err := s.Insert(&models.Subscription{EntityType: models.SubscriptionEntityProject, EntityID: leaf, UserID: botB})
				require.NoError(t, err)
				require.NoError(t, s.Commit())
				s.Close()
				assertManagedRefusal(t, share(leaf, "bot-a"))
			})

			// The accepted residual: ONE's take-out deletes the bot, and its
			// comments and assignments go with it.
			t.Run("control: once B is deleted, its old project may go to A", func(t *testing.T) {
				task := newTask(subB)
				rec := as(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task), fmt.Sprintf(`{"user_id":%d}`, botB))
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				rec = humaRequest(t, env.e, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/comments", task),
					`{"comment":"B's last words"}`, tokenB, "")
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				rec = as(http.MethodDelete, fmt.Sprintf("/api/v2/user/bots/%d", botB), "")
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
				rec = share(subB, "bot-a")
				assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
			})
		})
	}
}

// TestBotsReceiveNoNotifications pins the reverse direction of B1. Assigning a
// bot subscribes it to the task, and neither unsharing nor moving the task
// removes that subscription, while the comment listener notifies subscribers
// without asking whether they can still read the task. What stops a bot hearing
// about a task it has lost is upstream's user.User.ShouldNotify, which refuses
// every bot before notifications.Notify stores or mails anything. The webtests
// fake Notify ahead of that call, so this asserts the two pieces the real path
// uses: the subscriber the listener would iterate, as it loads it, and that
// subscriber's ShouldNotify. Mutation claim: deleting the IsBot branch of
// ShouldNotify fails the last assertion.
func TestBotsReceiveNoNotifications(t *testing.T) {
	env, teamRoot := newBotExceptionEnv(t, entitlement.EditionTeams)
	bot := createdID(t, env.request(http.MethodPost, "/api/v2/user/bots", `{"username":"bot-a","name":"A"}`, &testuser1))
	sub := env.newProject(&testuser1, "A (a)", teamRoot)
	createdID(t, env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", sub),
		`{"username":"bot-a","permission":1}`, &testuser1))
	task := createdID(t, env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", sub), `{"title":"work"}`, &testuser1))
	rec := env.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task), fmt.Sprintf(`{"user_id":%d}`, bot), &testuser1)
	require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
	rec = env.request(http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/users/bot-a", sub), "", &testuser1)
	require.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())

	s := db.NewSession()
	defer s.Close()
	subscribers, err := models.GetSubscriptionsForEntity(s, models.SubscriptionEntityTask, task)
	require.NoError(t, err)
	var botSubscriber *user.User
	for _, subscriber := range subscribers {
		if subscriber.UserID == bot {
			botSubscriber = subscriber.User
		}
	}
	require.NotNil(t, botSubscriber, "the bot is no longer subscribed, so this test no longer reaches the guard")
	should, err := botSubscriber.ShouldNotify(s)
	require.NoError(t, err)
	assert.False(t, should, "a bot that lost the task would be notified of its comments")
}

// TestBotLabelStaysOffAnotherBotsTasks covers the one way a bot's work reaches
// a project after that project was shared: the owner attaching a label the
// other bot made, on any of the four label routes. Labels the owner made, and a
// bot's label on its own bot's or an unshared task, attach as ever. Mutation
// claim: dropping the refusal in decideLabelAttach lets all four through.
func TestBotLabelStaysOffAnotherBotsTasks(t *testing.T) {
	env, teamRoot := newBotExceptionEnv(t, entitlement.EditionTeams)
	as := func(method, path, body string) *httptest.ResponseRecorder {
		return env.request(method, path, body, &testuser1)
	}
	createdID(t, as(http.MethodPost, "/api/v2/user/bots", `{"username":"bot-a","name":"A"}`))
	botB := createdID(t, as(http.MethodPost, "/api/v2/user/bots", `{"username":"bot-b","name":"B"}`))
	subA := env.newProject(&testuser1, "A (a)", teamRoot)
	subB := env.newProject(&testuser1, "B (b)", teamRoot)
	loose := env.newProject(&testuser1, "Loose", teamRoot)
	for project, bot := range map[int64]string{subA: "bot-a", subB: "bot-b"} {
		createdID(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", project),
			fmt.Sprintf(`{"username":%q,"permission":1}`, bot)))
	}
	newTask := func(project int64) int64 {
		return createdID(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", project), `{"title":"work"}`))
	}
	taskA := newTask(subA)

	s := db.NewSession()
	bLabel := &models.Label{Title: "B's label", CreatedByID: botB}
	ownLabel := &models.Label{Title: "my label", CreatedByID: testuser1.ID}
	_, err := s.Insert(bLabel)
	require.NoError(t, err)
	_, err = s.Insert(ownLabel)
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	attached := countRows(t, "label_tasks")
	for _, c := range []struct{ name, method, path, body string }{
		{"v1", http.MethodPut, "/api/v1/tasks/%d/labels", `{"label_id":%d}`},
		{"v1 bulk", http.MethodPost, "/api/v1/tasks/%d/labels/bulk", `{"labels":[{"id":%d}]}`},
		{"v2", http.MethodPost, "/api/v2/tasks/%d/labels", `{"label_id":%d}`},
		{"v2 bulk", http.MethodPut, "/api/v2/tasks/%d/labels/bulk", `{"labels":[{"id":%d}]}`},
	} {
		t.Run("B's label on A's task ("+c.name+")", func(t *testing.T) {
			assertManagedRefusal(t, as(c.method, fmt.Sprintf(c.path, taskA), fmt.Sprintf(c.body, bLabel.ID)))
		})
	}
	assert.Equal(t, attached, countRows(t, "label_tasks"), "a refused label was attached")

	for _, c := range []struct {
		name        string
		task, label int64
	}{
		{"my label on A's task", taskA, ownLabel.ID},
		{"B's label on B's task", newTask(subB), bLabel.ID},
		{"B's label on an unshared task", newTask(loose), bLabel.ID},
	} {
		t.Run("control: "+c.name, func(t *testing.T) {
			rec := as(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/labels", c.task), fmt.Sprintf(`{"label_id":%d}`, c.label))
			assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
		})
	}
}

// TestBotWorkIsNotCopiedByTaskDuplicate is the final re-review's B1': a task
// copy is made in the duplicator's name, creator and attachments both, so a
// copy of a bot's task would carry its work to another bot unmarked. Every
// other task duplicates as before, for every kind of caller. Mutation claims:
// dropping the requireNoBot call in decideTaskDuplicate lets "a task in B's
// project" through; dropping the taskHoldsBotWork check lets "a task holding
// B's upload" through.
func TestBotWorkIsNotCopiedByTaskDuplicate(t *testing.T) {
	env, teamRoot := newBotExceptionEnv(t, entitlement.EditionTeams)
	env.grant(testuser2.ID, entitlement.EditionPersonal, false)
	as := func(u *user.User, method, path, body string) *httptest.ResponseRecorder {
		return env.request(method, path, body, u)
	}
	newTask := func(u *user.User, project int64) int64 {
		return createdID(t, as(u, http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", project), `{"title":"work"}`))
	}
	botB := createdID(t, as(&testuser1, http.MethodPost, "/api/v2/user/bots", `{"username":"bot-b","name":"B"}`))
	subB := env.newProject(&testuser1, "B (b)", teamRoot)
	createdID(t, as(&testuser1, http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", subB), `{"username":"bot-b","permission":1}`))
	loose := env.newProject(&testuser1, "Loose", teamRoot)

	inB := newTask(&testuser1, subB)
	uploaded := newTask(&testuser1, loose)
	s := db.NewSession()
	_, err := s.Insert(&models.TaskAttachment{TaskID: uploaded, CreatedByID: botB})
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	tasks := countRows(t, "tasks")
	for _, c := range []struct {
		name string
		task int64
	}{{"a task in B's project", inB}, {"a task holding B's upload", uploaded}} {
		t.Run(c.name+" (v1)", func(t *testing.T) {
			assertManagedRefusal(t, as(&testuser1, http.MethodPut, fmt.Sprintf("/api/v1/tasks/%d/duplicate", c.task), "{}"))
		})
		t.Run(c.name+" (v2)", func(t *testing.T) {
			assertManagedRefusal(t, as(&testuser1, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/duplicate", c.task), "{}"))
		})
	}
	assert.Equal(t, tasks, countRows(t, "tasks"), "a refused duplicate was stored")

	duplicated := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		assert.Lessf(t, rec.Code, http.StatusBadRequest, "%s", rec.Body.String())
	}
	t.Run("control: an ordinary task on Teams, v1 and v2", func(t *testing.T) {
		task := newTask(&testuser1, loose)
		duplicated(t, as(&testuser1, http.MethodPut, fmt.Sprintf("/api/v1/tasks/%d/duplicate", task), "{}"))
		duplicated(t, as(&testuser1, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/duplicate", task), "{}"))
	})
	t.Run("control: Personal", func(t *testing.T) {
		task := newTask(&testuser2, env.newProject(&testuser2, "Mine", 0))
		duplicated(t, as(&testuser2, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/duplicate", task), "{}"))
	})
	t.Run("control: no entitlement", func(t *testing.T) {
		task := newTask(&testuser6, env.newProject(&testuser6, "Mine", 0))
		duplicated(t, as(&testuser6, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/duplicate", task), "{}"))
	})
	t.Run("control: a human's API token", func(t *testing.T) {
		everything := models.APIPermissions{}
		for group, routes := range models.GetAPITokenRoutes() {
			for permission := range routes {
				everything[group] = append(everything[group], permission)
			}
		}
		token := &models.APIToken{Title: "mine", APIPermissions: everything, ExpiresAt: time.Now().Add(time.Hour)}
		s := db.NewSession()
		require.NoError(t, token.Create(s, &testuser1))
		require.NoError(t, s.Commit())
		s.Close()
		task := newTask(&testuser1, loose)
		duplicated(t, humaRequest(t, env.e, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/duplicate", task), "{}", token.Token, ""))
	})

	// What does not exist is the handler's to answer (N1), not the gate's.
	t.Run("a task that does not exist answers 404", func(t *testing.T) {
		rec := as(&testuser1, http.MethodPost, "/api/v2/tasks/999999/duplicate", "{}")
		assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	})
	t.Run("a label that does not exist answers 404", func(t *testing.T) {
		rec := as(&testuser1, http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/labels", newTask(&testuser1, loose)), `{"label_id":999999}`)
		assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	})
}
