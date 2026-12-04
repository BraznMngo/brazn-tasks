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

package routes_test

// BRA-914 acceptance 8: "The route-classification test classifies the bot,
// token and share routes with this exception, and an unclassified new route
// still fails CI." Written from the ticket before the implementation existed.
// What the classified rule DOES is proven over HTTP in
// pkg/webtests/brazn_bra914_qa_test.go; these tests pin the table.

import (
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/routes"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bra914Entries(t *testing.T) map[string]classifiedRoute {
	t.Helper()

	entries := make(map[string]classifiedRoute)
	for _, entry := range readClassificationFile(t).Routes {
		entries[entry.key()] = entry
	}
	return entries
}

// TestBRA914BotTokenAndShareRoutesCarryTheException: the routes ONE's
// sequence creates through - a bot, a token, a share - each carry a managed
// policy rule that is neither "disabled" nor absent, and the take-out routes
// are not "disabled".
//
// "Neither disabled nor absent" is the whole of what the table can say about an
// exception. "disabled" is the 404 the base build answers on every edition; an
// absent rule on a guarded class fails TestGuardedRoutesCarryAManagedRule, and
// an absent rule on an ordinary class would leave the route ungated, so
// Personal could create bots. A rule name this build does not know is refused
// at runtime, so it is checked against KnownManagedRules.
//
// MUTATION CLAIM: restoring `"managed": "disabled"` on POST /api/v2/user/bots
// or POST /api/v2/tokens, or reclassifying either as ordinary with no rule,
// makes this fail. On the base build it fails for exactly the first reason.
func TestBRA914BotTokenAndShareRoutesCarryTheException(t *testing.T) {
	entries := bra914Entries(t)
	known := make(map[string]bool)
	for _, name := range routes.KnownManagedRules() {
		known[name] = true
	}

	for _, key := range []string{
		"POST /api/v2/user/bots",
		"POST /api/v2/tokens",
		"POST /api/v2/projects/:project/users",
	} {
		t.Run(key, func(t *testing.T) {
			entry, ok := entries[key]
			require.Truef(t, ok, "%s must be classified", key)
			assert.Truef(t, entry.isGuarded(),
				"%s must be protected-topology or access-expanding to carry a policy rule; class is %q", key, entry.Class)
			assert.NotEqualf(t, "", entry.Managed, "%s must carry a managed rule", key)
			assert.NotEqualf(t, "disabled", entry.Managed,
				"%s must carry the bot exception, not \"disabled\" (404 on every edition)", key)
			assert.Truef(t, known[entry.Managed], "%s names rule %q, which this build does not know", key, entry.Managed)
		})
	}

	for _, key := range []string{
		"DELETE /api/v2/tokens/:id",
		"DELETE /api/v2/user/bots/:bot",
		"DELETE /api/v2/projects/:project/users/:user",
	} {
		t.Run(key, func(t *testing.T) {
			entry, ok := entries[key]
			require.Truef(t, ok, "%s must be classified", key)
			assert.NotEqualf(t, "disabled", entry.Managed, "the owner must be able to %s", key)
		})
	}
}

// TestBRA914WebhooksCaldavTokensAndMigrationStayDisabled: the exception is
// for bots, their tokens and their shares only. Every webhook route, both
// CalDAV-token create routes and every migration "migrate" route still carry
// "disabled".
//
// The families are discovered by path, not listed, and their sizes are pinned
// as literals counted on the base build (bfde30613): 12 webhook rows, 2
// CalDAV-token create rows, 14 migrate rows. A merge that drops rows, or a
// rename that moves them out of the pattern, changes the count and fails here
// instead of making the loop vacuous.
//
// MUTATION CLAIM: changing any of those rows' "managed" away from "disabled"
// makes this fail.
func TestBRA914WebhooksCaldavTokensAndMigrationStayDisabled(t *testing.T) {
	counts := map[string]int{}
	for _, entry := range readClassificationFile(t).Routes {
		var family string
		switch {
		case strings.Contains(entry.Path, "/webhooks"):
			family = "webhooks"
		case strings.HasSuffix(entry.Path, "/settings/token/caldav"):
			family = "caldav-token-create"
		case strings.Contains(entry.Path, "/migration/") && strings.HasSuffix(entry.Path, "/migrate"):
			family = "migrate"
		default:
			continue
		}
		counts[family]++
		assert.Equalf(t, "disabled", entry.Managed, "%s (%s) must stay disabled in managed mode", entry.key(), family)
	}

	assert.Equal(t, map[string]int{"webhooks": 12, "caldav-token-create": 2, "migrate": 14}, counts,
		"the number of rows in each family changed; check whether rows were lost before updating these literals")
}

// TestBRA914AnUnclassifiedRouteStillFailsTheHarness: after BRA-914 a mutating
// route nobody classified must still be reported by the same derivation
// TestMutatingRoutesAreClassified fails CI on.
//
// A probe route is registered on top of the real route table through
// registeredMutatingRoutes - the harness's own definition, not a copy - and
// classificationGaps must report exactly it. The guard on the guard: the
// derived set really contains the real bot route, so the harness is reading
// the server's routes and not an empty table that would report nothing.
//
// MUTATION CLAIM: exempting any path pattern that covers the probe in
// registeredMutatingRoutes or classificationGaps (for example skipping
// /api/v2/ or bot routes from the inventory), or deriving the set from
// anything other than the registered router, makes this fail.
func TestBRA914AnUnclassifiedRouteStillFailsTheHarness(t *testing.T) {
	const probePath = "/api/v2/bra914-unclassified-probe"

	registered := registeredMutatingRoutes(t, func(e *echo.Echo) {
		e.POST(probePath, func(_ *echo.Context) error { return nil })
	})
	require.True(t, registered["POST /api/v2/user/bots"],
		"the harness must see the real route table, or an empty gap list proves nothing")
	require.True(t, registered["POST "+probePath], "the probe must be registered as a mutating route")

	classified := make(map[string]bool)
	for key := range bra914Entries(t) {
		classified[key] = true
	}

	missing, stale := classificationGaps(registered, classified)
	assert.Equal(t, []string{"POST " + probePath}, missing,
		"exactly the unclassified probe must be reported missing, which is what fails CI")
	assert.Empty(t, stale)
}
