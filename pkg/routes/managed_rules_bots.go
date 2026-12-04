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
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"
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
// sub-project. The caller has already established that the project sits under
// a Team or Public root.
//
// BOTS ARE KEPT APART BY KEEPING EVERY BOT SHARE ON A LEAF THAT NO OTHER BOT
// HOLDS. A share reaches every descendant of its project, so a share on a
// protected root, or on any project with children (an "Agents" parent), would
// hand the bot other bots' sub-projects. requireManagedParent keeps the leaf a
// leaf afterwards: nothing may be created, duplicated or moved beneath a
// project a bot holds. Work crosses between bots no other way either: a task
// enters a bot's project only by being created there (decideTeamsTaskMove),
// and a bot's project is never duplicated (decideTeamsProjectDuplicate), so
// a bot-free copy of it cannot be handed to another bot.
func (e *managedEval) requireOwnBotOnSubProject(bot *user.User) error {
	if err := e.requireOwnBot(bot); err != nil {
		return err
	}
	projectID := e.projectID()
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
	return nil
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
