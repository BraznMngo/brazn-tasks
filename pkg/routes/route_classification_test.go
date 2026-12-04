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

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/modules/keyvalue"
	"code.vikunja.io/api/pkg/routes"

	"github.com/labstack/echo/v5"
)

const classificationFileName = "route-classification.json"

type classifiedRoute struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Class   string `json:"class"`
	Managed string `json:"managed"`
	Write   string `json:"write"`
}

func (r classifiedRoute) key() string {
	return r.Method + " " + r.Path
}

func (r classifiedRoute) isGuarded() bool {
	return r.Class == "protected-topology" || r.Class == "access-expanding"
}

// readClassificationFile parses the file both tests work from.
func readClassificationFile(t *testing.T) classificationFile {
	t.Helper()

	raw, err := os.ReadFile(classificationFileName)
	if err != nil {
		t.Fatalf("could not read %s: %v", classificationFileName, err)
	}
	var file classificationFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("could not parse %s: %v", classificationFileName, err)
	}
	return file
}

type classificationFile struct {
	Routes []classifiedRoute `json:"routes"`
}

func isValidClass(class string) bool {
	return class == "protected-topology" || class == "access-expanding" || class == "ordinary"
}

// TestMutatingRoutesAreClassified derives the full route table from
// RegisterRoutes - the same call the server makes, never a hand-maintained
// duplicate - and fails when a mutating route (anything that is not a plain
// read) has no entry in route-classification.json, or when that file lists a
// route that no longer exists. This is the BRA-925 guardrail: an upstream
// upgrade cannot add a mutating endpoint without someone classifying it.
func TestMutatingRoutesAreClassified(t *testing.T) {
	registered := registeredMutatingRoutes(t, nil)

	file := readClassificationFile(t)

	classified := make(map[string]bool, len(file.Routes))
	for i, entry := range file.Routes {
		key := entry.key()
		if !isValidClass(entry.Class) {
			t.Errorf("%s: entry %q has invalid class %q, must be protected-topology, access-expanding or ordinary",
				classificationFileName, key, entry.Class)
		}
		if classified[key] {
			t.Errorf("%s: duplicate entry %q", classificationFileName, key)
		}
		classified[key] = true

		if i > 0 {
			prev := file.Routes[i-1]
			if entry.Path < prev.Path || (entry.Path == prev.Path && entry.Method < prev.Method) {
				t.Errorf("%s: entry %q is out of order, keep the file sorted by path then method so parallel additions merge cleanly",
					classificationFileName, key)
			}
		}
	}

	missing, stale := classificationGaps(registered, classified)

	if len(missing) > 0 {
		t.Errorf("%d mutating route(s) are registered in the source but have no entry in pkg/routes/%s:\n\n  %s\n\n"+
			"Add each one to that file, classified as exactly one of:\n\n"+
			"  protected-topology - creates, moves, renames or deletes a project or a team\n"+
			"  access-expanding   - shares a project, invites or adds a member, grants a right,\n"+
			"                       creates a link share, makes something public, or can move a\n"+
			"                       task out of a private Inbox into a shared project\n"+
			"  ordinary           - normal task work under stock Vikunja permissions\n\n"+
			"If in doubt, pick the safer class (protected-topology or access-expanding), not ordinary.\n"+
			"A protected-topology or access-expanding route must ALSO carry a \"managed\" rule, which\n"+
			"TestGuardedRoutesCarryAManagedRule checks; classifying it here only records the decision.",
			len(missing), classificationFileName, strings.Join(missing, "\n  "))
	}

	if len(stale) > 0 {
		t.Errorf("%d stale entries in pkg/routes/%s do not match any registered mutating route\n"+
			"(renamed or removed upstream?):\n\n  %s\n\n"+
			"Remove or update them so the file stays an exact inventory of the mutating surface.",
			len(stale), classificationFileName, strings.Join(stale, "\n  "))
	}
}

// registeredMutatingRoutes derives every mutating route from RegisterRoutes -
// the same call the server makes - keyed "METHOD /path". `extra`, when set,
// registers further routes afterwards; it exists so the BRA-914 check that an
// unclassified route still fails the harness goes through this one definition
// rather than a copy of it.
func registeredMutatingRoutes(t *testing.T, extra func(e *echo.Echo)) map[string]bool {
	t.Helper()

	config.InitDefaultConfig()

	// Route registration is gated by feature flags. Force-enable everything
	// that registers routes so the classification covers the full surface an
	// operator could expose, regardless of shipped defaults. Plugin routes
	// are the one deliberate exception: they come from external plugin files
	// which do not exist in this repository, so there is nothing to classify.
	for _, flag := range []config.Key{
		config.AuthLdapEnabled,
		config.AuthLocalEnabled,
		config.AuthOpenIDEnabled,
		config.BackgroundsEnabled,
		config.BackgroundsUnsplashEnabled,
		config.BackgroundsUploadEnabled,
		config.MigrationMicrosoftTodoEnable,
		config.MigrationTodoistEnable,
		config.MigrationTrelloEnable,
		config.ServiceEnableCaldav,
		config.ServiceEnableLinkSharing,
		config.ServiceEnableRegistration,
		config.ServiceEnableTaskAttachments,
		config.ServiceEnableTaskComments,
		config.ServiceEnableTotp,
		config.ServiceEnableUserDeletion,
		config.WebhooksEnabled,
	} {
		flag.Set(true)
	}
	config.ServiceTestingtoken.Set("route-classification-harness")

	log.InitLogger()
	keyvalue.InitStorage()

	e := routes.NewEcho()
	routes.RegisterRoutes(e)
	if extra != nil {
		extra(e)
	}

	registered := make(map[string]bool)
	for _, route := range e.Router().Routes() {
		if route.Method == "echo_route_not_found" {
			continue
		}
		method := route.Method
		if method == "echo_route_any" {
			method = "ANY"
		}
		if routes.IsReadOnlyMethod(method) {
			continue
		}
		registered[method+" "+route.Path] = true
	}
	return registered
}

