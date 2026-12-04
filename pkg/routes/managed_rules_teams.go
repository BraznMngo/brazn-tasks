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
	"net/http"
	"strconv"
	"strings"

	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"
)

// The Teams edition's policy table (BRA-787), and Collaboration's reuse of the
// same topology rules (BRA-1060 / BRA-1064). Collaboration is Teams-with-one-
// member commercially: same project/share/membership gates, plus a collaborator
// roster ceiling on team-member add.
func init() {
	registerTeamsLikeRules(entitlement.EditionTeams, decideTeamsMembership)
	registerTeamsLikeRules(entitlement.EditionCollaboration, decideCollaborationMembership)
}

func registerTeamsLikeRules(edition string, membership managedRuleFunc) {
	registerEditionRule(ruleProjectCreate, edition, decideTeamsProjectCreate)
	registerEditionRule(ruleProjectDuplicate, edition, decideTeamsProjectDuplicate)
	registerEditionRule(ruleProjectUpdate, edition, decideTeamsProjectUpdate)
	registerEditionRule(ruleProjectDelete, edition, decideTeamsProjectDelete)
	registerEditionRule(ruleProjectShare, edition, decideTeamsProjectShare)
	registerEditionRule(ruleLinkShare, edition, decideTeamsLinkShare)
	registerEditionRule(ruleTeamsOnly, edition, membership)
	registerEditionRule(ruleTaskMove, edition, decideTeamsTaskMove)
}

// decideTeamsProjectCreate requires a home. Creating, duplicating and importing
// all end in the same question - where would this live - and a project with no
// authorized root has no answer to it.
func decideTeamsProjectCreate(e *managedEval) error {
	body, err := e.requestBody()
	if err != nil {
		return e.refuseUnreadableBody(err)
	}
	return e.requireManagedParent(statedParentID(body))
}

// decideTeamsProjectDuplicate additionally refuses to copy a protected root.
// A duplicate of the Public root would be a second Public root wearing a
// different id, which is exactly the ambiguity the protected-entity mapping
// exists to prevent.
func decideTeamsProjectDuplicate(e *managedEval) error {
	source, err := models.GetProtectedEntityForProject(e.s, e.projectID())
	if err != nil {
		return e.refuse("the project being duplicated could not be resolved")
	}
	if source != nil {
		return e.refuse("a protected root cannot be duplicated")
	}
	if err := e.requireNoBot(e.projectID(), "a bot's project cannot be duplicated"); err != nil {
		return err
	}
	if held, err := e.holdsAnotherBotsWork(e.projectID(), 0); err != nil || held {
		return e.refuse("a project holding a bot's work cannot be duplicated")
	}

	body, err := e.requestBody()
	if err != nil {
		return e.refuseUnreadableBody(err)
	}
	return e.requireManagedParent(statedParentID(body))
}

// decideTeamsProjectUpdate lets teams name their own root and manage their own
// subprojects, and refuses everything that would move a structure out from
// under the topology.
//
// The question it asks is about the end state, not the intent: wherever this
// project sits once the request has been applied, that place must be beneath a
// Team or Public root. That covers a move, a rename that would detach as a
// side effect, and a request that changes neither - one check instead of three
// that have to agree with each other.
func decideTeamsProjectUpdate(e *managedEval) error {
	target := e.projectID()

	protected, err := models.GetProtectedEntityForProject(e.s, target)
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}

	current, err := models.GetProjectSimpleByID(e.s, target)
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}
	currentParent := int64(0)
	if current.ParentProjectID != nil {
		currentParent = *current.ParentProjectID
	}
	wanted, err := e.requestedParentID(currentParent)
	if err != nil {
		return e.refuseUnreadableBody(err)
	}

	if protected != nil {
		if wanted != currentParent {
			return e.refuse("a protected root cannot be moved")
		}
		// A team may name its own root. The Inbox and the Public root may not
		// be renamed: every member navigates by those names.
		if protected.Kind == models.ProtectedKindTeamRoot {
			return nil
		}
		return e.refuse("the Inbox, the Public root and Percy Feedback cannot be renamed")
	}

	if err := e.requireManagedParent(wanted); err != nil {
		return err
	}
	return e.requireBotsBeneathTeamRoot(target, wanted)
}

