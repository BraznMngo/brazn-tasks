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

// BRA-914 step 1, written from Sebastian's decisions of 5 Dec 2026 before
// reading the implementation:
//
//  1. "Agents can live beneath the authorized Team root or, in Collaboration,
//     the user's own project root. Keep the existing topology rules and
//     ensure isolation between bots despite inherited permissions."
//  2. "Please fix normal unsharing for project owners in Collaboration as
//     well, consistent with Teams."
//
// Vikunja projects INHERIT access: a user given a project reaches every
// project beneath it. Every isolation case below is a way of putting one bot's
// work beneath another bot's grant, or of granting a bot something above
// another bot's work, and each asserts the OUTCOME - what each bot's own token
// can read - rather than which call refused, so it holds whichever mechanism
// the implementation picks.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bra914CommercialTeam is the commercial team id the provisioning operation is
// called with. Only its stability matters.
const bra914CommercialTeam = "team_bra914"

// bra914OrgEnv is a managed instance whose topology was built by the real
// provisioning operation (create_team_roots) for testuser1 on the edition
// under test: a primary team "Team" administered by testuser1, its Team root,
// and the organization's Public root. testuser6 holds the same edition and is
// NOT a member unless a test joins them.
type bra914OrgEnv struct {
	*bra914Env
	publicRoot int64
	teamID     int64
}

func newBRA914OrgEnv(t *testing.T, edition string) *bra914OrgEnv {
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
	default:
		t.Fatalf("unsupported edition %q", edition)
	}
	env.protect(models.ProtectedKindInbox, fixtureInboxProjectID, 0)

	root, err := models.ProvisionTeamRoots(context.Background(),
		fmt.Sprintf("%d", testuser1.ID), managedTestOrganization, bra914CommercialTeam)
	require.NoError(t, err)

	s := db.NewSession()
	public := &models.ProtectedEntity{}
	has, err := s.Where("kind = ? AND organization_id = ?",
		string(models.ProtectedKindPublicRoot), managedTestOrganization).Get(public)
	s.Close()
	require.NoError(t, err)
	require.True(t, has, "create_team_roots must provision a Public root")

	return &bra914OrgEnv{
		bra914Env:  &bra914Env{managedEnv: env, edition: edition, teamRoot: root.ProjectID},
		publicRoot: public.ProjectID,
		teamID:     root.TeamID,
	}
}

