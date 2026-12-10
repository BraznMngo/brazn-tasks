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

// BRA-914 step 2 acceptance suite: a bot's token never does more than its
// owner's current commercial entitlement allows. Written from the decision
// before the implementation existed. Sebastian's decision 3, verbatim:
//
//	Bots must follow the same effective commercial entitlement as their
//	owner, including any applicable grace period. Existing bot tokens must
//	not bypass the loss of access or bot eligibility. Please reuse the
//	existing enforcement mechanisms and preserve projects, tasks and
//	history. ... the entitlement fix must be in place and tested before
//	customer release.
//
// Read as (the orchestrator's reading, D1-D3):
//
//   - D1. Owner with no live entitlement (cancelled past end and grace,
//     suspended, seat withdrawn, valid_to + grace passed) or on an edition that
//     does not allow bots (Personal): the bot's token is refused on every
//     request, reads included. Owner whose writes are restricted to settings:
//     the bot's writes are refused, its reads still work.
//   - D2. The grace period is the one the existing entitlement code applies.
//   - D3. This holds for a token minted BEFORE the owner's state changed,
//     immediately, without waiting for the token to expire.
//   - Nothing is deleted, and restoring the owner's entitlement makes the same
//     token work again with no manual step.
//   - With a full live Teams or Collaboration entitlement the bot still reads,
//     updates and comments on its own task, as step 1 left it.
//
// Every request goes through the real route table of a managed instance. Every
// bot token here is minted while the owner is live and has a far-future expiry
// (bra914Token: 2099), and the owner's projection is then replaced in the
// database with no sleep in between - so every refusal below is the owner's
// state reaching an already-issued token at once (D3), and none is the token
// lapsing.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/entitlement"
	"code.vikunja.io/api/pkg/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bra914OwnerState is one commercial state of a bot's owner, written as the
// projection the commercial service would deliver. Every field is the raw
// contract value, so a test names the state the way the contract does.
type bra914OwnerState struct {
	edition     string
	seatStatus  string
	effective   string
	validTo     *time.Time
	writeAccess *string
}

// bra914LiveOn is a subscription in good standing on an edition.
func bra914LiveOn(edition string) bra914OwnerState {
	return bra914OwnerState{edition: edition, seatStatus: "active", effective: "active"}
}

// bra914EndedAt is a cancelled subscription whose paid period ends at `end`.
// On the contract's wire a cancellation is an active state with an end date;
// what ends it is valid_to plus the grace period passing.
func bra914EndedAt(edition string, end time.Time) bra914OwnerState {
	state := bra914LiveOn(edition)
	state.validTo = &end
	return state
}

func bra914WriteAccess(value string) *string { return &value }

// bra914S2 is one owner (testuser1, organization admin), their bot, the bot's
// sub-project beneath the Team root with one task in it, two tokens for the
// bot minted while the owner was live, and the history the bot made while
// live: a title it set and a comment it wrote.
type bra914S2 struct {
	*bra914Env

	revision map[int64]int64

	bot   *user.User
	token string // exactly ONE's scopes, bra914AgentScopes
	wide  string // bra914WideScopes, so list and comment reads are in scope

	sub  int64
	task int64

	// history the bot wrote while its owner was live
	botTitle   string
	botComment string
}

func newBRA914S2(t *testing.T, edition string) *bra914S2 {
	t.Helper()

	env := &bra914S2{bra914Env: newBRA914Env(t, edition), revision: map[int64]int64{
		// newBRA914Env's grants are stored at revision 1.
		testuser1.ID: 1,
		testuser6.ID: 1,
	}}

	env.bot = env.bra914Bot(&testuser1, "bot-entitled-agent")
	_, env.token = env.bra914Token(&testuser1, env.bot.ID)
	env.wide = env.bra914WideToken(&testuser1, env.bot.ID)

	env.sub = env.newProject(&testuser1, "Writer (agent-7f3a)", env.teamRoot)
	env.bra914Share(env.sub, env.bot.ID)
	rec := env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", env.sub),
		`{"title":"Draft the brief"}`, &testuser1)
	require.Equal(t, http.StatusCreated, rec.Code, "setup: the owner's task: %s", rec.Body.String())
	env.task = bra914ID(t, rec)

	// The bot's history, made through its own token while its owner is live.
	env.botTitle = "Brief drafted by the bot"
	rec = env.call(http.MethodPatch, env.taskPath(2), fmt.Sprintf(`{"title":%q}`, env.botTitle),
		env.token, "application/merge-patch+json")
	require.Equal(t, http.StatusOK, rec.Code, "setup: the bot's update while live: %s", rec.Body.String())
	env.botComment = "Brief is in the description - the bot"
	rec = env.call(http.MethodPost, env.taskPath(2)+"/comments", fmt.Sprintf(`{"comment":%q}`, env.botComment),
		env.token, "")
	require.Equal(t, http.StatusCreated, rec.Code, "setup: the bot's comment while live: %s", rec.Body.String())
	return env
}

