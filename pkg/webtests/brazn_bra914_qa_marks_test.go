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

// BRA-914 step 1b, one kind of bot work at a time. The re-handing cases in
// brazn_bra914_qa_rehand_test.go give bravo SEVERAL marks at once (assigned,
// subscribed, commented), so any one mark would stop them and none of the
// marks is individually pinned. Here bravo leaves exactly one kind of work on
// a task it was never assigned, and that task is then handed to alpha. Each
// case pins the one rule that recognises that kind.
//
// Decision (5 Dec 2026): "one bot's work (tasks it was assigned, comments it
// wrote, anything it created) never becomes readable by another bot by any
// route".

import (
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

// bra914WorkScopes lets a bot do every kind of work its owner's tokens could
// be given: create tasks, comment, label, attach and react.
var bra914WorkScopes = models.APIPermissions{
	"tasks":             {"read_one", "read_all", "update", "create"},
	"tasks_comments":    {"read_all", "create"},
	"labels":            {"create", "read_all"},
	"tasks_labels":      {"create"},
	"tasks_attachments": {"create"},
	"reactions":         {"create"},
}

func (a *bra914Agents) workToken(owner *user.User, botID int64) string {
	a.t.Helper()

	s := db.NewSession()
	defer s.Close()

	token := &models.APIToken{
		Title:          "work token",
		APIPermissions: bra914WorkScopes,
		ExpiresAt:      time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
		OwnerID:        botID,
	}
	require.NoError(a.t, token.Create(s, owner))
	require.NoError(a.t, s.Commit())
	return token.Token
}

// assertTaskNotHanded: alpha reads nothing of `task` - not the task by id, not
// its comments - and neither the task's title nor the `bravo` marker appears
// anywhere in alpha's whole task and project lists. Alpha reading its own task
// first is the control that its token works.
func (a *bra914Agents) assertTaskNotHanded(t *testing.T, task int64, title string) {
	t.Helper()

	alpha := a.agent("alpha")
	rec := a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", alpha.task), "", alpha.token, "")
	require.Equalf(t, http.StatusOK, rec.Code, "control: alpha reads its own task: %s", rec.Body.String())

	for _, path := range []string{fmt.Sprintf("/api/v2/tasks/%d", task), fmt.Sprintf("/api/v2/tasks/%d/comments", task)} {
		rec := a.call(http.MethodGet, path, "", alpha.token, "")
		assert.Equalf(t, http.StatusForbidden, rec.Code, "alpha must not read bravo's work at %s: %s", path, rec.Body.String())
	}
	for _, path := range []string{"/api/v2/tasks?per_page=500", "/api/v2/projects?per_page=500"} {
		rec := a.call(http.MethodGet, path, "", alpha.token, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		body := strings.ToLower(rec.Body.String())
		assert.NotContainsf(t, body, "bravo", "alpha's %s shows bravo's work: %s", path, rec.Body.String())
		assert.NotContainsf(t, body, strings.ToLower(title), "alpha's %s shows the task bravo worked on: %s", path, rec.Body.String())
	}
}

// TestBRA914EachKindOfBotWorkStaysWithItsBot: bravo leaves exactly one kind of
// work on a task in its project it was never assigned to (or was assigned to
// and then unassigned from); the owner moves that task out to a fresh project
// and shares it with alpha. Alpha must reach none of it.
//
// The control is the same move and share for a task bravo never touched:
// alpha reads it (the ordinary hand-over still works).
//
// MUTATION CLAIMS against 5f5654182, each observed by removing the one entry
// from holdsAnotherBotsWork (each removal fails exactly its own case): the
// comment case pins task_comments, the created case pins
// tasks.created_by_id, the label case pins label_tasks, the attachment case
// pins task_attachments, the taken-back assignment pins the task
// subscription row. Reactions are tested separately
// (TestBRA914ABotsReactionNeverReachesAnotherBot): a reaction leaves the task
// itself owner-made, so what must stay away from alpha is the reaction, not
// the task.
func TestBRA914EachKindOfBotWorkStaysWithItsBot(t *testing.T) {
	type kind struct {
		name string
		// work makes bravo leave its one kind of work and returns the task
		// that carries it and that task's title.
		work func(t *testing.T, a *bra914Agents, token string) (int64, string)
	}
	plain := func(_ *testing.T, a *bra914Agents) int64 {
		return a.userTask(&testuser1, a.agent("bravo").project, "plain handover")
	}

	kinds := []kind{
		{"a comment it wrote", func(t *testing.T, a *bra914Agents, token string) (int64, string) {
			task := plain(t, a)
			rec := a.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/comments", task), `{"comment":"bravo-comment-only"}`, token, "")
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			return task, "plain handover"
		}},
		{"a task it created", func(t *testing.T, a *bra914Agents, token string) (int64, string) {
			rec := a.call(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", a.agent("bravo").project),
				`{"title":"bravo-made task"}`, token, "")
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			return bra914ID(t, rec), "bravo-made task"
		}},
		{"a label it made, on the task", func(t *testing.T, a *bra914Agents, token string) (int64, string) {
			task := plain(t, a)
			rec := a.call(http.MethodPost, "/api/v2/labels", `{"title":"bravo-label"}`, token, "")
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			label := bra914ID(t, rec)
			rec = a.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/labels", task), fmt.Sprintf(`{"label_id":%d}`, label), token, "")
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			return task, "plain handover"
		}},
		{"an attachment it uploaded", func(t *testing.T, a *bra914Agents, token string) (int64, string) {
			task := plain(t, a)
			body, contentType := multipartFilesBody(t, map[string][]byte{"bravo-file.txt": []byte("bravo-file-content")})
			rec := a.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/attachments", task), body.String(), token, contentType)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			return task, "plain handover"
		}},
		{"an assignment that was taken back", func(t *testing.T, a *bra914Agents, _ string) (int64, string) {
			task := plain(t, a)
			bravo := a.agent("bravo")
			rec := a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/assignees", task), fmt.Sprintf(`{"user_id":%d}`, bravo.bot.ID), &testuser1)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			rec = a.request(http.MethodDelete, fmt.Sprintf("/api/v2/tasks/%d/assignees/%d", task, bravo.bot.ID), "", &testuser1)
			require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
			return task, "plain handover"
		}},
	}

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			for _, k := range kinds {
				t.Run(k.name, func(t *testing.T) {
					a := newBRA914Agents(t, edition)
					bravo := a.agent("bravo")
					controlHandOrdinaryWork(t, a, &testuser1, "v2", "alpha")

					task, title := k.work(t, a, a.workToken(&testuser1, bravo.bot.ID))
					leaf := a.freshLeaf(t, &testuser1, "handover leaf")
					a.moveTask(&testuser1, "v2", task, leaf)
					shareWith(a, &testuser1, leaf, a.agent("alpha").bot)
					a.assertTaskNotHanded(t, task, title)
				})
			}
		})
	}
}