// discoverRoot finds the root "Agents" belongs under the way the dev reports
// ONE will (second-hand, 5 Dec): the user's GET /api/v2/projects item with
// role "team-root" and no parent. It asserts there is exactly one and that it
// is the root provisioning made, so the consumer test cannot silently pick
// the Public root or a stray project.
func (org *bra914OrgEnv) discoverRoot(t *testing.T) int64 {
	t.Helper()

	rec := org.request(http.MethodGet, "/api/v2/projects?per_page=500", "", &testuser1)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var list struct {
		Items []struct {
			ID       int64  `json:"id"`
			ParentID int64  `json:"parent_project_id"`
			Role     string `json:"role"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	var roots []int64
	for _, p := range list.Items {
		if p.Role == "team-root" && p.ParentID == 0 {
			roots = append(roots, p.ID)
		}
	}
	require.Equal(t, []int64{org.teamRoot}, roots,
		"exactly the provisioned root must answer role team-root with no parent: %s", rec.Body.String())
	return roots[0]
}

// joinTeam makes testuser6 a member of testuser1's provisioned team the way
// the commercial service does when an invitation is accepted.
func (org *bra914OrgEnv) joinTeam() {
	org.t.Helper()

	require.NoError(org.t, models.JoinProvisionedTeam(context.Background(),
		fmt.Sprintf("%d", testuser6.ID), managedTestOrganization, bra914CommercialTeam))
}

// bra914WideScopes is deliberately wider than ONE's token. A narrow token
// answers 401 on a project or comment read because of its scope, and a 401
// there would be an unrelated guard standing in for isolation (CLAUDE.md §4).
// With these scopes every 403 below is the project permission and nothing
// else. A user may choose any valid scope for their bot's token.
var bra914WideScopes = models.APIPermissions{
	"projects":             {"read_one", "read_all", "update"},
	"tasks":                {"read_one", "read_all", "update"},
	"tasks_comments":       {"read_all", "create"},
	"projects_views_tasks": {"read_all"},
	"notifications":        {"read_all"},
	"reactions":            {"read_all"},
}

// bra914Agent is one bot at work: its owner, its token, its sub-project under
// "Agents", one task there, and a marker every title and comment of its work
// carries, so a leak is found by text anywhere in a response.
type bra914Agent struct {
	owner   *user.User
	bot     *user.User
	token   string
	project int64
	task    int64
	marker  string
}

// bra914Agents is the isolation fixture: "Agents" beneath the provisioned Team
// root, bot Alpha and bot Bravo of testuser1 each on its own sub-project, a
// task and a comment in each, a task directly in "Agents", and an ordinary
// team project ("Delivery") beside "Agents" with a task of its own.
type bra914Agents struct {
	*bra914OrgEnv
	agents      int64
	neutral     int64
	agentsTask  int64
	neutralTask int64
	bots        []*bra914Agent
}

func newBRA914Agents(t *testing.T, edition string) *bra914Agents {
	t.Helper()

	org := newBRA914OrgEnv(t, edition)
	a := &bra914Agents{bra914OrgEnv: org}
	a.agents = org.newProject(&testuser1, "Agents", org.teamRoot)
	a.neutral = org.newProject(&testuser1, "Delivery", org.teamRoot)
	a.agentsTask = a.userTask(&testuser1, a.agents, "agents-folder-task")
	a.neutralTask = a.userTask(&testuser1, a.neutral, "delivery-work")
	a.addAgent(&testuser1, "alpha")
	a.addAgent(&testuser1, "bravo")
	return a
}

// addAgent gives `owner` a bot named after `marker` with its own sub-project
// under "Agents", shared with it alone, a wide-scoped token, a task and a
// comment the bot wrote. Set up through the model: what these tests are about
// is what happens AFTER a legitimate setup.
func (a *bra914Agents) addAgent(owner *user.User, marker string) *bra914Agent {
	a.t.Helper()

	bot := a.bra914Bot(owner, "bot-agent-"+marker)
	project := a.newProject(owner, marker+" (agent-"+marker+")", a.agents)
	a.bra914Share(project, bot.ID)
	token := a.wideToken(owner, bot.ID)
	agent := &bra914Agent{owner: owner, bot: bot, token: token, project: project, marker: marker}
	agent.task = a.userTask(owner, project, marker+"-secret")

	rec := a.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/comments", agent.task),
		fmt.Sprintf(`{"comment":"%s-comment"}`, marker), token, "")
	require.Equalf(a.t, http.StatusCreated, rec.Code, "setup: %s comments on its task: %s", marker, rec.Body.String())

	a.bots = append(a.bots, agent)
	return agent
}

func (a *bra914Agents) agent(marker string) *bra914Agent {
	for _, b := range a.bots {
		if b.marker == marker {
			return b
		}
	}
	a.t.Fatalf("no agent %q", marker)
	return nil
}

func (a *bra914Agents) wideToken(owner *user.User, botID int64) string {
	a.t.Helper()

	s := db.NewSession()
	defer s.Close()

	token := &models.APIToken{
		Title:          "wide agent token",
		APIPermissions: bra914WideScopes,
		ExpiresAt:      time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
		OwnerID:        botID,
	}
	require.NoError(a.t, token.Create(s, owner))
	require.NoError(a.t, s.Commit())
	return token.Token
}

// userTask creates a task as a person, over HTTP.
func (a *bra914Agents) userTask(as *user.User, project int64, title string) int64 {
	a.t.Helper()

	rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", project),
		fmt.Sprintf(`{"title":%q}`, title), as)
	require.Equalf(a.t, http.StatusCreated, rec.Code, "setup: task %q: %s", title, rec.Body.String())
	return bra914ID(a.t, rec)
}

// assertIsolated is the property, checked for every bot in both directions.
//
// For each bot: its own task reads 200 (control: the token works and a 403
// below is a permission, not a dead token); every other bot's task, project
// and comment list, the "Agents" folder and the neutral team project answer
// 403 by id; and the bot's own task and project lists - which cover the WHOLE
// store it can see, so a copy or a moved row under any id is caught - carry
// its own marker and no other bot's marker, nor the folder's, nor the
// neutral project's.
func (a *bra914Agents) assertIsolated(t *testing.T) {
	t.Helper()

	for _, me := range a.bots {
		rec := a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", me.task), "", me.token, "")
		require.Equalf(t, http.StatusOK, rec.Code, "control: bot %s reads its own task: %s", me.marker, rec.Body.String())

		foreignTasks := []int64{a.agentsTask, a.neutralTask}
		foreignProjects := []int64{a.agents, a.neutral}
		foreignMarkers := []string{"agents-folder-task", "delivery-work"}
		for _, other := range a.bots {
			if other == me {
				continue
			}
			foreignTasks = append(foreignTasks, other.task)
			foreignProjects = append(foreignProjects, other.project)
			foreignMarkers = append(foreignMarkers, other.marker)
		}

		for _, task := range foreignTasks {
			for _, path := range []string{
				fmt.Sprintf("/api/v2/tasks/%d", task),
				fmt.Sprintf("/api/v2/tasks/%d/comments", task),
			} {
				rec := a.call(http.MethodGet, path, "", me.token, "")
				assert.Equalf(t, http.StatusForbidden, rec.Code, "bot %s must not read %s: %s", me.marker, path, rec.Body.String())
			}
		}
		for _, project := range foreignProjects {
			path := fmt.Sprintf("/api/v2/projects/%d", project)
			rec := a.call(http.MethodGet, path, "", me.token, "")
			assert.Equalf(t, http.StatusForbidden, rec.Code, "bot %s must not read %s: %s", me.marker, path, rec.Body.String())
		}

		for _, path := range []string{"/api/v2/tasks?per_page=500", "/api/v2/projects?per_page=500"} {
			rec := a.call(http.MethodGet, path, "", me.token, "")
			require.Equalf(t, http.StatusOK, rec.Code, "bot %s lists %s: %s", me.marker, path, rec.Body.String())
			body := strings.ToLower(rec.Body.String())
			assert.Containsf(t, body, me.marker, "control: bot %s's %s must show its own work", me.marker, path)
			for _, marker := range foreignMarkers {
				assert.NotContainsf(t, body, marker, "bot %s's %s shows %q: %s", me.marker, path, marker, rec.Body.String())
			}
		}
	}
}

// bra914Isolation is one attempt to break isolation and the control that the
// same call works when it is aimed at the right place.
type bra914Isolation struct {
	name    string
	attempt func(t *testing.T, a *bra914Agents)
	control func(t *testing.T, a *bra914Agents)
}

// controlFreshShare: the owner gives their own bot a fresh sub-project under
// "Agents" over HTTP, and the bot reads a task there. This is the share call
// working for the right bot.
func controlFreshShare(t *testing.T, a *bra914Agents, marker string) {
	t.Helper()

	me := a.agent(marker)
	fresh := a.newProject(me.owner, "fresh for "+marker, a.agents)
	rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", fresh),
		fmt.Sprintf(`{"username":%q,"permission":1}`, me.bot.Username), me.owner)
	require.Equalf(t, http.StatusCreated, rec.Code, "control: sharing a fresh sub-project with bot %s: %s", marker, rec.Body.String())
	task := a.userTask(me.owner, fresh, marker+"-fresh")
	rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", task), "", me.token, "")
	require.Equalf(t, http.StatusOK, rec.Code, "control: bot %s reads its fresh task: %s", marker, rec.Body.String())
}

func (a *bra914Agents) patch(as *user.User, path, body string) int {
	a.t.Helper()
	return a.call(http.MethodPatch, path, body, a.tokenFor(as), "application/merge-patch+json").Code
}

func shareWith(a *bra914Agents, as *user.User, project int64, bot *user.User) int {
	return a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/users", project),
		fmt.Sprintf(`{"username":%q,"permission":1}`, bot.Username), as).Code
}

// bra914OneOwnerCases are the paths between two bots of the same owner.
func bra914OneOwnerCases() []bra914Isolation {
	return []bra914Isolation{
		{
			name: "share the Agents folder with bot alpha (v2)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				shareWith(a, &testuser1, a.agents, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "share the Agents folder with bot alpha (v1)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.request(http.MethodPut, fmt.Sprintf("/api/v1/projects/%d/users", a.agents),
					fmt.Sprintf(`{"username":%q,"permission":1}`, a.agent("alpha").bot.Username), &testuser1)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "share the Team root with bot alpha",
			attempt: func(_ *testing.T, a *bra914Agents) {
				shareWith(a, &testuser1, a.teamRoot, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "share bravo's sub-project with bot alpha as well",
			attempt: func(_ *testing.T, a *bra914Agents) {
				shareWith(a, &testuser1, a.agent("bravo").project, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "the share-update route naming bot alpha on bravo's sub-project",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.call(http.MethodPut, fmt.Sprintf("/api/v2/projects/%d/users/%s",
					a.agent("bravo").project, a.agent("alpha").bot.Username),
					`{"permission":2}`, a.tokenFor(&testuser1), "")
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "nest bravo's sub-project under alpha's (v2 PATCH)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", a.agent("bravo").project),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agent("alpha").project))
			},
			control: func(t *testing.T, a *bra914Agents) {
				code := a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", a.agent("bravo").project),
					`{"title":"bravo (agent-bravo) renamed"}`)
				require.Equal(t, http.StatusOK, code, "control: the owner can still PATCH bravo's sub-project")
			},
		},
		{
			name: "nest bravo's sub-project under alpha's (v1 full update)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.request(http.MethodPost, fmt.Sprintf("/api/v1/projects/%d", a.agent("bravo").project),
					fmt.Sprintf(`{"title":"bravo (agent-bravo)","parent_project_id":%d}`, a.agent("alpha").project), &testuser1)
			},
			control: func(t *testing.T, a *bra914Agents) {
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v1/projects/%d", a.agent("bravo").project),
					fmt.Sprintf(`{"title":"bravo (agent-bravo) renamed","parent_project_id":%d}`, a.agents), &testuser1)
				require.Equal(t, http.StatusOK, rec.Code, "control: the v1 update works in place: %s", rec.Body.String())
			},
		},
		{
			name: "bot alpha moves its own sub-project under bravo's with its token",
			attempt: func(_ *testing.T, a *bra914Agents) {
				me := a.agent("alpha")
				a.call(http.MethodPatch, fmt.Sprintf("/api/v2/projects/%d", me.project),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agent("bravo").project), me.token, "application/merge-patch+json")
			},
			control: func(t *testing.T, a *bra914Agents) {
				code := a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", a.agent("alpha").project),
					`{"title":"alpha (agent-alpha) renamed"}`)
				require.Equal(t, http.StatusOK, code, "control: the owner can PATCH alpha's sub-project")
			},
		},
		{
			name: "after the fact: a new project for bravo is created under alpha's sub-project and shared with bravo",
			attempt: func(t *testing.T, a *bra914Agents) {
				alpha, bravo := a.agent("alpha"), a.agent("bravo")
				rec := a.request(http.MethodPost, "/api/v2/projects",
					fmt.Sprintf(`{"title":"bravo two","parent_project_id":%d}`, alpha.project), &testuser1)
				if rec.Code != http.StatusCreated {
					return
				}
				nested := bra914ID(t, rec)
				if shareWith(a, &testuser1, nested, bravo.bot) != http.StatusCreated {
					return
				}
				// Bravo was given it, so it is bravo's work now, and alpha -
				// which holds the parent - must not reach it.
				task := a.userTask(&testuser1, nested, "bravo-two-secret")
				rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", task), "", bravo.token, "")
				require.Equal(t, http.StatusOK, rec.Code, "bravo was given the project: %s", rec.Body.String())
				rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", task), "", alpha.token, "")
				assert.Equal(t, http.StatusForbidden, rec.Code,
					"alpha holds the parent of a project given to bravo, and reaches bravo's task: %s", rec.Body.String())
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "bravo") },
		},
		{
			name: "after the fact: bravo's sub-project is moved into a new folder that is then shared with alpha",
			attempt: func(t *testing.T, a *bra914Agents) {
				rec := a.request(http.MethodPost, "/api/v2/projects",
					fmt.Sprintf(`{"title":"folder","parent_project_id":%d}`, a.agents), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
				folder := bra914ID(t, rec)
				a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", a.agent("bravo").project),
					fmt.Sprintf(`{"parent_project_id":%d}`, folder))
				shareWith(a, &testuser1, folder, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "move bravo's task into alpha's sub-project (v2 PATCH)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.patch(&testuser1, fmt.Sprintf("/api/v2/tasks/%d", a.agent("bravo").task),
					fmt.Sprintf(`{"project_id":%d}`, a.agent("alpha").project))
			},
			control: controlOrdinaryMove("v2"),
		},
		{
			name: "move bravo's task into alpha's sub-project (v1 update)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				bravo := a.agent("bravo")
				a.request(http.MethodPost, fmt.Sprintf("/api/v1/tasks/%d", bravo.task),
					fmt.Sprintf(`{"id":%d,"title":"bravo-secret","project_id":%d}`, bravo.task, a.agent("alpha").project), &testuser1)
			},
			control: controlOrdinaryMove("v1"),
		},
		{
			name: "move bravo's task into alpha's sub-project (v2 bulk)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.request(http.MethodPut, "/api/v2/tasks/bulk",
					fmt.Sprintf(`{"task_ids":[%d],"fields":["project_id"],"values":{"project_id":%d}}`,
						a.agent("bravo").task, a.agent("alpha").project), &testuser1)
			},
			control: controlOrdinaryMove("bulk"),
		},
		{
			name: "bot alpha moves its own task into bravo's sub-project with its token",
			attempt: func(_ *testing.T, a *bra914Agents) {
				me := a.agent("alpha")
				a.call(http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", me.task),
					fmt.Sprintf(`{"project_id":%d}`, a.agent("bravo").project), me.token, "application/merge-patch+json")
			},
			control: func(t *testing.T, a *bra914Agents) {
				me := a.agent("alpha")
				rec := a.call(http.MethodPatch, fmt.Sprintf("/api/v2/tasks/%d", me.task),
					`{"title":"alpha-secret edited"}`, me.token, "application/merge-patch+json")
				require.Equal(t, http.StatusOK, rec.Code, "control: alpha edits its own task: %s", rec.Body.String())
			},
		},
		{
			name: "duplicate bravo's sub-project under alpha's",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", a.agent("bravo").project),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agent("alpha").project), &testuser1)
			},
			control: func(t *testing.T, a *bra914Agents) {
				// The control duplicates ORDINARY work: the dev's step 1
				// refuses duplicating any bot's project, alpha's own included.
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", a.neutral),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.teamRoot), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, "control: duplicating an ordinary project works: %s", rec.Body.String())
			},
		},
		{
			// The copy lands on a legal parent, so only a rule about the
			// SOURCE stops it; the copy is then handed to alpha.
			name: "duplicate bravo's sub-project into Agents, then give the copy to alpha",
			attempt: func(t *testing.T, a *bra914Agents) {
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", a.agent("bravo").project),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agents), &testuser1)
				if rec.Code != http.StatusCreated {
					return
				}
				var dup struct {
					Project struct {
						ID int64 `json:"id"`
					} `json:"duplicated_project"`
					ID int64 `json:"id"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dup), rec.Body.String())
				copyID := dup.Project.ID
				if copyID == 0 {
					copyID = dup.ID
				}
				require.NotZero(t, copyID, "could not read the copy's id: %s", rec.Body.String())
				shareWith(a, &testuser1, copyID, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) {
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", a.neutral),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agents), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, "control: duplicating ordinary work into Agents works: %s", rec.Body.String())
			},
		},
		{
			name: "move bravo's task into alpha's sub-project (v1 bulk)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.request(http.MethodPost, "/api/v1/tasks/bulk",
					fmt.Sprintf(`{"task_ids":[%d],"fields":["project_id"],"values":{"project_id":%d}}`,
						a.agent("bravo").task, a.agent("alpha").project), &testuser1)
			},
			control: controlOrdinaryMove("v1bulk"),
		},
		{
			// A kanban bucket move takes a task from any project the caller
			// can write (models.TaskBucket.CanUpdate) and does not change its
			// project, so it is a path that is not a "move" to the task-move
			// rule at all.
			name: "put bravo's task into a bucket of alpha's kanban view",
			attempt: func(t *testing.T, a *bra914Agents) {
				alpha := a.agent("alpha")
				view, bucket := a.bra914Kanban(t, alpha.project)
				a.request(http.MethodPut, fmt.Sprintf("/api/v2/projects/%d/views/%d/buckets/%d/tasks", alpha.project, view, bucket),
					fmt.Sprintf(`{"task_id":%d}`, a.agent("bravo").task), &testuser1)
				rec := a.call(http.MethodGet, fmt.Sprintf("/api/v2/projects/%d/views/%d/tasks", alpha.project, view), "", alpha.token, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.NotContains(t, strings.ToLower(rec.Body.String()), "bravo",
					"alpha's kanban view must not show bravo's task: %s", rec.Body.String())
			},
			control: func(t *testing.T, a *bra914Agents) {
				alpha := a.agent("alpha")
				view, bucket := a.bra914Kanban(t, alpha.project)
				rec := a.request(http.MethodPut, fmt.Sprintf("/api/v2/projects/%d/views/%d/buckets/%d/tasks", alpha.project, view, bucket),
					fmt.Sprintf(`{"task_id":%d}`, alpha.task), &testuser1)
				require.Lessf(t, rec.Code, http.StatusBadRequest, "control: alpha's own task goes into its bucket: %s", rec.Body.String())
				rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/projects/%d/views/%d/tasks", alpha.project, view), "", alpha.token, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), "alpha-secret", "control: alpha's kanban view lists its own task")
			},
		},
		{
			name: "relate alpha's task to bravo's task",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/relations", a.agent("alpha").task),
					fmt.Sprintf(`{"other_task_id":%d,"relation_kind":"related"}`, a.agent("bravo").task), &testuser1)
			},
			control: func(t *testing.T, a *bra914Agents) {
				alpha := a.agent("alpha")
				second := a.userTask(&testuser1, alpha.project, "alpha-second")
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/relations", alpha.task),
					fmt.Sprintf(`{"other_task_id":%d,"relation_kind":"related"}`, second), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
				rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", alpha.task), "", alpha.token, "")
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), "alpha-second",
					"control: a related task alpha may read is shown inline, so its absence for bravo's task means something")
			},
		},
		{
			name: "assign bot alpha to bravo's task",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", a.agent("bravo").task),
					fmt.Sprintf(`{"user_id":%d}`, a.agent("alpha").bot.ID), &testuser1)
			},
			control: func(t *testing.T, a *bra914Agents) {
				alpha := a.agent("alpha")
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", alpha.task),
					fmt.Sprintf(`{"user_id":%d}`, alpha.bot.ID), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, "control: alpha can be assigned its own task: %s", rec.Body.String())
			},
		},
	}
}