func (env *bra914S2) taskPath(version int) string {
	return fmt.Sprintf("/api/v%d/tasks/%d", version, env.task)
}

// bra914WideToken mints a second token for the bot with bra914WideScopes. A
// user may choose any valid scope for their bot's token, and a refusal on a
// list read must not be the narrow token's 401 for an out-of-scope route.
func (env *bra914S2) bra914WideToken(owner *user.User, botID int64) string {
	env.t.Helper()

	s := db.NewSession()
	defer s.Close()

	token := &models.APIToken{
		Title:          "wide agent token",
		APIPermissions: bra914WideScopes,
		ExpiresAt:      time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
		OwnerID:        botID,
	}
	require.NoError(env.t, token.Create(s, owner))
	require.NoError(env.t, s.Commit())
	return token.Token
}

// setState replaces a user's projection with a correctly signed one carrying
// `state`, at the next revision. This is what a delivered state change looks
// like from this side: one row per subject, replaced.
//
// valid_from is put a year back, so a valid_to in the past is never before it
// and no projection here is refused by the verifier for an inverted window -
// a refusal that would read as "the owner lost access" for the wrong reason.
func (env *bra914S2) setState(u *user.User, state bra914OwnerState) {
	env.t.Helper()

	env.revoke(u.ID)
	env.revision[u.ID]++
	revision := env.revision[u.ID]

	admin := u.ID == testuser1.ID
	var maxCollaborators *int
	if state.edition == entitlement.EditionCollaboration && admin {
		ceiling := 10
		maxCollaborators = &ceiling
	}

	signed, err := json.Marshal(entitlement.Signed{
		ContractVersion: entitlement.ContractVersion,
		Subject: entitlement.Subject{
			OrganizationID: managedTestOrganization,
			UserID:         strconv.FormatInt(u.ID, 10),
		},
		Revision: revision,
		IssuedAt: time.Now().UTC(),
		State: entitlement.State{
			Edition:           state.edition,
			SeatStatus:        state.seatStatus,
			OrganizationAdmin: admin,
			EffectiveState:    state.effective,
			MaxCollaborators:  maxCollaborators,
			WriteAccess:       state.writeAccess,
			ValidFrom:         time.Now().UTC().Add(-400 * 24 * time.Hour),
			ValidTo:           state.validTo,
		},
	})
	require.NoError(env.t, err)
	envelope, err := json.Marshal(map[string]interface{}{
		"signed": json.RawMessage(signed),
		"signature": map[string]string{
			"key_id":    managedTestKeyID,
			"algorithm": "ed25519",
			"value": base64.RawURLEncoding.EncodeToString(
				ed25519.Sign(env.signingKey, entitlement.SigningInput(signed))),
		},
	})
	require.NoError(env.t, err)
	env.storeProjectionIn(u.ID, revision, string(envelope), managedTestOrganization)
}

// bra914Probe is one request the bot's token makes.
type bra914Probe struct {
	name        string
	method      string
	path        string
	body        string
	contentType string
	token       string
	write       bool
	// live is the status the probe gets while the owner is live - the control
	// that makes a refusal of the same probe mean something.
	live int
}

