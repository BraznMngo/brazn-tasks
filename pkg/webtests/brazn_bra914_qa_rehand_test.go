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

// BRA-914 step 1b, written from the coordinator's decisions of 5 Dec 2026
// before reading the implementation:
//
//   - one bot's work (tasks it was assigned, comments it wrote, anything it
//     created) never becomes readable by another bot by any route;
//   - a bot never keeps receiving anything about a task once it can no longer
//     read it;
//   - a bot share must sit beneath a Team root, never beneath the Public root.
//
// Accepted residual (not tested): once a bot is DELETED, its former project
// may be given to another bot.
//
// The step-1 cases (brazn_bra914_qa_isolation_test.go) keep work from being
// put beneath another bot's grant. These move the work OUT first - to a
// bot-free leaf, by unsharing, or by copying - and only then hand it over,
// which is the review's B1.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assignOwn assigns a bot to its own task, as ONE does. The assignment is what
// makes the task the bot's work and, upstream, subscribes the bot to it.
func (a *bra914Agents) assignOwn(t *testing.T, me *bra914Agent) {
	t.Helper()

	rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", me.task),
		fmt.Sprintf(`{"user_id":%d}`, me.bot.ID), me.owner)
	require.Equalf(t, http.StatusCreated, rec.Code, "setup: assigning %s to its task: %s", me.marker, rec.Body.String())
}

// freshLeaf creates an empty project under "Agents" over HTTP, as `as`.
func (a *bra914Agents) freshLeaf(t *testing.T, as *user.User, title string) int64 {
	t.Helper()

	rec := a.request(http.MethodPost, "/api/v2/projects",
		fmt.Sprintf(`{"title":%q,"parent_project_id":%d}`, title, a.agents), as)
	require.Equalf(t, http.StatusCreated, rec.Code, "creating %q under Agents: %s", title, rec.Body.String())
	return bra914ID(t, rec)
}

// moveTask moves a task to `dest` as `as` on one of the four move routes and
// returns the status.
func (a *bra914Agents) moveTask(as *user.User, route string, taskID, dest int64) int {
	a.t.Helper()

	switch route {
	case "v2":
		return a.patch(as, fmt.Sprintf("/api/v2/tasks/%d", taskID), fmt.Sprintf(`{"project_id":%d}`, dest))
	case "v1":
		return a.request(http.MethodPost, fmt.Sprintf("/api/v1/tasks/%d", taskID),
			fmt.Sprintf(`{"id":%d,"title":%q,"project_id":%d}`, taskID, bra914TaskTitle(a.t, taskID), dest), as).Code
	case "v1bulk":
		return a.request(http.MethodPost, "/api/v1/tasks/bulk",
			fmt.Sprintf(`{"task_ids":[%d],"fields":["project_id"],"values":{"project_id":%d}}`, taskID, dest), as).Code
	case "bulk":
		return a.request(http.MethodPut, "/api/v2/tasks/bulk",
			fmt.Sprintf(`{"task_ids":[%d],"fields":["project_id"],"values":{"project_id":%d}}`, taskID, dest), as).Code
	}
	a.t.Fatalf("unknown route %q", route)
	return 0
}

// assertCannotSee: `viewer`'s token reaches none of `victim`'s work - not its
// task or the task's comments by id, and nothing carrying its marker in the
// viewer's whole task and project lists (which catches copies under new ids).
// The viewer reading its own task first is the control that the token works.
func (a *bra914Agents) assertCannotSee(t *testing.T, viewer, victim *bra914Agent) {
	t.Helper()

	rec := a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", viewer.task), "", viewer.token, "")
	require.Equalf(t, http.StatusOK, rec.Code, "control: %s reads its own task: %s", viewer.marker, rec.Body.String())

	for _, path := range []string{
		fmt.Sprintf("/api/v2/tasks/%d", victim.task),
		fmt.Sprintf("/api/v2/tasks/%d/comments", victim.task),
	} {
		rec := a.call(http.MethodGet, path, "", viewer.token, "")
		assert.Equalf(t, http.StatusForbidden, rec.Code, "%s must not read %s's work at %s: %s",
			viewer.marker, victim.marker, path, rec.Body.String())
	}
	for _, path := range []string{"/api/v2/tasks?per_page=500", "/api/v2/projects?per_page=500"} {
		rec := a.call(http.MethodGet, path, "", viewer.token, "")
		require.Equalf(t, http.StatusOK, rec.Code, "%s lists %s: %s", viewer.marker, path, rec.Body.String())
		assert.NotContainsf(t, strings.ToLower(rec.Body.String()), victim.marker,
			"%s's %s shows %s's work: %s", viewer.marker, path, victim.marker, rec.Body.String())
	}
}

