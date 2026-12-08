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
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBotFollowsItsOwnersEntitlement is BRA-914 decision 3: a bot's token can
// never do more than its owner may do now. The token is minted once, while the
// owner is in good standing, and the owner's entitlement then changes under it,
// as it would during the token's 90 days.
//
// Mutation claims, each run on 2026-12-08 against refuseBotBeyondItsOwner:
// letting a nil owner entitlement through makes every request in "no
// entitlement" and "past valid_to and grace" succeed; dropping the allowsBots
// check does the same for "moved to Personal"; dropping the WriteRestricted
// branch makes the settings_only write and comment succeed; dropping the call
// from RequireManagedPolicy does all of these at once. Before this change the
// bot's token passed every one of them.
func TestBotFollowsItsOwnersEntitlement(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env, teamRoot := newBotExceptionEnv(t, edition)
			setConfigForTest(t, config.BraznEntitlementGrace, "24h")
			bot := handBotATask(t, env, teamRoot)
			setOwner := func(grant func()) {
				env.revoke(testuser1.ID)
				grant()
			}
			full := func() {
				if edition == entitlement.EditionCollaboration {
					ceiling := 10
					env.grantCollaboration(testuser1.ID, true, &ceiling)
					return
				}
				env.grant(testuser1.ID, edition, true)
			}

			bot.works("full")

			// Kept, never deleted: every row the bot and its work live in is
			// counted across the refusals and the restore.
			before := countBotRows(t)

			setOwner(func() { env.grantWriteAccess(testuser1.ID, edition, settingsOnly()) })
			rec := bot.read()
			assert.Equal(t, http.StatusOK, rec.Code, "settings_only must leave reads: %s", rec.Body.String())
			assert.Contains(t, rec.Body.String(), "by the bot while full")
			rec = bot.write("must not land")
			requireWriteRestricted(t, "a bot's write under settings_only", rec.Code, rec.Body.String())
			rec = bot.comment()
			requireWriteRestricted(t, "a bot's comment under settings_only", rec.Code, rec.Body.String())

			setOwner(func() {})
			bot.refused("no entitlement")

			ended := time.Now().Add(-48 * time.Hour)
			setOwner(func() { env.grantUntil(testuser1.ID, edition, true, &ended) })
			bot.refused("past valid_to and grace")

			setOwner(func() { env.grant(testuser1.ID, entitlement.EditionPersonal, true) })
			bot.refused("moved to Personal")

			inGrace := time.Now().Add(-time.Hour)
			setOwner(func() { env.grantUntil(testuser1.ID, edition, true, &inGrace) })
			bot.works("inside grace")

			// works("inside grace") adds one comment and nothing else.
			before["task_comments"]++
			assert.Equal(t, before, countBotRows(t), "rows changed while the owner lapsed")

			setOwner(full)
			bot.works("restored")
		})
	}
}

// TestBotFollowsItsOwnersAccountStatus: an owner whose account is disabled or
// locked has lost access, so their bot's token is refused, reads included,
// until the account is active again. A pending email confirmation is not lost
// access - an ordinary email change sets it - and the bot keeps working.
//
// Mutation claims, run on 2026-12-08 against refuseBotBeyondItsOwner: making
// the owner status read always answer "not shut out" makes every request in
// "disabled" and "locked" succeed; refusing on any status but active instead
// fails "email confirmation pending".
func TestBotFollowsItsOwnersAccountStatus(t *testing.T) {
	env, teamRoot := newBotExceptionEnv(t, entitlement.EditionTeams)
	bot := handBotATask(t, env, teamRoot)
	setStatus := func(status user.Status) {
		s := db.NewSession()
		defer s.Close()
		require.NoError(t, user.SetUserStatus(s, &testuser1, status))
		require.NoError(t, s.Commit())
	}

	before := countBotRows(t)

	setStatus(user.StatusDisabled)
	bot.refused("disabled")
	setStatus(user.StatusAccountLocked)
	bot.refused("locked")

	assert.Equal(t, before, countBotRows(t), "rows changed while the owner was shut out")

	setStatus(user.StatusEmailConfirmationRequired)
	bot.works("email confirmation pending")
	setStatus(user.StatusActive)
	bot.works("active again")
}

