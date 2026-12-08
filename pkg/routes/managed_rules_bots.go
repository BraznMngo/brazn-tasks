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

package routes

import (
	"strconv"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"

	"github.com/labstack/echo/v5"
	"xorm.io/builder"
)

// The bot exception (BRA-914, reopened 2026-12-03). Bots and API tokens stay
// disabled in the managed edition, except that a Teams or Collaboration user
// may create bots they own, create API tokens owned by those bots, delete
// both, and share a sub-project with them. This is what lets ONE hand a task
// to an agent that works with its own narrowly scoped key.
//
// Only the v2 create routes are opened; their v1 twins stay disabled. Personal
// has no registration here, so it is refused by decideByEdition's "no policy
// is defined for this edition". Deleting a bot or a token was never gated.
//
// A token owned by a bot cannot reach either create route at all: upstream
// leaves the `tokens` and `user_*` route groups out of the API-token
// permission table (models.CollectRoutesForAPITokenUsage), so every API token
// is turned away there with a 401 before this gate runs.
func init() {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		// The new bot is owned by the acting user by construction
		// (user.CreateBotUser), so the edition is the whole decision.
		registerEditionRule(ruleBotCreate, edition, func(_ *managedEval) error {
			return nil
		})
		registerEditionRule(ruleBotToken, edition, decideBotToken)
	}

	// Attaching a label is ordinary task work, so this is decided before any
	// entitlement is read and refuses only the one case it exists for.
	registerPreflightRule(ruleLabelAttach, decideLabelAttach)
	registerPreflightRule(ruleTaskDuplicate, decideTaskDuplicate)
}

// refuseBotBeyondItsOwner holds a request made with a bot's API token to what
// the bot's owner may do at this moment (BRA-914, decision 3): the token is
// refused outright while the owner is disabled or locked or has no live
// entitlement on an edition that allows bots, and its writes are refused while
// the owner's are cut back to settings. Nothing is deleted, so restoring the
// owner lets the bot back in on its next request.
//
// THE OWNER IS READ ON EVERY REQUEST, unlike a session token's claims. Nothing
// is stamped into an API token, and ONE mints a bot's for 90 days, so a reading
// taken once would let a lapsed owner's bot work on for months. Two reads: the
// owner's account status, and the entitlement read writeRestrictedBasicAuthSubject
// makes for CalDAV, through the same decision function, so the grace period is
// the one a login applies.
//
// An edition allows bots when the bot-token rule has a policy for it, which is
// the same list that decides whether the owner may mint the token at all.
func refuseBotBeyondItsOwner(c *echo.Context) error {
	bot, isAPIUser := c.Get("api_user").(*user.User)
	if !isAPIUser || bot == nil || !bot.IsBot() {
		return nil
	}

	// Closed before the handler runs, as decideByEdition's is.
	s := db.NewSession()
	// An owner who is disabled or locked has lost access, so their bot has too.
	// Read directly rather than through user.GetUserByID, whose status error
	// also covers StatusEmailConfirmationRequired - which an ordinary email
	// change sets, and which must not take the bot away.
	ownerShutOut, err := s.Table("users").Where("id = ?", bot.BotOwnerID).
		In("status", user.StatusDisabled, user.StatusAccountLocked).Exist()
	owner := models.EntitlementForToken(s, bot.BotOwnerID, time.Now())
	s.Close()

	if err != nil || ownerShutOut {
		log.Debugf("[managed] %s %s refused for bot %d: its owner %d is disabled or locked (err: %v)",
			c.Request().Method, c.Path(), bot.ID, bot.BotOwnerID, err)
		return errManagedUnavailable(c)
	}
	if owner == nil {
		log.Debugf("[managed] %s %s refused for bot %d: its owner %d has no live entitlement",
			c.Request().Method, c.Path(), bot.ID, bot.BotOwnerID)
		return errManagedUnavailable(c)
	}
	if _, allowsBots := editionRules[ruleBotToken][owner.Edition]; !allowsBots {
		log.Debugf("[managed] %s %s refused for bot %d: its owner's edition %q has no bots",
			c.Request().Method, c.Path(), bot.ID, owner.Edition)
		return errManagedUnavailable(c)
	}
	if owner.WriteRestricted && !IsReadOnlyMethod(c.Request().Method) {
		return refuseWriteOutsideSettings(c)
	}
	return nil
}