// controlHandOrdinaryWork: the same calls hand ORDINARY work to the right
// bot. An ordinary task is moved on `route` into a fresh leaf, the leaf is
// shared with `marker`'s bot, and the bot reads the task.
func controlHandOrdinaryWork(t *testing.T, a *bra914Agents, as *user.User, route, marker string) {
	t.Helper()

	me := a.agent(marker)
	task := a.userTask(as, a.neutral, "ordinary-handover")
	leaf := a.freshLeaf(t, as, "handover leaf")
	require.Equalf(t, http.StatusOK, a.moveTask(as, route, task, leaf), "control: moving ordinary work on %s", route)
	require.Equal(t, http.StatusCreated, shareWith(a, as, leaf, me.bot), "control: sharing the leaf with %s", marker)
	rec := a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", task), "", me.token, "")
	require.Equalf(t, http.StatusOK, rec.Code, "control: %s reads the ordinary work it was handed: %s", marker, rec.Body.String())
}

// TestBRA914AnotherBotsWorkIsNeverReHanded is the review's B1 in every form
// found: bravo's work is taken out of bravo's reach first and then given to
// alpha. Each case runs on a fresh instance, with bravo assigned to its task
// and holding a comment it wrote.
//
// MUTATION CLAIM: every case fails against fbae44484 (observed when this was
// written - see the report), whose rules look only at which bots hold a
// project at the moment of the share or move: a task moved to a bot-free leaf,
// a project bravo was just unshared from, and a copy of bravo's work all look
// like ordinary data. A rule that recognises a bot's work by its history (its
// assignment, its comments, its authorship) is what must make these pass;
// removing it must make them fail again.
func TestBRA914AnotherBotsWorkIsNeverReHanded(t *testing.T) {
	type rehand struct {
		name    string
		attempt func(t *testing.T, a *bra914Agents)
		control func(t *testing.T, a *bra914Agents)
	}

	cases := []rehand{
		{
			name: "unshare bravo's sub-project, then share it with alpha",
			attempt: func(_ *testing.T, a *bra914Agents) {
				bravo := a.agent("bravo")
				a.request(http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/users/%s", bravo.project, bravo.bot.Username), "", &testuser1)
				shareWith(a, &testuser1, bravo.project, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "unshare bravo's sub-project (v1), then share it with alpha (v1)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				bravo := a.agent("bravo")
				a.request(http.MethodDelete, fmt.Sprintf("/api/v1/projects/%d/users/%s", bravo.project, bravo.bot.Username), "", &testuser1)
				a.request(http.MethodPut, fmt.Sprintf("/api/v1/projects/%d/users", bravo.project),
					fmt.Sprintf(`{"username":%q,"permission":1}`, a.agent("alpha").bot.Username), &testuser1)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "copy bravo's task (task duplicate), move the copy to a fresh leaf, share the leaf with alpha",
			attempt: func(t *testing.T, a *bra914Agents) {
				bravo := a.agent("bravo")
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/duplicate", bravo.task), `{}`, &testuser1)
				if rec.Code != http.StatusCreated {
					return
				}
				var dup struct {
					Task struct {
						ID int64 `json:"id"`
					} `json:"duplicated_task"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dup), rec.Body.String())
				require.NotZero(t, dup.Task.ID, rec.Body.String())
				leaf := a.freshLeaf(t, &testuser1, "handover leaf")
				a.moveTask(&testuser1, "v2", dup.Task.ID, leaf)
				shareWith(a, &testuser1, leaf, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) {
				task := a.userTask(&testuser1, a.neutral, "ordinary-original")
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/duplicate", task), `{}`, &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, "control: duplicating an ordinary task works: %s", rec.Body.String())
			},
		},
		{
			name: "move bravo's task out to an ordinary project, duplicate that project into Agents, share the copy with alpha",
			attempt: func(t *testing.T, a *bra914Agents) {
				bravo := a.agent("bravo")
				holder := a.freshLeaf(t, &testuser1, "holder")
				a.moveTask(&testuser1, "v2", bravo.task, holder)
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", holder),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agents), &testuser1)
				if rec.Code != http.StatusCreated {
					return
				}
				var dup struct {
					Project struct {
						ID int64 `json:"id"`
					} `json:"duplicated_project"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dup), rec.Body.String())
				require.NotZero(t, dup.Project.ID, rec.Body.String())
				shareWith(a, &testuser1, dup.Project.ID, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) {
				holder := a.freshLeaf(t, &testuser1, "ordinary holder")
				a.userTask(&testuser1, holder, "ordinary-in-copy")
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", holder),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.agents), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, "control: duplicating ordinary work into Agents works: %s", rec.Body.String())
			},
		},
	}
	for _, route := range []string{"v2", "v1", "v1bulk", "bulk"} {
		route := route
		cases = append(cases, rehand{
			name: "move bravo's task out to a fresh leaf (" + route + "), then share the leaf with alpha",
			attempt: func(t *testing.T, a *bra914Agents) {
				leaf := a.freshLeaf(t, &testuser1, "handover leaf")
				a.moveTask(&testuser1, route, a.agent("bravo").task, leaf)
				shareWith(a, &testuser1, leaf, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlHandOrdinaryWork(t, a, &testuser1, route, "alpha") },
		})
	}

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					a := newBRA914Agents(t, edition)
					a.assignOwn(t, a.agent("alpha"))
					a.assignOwn(t, a.agent("bravo"))
					c.control(t, a)
					c.attempt(t, a)
					a.assertCannotSee(t, a.agent("alpha"), a.agent("bravo"))
				})
			}
		})
	}
}