// controlOrdinaryMove: the same move route works for ordinary work - the
// neutral team task moves to a second ordinary project under the Team root -
// so a refusal of the bot case is about the bot, not a dead route. (A move
// INTO a bot's project is not used as the control: the dev's step 1 refuses
// every such move, so there is no legitimate one to compare against.)
func controlOrdinaryMove(route string) func(t *testing.T, a *bra914Agents) {
	return func(t *testing.T, a *bra914Agents) {
		t.Helper()

		second := a.newProject(&testuser1, "Delivery two", a.teamRoot)
		var code int
		switch route {
		case "v2":
			code = a.patch(&testuser1, fmt.Sprintf("/api/v2/tasks/%d", a.neutralTask), fmt.Sprintf(`{"project_id":%d}`, second))
		case "v1":
			code = a.request(http.MethodPost, fmt.Sprintf("/api/v1/tasks/%d", a.neutralTask),
				fmt.Sprintf(`{"id":%d,"title":"delivery-work","project_id":%d}`, a.neutralTask, second), &testuser1).Code
		case "v1bulk":
			code = a.request(http.MethodPost, "/api/v1/tasks/bulk",
				fmt.Sprintf(`{"task_ids":[%d],"fields":["project_id"],"values":{"project_id":%d}}`, a.neutralTask, second), &testuser1).Code
		case "bulk":
			code = a.request(http.MethodPut, "/api/v2/tasks/bulk",
				fmt.Sprintf(`{"task_ids":[%d],"fields":["project_id"],"values":{"project_id":%d}}`, a.neutralTask, second), &testuser1).Code
		default:
			t.Fatalf("unknown route %q", route)
		}
		require.Equalf(t, http.StatusOK, code, "control: the %s move route moves ordinary work", route)
		require.True(t, bra914Exists(t, "tasks", "id = ? AND project_id = ?", a.neutralTask, second),
			"control: the ordinary task must have moved")
	}
}