// decideBotToken admits a token only for a bot the acting user owns. A token
// for the user themself is the API token the managed edition does not offer;
// an absent owner_id means exactly that, which is why it is refused.
func decideBotToken(e *managedEval) error {
	body, err := e.requestBody()
	if err != nil {
		return e.refuseUnreadableBody(err)
	}
	if body.OwnerID == nil {
		return e.refuse("an API token may only be created for the user's own bot")
	}
	owner, err := user.GetUserByID(e.s, *body.OwnerID)
	if err != nil {
		return e.refuse("the token's owner could not be resolved")
	}
	return e.requireOwnBot(owner)
}

// requireOwnBotOnSubProject admits a share to the acting user's own bot on a
// sub-project of a Team root - never beneath the Public root, where the
// anonymous internet may hold a link.
//
// WHAT IS GUARANTEED: a bot can read only the project it is given and the work
// in it, and that project holds no other bot's work. Three rules make that so.
// A share reaches every descendant of its project, so a bot share must sit on
// a leaf, and requireManagedParent keeps it one: nothing may be created,
// duplicated or moved beneath a project a bot holds. Only one bot may hold a
// project. And no share may hand a bot a project holding another bot's work
// (holdsAnotherBotsWork), which is the one check that sees work wherever it
// came from - a task moved out of another bot's project, or that bot's own
// project after its share was removed. Work cannot arrive after the share
// either: moves into a bot's project are refused (decideTeamsTaskMove), and so
// is putting a label another bot made on its tasks (decideLabelAttach). Nor
// is a bot's work copied under a new author: a task or project holding it is
// never duplicated (decideTaskDuplicate, decideTeamsProjectDuplicate). And a
// project with a bot share beneath it moves only beneath a Team root
// (requireBotsBeneathTeamRoot).
//
// What it does not guarantee. Once a bot is deleted, which ONE's take-out
// does, its comments, assignments, uploads and subscriptions go with it, and
// its project may be handed to another bot, which then reads whatever the
// first bot wrote into task titles and descriptions - accepted (product owner
// note, 5 December). The same holds, while the bot still exists, for a task
// the bot was never assigned: what it typed into that task carries no mark of
// it, so the task can leave its project and go to another bot. Two shares of
// one project to two different bots made at the same moment can both pass the
// one-bot check, because the gate reads the shares in its own session before
// either handler writes. A bot receives no notifications at all: upstream's
// user.User.ShouldNotify refuses every bot, and this guarantee rests on that
// line.
func (e *managedEval) requireOwnBotOnSubProject(bot *user.User) error {
	if err := e.requireOwnBot(bot); err != nil {
		return err
	}
	projectID := e.projectID()
	root, err := models.ProtectedRootOf(e.s, projectID)
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}
	if root == nil || root.Kind != models.ProtectedKindTeamRoot {
		return e.refuse("a bot may only be given work beneath a Team root")
	}
	protected, err := models.GetProtectedEntityForProject(e.s, projectID)
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}
	if protected != nil {
		return e.refuse("a bot may be given a sub-project, never a protected root")
	}
	hasChildren, err := e.s.Where("parent_project_id = ?", projectID).Exist(&models.Project{})
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}
	if hasChildren {
		return e.refuse("a bot may only be given a project with no sub-projects")
	}
	others, err := e.botSharesOn(projectID, bot.ID)
	if err != nil {
		return e.refuse("the target project's shares could not be read")
	}
	if others > 0 {
		return e.refuse("the project is already given to another bot")
	}
	foreign, err := e.holdsAnotherBotsWork(projectID, bot.ID)
	if err != nil {
		return e.refuse("the target project's work could not be read")
	}
	if foreign {
		return e.refuse("the project holds another bot's work")
	}
	return nil
}

// holdsAnotherBotsWork reports whether a project holds work of any bot other
// than botID (0: of any bot) - anything a bot made that the project shows: a
// task it created or is assigned, its comments, attachments, labels,
// reactions, relations, reminders, time entries and kanban buckets. What is
// left out is private to the bot (favourites, unread marks, saved filters) or
// carries no author to count: a project view a bot creates records none.
//
// A SUBSCRIPTION COUNTS AS WORK because it is the one mark that outlives the
// ways attribution is otherwise lost. Assigning a bot subscribes it to the
// task, and nothing but deleting the bot removes that row: not unassigning it,
// not removing its share, not moving the task.
func (e *managedEval) holdsAnotherBotsWork(projectID, botID int64) (bool, error) {
	return e.holdsBotWork(builder.Select("id").From("tasks").Where(builder.Eq{"project_id": projectID}),
		projectID, botID)
}