// probes is every request the suite makes with the bot's tokens: ONE's own
// three operations on both API versions, list and comment reads with the wide
// token, and the token-test route, which upstream lets any valid API token
// reach without a scope check at all. A unique `tag` keeps each write's body
// distinct, so an applied write is visible in the store.
func (env *bra914S2) probes(tag string) []bra914Probe {
	merge := "application/merge-patch+json"
	return []bra914Probe{
		{"read the task (v2)", http.MethodGet, env.taskPath(2), "", "", env.token, false, http.StatusOK},
		{"read the task (v1)", http.MethodGet, env.taskPath(1), "", "", env.token, false, http.StatusOK},
		{"update the task (v2)", http.MethodPatch, env.taskPath(2),
			fmt.Sprintf(`{"title":"v2 update %s"}`, tag), merge, env.token, true, http.StatusOK},
		{"update the task (v1)", http.MethodPost, env.taskPath(1),
			fmt.Sprintf(`{"title":"v1 update %s","project_id":%d}`, tag, env.sub), "", env.token, true, http.StatusOK},
		{"comment on the task (v2)", http.MethodPost, env.taskPath(2) + "/comments",
			fmt.Sprintf(`{"comment":"v2 comment %s"}`, tag), "", env.token, true, http.StatusCreated},
		{"comment on the task (v1)", http.MethodPut, env.taskPath(1) + "/comments",
			fmt.Sprintf(`{"comment":"v1 comment %s"}`, tag), "", env.token, true, http.StatusCreated},
		{"list projects (v2, wide token)", http.MethodGet, "/api/v2/projects", "", "", env.wide, false, http.StatusOK},
		{"read the sub-project (v2, wide token)", http.MethodGet,
			fmt.Sprintf("/api/v2/projects/%d", env.sub), "", "", env.wide, false, http.StatusOK},
		{"list the sub-project's tasks (v2, wide token)", http.MethodGet,
			fmt.Sprintf("/api/v2/projects/%d/tasks", env.sub), "", "", env.wide, false, http.StatusOK},
		{"list the task's comments (v2, wide token)", http.MethodGet, env.taskPath(2) + "/comments",
			"", "", env.wide, false, http.StatusOK},
		{"list the task's comments (v1, wide token)", http.MethodGet, env.taskPath(1) + "/comments",
			"", "", env.wide, false, http.StatusOK},
		{"token test, no scope check (v1)", http.MethodGet, "/api/v1/token/test", "", "", env.token, false, http.StatusOK},
	}
}

func (env *bra914S2) send(p bra914Probe) *httptest.ResponseRecorder {
	env.t.Helper()
	return env.call(p.method, p.path, p.body, p.token, p.contentType)
}

// bra914S2Tables is every table a bot's request could write, or the loss of
// access could empty: the bot and its owner, the tokens, the projects and the
// share, the tasks, their comments and assignments.
var bra914S2Tables = []string{
	"users", "api_tokens", "projects", "users_projects", "tasks", "task_comments", "task_assignees",
}

// bra914S2Store reads those tables WHOLE, every row and every column, ordered
// by id. A refused write that landed under another id, a token or a share
// quietly removed, a comment edited in place - each changes this value
// (CLAUDE.md §4, "the evidence moves").
func bra914S2Store(t *testing.T) map[string][]map[string]string {
	t.Helper()

	s := db.NewSession()
	defer s.Close()

	store := make(map[string][]map[string]string, len(bra914S2Tables))
	for _, table := range bra914S2Tables {
		rows, err := s.QueryString("SELECT * FROM " + table + " ORDER BY id")
		require.NoError(t, err, table)
		store[table] = rows
	}
	return store
}

// assertWorks is the live owner's case, probe by probe, with the exact status
// each one gets. It is also the control for every refusal below: the same
// tokens, the same routes, answered.
//
// Guard the guard: the store must MOVE across the live writes, or the
// "nothing changed" assertions elsewhere would hold for a frozen reader.
func (env *bra914S2) assertWorks(t *testing.T, tag string) {
	t.Helper()

	before := bra914S2Store(t)
	for _, p := range env.probes(tag) {
		rec := env.send(p)
		assert.Equalf(t, p.live, rec.Code, "%s with the owner live: %s", p.name, rec.Body.String())
	}
	assert.NotEqual(t, before, bra914S2Store(t), "the live owner's bot writes must reach the store")
	assert.Equal(t, "v1 update "+tag, bra914TaskTitle(t, env.task), "the bot's last update must be applied")
	assert.True(t, bra914Exists(t, "task_comments", "task_id = ? AND author_id = ? AND comment = ?",
		env.task, env.bot.ID, "v2 comment "+tag), "the bot's comment must be stored under the bot")

	// The title the bot just set is now the history a later loss must keep.
	env.botTitle = "v1 update " + tag
}