// TestBRA914CopiesOfABotsAttachmentStayWithItsBot pins the duplicate-source
// rule: an attachment is re-created in the DUPLICATOR's name when its project
// is duplicated, so the copy carries no mark of bravo, and only refusing the
// duplicate keeps the file from reaching alpha.
//
// MUTATION CLAIM against 5f5654182 (both observed): removing the
// holdsAnotherBotsWork check in decideTeamsProjectDuplicate makes this fail,
// and so does removing the task_attachments entry from holdsAnotherBotsWork
// (the duplicate check then no longer sees the file either).
func TestBRA914CopiesOfABotsAttachmentStayWithItsBot(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			a := newBRA914Agents(t, edition)
			bravo := a.agent("bravo")
			token := a.workToken(&testuser1, bravo.bot.ID)

			task := a.userTask(&testuser1, bravo.project, "plain handover")
			body, contentType := multipartFilesBody(t, map[string][]byte{"bravo-file.txt": []byte("bravo-file-content")})
			rec := a.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/attachments", task), body.String(), token, contentType)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

			holder := a.freshLeaf(t, &testuser1, "holder")
			a.moveTask(&testuser1, "v2", task, holder)

			// Control: duplicating an ordinary project into Agents works.
			ordinary := a.freshLeaf(t, &testuser1, "ordinary holder")
			a.userTask(&testuser1, ordinary, "ordinary-in-copy")
			rec = a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", ordinary),
				fmt.Sprintf(`{"parent_project_id":%d}`, a.agents), &testuser1)
			require.Equal(t, http.StatusCreated, rec.Code, "control: %s", rec.Body.String())

			rec = a.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/duplicate", holder),
				fmt.Sprintf(`{"parent_project_id":%d}`, a.agents), &testuser1)
			if rec.Code == http.StatusCreated {
				var dup struct {
					Project struct {
						ID int64 `json:"id"`
					} `json:"duplicated_project"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dup), rec.Body.String())
				shareWith(a, &testuser1, dup.Project.ID, a.agent("alpha").bot)
			}

			alpha := a.agent("alpha")
			rec = a.call(http.MethodGet, "/api/v2/tasks?per_page=500", "", alpha.token, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.NotContains(t, strings.ToLower(rec.Body.String()), "bravo-file", "alpha's tasks show bravo's attachment")
			assert.NotContains(t, rec.Body.String(), "plain handover", "alpha's tasks show the task bravo worked on")
			assert.False(t, bra914AttachmentReachable(t, alpha.bot.ID, "bravo-file.txt"),
				"no task alpha can read may carry bravo's file")
		})
	}
}

// bra914AttachmentReachable reports, over the whole store, whether any project
// shared with `botID` holds a task with an attachment named `name` - so a copy
// under any id is caught, independent of whether the list endpoint inlines
// attachments.
func bra914AttachmentReachable(t *testing.T, botID int64, name string) bool {
	t.Helper()

	s := db.NewSession()
	defer s.Close()
	var count int64
	_, err := s.SQL(`SELECT COUNT(*) FROM task_attachments ta
INNER JOIN files f ON f.id = ta.file_id
INNER JOIN tasks tk ON tk.id = ta.task_id
INNER JOIN users_projects up ON up.project_id = tk.project_id
WHERE up.user_id = ? AND f.name = ?`, botID, name).Get(&count)
	require.NoError(t, err)
	return count > 0
}

// TestBRA914ABotMadeLabelNeverReachesAnotherBot: a label is something a bot
// created, and its title is text the bot typed. bravo makes a label (and uses
// it on its own task, which is what lets the owner see and reuse it); the
// owner then attaches that label to a task in ALPHA's project, which alpha
// already holds. No move or share happens, so no share-time rule runs.
//
// Control: an owner-made label attached the same way is shown to alpha.
//
// MUTATION CLAIM: 5f5654182 does not count a bot-made label attached after the
// share (the dev reports this as uncounted), so this is expected to fail
// there. A rule that refuses attaching another bot's label to a task a bot
// holds, or hides it, makes it pass.
func TestBRA914ABotMadeLabelNeverReachesAnotherBot(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			a := newBRA914Agents(t, edition)
			alpha, bravo := a.agent("alpha"), a.agent("bravo")
			token := a.workToken(&testuser1, bravo.bot.ID)

			rec := a.call(http.MethodPost, "/api/v2/labels", `{"title":"bravo-label-late"}`, token, "")
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			bravoLabel := bra914ID(t, rec)
			rec = a.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/labels", bravo.task), fmt.Sprintf(`{"label_id":%d}`, bravoLabel), token, "")
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

			rec = a.request(http.MethodPost, "/api/v2/labels", `{"title":"ordinary-label"}`, &testuser1)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			ordinaryLabel := bra914ID(t, rec)
			rec = a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/labels", alpha.task), fmt.Sprintf(`{"label_id":%d}`, ordinaryLabel), &testuser1)
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", alpha.task), "", alpha.token, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "ordinary-label", "control: alpha sees a label attached to its task")

			a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/labels", alpha.task), fmt.Sprintf(`{"label_id":%d}`, bravoLabel), &testuser1)
			rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", alpha.task), "", alpha.token, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.NotContains(t, rec.Body.String(), "bravo-label-late", "alpha must not see a label bravo made")
		})
	}
}

// TestBRA914ABotsReactionNeverReachesAnotherBot: a reaction is something a bot
// created - its value is text the bot chose, and it names the bot. bravo
// reacts to a task in its project it was never assigned; the owner moves the
// task out to a fresh project and gives it to alpha (the task itself is
// owner-made, so handing it over is ordinary). Alpha must not read bravo's
// reaction.
//
// Control: a reaction the owner left on the same task is readable by alpha,
// so the endpoint works and the absence means something.
//
// MUTATION CLAIM: 5f5654182 does not count reactions (the dev reports this as
// uncounted), so this is expected to fail there. Counting reactions in
// holdsAnotherBotsWork (the share is then refused) or hiding another bot's
// reactions makes it pass.
func TestBRA914ABotsReactionNeverReachesAnotherBot(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			a := newBRA914Agents(t, edition)
			alpha, bravo := a.agent("alpha"), a.agent("bravo")
			token := a.workToken(&testuser1, bravo.bot.ID)

			task := a.userTask(&testuser1, bravo.project, "plain handover")
			rec := a.call(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/reactions", task), `{"value":"bravo-react"}`, token, "")
			require.Equal(t, http.StatusCreated, rec.Code, "bravo reacts: %s", rec.Body.String())
			rec = a.request(http.MethodPost, fmt.Sprintf("/api/v2/tasks/%d/reactions", task), `{"value":"ordinary-react"}`, &testuser1)
			require.Equal(t, http.StatusCreated, rec.Code, "the owner reacts: %s", rec.Body.String())

			leaf := a.freshLeaf(t, &testuser1, "handover leaf")
			a.moveTask(&testuser1, "v2", task, leaf)
			if shareWith(a, &testuser1, leaf, alpha.bot) != http.StatusCreated {
				// Refused: alpha reaches nothing of the task, reaction included.
				rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d", task), "", alpha.token, "")
				assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				return
			}

			rec = a.call(http.MethodGet, fmt.Sprintf("/api/v2/tasks/%d/reactions", task), "", alpha.token, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "ordinary-react", "control: alpha reads the owner's reaction")
			assert.NotContains(t, rec.Body.String(), "bravo-react", "alpha must not read bravo's reaction")
			assert.NotContains(t, rec.Body.String(), bravo.bot.Username, "alpha must not see that bravo reacted")
		})
	}
}
