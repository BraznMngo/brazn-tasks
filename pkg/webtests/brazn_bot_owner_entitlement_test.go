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
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"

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
			read := func() *httptest.ResponseRecorder {
				return humaRequest(t, env.e, http.MethodGet, taskPath, "", token, "")
			}
			readV1 := func() *httptest.ResponseRecorder {
				return humaRequest(t, env.e, http.MethodGet, fmt.Sprintf("/api/v1/tasks/%d", task), "", token, "")
			}
			write := func(title string) *httptest.ResponseRecorder {
				return humaRequest(t, env.e, http.MethodPatch, taskPath,
					fmt.Sprintf(`{"title":%q}`, title), token, "application/merge-patch+json")
			}
			comment := func() *httptest.ResponseRecorder {
				return humaRequest(t, env.e, http.MethodPost, taskPath+"/comments", `{"comment":"x"}`, token, "")
			}
			works := func(state string) {
				t.Helper()
				rec := read()
				require.Equal(t, http.StatusOK, rec.Code, "%s: read: %s", state, rec.Body.String())
				rec = readV1()
				require.Equal(t, http.StatusOK, rec.Code, "%s: v1 read: %s", state, rec.Body.String())
				rec = write("by the bot while " + state)
				require.Equal(t, http.StatusOK, rec.Code, "%s: write: %s", state, rec.Body.String())
				rec = comment()
				require.Lessf(t, rec.Code, http.StatusBadRequest, "%s: comment: %s", state, rec.Body.String())
			}
			refused := func(state string) {
				t.Helper()
				for name, rec := range map[string]*httptest.ResponseRecorder{
					"read": read(), "v1 read": readV1(), "write": write("must not land"), "comment": comment(),
				} {
					t.Run(state+"/"+name, func(t *testing.T) { assertManagedRefusal(t, rec) })
				}
			}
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

			works("full")

			// Kept, never deleted: every row the bot and its work live in is
			// counted across the refusals and the restore.
			tables := []string{"users", "api_tokens", "projects", "users_projects", "tasks", "task_comments"}
			before := map[string]int{}
			for _, table := range tables {
				before[table] = countRows(t, table)
			}

			setOwner(func() { env.grantWriteAccess(testuser1.ID, edition, settingsOnly()) })
			rec := read()
			assert.Equal(t, http.StatusOK, rec.Code, "settings_only must leave reads: %s", rec.Body.String())
			assert.Contains(t, rec.Body.String(), "by the bot while full")
			rec = write("must not land")
			requireWriteRestricted(t, "a bot's write under settings_only", rec.Code, rec.Body.String())
			rec = comment()
			requireWriteRestricted(t, "a bot's comment under settings_only", rec.Code, rec.Body.String())

			setOwner(func() {})
			refused("no entitlement")

			ended := time.Now().Add(-48 * time.Hour)
			setOwner(func() { env.grantUntil(testuser1.ID, edition, true, &ended) })
			refused("past valid_to and grace")

			setOwner(func() { env.grant(testuser1.ID, entitlement.EditionPersonal, true) })
			refused("moved to Personal")

			inGrace := time.Now().Add(-time.Hour)
			setOwner(func() { env.grantUntil(testuser1.ID, edition, true, &inGrace) })
			works("inside grace")

			for _, table := range tables {
				// works("inside grace") adds one comment and nothing else.
				want := before[table]
				if table == "task_comments" {
					want++
				}
				assert.Equal(t, want, countRows(t, table), "%s changed while the owner lapsed", table)
			}

			setOwner(full)
			works("restored")
		})
	}
}