// bra914ManagedUnavailable is the existing managed refusal for an account with
// no entitlement for what it asks: 403, code 20002, on both API versions
// (errManagedUnavailable, pinned by TestBRA914TopLevelAgentsStaysRefused).
// The decision says "reuse the existing enforcement mechanisms", so this is the
// refusal a bot whose owner lost access gets. The exact code was confirmed
// against the implementation at handover; the decision itself fixes no code.
const bra914ManagedUnavailable = 20002

// assertManagedUnavailable asserts a response IS that refusal - status and
// machine code - and not some other guard's 401 or 404.
func assertManagedUnavailable(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()

	assert.Equalf(t, http.StatusForbidden, rec.Code, "%s must be refused: %s", name, rec.Body.String())
	var refusal struct {
		Code int `json:"code"`
	}
	if assert.NoErrorf(t, json.Unmarshal(rec.Body.Bytes(), &refusal), "%s: %s", name, rec.Body.String()) {
		assert.Equalf(t, bra914ManagedUnavailable, refusal.Code, "%s: the refusal's code: %s", name, rec.Body.String())
	}
}

// assertAllRefused is D1's first half: every probe refused, reads included,
// no task data in any answer, and the store exactly as it was.
func (env *bra914S2) assertAllRefused(t *testing.T, tag string) {
	t.Helper()

	before := bra914S2Store(t)
	for _, p := range env.probes(tag) {
		rec := env.send(p)
		assertManagedUnavailable(t, p.name, rec)
		assert.NotContainsf(t, rec.Body.String(), env.botTitle, "%s leaked the task", p.name)
		assert.NotContainsf(t, rec.Body.String(), env.botComment, "%s leaked the comment", p.name)
	}
	assert.Equal(t, before, bra914S2Store(t),
		"a refused bot must not have written, changed or deleted anything in "+strings.Join(bra914S2Tables, ", "))
}

// assertReadOnly is D1's second half: every read answers as it does live, and
// carries the bot's history; every write is refused BY THE EXISTING WRITE
// RESTRICTION (403, code 20001, its own sentence), and the store is unchanged.
func (env *bra914S2) assertReadOnly(t *testing.T, tag string) {
	t.Helper()

	before := bra914S2Store(t)
	for _, p := range env.probes(tag) {
		rec := env.send(p)
		if !p.write {
			assert.Equalf(t, p.live, rec.Code, "%s must still be answered: %s", p.name, rec.Body.String())
			continue
		}
		requireWriteRestricted(t, p.name, rec.Code, rec.Body.String())
		var refusal struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &refusal), rec.Body.String())
		assert.Equalf(t, 20001, refusal.Code, "%s: the write restriction's code", p.name)
	}

	// The reads carry the data, not just a status.
	rec := env.call(http.MethodGet, env.taskPath(2), "", env.token, "")
	assert.Contains(t, rec.Body.String(), env.botTitle, "the bot must still read its task")
	rec = env.call(http.MethodGet, env.taskPath(2)+"/comments", "", env.wide, "")
	assert.Contains(t, rec.Body.String(), env.botComment, "the bot must still read its comment")

	assert.Equal(t, before, bra914S2Store(t), "a refused write must not have changed anything")
}