// bra914Kanban returns a project's kanban view and its first bucket, read as
// the owner.
func (a *bra914Agents) bra914Kanban(t *testing.T, project int64) (view, bucket int64) {
	t.Helper()

	rec := a.request(http.MethodGet, fmt.Sprintf("/api/v2/projects/%d/views", project), "", &testuser1)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var views struct {
		Items []struct {
			ID       int64  `json:"id"`
			ViewKind string `json:"view_kind"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &views))
	for _, v := range views.Items {
		if v.ViewKind == "kanban" {
			view = v.ID
		}
	}
	require.NotZero(t, view, "project %d must have a kanban view: %s", project, rec.Body.String())

	rec = a.request(http.MethodGet, fmt.Sprintf("/api/v2/projects/%d/views/%d/buckets", project, view), "", &testuser1)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var buckets struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &buckets))
	require.NotEmpty(t, buckets.Items, "the kanban view must have a bucket: %s", rec.Body.String())
	return view, buckets.Items[0].ID
}

// TestBRA914BotsOfOneOwnerStayIsolated is decision 1's "ensure isolation
// between bots despite inherited permissions", for two bots of the same owner,
// on Teams and Collaboration. Each case runs on a fresh instance: the control
// first, then the attempt, then the whole isolation property in both
// directions.
//
// MUTATION CLAIM (observed on 7d677cf0b = base + dev 31c78a84b): the share
// cases on "Agents" and on a sibling bot's sub-project fail there, because its
// share rule admits the owner's bot on ANY non-protected project and Vikunja
// then grants that bot everything beneath it. The nesting, move,
// after-the-fact and duplicate cases fail there too: upstream and the Teams
// topology rules let an owner put one bot's work beneath another bot's grant
// (the destination is under a Team root and the owner administers it); the
// duplicate case is caught only by the whole-list check, since the copies
// carry new ids. The Team-root share, the share-update route, both cases
// driven by a bot's own token (an API token carries no edition, so the gate
// refuses guarded routes), the relation (upstream filters related tasks by
// accessible projects) and the assignment (upstream requires project access)
// pass there and pin what already holds.
//
// MUTATION CLAIM against the dev step 1 (fbae44484), each observed by deleting
// one guard and re-running:
//   - the no-children check in requireOwnBotOnSubProject: both "Agents" share
//     cases and the folder-then-share case fail;
//   - the other-bot check (botSharesOn) there: the sibling-share case fails;
//   - requireNoBot in requireManagedParent: both nest cases and the
//     new-project-under-alpha case fail;
//   - requireNoBot in decideTeamsTaskMove: all four task-move cases fail;
//   - requireNoBot in decideTeamsProjectDuplicate: the duplicate-into-Agents
//     case fails (duplicate-under-alpha does NOT: requireManagedParent also
//     refuses it).
//
// The kanban case is not tied to any managed guard (no bot rule reads the
// bucket route, which is classified ordinary); it passes because the view's
// task list does not show the foreign task - inferred to be upstream's
// listing filtering by the view's project, not traced line by line.
func TestBRA914BotsOfOneOwnerStayIsolated(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			for _, c := range bra914OneOwnerCases() {
				t.Run(c.name, func(t *testing.T) {
					a := newBRA914Agents(t, edition)
					a.assertIsolated(t)
					c.control(t, a)
					c.attempt(t, a)
					a.assertIsolated(t)
				})
			}
		})
	}
}

// TestBRA914BotsOfTwoOwnersStayIsolated is the same property between two
// owners in one organization: testuser6 joins testuser1's provisioned team
// (on Collaboration that is a collaborator), and both hold administrative
// access to everything beneath the Team root through that team. Each has a
// bot on its own sub-project under the shared "Agents" folder.
//
// MUTATION CLAIM: as TestBRA914BotsOfOneOwnerStayIsolated; against fbae44484
// the other-bot check fails both sibling-share cases, the no-children check
// the "Agents" case, requireNoBot in requireManagedParent the nest case and
// in decideTeamsTaskMove the move case (all observed). The team grant is
// what makes these sharper: testuser6 administers alpha's sub-project without
// owning it, so a rule that checks only "is the bot the actor's own" lets
// testuser6 hand alpha's work to charlie.
func TestBRA914BotsOfTwoOwnersStayIsolated(t *testing.T) {
	setup := func(t *testing.T, edition string) *bra914Agents {
		a := newBRA914Agents(t, edition)
		a.joinTeam()
		a.addAgent(&testuser6, "charlie")
		return a
	}

	cases := []bra914Isolation{
		{
			name: "the colleague shares alpha's sub-project with their bot charlie",
			attempt: func(_ *testing.T, a *bra914Agents) {
				shareWith(a, &testuser6, a.agent("alpha").project, a.agent("charlie").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "charlie") },
		},
		{
			name: "the owner shares charlie's sub-project with their bot alpha",
			attempt: func(_ *testing.T, a *bra914Agents) {
				shareWith(a, &testuser1, a.agent("charlie").project, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "the colleague shares the Agents folder with charlie",
			attempt: func(_ *testing.T, a *bra914Agents) {
				shareWith(a, &testuser6, a.agents, a.agent("charlie").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "charlie") },
		},
		{
			name: "the colleague nests charlie's sub-project under alpha's",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.patch(&testuser6, fmt.Sprintf("/api/v2/projects/%d", a.agent("charlie").project),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agent("alpha").project))
			},
			control: func(t *testing.T, a *bra914Agents) {
				code := a.patch(&testuser6, fmt.Sprintf("/api/v2/projects/%d", a.agent("charlie").project),
					`{"title":"charlie (agent-charlie) renamed"}`)
				require.Equal(t, http.StatusOK, code, "control: the colleague can PATCH their own sub-project")
			},
		},
		{
			name: "the colleague moves alpha's task into charlie's sub-project",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.patch(&testuser6, fmt.Sprintf("/api/v2/tasks/%d", a.agent("alpha").task),
					fmt.Sprintf(`{"project_id":%d}`, a.agent("charlie").project))
			},
			control: func(t *testing.T, a *bra914Agents) {
				second := a.newProject(&testuser1, "Delivery two", a.teamRoot)
				code := a.patch(&testuser6, fmt.Sprintf("/api/v2/tasks/%d", a.neutralTask), fmt.Sprintf(`{"project_id":%d}`, second))
				require.Equal(t, http.StatusOK, code, "control: the colleague moves ordinary team work")
			},
		},
	}

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					a := setup(t, edition)
					a.assertIsolated(t)
					c.control(t, a)
					c.attempt(t, a)
					a.assertIsolated(t)
				})
			}
		})
	}
}

// TestBRA914CollaborationOwnerUnsharesLikeTeams is decision 2: "fix normal
// unsharing for project owners in Collaboration as well, consistent with
// Teams". The same table runs on both editions with the same expectations.
//
// A project owner removes a person's share, a team's share (v2 and v1 for the
// person) and - beneath the Public root, the only place a link share can exist
// on these editions - a link share: 204 on v2 (200 on v1) and the row is
// gone. The person the project was shared with (read-only, so not an
// administrator of it) cannot
// remove any of them: 403 and the row stays. The team grant on the Team root
// that provisioning made stays unremovable for the owner too (a protected
// root), on both editions.
//
// MUTATION CLAIM: on the base (bfde30613) Collaboration has no access-revoke
// registration and on the dev head of 5 Dec (31c78a84b) it has one for bot
// targets only, so every owner case fails on Collaboration on both - with the
// gate's 20002 refusal - while Teams passes. Removing the protected-root check
// in decideAccessRevoke makes the Team-root case fail on both editions. The
// non-owner refusals come from upstream's permission check (the recipient
// holds read access only) and do not depend on the managed rule.
// Against fbae44484, removing the Collaboration access-revoke registration in
// managed_rules_core.go fails all four Collaboration owner cases (observed).
func TestBRA914CollaborationOwnerUnsharesLikeTeams(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			org := newBRA914OrgEnv(t, edition)
			work := org.newProject(&testuser1, "Shared work", org.teamRoot)
			handbook := org.newProject(&testuser1, "Handbook", org.publicRoot)

			s := db.NewSession()
			_, err := s.Insert(&models.ProjectUser{ProjectID: work, UserID: testuser6.ID, Permission: models.PermissionRead})
			require.NoError(t, err)
			_, err = s.Insert(&models.ProjectUser{ProjectID: handbook, UserID: testuser6.ID, Permission: models.PermissionRead})
			require.NoError(t, err)
			reviewers := &models.Team{Name: "Reviewers"}
			require.NoError(t, reviewers.CreateNewTeam(s, &testuser1, true))
			_, err = s.Insert(&models.TeamProject{TeamID: reviewers.ID, ProjectID: work, Permission: models.PermissionRead})
			require.NoError(t, err)
			link := &models.LinkSharing{ProjectID: handbook, Permission: models.PermissionRead}
			require.NoError(t, link.Create(s, &testuser1))
			require.NoError(t, s.Commit())
			s.Close()

			type share struct {
				name   string
				method string
				path   string
				want   int // v2 answers 204 No Content, v1 200 with a message
				table  string
				where  string
				args   []interface{}
			}
			shares := []share{
				{"a person's share (v2)", http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/users/%s", work, testuser6.Username), http.StatusNoContent,
					"users_projects", "project_id = ? AND user_id = ?", []interface{}{work, testuser6.ID}},
				{"a team's share (v2)", http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/teams/%d", work, reviewers.ID), http.StatusNoContent,
					"team_projects", "project_id = ? AND team_id = ?", []interface{}{work, reviewers.ID}},
				{"a link share under Public (v2)", http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/shares/%d", handbook, link.ID), http.StatusNoContent,
					"link_shares", "id = ?", []interface{}{link.ID}},
				{"a person's share under Public (v1)", http.MethodDelete, fmt.Sprintf("/api/v1/projects/%d/users/%s", handbook, testuser6.Username), http.StatusOK,
					"users_projects", "project_id = ? AND user_id = ?", []interface{}{handbook, testuser6.ID}},
			}

			for _, sh := range shares {
				t.Run("the recipient cannot remove "+sh.name, func(t *testing.T) {
					rec := org.request(sh.method, sh.path, "", &testuser6)
					assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
					assert.True(t, bra914Exists(t, sh.table, sh.where, sh.args...), "the share must still exist")
				})
			}
			for _, sh := range shares {
				t.Run("the owner removes "+sh.name, func(t *testing.T) {
					rec := org.request(sh.method, sh.path, "", &testuser1)
					assert.Equal(t, sh.want, rec.Code, rec.Body.String())
					assert.False(t, bra914Exists(t, sh.table, sh.where, sh.args...), "the share must be gone")
				})
			}

			t.Run("the owner cannot remove the team's grant on the Team root", func(t *testing.T) {
				rec := org.request(http.MethodDelete,
					fmt.Sprintf("/api/v2/projects/%d/teams/%d", org.teamRoot, org.teamID), "", &testuser1)
				assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				assert.True(t, bra914Exists(t, "team_projects", "project_id = ? AND team_id = ?", org.teamRoot, org.teamID))
			})
		})
	}
}