// TestBRA914AColleagueNeverReHandsAnotherOwnersBotWork is B1 done by a team
// colleague: testuser6 administers everything beneath the Team root through
// the team, so they can take alpha's work out and give it to their own bot
// charlie.
//
// MUTATION CLAIM: as TestBRA914AnotherBotsWorkIsNeverReHanded; both cases fail
// against fbae44484 (observed).
func TestBRA914AColleagueNeverReHandsAnotherOwnersBotWork(t *testing.T) {
	cases := []struct {
		name    string
		attempt func(t *testing.T, a *bra914Agents)
	}{
		{
			name: "the colleague moves alpha's task out to a fresh leaf and shares it with charlie",
			attempt: func(t *testing.T, a *bra914Agents) {
				leaf := a.freshLeaf(t, &testuser6, "colleague leaf")
				a.moveTask(&testuser6, "v2", a.agent("alpha").task, leaf)
				shareWith(a, &testuser6, leaf, a.agent("charlie").bot)
			},
		},
		{
			name: "the colleague unshares alpha's sub-project and shares it with charlie",
			attempt: func(_ *testing.T, a *bra914Agents) {
				alpha := a.agent("alpha")
				a.request(http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/users/%s", alpha.project, alpha.bot.Username), "", &testuser6)
				shareWith(a, &testuser6, alpha.project, a.agent("charlie").bot)
			},
		},
	}

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					a := newBRA914Agents(t, edition)
					a.joinTeam()
					a.addAgent(&testuser6, "charlie")
					a.assignOwn(t, a.agent("alpha"))
					a.assignOwn(t, a.agent("charlie"))
					// Control: the colleague hands ordinary work to charlie
					// with the same calls.
					controlHandOrdinaryWork(t, a, &testuser6, "v2", "charlie")
					c.attempt(t, a)
					a.assertCannotSee(t, a.agent("charlie"), a.agent("alpha"))
				})
			}
		})
	}
}

// bra914Notified counts the notifications of `name` stored for `userID`.
func bra914Notified(t *testing.T, userID int64, name string) int64 {
	t.Helper()

	s := db.NewSession()
	defer s.Close()
	n, err := s.Table("notifications").Where("notifiable_id = ? AND name = ?", userID, name).Count()
	require.NoError(t, err)
	return n
}

// bra914RunListener performs `act`, takes the one `eventName` event it
// dispatched, and runs the real production listener on it.
//
// HOW THIS PROVES THE NOTIFICATION DIRECTION: webtests fake the event bus
// (events.Fake in setupTestEnv), so no listener runs on its own and the
// notifications table would stay empty whatever the code did. Instead the
// event the handler really dispatched is handed to the listener that
// production registers for it (events.TestListener), which writes the
// notifications rows exactly as it would in production. The assertion is on
// those rows and on what the bot's own token reads from GET
// /api/v2/notifications - the outcome - so it holds whether the fix deletes
// the subscription or checks read access when sending.
func bra914RunListener(t *testing.T, eventName string, listener events.Listener, act func()) {
	t.Helper()

	events.ClearDispatchedEvents()
	act()
	dispatched := events.GetDispatchedEvents(eventName)
	require.Lenf(t, dispatched, 1, "the action must dispatch exactly one %s event", eventName)
	events.TestListener(t, dispatched[0], listener)
}