// assertHistoryKept checks, by id and content, what the loss of access must not
// take: the bot, both of its tokens, its share, the sub-project, the task with
// the title the bot gave it and the bot's comment. The whole-store equality in
// assertAllRefused already covers it; this says which row went if one does.
func (env *bra914S2) assertHistoryKept(t *testing.T) {
	t.Helper()

	assert.True(t, bra914Exists(t, "users", "id = ? AND bot_owner_id = ?", env.bot.ID, testuser1.ID), "the bot")
	assert.True(t, bra914Exists(t, "api_tokens", "owner_id = ?", env.bot.ID), "the bot's tokens")
	s := db.NewSession()
	tokens, err := s.Table("api_tokens").Where("owner_id = ?", env.bot.ID).Count()
	s.Close()
	require.NoError(t, err)
	assert.Equal(t, int64(2), tokens, "both of the bot's tokens")
	assert.True(t, bra914Exists(t, "users_projects", "project_id = ? AND user_id = ?", env.sub, env.bot.ID), "the share")
	assert.True(t, bra914Exists(t, "projects", "id = ?", env.sub), "the sub-project")
	assert.Equal(t, env.botTitle, bra914TaskTitle(t, env.task), "the task, with the bot's title")
	assert.True(t, bra914Exists(t, "task_comments", "task_id = ? AND author_id = ? AND comment = ?",
		env.task, env.bot.ID, env.botComment), "the bot's comment")
}

// assertRestored is "restoring the owner's entitlement makes the same token
// work again with no manual step", plus history read back through the bot's own
// token after the restore.
func (env *bra914S2) assertRestored(t *testing.T, state bra914OwnerState) {
	t.Helper()

	env.setState(&testuser1, state)
	rec := env.call(http.MethodGet, env.taskPath(2)+"/comments", "", env.wide, "")
	require.Equal(t, http.StatusOK, rec.Code, "after the restore: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), env.botComment, "the bot's earlier comment must be back in view")
	env.assertWorks(t, "after-restore")
}

// TestBRA914QAOwnerLiveKeepsTheBotAsStepOneLeftIt is the last bullet: with a
// full live Teams or Collaboration entitlement the bot reads, updates and
// comments on its own task with ONE's scopes, on both API versions. A cancelled
// subscription still inside its paid period is live too (the existing rule:
// a cancelled customer keeps what they paid for to the end).
//
// MUTATION CLAIM, as run on 866b95043 (step 1 + the developer's 919c44cbb):
// reading the entitlement of the bot itself instead of its owner
// (EntitlementForToken(s, bot.ID, ...) in refuseBotBeyondItsOwner - a bot has
// no projection) makes every case here fail with 403/20002.
func TestBRA914QAOwnerLiveKeepsTheBotAsStepOneLeftIt(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition, func(t *testing.T) {
			env := newBRA914S2(t, edition)
			env.assertWorks(t, "live")
		})
		t.Run(edition+" cancelled, paid period still running", func(t *testing.T) {
			env := newBRA914S2(t, edition)
			env.setState(&testuser1, bra914EndedAt(edition, time.Now().UTC().Add(30*24*time.Hour)))
			env.assertWorks(t, "paid-period")
		})
	}
}

// TestBRA914QABotLosesEverythingWithItsOwner is D1's first half and D3, then
// the restore: for each way the owner loses access or bot eligibility, a token
// minted while they were live is refused on every probe at once, nothing is
// written or deleted, and putting the owner back makes the same token work.
//
// MUTATION CLAIMS, as run on 866b95043:
//   - the gate not calling refuseBotBeyondItsOwner at all (also the base build
//     cdc3a2fcc): every case fails - reads answer 200 with the task, writes are
//     applied, the store moves.
//   - its `owner == nil` branch permitting instead of refusing: the four
//     no-live-entitlement cases fail; Personal and Community still pass.
//   - its edition check (`!allowsBots`) disabled: exactly the Personal and
//     Community cases fail.
//   - the call moved below `if !guarded { return next(c) }`, so it runs only
//     on classified routes: every case fails (task reads and updates are
//     ordinary, unclassified routes).
//   - the `owner == nil` branch deleting the bot's shares before refusing:
//     the four no-live-entitlement cases fail on the whole-store comparison
//     and on "the share", and the restore fails (the bot reads 403).
func TestBRA914QABotLosesEverythingWithItsOwner(t *testing.T) {
	ended := time.Now().UTC().Add(-config.BraznEntitlementGrace.GetDuration() - time.Hour)

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		suspended := bra914LiveOn(edition)
		suspended.effective = "suspended"
		withdrawn := bra914LiveOn(edition)
		withdrawn.seatStatus = "inactive"

		losses := []struct {
			name  string
			state *bra914OwnerState // nil: the projection is gone
		}{
			{"cancelled, past the end and the grace period", ptrTo(bra914EndedAt(edition, ended))},
			{"subscription suspended", &suspended},
			{"seat withdrawn", &withdrawn},
			{"no projection at all", nil},
			{"moved to Personal, which has no bots", ptrTo(bra914LiveOn(entitlement.EditionPersonal))},
			{"moved to Community, which has no bots", ptrTo(bra914LiveOn(entitlement.EditionCommunity))},
		}
		for _, loss := range losses {
			t.Run(edition+" "+loss.name, func(t *testing.T) {
				env := newBRA914S2(t, edition)
				env.assertWorks(t, "before")

				if loss.state == nil {
					env.revoke(testuser1.ID)
				} else {
					env.setState(&testuser1, *loss.state)
				}
				env.assertAllRefused(t, "lost")
				env.assertHistoryKept(t)
				env.assertRestored(t, bra914LiveOn(edition))
			})
		}
	}
}