// decideTeamsProjectDelete lets a team remove its own work and refuses to
// remove the structures the product guarantees. A protected root is dismantled
// by the commercial service, if at all - not by an ordinary DELETE that happens
// to arrive with admin rights.
func decideTeamsProjectDelete(e *managedEval) error {
	target := e.projectID()

	protected, err := models.GetProtectedEntityForProject(e.s, target)
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}
	if protected != nil {
		return e.refuse("a protected root cannot be deleted")
	}
	return e.requireManagedRoot(target)
}

// decideTeamsProjectShare confines sharing to the collaborative part of the
// topology and to accounts that belong there.
//
// requireManagedRoot is what keeps an Inbox out of reach: an Inbox's root is
// the Inbox, so no share can ever be attached to one, and an organization
// administrator gets the same refusal a colleague does.
//
// A bot holds no entitlement, so the entitled-target check would refuse every
// bot; the BRA-914 exception admits the acting user's own bot instead, on a
// sub-project only (requireOwnBotOnSubProject).
func decideTeamsProjectShare(e *managedEval) error {
	if err := e.requireManagedRoot(e.projectID()); err != nil {
		return err
	}
	target, err := e.targetAccount()
	if err != nil || target == nil {
		return err
	}
	if target.IsBot() {
		return e.requireOwnBotOnSubProject(target)
	}
	return e.requireEntitledAccount(target)
}

// decideTeamsLinkShare allows anonymous read-only links, and only beneath the
// organization's Public root. Public is the one part of the topology the
// organization has decided is public; a team's work is not, and an Inbox
// certainly is not.
func decideTeamsLinkShare(e *managedEval) error {
	root, err := models.ProtectedRootOf(e.s, e.projectID())
	if err != nil {
		return e.refuse("the target project could not be resolved")
	}
	if root == nil || root.Kind != models.ProtectedKindPublicRoot {
		return e.refuse("only the Public root and its subprojects can be shared by link")
	}

	body, err := e.requestBody()
	if err != nil {
		return e.refuseUnreadableBody(err)
	}

	// An omitted permission is read-only, which is the default the API already
	// documents; anything else asks the anonymous internet to be able to write.
	// Absence may only be read that way because requestBody confirmed it read
	// the body: an unread permission is not an absent one.
	if body.Permission != nil && *body.Permission != 0 {
		return e.refuse("a link share may only be read-only")
	}
	return nil
}

// decideTeamsMembership covers renaming a team and changing who is in it. The
// team itself is ordinary Teams work; who is added to it is not, because a
// member added here reaches everything the team can reach.
func decideTeamsMembership(e *managedEval) error {
	return e.requireEntitledTarget()
}

// decideCollaborationMembership is Teams membership plus the BRA-1064 roster
// ceiling: owner + max_collaborators outsiders on the primary team.
func decideCollaborationMembership(e *managedEval) error {
	if err := e.requireEntitledTarget(); err != nil {
		return err
	}
	return e.requireCollaboratorCapacity()
}

// decideTeamsTaskMove allows a task into the member's own Inbox, into the
// member's own Percy Feedback sub-project, or anywhere inside the
// collaborative topology - and nowhere else.
//
// THE PROTECTED LOOKUP WALKS TO THE ROOT (ProtectedRootOf), matching
// decidePersonalTaskMove's own reasoning: a Percy Feedback destination is a
// reporter's own sub-project (BRA-1180/A1), and only the root carries the
// managed-topology registration - matching destination exactly, as this used
// to, never finds it, since a sub-project carries no protected-entity row of
// its own. That refused a Teams member's own feedback submission outright.
//
// Feedback access is also checked with hasFeedbackAccess rather than allowed
// unconditionally once the root resolves - for the same reason
// decidePersonalTaskMove checks it, and because unconditional allow is unsafe
// in a way exact-matching used to mask: naming the shared root itself, rather
// than a sub-project beneath it, also resolves to a Feedback root, and
// nothing before this check has confirmed the caller has any membership
// there at all.
func decideTeamsTaskMove(e *managedEval) error {
	body, err := e.requestBody()
	if err != nil {
		return e.refuseUnreadableBody(err)
	}

	stated := body.destinationProjectID()
	if stated == nil {
		return nil
	}
	destination := *stated

	protected, err := models.ProtectedRootOf(e.s, destination)
	if err != nil {
		return e.refuse("the destination project could not be resolved")
	}
	if protected != nil && protected.Kind == models.ProtectedKindFeedback {
		has, err := e.hasFeedbackAccess(destination)
		if err != nil {
			return e.refuse("the destination project could not be resolved")
		}
		if has {
			return nil
		}
		return e.refuse("the destination is another reporter's Percy Feedback project")
	}
	if protected != nil && protected.Kind == models.ProtectedKindInbox {
		owns, err := e.ownsProject(destination)
		if err != nil {
			return e.refuse("the destination project could not be resolved")
		}
		if owns {
			return nil
		}
		return e.refuse("the destination is another member's Inbox")
	}

	if err := e.requireManagedRoot(destination); err != nil {
		return err
	}
	return e.requireNoBot(destination, "a task enters a bot's project only by being created there")
}