// classificationGaps returns, each sorted, the registered mutating routes the
// file does not classify (missing) and the file entries no registered route
// matches (stale).
func classificationGaps(registered, classified map[string]bool) (missing, stale []string) {
	for key := range registered {
		if !classified[key] {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)

	for key := range classified {
		if !registered[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	return missing, stale
}

// TestGuardedRoutesCarryAManagedRule is the second half of the guardrail, and
// the one that stops an upstream upgrade from quietly opening a hole: a route
// classified protected-topology or access-expanding but left without a policy
// decision fails CI here.
//
// It checks the decision exists and is spelled correctly. What the decision
// does is checked by exercising the real route table over HTTP in
// pkg/webtests/brazn_managed_mode_test.go, which is also what proves the
// middleware is actually attached to the group each route lives on.
func TestGuardedRoutesCarryAManagedRule(t *testing.T) {
	file := readClassificationFile(t)

	known := make(map[string]bool)
	for _, name := range routes.KnownManagedRules() {
		known[name] = true
	}

	var unenforced, unknown, overreaching []string
	for _, entry := range file.Routes {
		switch {
		case entry.isGuarded() && entry.Managed == "":
			unenforced = append(unenforced, entry.key())
		case entry.Managed != "" && !known[entry.Managed]:
			unknown = append(unknown, entry.key()+" -> "+entry.Managed)
		case !entry.isGuarded() && entry.Managed != "" && entry.Managed != "disabled":
			overreaching = append(overreaching, entry.key()+" -> "+entry.Managed)
		}
	}
	sort.Strings(unenforced)
	sort.Strings(unknown)
	sort.Strings(overreaching)

	if len(unenforced) > 0 {
		t.Errorf("%d guarded route(s) in pkg/routes/%s have no \"managed\" rule:\n\n  %s\n\n"+
			"Every protected-topology and access-expanding route needs one. Managed mode refuses a\n"+
			"guarded route it has no decision for, so shipping without one turns the route off\n"+
			"rather than opening it - but that is a failure to decide, not a decision.\n"+
			"Known rules: %s",
			len(unenforced), classificationFileName, strings.Join(unenforced, "\n  "),
			strings.Join(routes.KnownManagedRules(), ", "))
	}

	if len(unknown) > 0 {
		t.Errorf("%d entr(ies) in pkg/routes/%s name a \"managed\" rule this build does not have:\n\n  %s\n\n"+
			"A misspelled rule refuses every request to that route, which looks like working policy.\n"+
			"Known rules: %s",
			len(unknown), classificationFileName, strings.Join(unknown, "\n  "),
			strings.Join(routes.KnownManagedRules(), ", "))
	}

	if len(overreaching) > 0 {
		t.Errorf("%d ordinary route(s) in pkg/routes/%s carry a policy rule:\n\n  %s\n\n"+
			"An ordinary route may only ever be \"disabled\" - a feature the managed edition does not\n"+
			"offer at all. Anything else would make normal task work depend on entitlement state,\n"+
			"which must keep working while the commercial service is unreachable.",
			len(overreaching), classificationFileName, strings.Join(overreaching, "\n  "))
	}
}

// TestWriteMarkersAreSpelledCorrectly guards the permit list the write
// restriction reads (BRA-1087), and it guards it in the direction that fails
// SILENTLY.
//
// A misspelled "managed" rule refuses a route, which someone notices. A
// misspelled "write" marker also refuses - the gate permits only markers it
// recognises - but the route it refuses is one of the four that must stay
// writable, so what breaks is a customer's ability to pay an invoice, change
// their password or export their data, on the accounts least able to report it.
// Nothing else in CI would see that.
//
// The second assertion is the one a merge needs. These markers are pure
// additions to a shared registry file, which is the shape git takes both sides
// of and gets wrong without raising a conflict: a resolution that dropped every
// "credentials" entry would leave a valid file, a passing build, and an unpaid
// customer locked out of their own password. Requiring each category to still
// have members turns that into a test failure.
func TestWriteMarkersAreSpelledCorrectly(t *testing.T) {
	file := readClassificationFile(t)

	known := make(map[string]bool)
	for _, name := range routes.KnownWriteMarkers() {
		known[name] = true
	}

	seen := make(map[string]int)
	var unknown []string
	for _, entry := range file.Routes {
		if entry.Write == "" {
			continue
		}
		if !known[entry.Write] {
			unknown = append(unknown, entry.key()+" -> "+entry.Write)
			continue
		}
		seen[entry.Write]++
	}
	sort.Strings(unknown)

	if len(unknown) > 0 {
		t.Errorf("%d entr(ies) in pkg/routes/%s name a \"write\" marker this build does not have:\n\n  %s\n\n"+
			"An unrecognised marker is not a permit, so the route is refused for any account whose\n"+
			"writes are restricted to settings - which is the failure nobody sees until a customer\n"+
			"cannot pay.\nKnown markers: %s",
			len(unknown), classificationFileName, strings.Join(unknown, "\n  "),
			strings.Join(routes.KnownWriteMarkers(), ", "))
	}

	for _, marker := range routes.KnownWriteMarkers() {
		if seen[marker] == 0 {
			t.Errorf("no route in pkg/routes/%s carries the %q write marker.\n\n"+
				"Every category in the ruling of 2026-08-03 has routes, so an empty one means entries\n"+
				"were lost - most likely to a merge that took both sides of an addition and dropped\n"+
				"one. Restore them rather than removing the category.",
				classificationFileName, marker)
		}
	}
}