func ptrTo(state bra914OwnerState) *bra914OwnerState { return &state }

// TestBRA914QABotIsReadOnlyWhileItsOwnerIs is D1's second half: the owner's
// writes are restricted to settings (trial ended, invoice unpaid past grace,
// unconfirmed sign-up - one `settings_only` on the wire for all three), so the
// bot's writes are refused by the existing write restriction and its reads
// still work. An unrecognised write_access restricts too, as the existing
// mechanism reads it fail-closed. Then `full` arrives and the same token
// writes again.
//
// MUTATION CLAIMS, as run on 866b95043: disabling refuseBotBeyondItsOwner's
// `owner.WriteRestricted && !IsReadOnlyMethod(...)` branch fails all four
// cases (writes applied, store moves); dropping its `!IsReadOnlyMethod` half,
// so reads are refused too, fails all four on the read probes.
func TestBRA914QABotIsReadOnlyWhileItsOwnerIs(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		for _, value := range []string{entitlement.WriteAccessSettingsOnly, "frozen-by-a-newer-producer"} {
			t.Run(edition+" write_access "+value, func(t *testing.T) {
				env := newBRA914S2(t, edition)
				env.assertWorks(t, "before")

				restricted := bra914LiveOn(edition)
				restricted.writeAccess = bra914WriteAccess(value)
				env.setState(&testuser1, restricted)
				env.assertReadOnly(t, "restricted")
				env.assertHistoryKept(t)

				full := bra914LiveOn(edition)
				full.writeAccess = bra914WriteAccess(entitlement.WriteAccessFull)
				env.assertRestored(t, full)
			})
		}
	}
}

// TestBRA914QABotKeepsTheOwnersGracePeriod is D2 on both sides of the
// boundary, with the grace period this instance is configured with and no
// other: an owner whose paid period ended less than one grace period ago keeps
// their bot; one whose paid period ended more than one grace period ago does
// not. The owner's own next session is checked to agree, which is what "the
// same effective entitlement as their owner" means.
//
// The inside case's end date is in the PAST (required below), so it passes
// only if the grace period is applied: a guard that ignores grace fails it.
// MUTATION CLAIMS, as run on 866b95043: the bot's check computed with a zero
// grace (signed.ForToken(time.Now(), 0) in place of EntitlementForToken) fails
// both "inside" cases; the check removed or its `owner == nil` refusal
// permitting fails both "past" cases.
func TestBRA914QABotKeepsTheOwnersGracePeriod(t *testing.T) {
	grace := config.BraznEntitlementGrace.GetDuration()
	margin := 10 * time.Minute
	require.Greater(t, grace, 2*margin, "the fixture needs a grace period longer than its margins")

	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		t.Run(edition+" inside the grace period", func(t *testing.T) {
			env := newBRA914S2(t, edition)
			end := time.Now().UTC().Add(-grace + margin)
			require.True(t, end.Before(time.Now()), "the paid period must already have ended")

			env.setState(&testuser1, bra914EndedAt(edition, end))
			require.True(t, env.tokenIsEntitled(&testuser1), "the owner is still entitled inside grace")
			env.assertWorks(t, "inside-grace")
		})
		t.Run(edition+" past the grace period", func(t *testing.T) {
			env := newBRA914S2(t, edition)
			env.assertWorks(t, "before")

			env.setState(&testuser1, bra914EndedAt(edition, time.Now().UTC().Add(-grace-margin)))
			require.False(t, env.tokenIsEntitled(&testuser1), "the owner is no longer entitled past grace")
			env.assertAllRefused(t, "past-grace")
			env.assertHistoryKept(t)
		})
	}
}