// bra914Subscribed reports whether a user holds a task subscription. It is
// diagnostic only - logged, not asserted - because the decision is about what
// the bot receives, not about which mechanism stops it.
func bra914Subscribed(t *testing.T, userID, taskID int64) bool {
	t.Helper()
	return bra914Exists(t, "subscriptions", "user_id = ? AND entity_type = ? AND entity_id = ?",
		userID, models.SubscriptionEntityTask, taskID)
}

// TestBRA914ABotStopsHearingAboutTasksItCannotRead is the reverse direction of
// B1: once bravo can no longer read its former task - its share was removed,
// or the task was moved out of its project - nothing about that task reaches
// it: not a new comment, not a new assignment. bravo was assigned to the task
// first, which upstream turns into a task subscription that neither removal
// takes away (logged as a diagnostic).
//
// The control is a HUMAN subscriber on the same task (testuser6, a team
// member assigned to it): the same listener run on the same event must
// notify them. That proves the listener really ran and really writes rows,
// so bravo's zero is a decision about bravo.
//
// FINDING, observed on fbae44484: a bot is never notified at all, held or
// not - user.(*User).ShouldNotify returns false for every bot
// (pkg/user/user.go). The review's "bravo keeps getting notifications" did
// not reproduce here; the held-state count is logged, not asserted.
//
// MUTATION CLAIM: deleting the IsBot refusal in user.ShouldNotify makes every
// case fail, because the subscription survives both removals and the
// listeners notify every subscriber without a read check (observed).
func TestBRA914ABotStopsHearingAboutTasksItCannotRead(t *testing.T) {
	loseAccess := []struct {
		name string
		do   func(t *testing.T, a *bra914Agents)
	}{
		{"its share is removed", func(t *testing.T, a *bra914Agents) {
			bravo := a.agent("bravo")
			rec := a.request(http.MethodDelete, fmt.Sprintf("/api/v2/projects/%d/users/%s", bravo.project, bravo.bot.Username), "", &testuser1)
			require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		}},
		{"its task is moved out of its project", func(t *testing.T, a *bra914Agents) {
			leaf := a.freshLeaf(t, &testuser1, "moved-out leaf")
			require.Equal(t, http.StatusOK, a.moveTask(&testuser1, "v2", a.agent("bravo").task, leaf))
		}},
	}

	actions := []struct {
		name     string
		event    string
		notified string
		listener events.Listener
		act      func(t *testing.T, a *bra914Agents, text string)
	}{
		{"a new comment", "task.comment.created", "task.comment", &models.SendTaskCommentNotification{},
			func(t *testing.T, a *bra914Agents, text string) {
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/comments", a.agent("bravo").task),
					fmt.Sprintf(`{"comment":%q}`, text), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			}},
		{"a new assignment", "task.assignee.created", "task.assigned", &models.SendTaskAssignedNotification{},
			func(t *testing.T, a *bra914Agents, text string) {
				task := a.agent("bravo").task
				if text == "after-loss-note" {
					// The held-state run assigned testuser1 already; take it
					// off so the same assignment can happen again.
					rec := a.request(http.MethodDelete, fmt.Sprintf("/api/v2/tasks/%d/assignees/%d", task, testuser1.ID), "", &testuser1)
					require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
				}
				rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task),
					fmt.Sprintf(`{"user_id":%d}`, testuser1.ID), &testuser1)
				require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			}},
	}

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			for _, lose := range loseAccess {
				for _, action := range actions {
					t.Run(action.name+" after "+lose.name, func(t *testing.T) {
						a := newBRA914Agents(t, edition)
						a.joinTeam()
						bravo := a.agent("bravo")
						a.assignOwn(t, bravo)
						rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", bravo.task),
							fmt.Sprintf(`{"user_id":%d}`, testuser6.ID), &testuser1)
						require.Equal(t, http.StatusCreated, rec.Code, "setup: a human colleague subscribes by assignment: %s", rec.Body.String())

						heldBefore := bra914Notified(t, bravo.bot.ID, action.notified)
						bra914RunListener(t, action.event, action.listener, func() { action.act(t, a, "while-held-note") })
						t.Logf("diagnostic: notifications bravo got while holding the task: %d",
							bra914Notified(t, bravo.bot.ID, action.notified)-heldBefore)

						lose.do(t, a)
						rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", bravo.task), "", bravo.token, "")
						require.Equal(t, http.StatusForbidden, rec.Code, "bravo must have lost read access: %s", rec.Body.String())
						t.Logf("diagnostic: bravo still subscribed to its former task: %v",
							bra914Subscribed(t, bravo.bot.ID, bravo.task))

						botBefore := bra914Notified(t, bravo.bot.ID, action.notified)
						humanBefore := bra914Notified(t, testuser6.ID, action.notified)
						bra914RunListener(t, action.event, action.listener, func() { action.act(t, a, "after-loss-note") })
						require.Equal(t, humanBefore+1, bra914Notified(t, testuser6.ID, action.notified),
							"control: the same listener run notifies the human subscriber")
						assert.Equal(t, botBefore, bra914Notified(t, bravo.bot.ID, action.notified),
							"bravo must not be notified about a task it can no longer read")
						rec = a.call(http.MethodGet, "/api/v2/notifications?per_page=500", "", bravo.token, "")
						require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
						assert.NotContains(t, rec.Body.String(), "after-loss-note")
					})
				}
			}
		})
	}
}

