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

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"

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

// TestBotExceptionHandsWorkToABot is acceptance 6 on both editions, with ONE's
// take-out at the end. Mutation claims: removing either bot registration in
// managed_rules_bots.go, or the bot branch of decideTeamsProjectShare, refuses
// a step here; removing the Collaboration access-revoke registration refuses
// the Collaboration take-out.
func TestBotExceptionHandsWorkToABot(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env, teamRoot := newBotExceptionEnv(t, edition)
			as := func(method, path, body string) *httptest.ResponseRecorder {
				return env.request(method, path, body, &testuser1)
			}

			bot := createdID(t, as(http.MethodPost, "/api/v2/user/bots",
				fmt.Sprintf(`{"username":%q,"name":"Agent 7"}`, botTestUsername)))
			sub := createdID(t, as(http.MethodPost, "/api/v2/projects",
				fmt.Sprintf(`{"title":"Agent 7 (agent7)","parent_project_id":%d}`, teamRoot)))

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
// registration, so decideByEdition refuses for want of a policy. Mutation
// claim: registering bot-create or bot-token for Personal lets the first two
// through and moves the row counts.
func TestBotExceptionRefusedOnPersonal(t *testing.T) {
	env := newManagedEnv(t)
	env.grant(testuser1.ID, entitlement.EditionPersonal, false)
	env.protect(models.ProtectedKindInbox, fixtureInboxProjectID, 0)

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
		{"create a token", http.MethodPost, "/api/v2/tokens", botTokenBody(testuser1.ID), http.StatusForbidden},
		{"create a sub-project", http.MethodPost, "/api/v2/projects",
			fmt.Sprintf(`{"title":"Agent","parent_project_id":%d}`, fixtureInboxProjectID), http.StatusForbidden},
		{"share the Inbox", http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", fixtureInboxProjectID),
			`{"username":"bot-owner-a-assistant","permission":1}`, http.StatusForbidden},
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