// TestBRA914QABotGraceIsTheConfiguredOne pins that the bot's grace is the
// configured value (brazn.entitlementgrace), not a constant of its own. With
// the grace set to one hour, an end 70 minutes ago is past it - under the
// 24-hour default it would not be - and an end 50 minutes ago is inside it -
// under a zero grace it would not be.
//
// MUTATION CLAIMS, as run on 866b95043: a hard-coded 24h grace
// (signed.ForToken(time.Now(), 24*time.Hour)) fails "70 minutes"; a zero grace
// fails "50 minutes".
func TestBRA914QABotGraceIsTheConfiguredOne(t *testing.T) {
	for _, c := range []struct {
		name   string
		ago    time.Duration
		works  bool
		reason string
	}{
		{"ended 50 minutes ago", 50 * time.Minute, true, "inside a one-hour grace"},
		{"ended 70 minutes ago", 70 * time.Minute, false, "past a one-hour grace"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newBRA914S2(t, entitlement.EditionTeams)
			setConfigForTest(t, config.BraznEntitlementGrace, "1h")
			env.assertWorks(t, "before")

			env.setState(&testuser1, bra914EndedAt(entitlement.EditionTeams, time.Now().UTC().Add(-c.ago)))
			require.Equal(t, c.works, env.tokenIsEntitled(&testuser1), "the owner's own answer, %s", c.reason)
			if c.works {
				env.assertWorks(t, "configured-grace")
			} else {
				env.assertAllRefused(t, "configured-grace")
			}
		})
	}
}

// TestBRA914QABotFollowsItsOwnerNotTheProjectsOwner: "Bots must follow the
// same effective commercial entitlement as THEIR OWNER." The bot is given a
// colleague's project (set up through the model - the API keeps a bot on its
// owner's sub-project, but the property is about whose entitlement counts, not
// about how the share came to be). The colleague losing access changes
// nothing for the bot; the bot's owner losing access refuses it, though the
// project's owner is still live.
//
// MUTATION CLAIMS: keyed on the bot itself (bot.ID), both cases fail - run on
// 866b95043. Keyed on the project's owner: NOT run, reasoned - the first case
// would be refused and the second admitted, so both fail. Removing the owner
// check (the gate not calling it) fails the second case - run.
func TestBRA914QABotFollowsItsOwnerNotTheProjectsOwner(t *testing.T) {
	setup := func(t *testing.T) (*bra914S2, string) {
		env := newBRA914S2(t, entitlement.EditionTeams)
		colleagues := env.newProject(&testuser6, "Colleague's project", 0)
		env.bra914Share(colleagues, env.bot.ID)
		rec := env.request(http.MethodPost, fmt.Sprintf("/api/v2/projects/%d/tasks", colleagues),
			`{"title":"Colleague's task"}`, &testuser6)
		require.Equal(t, http.StatusCreated, rec.Code, "setup: the colleague's task: %s", rec.Body.String())
		path := fmt.Sprintf("/api/v2/tasks/%d", bra914ID(t, rec))

		rec = env.call(http.MethodGet, path, "", env.token, "")
		require.Equal(t, http.StatusOK, rec.Code, "control: the bot reads the colleague's task: %s", rec.Body.String())
		return env, path
	}
	suspended := bra914LiveOn(entitlement.EditionTeams)
	suspended.effective = "suspended"

	t.Run("the project's owner loses access, the bot's owner does not", func(t *testing.T) {
		env, path := setup(t)
		env.setState(&testuser6, suspended)
		require.False(t, env.tokenIsEntitled(&testuser6), "fixture: the colleague has lost access")

		rec := env.call(http.MethodGet, path, "", env.token, "")
		assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		env.assertWorks(t, "colleague-lost")
	})
	t.Run("the bot's owner loses access, the project's owner does not", func(t *testing.T) {
		env, path := setup(t)
		env.setState(&testuser1, suspended)
		require.True(t, env.tokenIsEntitled(&testuser6), "fixture: the colleague is still live")

		rec := env.call(http.MethodGet, path, "", env.token, "")
		assertManagedUnavailable(t, "the colleague's task", rec)
		assert.NotContains(t, rec.Body.String(), "Colleague's task")
		env.assertAllRefused(t, "owner-lost")
	})
}