// requireManagedParent refuses unless a project would sit beneath an authorized
// Team or Public root. A top-level project is therefore not something a
// customer can create: outside the provisioned topology there is no legal
// parent to name.
//
// Nor may a project live beneath one a bot holds: the bot would inherit it
// (BRA-914, see requireOwnBotOnSubProject).
func (e *managedEval) requireManagedParent(parent int64) error {
	if parent <= 0 {
		return e.refuse("a project must live beneath a Team or Public root")
	}
	if err := e.requireManagedRoot(parent); err != nil {
		return err
	}
	return e.requireNoBot(parent, "a bot's project cannot hold sub-projects")
}

// statedParentID reads parent_project_id from a create or duplicate request.
// Absence means the top level, which is what the API already documents.
func statedParentID(body *managedBody) int64 {
	if body.ParentProjectID == nil {
		return 0
	}
	return *body.ParentProjectID
}

// requestedParentID returns the parent a project would have once an update has
// been applied.
//
// Absence is not silence on a full update: upstream treats an omitted
// parent_project_id exactly like an explicit 0 and detaches the project to the
// top level. Reading absence as "leave it alone" would therefore have let any
// client move a project out of the topology just by not mentioning it. PATCH is
// the one method that genuinely merges.
func (e *managedEval) requestedParentID(current int64) (int64, error) {
	body, err := e.requestBody()
	if err != nil {
		return 0, err
	}
	if body.ParentProjectID != nil {
		return *body.ParentProjectID, nil
	}
	if e.c.Request().Method == http.MethodPatch {
		return current, nil
	}
	return 0, nil
}

// requireManagedRoot refuses unless a project already sits inside the
// collaborative topology. An Inbox-rooted or Feedback-rooted project fails
// here, which is how one check keeps private space private across sharing,
// moving and deleting alike.
func (e *managedEval) requireManagedRoot(projectID int64) error {
	root, err := models.ProtectedRootOf(e.s, projectID)
	if err != nil {
		return e.refuse("the project's place in the topology could not be resolved")
	}
	if root == nil {
		return e.refuse("the project is not part of the managed topology")
	}
	if root.Kind != models.ProtectedKindPublicRoot && root.Kind != models.ProtectedKindTeamRoot {
		return e.refuse("only a Team or Public root may hold shared work")
	}
	return nil
}

// requireEntitledTarget refuses when the account being given access is not an
// active Teams or Collaboration account.
//
// This is the receiving half of "a personal account can neither send nor
// receive project or team shares": a personal account cannot be invited, and
// the refusal happens where the invitation is issued, so every alternate route
// - project share, team membership, admin promotion, either API version -
// closes at the same point.
//
// Collaboration invitees may hold Collaboration or Teams (BRA-1064): each
// collaborator pays for their own account. Personal stays refused.
//
// THE ORGANIZATION IS DELIBERATELY NOT CHECKED. "An active member of a Teams
// organization" means any Teams organization, not the caller's own: two Teams
// accounts at different customers may share with each other, and that is the
// product rather than an oversight. A comparison of the two subjects'
// OrganizationID was added here once and reverted, because it reads like a
// tenancy fix while removing the collaboration the Teams edition exists for.
//
// A team share needs no equivalent check: a team can only contain accounts
// that passed this one when they were added to it.
func (e *managedEval) requireEntitledTarget() error {
	target, err := e.targetAccount()
	if err != nil || target == nil {
		return err
	}
	return e.requireEntitledAccount(target)
}