// botProbe is a bot's token, minted while its owner (user1) is in good
// standing, aimed at a task in the bot's own sub-project.
type botProbe struct {
	read, readV1, comment func() *httptest.ResponseRecorder
	write                 func(title string) *httptest.ResponseRecorder
	// works asserts every request succeeds; refused that the gate refuses each.
	works, refused func(state string)
}

// handBotATask lays out step 1's hand-over as user1 and returns the bot's view.
func handBotATask(t *testing.T, env *managedEnv, teamRoot int64) *botProbe {
	t.Helper()

	as := func(method, path, body string) *httptest.ResponseRecorder {
		return env.request(method, path, body, &testuser1)
	}
	bot := createdID(t, as(http.MethodPost, "/api/v2/user/bots",
		fmt.Sprintf(`{"username":%q,"name":"Agent 7"}`, botTestUsername)))
	agents := createdID(t, as(http.MethodPost, "/api/v2/projects",
		fmt.Sprintf(`{"title":"Agents","parent_project_id":%d}`, teamRoot)))
	sub := createdID(t, as(http.MethodPost, "/api/v2/projects",
		fmt.Sprintf(`{"title":"Agent 7 (agent7)","parent_project_id":%d}`, agents)))
	token := mintBotToken(t, env, bot)
	createdID(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", sub),
		fmt.Sprintf(`{"username":%q,"permission":1}`, botTestUsername)))
	task := createdID(t, as(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", sub),
		`{"title":"handed over"}`))

	taskPath := fmt.Sprintf("/api/v2/tasks/%d", task)
	p := &botProbe{
		read: func() *httptest.ResponseRecorder {
			return humaRequest(t, env.e, http.MethodGet, taskPath, "", token, "")
		},
		readV1: func() *httptest.ResponseRecorder {
			return humaRequest(t, env.e, http.MethodGet, fmt.Sprintf("/api/v1/tasks/%d", task), "", token, "")
		},
		write: func(title string) *httptest.ResponseRecorder {
			return humaRequest(t, env.e, http.MethodPatch, taskPath,
				fmt.Sprintf(`{"title":%q}`, title), token, "application/merge-patch+json")
		},
		comment: func() *httptest.ResponseRecorder {
			return humaRequest(t, env.e, http.MethodPost, taskPath+"/comments", `{"comment":"x"}`, token, "")
		},
	}
	p.works = func(state string) {
		t.Helper()
		rec := p.read()
		require.Equal(t, http.StatusOK, rec.Code, "%s: read: %s", state, rec.Body.String())
		rec = p.readV1()
		require.Equal(t, http.StatusOK, rec.Code, "%s: v1 read: %s", state, rec.Body.String())
		rec = p.write("by the bot while " + state)
		require.Equal(t, http.StatusOK, rec.Code, "%s: write: %s", state, rec.Body.String())
		rec = p.comment()
		require.Lessf(t, rec.Code, http.StatusBadRequest, "%s: comment: %s", state, rec.Body.String())
	}
	p.refused = func(state string) {
		t.Helper()
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"read": p.read(), "v1 read": p.readV1(), "write": p.write("must not land"), "comment": p.comment(),
		} {
			t.Run(state+"/"+name, func(t *testing.T) { assertManagedRefusal(t, rec) })
		}
	}
	return p
}

// countBotRows counts every table the bot and its work live in, so a refusal
// that deleted anything shows.
func countBotRows(t *testing.T) map[string]int {
	t.Helper()

	counts := map[string]int{}
	for _, table := range []string{"users", "api_tokens", "projects", "users_projects", "tasks", "task_comments"} {
		counts[table] = countRows(t, table)
	}
	return counts
}