// setAccountStatus sets a user's account status through the model, the way an
// administrator disabling an account or a lockout would.
func (env *bra914S2) setAccountStatus(u *user.User, status user.Status) {
	env.t.Helper()

	s := db.NewSession()
	defer s.Close()

	require.NoError(env.t, (&user.User{ID: u.ID}).SetStatus(s, status))
	require.NoError(env.t, s.Commit())
}

// requireOwnerEntitlementLive asserts the owner's projection is still in force,
// so a refusal in the account-status cases cannot be the entitlement's.
func requireOwnerEntitlementLive(t *testing.T) {
	t.Helper()

	s := db.NewSession()
	defer s.Close()
	require.NotNil(t, models.EntitlementForToken(s, testuser1.ID, time.Now()),
		"fixture: the owner's entitlement must still be live, so only the account status changed")
}

// TestBRA914QABotStopsWithItsOwnersAccount is the coordinator's Gate 2 ruling
// on decision 3's "loss of access": an owner whose account is Disabled
// (users.status 2) or Locked (3) has lost access, so the bot's existing token
// is refused on every request, reads included, with 403 and code 20002; when
// the owner is Active again the same token works, and nothing was deleted. An
// owner in StatusEmailConfirmationRequired (1), which an ordinary email change
// sets, keeps a working bot.
//
// The owner's entitlement stays live throughout (required below), so these
// refusals can only be the account status.
//
// MUTATION CLAIMS, as run on 800ec6052 (the developer's 561608b1f merged):
// disabling the `err != nil || ownerShutOut` refusal in refuseBotBeyondItsOwner
// fails all four Disabled and Locked cases - upstream checks only the BOT's own
// status when it validates an API token (auth.ValidateAPITokenString), so the
// bot reads 200 and its writes are applied (the same failure the build without
// the fix, d1e6ac457, gave). Adding StatusEmailConfirmationRequired to that
// guard's status list fails both email-confirmation cases with 403/20002.
func TestBRA914QABotStopsWithItsOwnersAccount(t *testing.T) {
	for _, edition := range []string{entitlement.EditionTeams, entitlement.EditionCollaboration} {
		for _, c := range []struct {
			name   string
			status user.Status
		}{
			{"disabled", user.StatusDisabled},
			{"locked", user.StatusAccountLocked},
		} {
			t.Run(edition+" owner "+c.name, func(t *testing.T) {
				env := newBRA914S2(t, edition)
				env.assertWorks(t, "before")

				env.setAccountStatus(&testuser1, c.status)
				requireOwnerEntitlementLive(t)
				env.assertAllRefused(t, "account-"+c.name)
				env.assertHistoryKept(t)

				env.setAccountStatus(&testuser1, user.StatusActive)
				rec := env.call(http.MethodGet, env.taskPath(2)+"/comments", "", env.wide, "")
				require.Equal(t, http.StatusOK, rec.Code, "after the owner is Active again: %s", rec.Body.String())
				assert.Contains(t, rec.Body.String(), env.botComment, "the bot's earlier comment must be back in view")
				env.assertWorks(t, "account-active-again")
			})
		}
		t.Run(edition+" owner awaiting email confirmation", func(t *testing.T) {
			env := newBRA914S2(t, edition)
			env.setAccountStatus(&testuser1, user.StatusEmailConfirmationRequired)
			requireOwnerEntitlementLive(t)
			env.assertWorks(t, "email-confirmation")
		})
	}
}