// targetAccount resolves the individual account a route would give access to
// or take it from. It answers nil, nil for a route that names a team instead.
func (e *managedEval) targetAccount() (*user.User, error) {
	if !e.targetsAnAccount() {
		return nil, nil
	}

	username := e.c.Param("user")
	if username == "" {
		body, err := e.requestBody()
		if err != nil {
			return nil, e.refuseUnreadableBody(err)
		}
		if body.Username != nil {
			username = *body.Username
		}
	}
	if username == "" {
		return nil, e.refuse("the request does not name the account it would give access to")
	}

	target, err := user.GetUserByUsername(e.s, username)
	if err != nil {
		return nil, e.refuse("the named account could not be resolved")
	}
	return target, nil
}

func (e *managedEval) requireEntitledAccount(target *user.User) error {
	// THE ONE ENTITLEMENT READ LEFT ON A REQUEST PATH, and it has to stay one.
	// The acting user's edition comes off their session token, which is why
	// decideByEdition no longer queries; this is a DIFFERENT user - the person
	// being given access - and nobody here holds their token. There is nothing
	// to read it from and nothing to cap, so the projection is the only source.
	//
	// It is also the read whose freshness matters most, since it decides whether
	// somebody may be handed access, so a stale answer would be the wrong
	// trade even if a cached one existed.
	projection, err := models.GetEntitlement(e.s, target.ID)
	if err != nil {
		return e.refuse("the named account has no valid entitlement projection")
	}
	if !projection.Active() {
		return e.refuse("the named account is not an active member of a Teams organization")
	}
	edition := projection.State.Edition
	if edition != entitlement.EditionTeams && edition != entitlement.EditionCollaboration {
		return e.refuse("the named account is not an active member of a Teams organization")
	}
	return nil
}

// requireCollaboratorCapacity refuses a team-member add that would push a
// Collaboration primary-team roster past owner + max_collaborators (BRA-1064).
//
// CHEAP CHECK: deleting this guard (or the count comparison) must make the
// eleventh-outsider test fail. Absence of max_collaborators refuses rather
// than admitting unlimited adds.
func (e *managedEval) requireCollaboratorCapacity() error {
	if !e.targetsAnAccount() {
		return nil
	}
	// Only expanding membership — rename / remove do not grow the roster.
	method := e.c.Request().Method
	if method != http.MethodPost && method != http.MethodPut {
		return nil
	}

	acting, err := models.GetEntitlement(e.s, e.user.ID)
	if err != nil || acting == nil || !acting.Active() {
		return e.refuse("the acting account has no valid entitlement projection")
	}
	if acting.State.Edition != entitlement.EditionCollaboration {
		return nil
	}
	ceiling := acting.State.MaxCollaborators
	if ceiling == nil {
		// Fail closed: a Collaboration admin projection without the ceiling
		// must not admit collaborators until commercial delivers one.
		return e.refuse("collaborator_limit: the collaborator ceiling is not configured")
	}

	teamID, err := strconv.ParseInt(e.c.Param("id"), 10, 64)
	if err != nil || teamID <= 0 {
		// v1 uses the same param name on /teams/:id/members.
		teamID, err = strconv.ParseInt(e.c.Param("team"), 10, 64)
		if err != nil || teamID <= 0 {
			return e.refuse("the request does not name the team it would enlarge")
		}
	}

	count, err := e.s.Where("team_id = ?", teamID).Count(&models.TeamMember{})
	if err != nil {
		return e.refuse("the team roster could not be counted")
	}
	// Roster ceiling is 1 (owner) + max_collaborators outsiders.
	if count >= int64(1+*ceiling) {
		return e.refuse("collaborator_limit: the collaborator list is full")
	}
	return nil
}

// targetsAnAccount reports whether a route names an individual account rather
// than a team.
func (e *managedEval) targetsAnAccount() bool {
	path := e.c.Path()
	return strings.Contains(path, "/users") || strings.Contains(path, "/members")
}
