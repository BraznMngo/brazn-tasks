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

	// Collaboration has no revocation rule of its own, so every revocation is
	// refused there. Only the exception's take-out - withdrawing a sub-project
	// from the user's own bot - is opened, so nothing else changes.
	registerEditionRule(ruleAccessRevoke, entitlement.EditionCollaboration, decideCollaborationAccessRevoke)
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

// decideCollaborationAccessRevoke opens only the revocation of a share held by
// the acting user's own bot. decideAccessRevoke then still keeps the protected
// roots out of reach.
func decideCollaborationAccessRevoke(e *managedEval) error {
	target, err := e.targetAccount()
	if err != nil {
		return err
	}
	if target == nil || !target.IsBot() {
		return e.refuse("no policy is defined for this edition")
	}
	if err := e.requireOwnBot(target); err != nil {
		return err
	}
	return decideAccessRevoke(e)
}

// requireOwnBotOnSubProject admits a share to the acting user's own bot on a
// sub-project. A protected root is never given to a bot: a Team root would
// hand the bot the whole team's work. The caller has already established that
// the project sits under a Team or Public root.
func (e *managedEval) requireOwnBotOnSubProject(bot *user.User) error {
	if err := e.requireOwnBot(bot); err != nil {
		return err
	}
	protected, err := models.GetProtectedEntityForProject(e.s, e.projectID())
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}
	if protected != nil {
		return e.refuse("a bot may be given a sub-project, never a protected root")
	}
	return nil
}

func (e *managedEval) requireOwnBot(account *user.User) error {
	if !account.IsBot() || account.BotOwnerID != e.user.ID {
		return e.refuse("the account is not a bot the acting user owns")
	}
	return nil
}