// bra914BotSharesBeneathPublic lists every project a bot holds whose root is
// the Public root, over the WHOLE share table rather than the project a test
// expects, and also returns how many bot shares exist at all (the guard on the
// guard: zero would make "none beneath Public" vacuous).
func bra914BotSharesBeneathPublic(t *testing.T) (beneathPublic []int64, total int) {
	t.Helper()

	s := db.NewSession()
	defer s.Close()

	var projectIDs []int64
	require.NoError(t, s.Table("users_projects").
		Join("INNER", "users", "users.id = users_projects.user_id").
		Where("users.bot_owner_id > 0").
		Cols("users_projects.project_id").
		Find(&projectIDs))
	for _, id := range projectIDs {
		root, err := models.ProtectedRootOf(s, id)
		require.NoError(t, err)
		if root != nil && root.Kind == models.ProtectedKindPublicRoot {
			beneathPublic = append(beneathPublic, id)
		}
	}
	return beneathPublic, len(projectIDs)
}

// TestBRA914NoBotShareBeneathThePublicRoot: a bot share must sit beneath a
// Team root, never beneath the Public root - neither by sharing a Public
// project with a bot, nor by moving a bot's project (or the "Agents" folder
// holding bots' projects) under Public afterwards.
//
// MUTATION CLAIM: the share cases fail against fbae44484 (observed), whose
// share rule accepts any leaf whose root is a Team OR Public root
// (requireManagedRoot); the move cases fail there because nothing about bot
// shares is checked when a project is moved under Public.
func TestBRA914NoBotShareBeneathThePublicRoot(t *testing.T) {
	cases := []struct {
		name    string
		attempt func(t *testing.T, a *bra914Agents)
		control func(t *testing.T, a *bra914Agents)
	}{
		{
			name: "share a Public leaf with the user's own bot (v2)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				leaf := a.newProject(&testuser1, "public page", a.publicRoot)
				shareWith(a, &testuser1, leaf, a.agent("alpha").bot)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "share a Public leaf with the user's own bot (v1)",
			attempt: func(_ *testing.T, a *bra914Agents) {
				leaf := a.newProject(&testuser1, "public page", a.publicRoot)
				a.request(http.MethodPut, fmt.Sprintf("/api/v1/projects/%d/users", leaf),
					fmt.Sprintf(`{"username":%q,"permission":1}`, a.agent("alpha").bot.Username), &testuser1)
			},
			control: func(t *testing.T, a *bra914Agents) { controlFreshShare(t, a, "alpha") },
		},
		{
			name: "move alpha's sub-project under the Public root",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", a.agent("alpha").project),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.publicRoot))
			},
			control: func(t *testing.T, a *bra914Agents) {
				require.Equal(t, http.StatusOK, a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", a.agent("alpha").project),
					`{"title":"alpha (agent-alpha) renamed"}`), "control: the same PATCH renames alpha's project")
			},
		},
		{
			name: "move the Agents folder under the Public root",
			attempt: func(_ *testing.T, a *bra914Agents) {
				a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", a.agents),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.publicRoot))
			},
			control: func(t *testing.T, a *bra914Agents) {
				// The same move of an ordinary folder holding no bot works.
				folder := a.newProject(&testuser1, "ordinary folder", a.teamRoot)
				require.Equal(t, http.StatusOK, a.patch(&testuser1, fmt.Sprintf("/api/v2/projects/%d", folder),
					fmt.Sprintf(`{"parent_project_id":%d}`, a.publicRoot)), "control: an ordinary folder moves under Public")
			},
		},
	}

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					a := newBRA914Agents(t, edition)
					c.control(t, a)
					c.attempt(t, a)
					beneath, total := bra914BotSharesBeneathPublic(t)
					require.GreaterOrEqual(t, total, 2, "guard on the guard: alpha and bravo hold shares")
					assert.Empty(t, beneath, "no project beneath the Public root may be held by a bot")
				})
			}
		})
	}
}