// taskHoldsBotWork is holdsAnotherBotsWork for one task and any bot, counting
// the kinds that belong to a task rather than to its project.
func (e *managedEval) taskHoldsBotWork(taskID int64) (bool, error) {
	return e.holdsBotWork(builder.Select("id").From("tasks").Where(builder.Eq{"id": taskID}), 0, 0)
}

// holdsBotWork looks for work of any bot but botID on the tasks `tasks`
// selects and, when projectID is set, on that project itself.
func (e *managedEval) holdsBotWork(tasks *builder.Builder, projectID, botID int64) (bool, error) {
	otherBots := builder.Select("id").From("users").
		Where(builder.And(builder.Gt{"bot_owner_id": 0}, builder.Neq{"id": botID}))
	type query struct {
		table string
		cond  builder.Cond
	}
	queries := []query{
		{"tasks", builder.In("id", tasks).And(builder.In("created_by_id", otherBots))},
		{"task_assignees", builder.In("task_id", tasks).And(builder.In("user_id", otherBots))},
		{"task_comments", builder.In("task_id", tasks).And(builder.In("author_id", otherBots))},
		{"task_attachments", builder.In("task_id", tasks).And(builder.In("created_by_id", otherBots))},
		{"label_tasks", builder.In("task_id", tasks).And(builder.In("label_id",
			builder.Select("id").From("labels").Where(builder.In("created_by_id", otherBots))))},
		{"subscriptions", builder.Eq{"entity_type": int(models.SubscriptionEntityTask)}.
			And(builder.In("entity_id", tasks)).And(builder.In("user_id", otherBots))},
		{"reactions", builder.Eq{"entity_kind": int(models.ReactionKindTask)}.
			And(builder.In("entity_id", tasks)).And(builder.In("user_id", otherBots))},
		{"reactions", builder.Eq{"entity_kind": int(models.ReactionKindComment)}.
			And(builder.In("entity_id", builder.Select("id").From("task_comments").Where(builder.In("task_id", tasks)))).
			And(builder.In("user_id", otherBots))},
		{"task_relations", builder.Or(builder.In("task_id", tasks), builder.In("other_task_id", tasks)).
			And(builder.In("created_by_id", otherBots))},
		{"task_reminders", builder.In("task_id", tasks).And(builder.In("created_by_id", otherBots))},
		{"time_entries", builder.In("task_id", tasks).And(builder.In("user_id", otherBots))},
	}
	if projectID > 0 {
		queries = append(queries,
			query{"subscriptions", builder.Eq{"entity_type": int(models.SubscriptionEntityProject), "entity_id": projectID}.
				And(builder.In("user_id", otherBots))},
			query{"time_entries", builder.Eq{"project_id": projectID}.And(builder.In("user_id", otherBots))},
			query{"buckets", builder.In("project_view_id",
				builder.Select("id").From("project_views").Where(builder.Eq{"project_id": projectID})).
				And(builder.In("created_by_id", otherBots))},
		)
	}
	for _, q := range queries {
		found, err := e.s.Table(q.table).Where(q.cond).Exist()
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// requireNoBot refuses, for `reason`, when any bot holds the project.
func (e *managedEval) requireNoBot(projectID int64, reason string) error {
	bots, err := e.botSharesOn(projectID, 0)
	if err != nil {
		return e.refuse("the project's shares could not be read")
	}
	if bots > 0 {
		return e.refuse(reason)
	}
	return nil
}

// botSharesOn counts the bots other than exceptBotID a project is shared with.
func (e *managedEval) botSharesOn(projectID, exceptBotID int64) (int64, error) {
	return e.s.Table("users_projects").
		Join("INNER", "users", "users.id = users_projects.user_id").
		Where("users_projects.project_id = ? AND users.bot_owner_id > 0 AND users.id != ?",
			projectID, exceptBotID).
		Count()
}

func (e *managedEval) requireOwnBot(account *user.User) error {
	if !account.IsBot() || account.BotOwnerID != e.user.ID {
		return e.refuse("the account is not a bot the acting user owns")
	}
	return nil
}

// requireBotsBeneathTeamRoot refuses moving a project to beneath anything but
// a Team root while it or any project beneath it is shared with a bot, so a
// bot share never ends up beneath the Public root by a move rather than a
// share.
func (e *managedEval) requireBotsBeneathTeamRoot(projectID, parent int64) error {
	var bots int64
	_, err := e.s.SQL(`WITH RECURSIVE subtree (id) AS (
    SELECT id FROM projects WHERE id = ?
    UNION ALL
    SELECT p.id FROM projects p INNER JOIN subtree st ON p.parent_project_id = st.id
)
SELECT COUNT(*) FROM users_projects up INNER JOIN users u ON u.id = up.user_id
WHERE up.project_id IN (SELECT id FROM subtree) AND u.bot_owner_id > 0`, projectID).Get(&bots)
	if err != nil {
		return e.refuse("the project's shares could not be read")
	}
	if bots == 0 {
		return nil
	}
	root, err := models.ProtectedRootOf(e.s, parent)
	if err != nil {
		return e.refuse("the destination could not be resolved")
	}
	if root == nil || root.Kind != models.ProtectedKindTeamRoot {
		return e.refuse("a bot's project may only sit beneath a Team root")
	}
	return nil
}

// decideLabelAttach refuses putting a label a bot made on a task in a project
// another bot holds. No share rule sees that: the project was shared before the
// label arrived. Every other label passes, entitlement or none. A task or label
// that does not exist passes too, so the handler gives its own 404: nothing can
// be attached to or with something that is not there.
func decideLabelAttach(e *managedEval) error {
	body, err := e.requestBody()
	if err != nil {
		return e.refuseUnreadableBody(err)
	}
	labelIDs := make([]int64, 0, len(body.Labels)+1)
	if body.LabelID != nil {
		labelIDs = append(labelIDs, *body.LabelID)
	}
	for _, l := range body.Labels {
		labelIDs = append(labelIDs, l.ID)
	}
	if len(labelIDs) == 0 {
		return nil
	}

	s := db.NewSession()
	defer s.Close()
	e.s = s

	task, err := e.pathTask()
	if err != nil || task == nil {
		return err
	}
	for _, labelID := range labelIDs {
		label := &models.Label{}
		has, err := s.Table("labels").ID(labelID).Cols("created_by_id").Get(label)
		if err != nil {
			return e.refuse("the label could not be resolved")
		}
		if !has {
			continue
		}
		madeByBot, err := s.Table("users").Where("id = ? AND bot_owner_id > 0", label.CreatedByID).Exist()
		if err != nil {
			return e.refuse("the label's maker could not be resolved")
		}
		if !madeByBot {
			continue
		}
		others, err := e.botSharesOn(task.ProjectID, label.CreatedByID)
		if err != nil {
			return e.refuse("the task's project shares could not be read")
		}
		if others > 0 {
			return e.refuse("a bot's label cannot go on a task another bot holds")
		}
	}
	return nil
}

// decideTaskDuplicate refuses copying a task a bot holds or worked on. A copy
// is made in the duplicator's name - its creator and every attachment - so
// the bot's mark would not travel with it and the copy could go to another
// bot. Every other task duplicates as before, entitlement or none, and a task
// that does not exist passes to the handler's 404.
func decideTaskDuplicate(e *managedEval) error {
	s := db.NewSession()
	defer s.Close()
	e.s = s

	task, err := e.pathTask()
	if err != nil || task == nil {
		return err
	}
	if err := e.requireNoBot(task.ProjectID, "a task in a bot's project cannot be duplicated"); err != nil {
		return err
	}
	worked, err := e.taskHoldsBotWork(task.ID)
	if err != nil {
		return e.refuse("the task's work could not be read")
	}
	if worked {
		return e.refuse("a task holding a bot's work cannot be duplicated")
	}
	return nil
}

// pathTask resolves the task a route names, or nil when there is none to
// resolve, which the handler then answers for itself. It needs e.s.
func (e *managedEval) pathTask() (*models.Task, error) {
	// A path that does not parse names no task; the handler answers for it.
	taskID, _ := strconv.ParseInt(e.c.Param("projecttask"), 10, 64)
	if taskID <= 0 {
		return nil, nil
	}
	task := &models.Task{}
	has, err := e.s.Table("tasks").ID(taskID).Cols("id", "project_id").Get(task)
	if err != nil {
		return nil, e.refuse("the task could not be resolved")
	}
	if !has {
		return nil, nil
	}
	return task, nil
}
