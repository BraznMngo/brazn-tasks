/**
 * view-settings.js — the settings view (BRA-1358): Account, Organization, Team management.
 *
 * Ported from the prototype's `settingsPage()` / `accountSettings()` / `organizationSettings()` /
 * `teamManagement()` (prototype-pristine.html:1086-1133) and its fifteen settings modals
 * (:1150-1230). The prototype is the scope bar (bar 10): every control it draws is here, and
 * nothing it leaves out has been added. Every `isLive(` branch collapsed to its live arm, so the
 * demo fixtures, the role switcher and `state.accountDeleted` (the demo arm of
 * confirm-delete-account, :1405 — the live arm at :1404 opens the "Deletion requested" modal
 * instead) are gone with them.
 *
 * WHAT THIS FILE MAY DO. It renders markup and calls api.js. It defines no route, no service
 * method and no model field (bar 1), and it never builds a URL itself — every path below comes
 * from an api.js export, which is what keeps the /api/v1, /api/v2 and /v1 prefixes in one place
 * (bar 6, ruling C16).
 *
 * ONE DECLARED EXCEPTION, and it is declared rather than quiet: `readAvatarObjectUrl` (§1c) issues
 * its own `fetch` for `GET /api/v2/avatar/{username}`, because api.js exports the avatar UPLOAD and
 * the provider set but nothing that returns the image bytes, and this file may not add one to it.
 * The BASE still comes from api.js (`forkV2Url`), so the prefix decision bar 6 is about is still
 * made in one place, and the 401 path defers to api.js's own `refreshSession()` rather than
 * carrying a second copy of the refresh policy. The report asks for `api.getAvatarBlob()`, after
 * which the exception disappears.
 *
 * GATES ARE DECLARED, NEVER DECIDED HERE (ruling C4). Every gated node is emitted unconditionally
 * with `data-requires`; app.js resolves it and either hides it or leaves it visible, disabled and
 * carrying a reason. The one exception is a control refused by a fact no gate token can express —
 * an absent route, or `can_create_team:false` — which is emitted already refused and WITHOUT
 * `data-requires`, because `applyGates` releases any node whose gate passes and would hand the
 * control back (app.js `releaseControl`).
 *
 * BAR 8 IS THE REASON EVERY COMMERCIAL PATH LOOKS OVERBUILT. `/v1` answers 200 with the failure in
 * the body, and on an instance with no commercial service the fork's static handler answers with
 * the SPA's index.html at 200 as well. `api.readCommercialResult` (ruling C14) is therefore the
 * only thing allowed to decide, and no toast claims "sent", "revoked" or "transferred" before its
 * `ok` is true. Seat numbers are re-read from the FORK organization endpoint afterwards, never
 * taken from the commercial response.
 */

import * as api from './api.js';
import {t, currentLocale} from './i18n.js';
// The browser-side half of the site-wide lockout: the ONLY way this front end
// builds an address to navigate to, so a control here can never send somebody
// into the old application (BRA-1475).
import {oneUrl} from './pages.js';
import {timezoneOptions, zoneLabel} from './timezones.js';
import {
  DENY,
  closeModal,
  currentUserId,
  describeCommercialRefusal,
  describeForkError,
  editionMessageKey,
  formatDate,
  getOrganization,
  getSettings,
  getTeamState,
  getUser,
  getViewState,
  openModal,
  publishedAddress,
  readSeatMeter,
  refusalText,
  registerActions,
  registerView,
  reloadOrganization,
  reloadUser,
  renderRefusal,
  requestRender,
  requiredSeatsForTeams,
  setViewState,
  toast,
} from './app.js';

/* ------------------------------------------------------------------ *
 * 1. Local primitives
 * ------------------------------------------------------------------ */

const NS = 'settings';

/**
 * The six icons these three tabs use, lifted verbatim from the prototype's `ICON` map
 * (prototype-pristine.html:512-539). They live here rather than in app.js because app.d.ts is the
 * view modules' contract and exports no icon helper: a view owns its own glyphs.
 */
const ICON = Object.freeze({
  close: '<path d="M6 6l12 12M18 6 6 18"/>',
  edit: '<path d="m4 16-.8 4 4-.8L18 8.4 15.6 6z"/><path d="m14.5 7.2 2.3 2.3"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  download: '<path d="M12 3v12M8 11l4 4 4-4"/><path d="M5 20h14"/>',
  image: '<rect x="4" y="4" width="16" height="16" rx="2"/><circle cx="9" cy="9" r="1.5"/><path d="m5 17 4-4 3 3 2-2 5 5"/>',
  info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 8h.01"/>',
});

/** `aria-hidden` on every glyph, exactly as the prototype's `ic()` does (:541). */
function ic(name) {
  return `<svg viewBox="0 0 24 24" aria-hidden="true">${ICON[name]}</svg>`;
}

function esc(value) {
  return String(value ?? '').replace(/[&<>"']/g, (ch) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[ch]));
}

/**
 * A translated string, escaped for insertion into markup. Every user-facing string in this file
 * goes through here or through `t()` — there are no English literals (brief, i18n).
 */
function tx(key, params) {
  return esc(t(key, params));
}

/** ` · ` as a catalogue value, because the separator is not the same glyph in every language. */
function joinParts(parts) {
  return parts.filter(Boolean).join(t('one.common.separator'));
}

/**
 * Format a seat-proration quote for the confirmation modal (BRA-1442).
 * Reads only `base_minor` and `currency` from `SeatProration`. Returns null when
 * there is nothing to charge (`null` proration, non-positive amount, or unreadable fields).
 */
function formatSeatProrationDue(proration) {
  if (proration === null || typeof proration !== 'object') return null;
  const minor = proration.base_minor;
  const currency = proration.currency;
  if (!Number.isInteger(minor) || minor <= 0) return null;
  if (typeof currency !== 'string' || currency.trim() === '') return null;
  return formatMinor(minor, currency.trim());
}

/** An amount in minor units, written as money in the reader's language, or null when it cannot be. */
function formatMinor(minor, currency) {
  try {
    return new Intl.NumberFormat(currentLocale(), {style: 'currency', currency}).format(minor / 100);
  } catch {
    return null;
  }
}

/**
 * The refused-in-markup state: a control the SERVER or the ROUTE TABLE refuses, not a gate.
 * Carries no `data-requires` on purpose — `applyGates` would release it (see the file header).
 * `isRefused` in app.js walks ancestors, so putting this on a group blocks its buttons too; the
 * button inside still gets its own `aria-disabled`, because a wrapper cannot announce anything.
 */
function refusedGroup(reason, extraClass = '') {
  const classes = extraClass === '' ? 'is-refused' : `${extraClass} is-refused`;
  return `class="${esc(classes)}" data-deny-reason="${esc(reason)}"`;
}

/**
 * The sentence that goes with it. `data-refusal-source="server"` matters: `applyGates` clears
 * only `gate`-sourced sentences on a re-render, so this survives one (app.js `clearRefusal`).
 */
function refusalNote(text, {notice = false} = {}) {
  const className = notice ? 'notice refusal-text' : 'refusal-text';
  return `<p class="${className}" data-refusal-source="server">${esc(text)}</p>`;
}

function displayName(user) {
  const name = typeof user?.name === 'string' && user.name.trim() !== '' ? user.name.trim() : null;
  return name ?? user?.username ?? '';
}

/** Two letters at most, from the display name — the prototype's `initials()` (:597). */
function initials(user) {
  const source = displayName(user);
  const words = String(source).trim().split(/\s+/).filter(Boolean);
  if (words.length === 0) return '?';
  const letters = words.length === 1 ? words[0].slice(0, 2) : words[0][0] + words[1][0];
  return letters.toUpperCase();
}

function scratch() {
  return getViewState(NS);
}

/* ------------------------------------------------------------------ *
 * 1b. THE ACCOUNT OVERLAY IS GONE. `reloadUser()` is the single path now.
 *
 * What used to live here: a private copy of the account (`accountUser()` / `accountSettings()` /
 * `refreshAccount()`) held in this view's own scratch state, written from its own
 * `GET /api/v2/user`, and preferred over `getUser()` / `getSettings()` by every account-tab read.
 * It existed because `app.js` read the user ONCE in `boot()` and exported no way to re-read it —
 * so a saved timezone was correct on the server and stale on screen (PM finding 4).
 *
 * `app.js` now exports `reloadUser()`, which reads `GET /api/v2/user` once, adopts the body into
 * `state` and re-renders only when it actually differs. Every read below is therefore `getUser()`
 * and `getSettings()` again — app.js's copy, which after an awaited `reloadUser()` IS the fresh
 * one.
 *
 * REMOVING IT FIXES MORE THAN IT TIDIES, which is why it is a deletion rather than a wrapper. An
 * overlay can only correct what THIS view reads: the colour scheme and the `Intl` formatters are
 * applied by app.js's `adoptAccount`, so a timezone saved through the overlay reached the server
 * and the select, and every date on the task view kept formatting in the old zone until a page
 * reload. It also cost a second `GET /api/v2/user` on every save — the view's read and app.js's
 * throttled resync — where `reloadUser()` is a single in-flight promise both share.
 *
 * ONE BEHAVIOUR IS UNCHANGED AND IS THE POINT OF EVERY `await` below: the re-read is awaited
 * BEFORE the toast, so a success message never lands ahead of the value it describes. A failed
 * re-read is still not a failed write — `reloadUser()` logs it, resolves false and leaves the
 * previous copy standing; only `SessionLostError` rejects, and app.js owns that surface.
 * ------------------------------------------------------------------ */

/**
 * S5. THE ADDRESS IS NOT ON THE WIRE, and that is a server fact rather than a bug in this file.
 *
 * `GET /api/v2/user` embeds `user.User`, whose `Email` is `json:"email,omitempty"`
 * (pkg/user/user.go:96) — but the handler reads the row through
 * `models.GetUserOrLinkShareUser` → `user.GetUserByID` → `getUser(s, u, false)`, and that last
 * argument is what blanks it: `if !withEmail { userOut.Email = "" }` (pkg/user/user.go:332-334).
 * `omitempty` then drops the key entirely. The v1 `/user` handler is the same code
 * (pkg/routes/api/v1/user_show.go:64) and the JWT carries no address either
 * (pkg/modules/auth/auth.go:244-249), so NO endpoint this page may call answers with it.
 *
 * This reads the field anyway rather than hard-coding the absence: `GetUserWithEmail` is one
 * argument away in the same function, so the day the fork passes `true` there this line starts
 * showing the address with no change here. Until then the sentence beside it says why it is blank,
 * which is the honest render — an empty row is what the PM reported as "does not show the current
 * email address", and it looked broken because nothing on screen said it was not.
 */
function accountEmail() {
  const email = getUser()?.email;
  return typeof email === 'string' ? email.trim() : '';
}

/* ------------------------------------------------------------------ *
 * 1c. The avatar image
 *
 * `GET /api/v2/avatar/{username}?size=` is a real route (pkg/routes/api/v2/avatar.go:52) and is
 * AUTHENTICATED like every other one (its own Description says so, :50) — it is not in
 * `unauthenticatedAPIPaths` (pkg/routes/routes.go:349-379). So a bare `<img src>` cannot load it:
 * an `<img>` sends no `Authorization` header and the page's bearer lives in a module variable, not
 * a cookie. It has to be fetched and turned into an object URL, which is what the Vue app does for
 * the same route (frontend/src/models/user.ts:29, `avatarService.getBlobUrl`).
 *
 * That is why both views drew initials and said so. The initials fallback stays — it is what shows
 * before the bytes arrive and whenever they do not — but the circle now shows the real avatar,
 * which is what makes an upload visible (PM finding 1).
 * ------------------------------------------------------------------ */

/** 58 px circle (one.css `.profile-avatar`) at 2×, so it is not soft on a retina display. */
const AVATAR_SIZE = 116;

/**
 * Identity of the image currently wanted: whose it is, and which upload generation.
 * `avatarVersion` is bumped by `saveAvatar` AFTER BOTH CALLS, and that bump is the whole
 * cache-busting mechanism — a new key forces a re-read, and the re-read produces a new object URL,
 * so the `<img src>` changes and the browser cannot paint the old bytes.
 */
function avatarKey(user) {
  return `${user?.username ?? ''}|${scratch().avatarVersion ?? 0}`;
}

/**
 * Read the avatar once per key. Re-entrant by design: `mount` runs on every render and this is
 * what makes it a no-op after the first.
 *
 * The read is fire-and-forget on purpose. It is decorative, `mount` is synchronous, and a slow or
 * refused avatar must never delay or fail the tab around it.
 */
function ensureAvatar() {
  const user = getUser();
  const username = user?.username ?? '';
  if (username === '') return;

  const key = avatarKey(user);
  if (scratch().avatarKey === key) return;
  // Written BEFORE the await: a second render during the fetch must not start a second one.
  setViewState(NS, {avatarKey: key});

  readAvatarObjectUrl(username).then((url) => {
    // The key moved while this was in flight — another upload, or another account. The bytes are
    // for a picture nobody is asking for any more, so the URL is released rather than shown.
    if (scratch().avatarKey !== key) {
      if (url !== null) URL.revokeObjectURL(url);
      return;
    }
    const previous = scratch().avatarUrl ?? null;
    if (previous === url) return;
    setViewState(NS, {avatarUrl: url});
    // Revoked only after the state no longer points at it, and only once: revoking a URL that is
    // still an `<img src>` blanks the picture that is currently on screen.
    if (typeof previous === 'string') URL.revokeObjectURL(previous);
    requestRender();
  });
}

/**
 * The one request this view issues itself, and the deviation is recorded rather than quiet.
 *
 * The PREFIX still comes from `api.js` (`forkV2Url`), which is the whole point of the file
 * header's "never builds a URL itself" rule — bar 6 and ruling C16 are about which of the three
 * bases a path is hung off, and that decision is still made in one place. What is NOT in api.js is
 * a binary avatar read; it exports the upload and the provider set but nothing that returns the
 * image, and this file may not add one to it. Requested in the report as `getAvatarBlob()`, after
 * which this function becomes a one-line call.
 *
 * `cache: 'reload'` IS THE CACHE-BUSTER, in place of a `?v=` parameter. The parameter would be the
 * usual trick, but `avatarGet`'s input declares `username` and `size` and nothing else
 * (pkg/routes/api/v2/avatar.go:37-40) — hanging an undeclared parameter off a Huma-validated route
 * to defeat a browser cache is betting the fix on a validator's leniency. `cache: 'reload'`
 * bypasses the HTTP cache for this request outright, needs nothing from the server, and cannot be
 * rejected by it.
 *
 * The 401 path mirrors `api.js`'s own `authedFetch` (api.js:337-352) rather than reinventing it:
 * `refreshSession()` is api.js's SINGLE IN-FLIGHT refresh promise, so a stale token here waits on
 * the same refresh every other call waits on and cannot start a second one. One retry, then give
 * up — a second 401 on a token minted seconds ago is not a token problem. Nothing here marks the
 * session lost: an avatar is not the request that should end someone's session.
 */
async function readAvatarObjectUrl(username) {
  const url = api.forkV2Url(`avatar/${encodeURIComponent(username)}?size=${AVATAR_SIZE}`);
  try {
    let res = await avatarFetch(url, api.getToken());
    if (res.status === 401) {
      const token = await api.refreshSession();
      if (token === null) return null;
      res = await avatarFetch(url, token);
    }
    // No `outcome` check and no JSON check: this is a fork route returning image bytes, not a
    // commercial one (bar 8 is about `/v1`). A non-2xx simply means "no picture", and the
    // initials fallback is already on screen.
    if (!res.ok) return null;
    const blob = await res.blob();
    return blob.size === 0 ? null : URL.createObjectURL(blob);
  } catch (err) {
    console.error('[one/settings] avatar read failed', err);
    return null;
  }
}

function avatarFetch(url, token) {
  const headers = {Accept: 'image/*'};
  if (typeof token === 'string' && token !== '') headers.Authorization = `Bearer ${token}`;
  return fetch(url, {method: 'GET', headers, credentials: 'same-origin', cache: 'reload'});
}

/* ------------------------------------------------------------------ *
 * 2. Organization-shaped reads
 *
 * All of these read the FORK organization payload that app.js already loaded. The commercial
 * service is never the source for a seat number or a roster (brief, "Mis-wired calls").
 * ------------------------------------------------------------------ */

function organizationTeams() {
  const teams = getOrganization()?.teams;
  return Array.isArray(teams) ? teams : [];
}

function organizationMembers() {
  const members = getOrganization()?.members;
  return Array.isArray(members) ? members : [];
}

/**
 * The team the Team-management tab is pointed at. Defaults to the payload's own `primary` team
 * and falls back to the first listed — `primary` is server-carried precisely so a client never
 * infers "the first one" (brief, §1.4).
 */
function selectedTeam() {
  const teams = organizationTeams();
  if (teams.length === 0) return null;
  const wanted = scratch().selectedTeamId;
  const chosen = teams.find((team) => String(team.team_id) === String(wanted));
  return chosen ?? teams.find((team) => team.primary === true) ?? teams[0];
}

/** The roster `GET /api/v2/teams/{id}` returned, or `[]` when that read was refused (ruling C11). */
function teamMembers(teamId) {
  const members = getTeamState(teamId)?.team?.members;
  return Array.isArray(members) ? members : [];
}

/** A 403 on the team read is the EXPECTED case for the commercially provisioned primary team. */
function isTeamMember(teamId) {
  const me = currentUserId();
  if (me === null) return false;
  return teamMembers(teamId).some((member) => member?.id === me);
}

/** `administrator` is never null in a 200 (brief, §1.4), but a bad payload must not throw. */
function organizationAdministratorId() {
  const administrator = getOrganization()?.administrator;
  return administrator?.user_id ?? administrator?.id ?? null;
}

function isOrganizationAdministrator(member) {
  const adminId = organizationAdministratorId();
  const memberId = memberUserId(member);
  return adminId !== null && memberId !== null && String(memberId) === String(adminId);
}

/** Fork user id on a team roster row (`id`) or an organization member (`user_id`). */
function memberUserId(member) {
  if (member == null) return null;
  if (member.user_id != null) return member.user_id;
  if (member.id != null) return member.id;
  return null;
}

/**
 * BRA-1469 / BRA-1068: Administrator (org admin), Member (holds an org seat),
 * or External member (on the team roster without an org seat). Derived — never
 * a stored flag.
 */
function memberRoleBadge(member) {
  if (isOrganizationAdministrator(member)) {
    return {className: 'admin', label: tx('organization.members.roleAdministrator')};
  }
  const id = memberUserId(member);
  const inOrganization = id !== null && organizationMembers().some(
    (row) => String(row?.user_id ?? row?.id ?? '') === String(id),
  );
  if (inOrganization) {
    return {className: '', label: tx('organization.members.roleMember')};
  }
  return {className: 'external', label: tx('organization.members.roleExternal')};
}

/** True when the string looks like a complete email (local@domain), not a fragment. */
function looksLikeFullEmail(value) {
  const trimmed = String(value ?? '').trim();
  if (trimmed === '' || trimmed.includes(' ')) return false;
  const at = trimmed.indexOf('@');
  if (at < 1) return false;
  const domain = trimmed.slice(at + 1);
  return domain.includes('.') && !domain.startsWith('.') && !domain.endsWith('.');
}

/* ------------------------------------------------------------------ *
 * 3. The view
 * ------------------------------------------------------------------ */

function render(ctx) {
  return hero() + nav(ctx) + `<div class="settings-body">${tabBody(ctx)}</div>`;
}

/**
 * The hero. `#app` already carries `settings-window` (app.js `render`), so this must not wrap
 * itself in it again the way the prototype's `settingsPage()` did (:1089).
 *
 * The logo pair is the shell's `<template>`; reading its `innerHTML` serialises both `<img>`s, and
 * app.js hydrates their `data-i18n-alt` once they are ordinary nodes inside `#app`.
 */
function hero() {
  const user = getUser();
  const logo = document.getElementById('brandLogo')?.innerHTML ?? '';
  return `<header class="settings-hero">${logo}<div>
    <div class="settings-title">${tx('one.brand.settingsPage')}</div>
  </div><div class="settings-role">
    <strong>${esc(displayName(user))}</strong>
    <span>${esc(editionLine())}</span>
  </div></header>`;
}

/**
 * "ONE Teams · Administrator" — OR "Administrator" alone. Two facts, two sources, and the round-1
 * finding was that one node carried both under ONE gate.
 *
 * THE ROLE DOES NOT COME FROM THE EDITION CLAIM. `roleLabel()` says Administrator because the
 * organization read returned 200 (ruling C1.5 — organization surfaces are gated on that read, never
 * on the edition), and that is a fact this page has actually established. The edition comes from
 * the `brazn_edition` JWT claim and is frequently absent — every CI session, every unentitled
 * account. The span used to carry `data-requires="edition"`, which is in `GATES_THAT_HIDE`
 * (app.js:93), so an absent claim REMOVED THE WHOLE NODE and took "Administrator" off the header
 * with it: a known role deleted because an unrelated claim was missing.
 *
 * So the gate is gone from the span and the composition happens here instead. No edition is ever
 * invented — an absent claim still prints no edition, exactly as before (bar 7, and app.js's own
 * "absent is not Teams *here*") — but the role stands on its own, because it is separately true.
 * The wire strings (`personal-cloud`, `teams-cloud`) are identifiers and are never displayed; the
 * mapping is a lookup (ruling C10).
 *
 * THE EMPTY CASE IS STILL POSSIBLE and is left empty rather than filled. A session with no
 * organization read AND no edition claim knows neither fact, so the span renders empty — an empty
 * inline `<span>` occupies nothing, which is what the removed node used to achieve. It is NOT the
 * case the PM reported: the reported one is an administrator, whose role IS known.
 */
function editionLine() {
  const role = roleLabel();
  const edition = editionLabel();
  // Both are sourced from the same absent claim when there is no organization read, so this is
  // "nothing is known", not "one of the two is missing".
  if (role === null) return edition === null ? '' : edition;
  if (edition === null) return role;
  return t('one.edition.withRole', {edition, role});
}

/**
 * Every key below is written out as a LITERAL inside its own `t()` call rather than passed through
 * as a variable. Ruling C10 has the fork-guards step prove each key exists by grepping `t('…')`
 * literals, and a key reached through a variable is invisible to it — a missing one would then
 * degrade at runtime with nothing reporting it, which is the silent failure §4 warns about.
 */
function editionLabel() {
  const key = editionMessageKey();
  if (key === null) return null;
  return key === 'one.edition.personal' ? t('one.edition.personal') : t('one.edition.teams');
}

/**
 * The role, or null when this page has not established one.
 *
 * ADMINISTRATOR IS THE FACT THE PAGE READ FOR ITSELF: `GET /api/v1/brazn/organization` returned
 * 200, which is the same fact the `admin` gate is derived from (ruling C1.5) and has nothing to do
 * with the entitlement claim. It is therefore true whether or not a `brazn_edition` claim came with
 * the session, which is exactly the round-1 finding.
 *
 * THE OTHER TWO ARE READ OFF THE CLAIM, so they are null when the claim is absent rather than
 * defaulting to "Team member". For CAPABILITY purposes an absent claim is the permissive Teams
 * shape (ruling C1) and `decideGate` implements that; for DISPLAY app.js is explicit that absence
 * is not Teams (`editionMessageKey`, "printing 'ONE Teams' for it would be stating a subscription
 * the page never read"). "Team member" is that same unread sentence in a different voice, so it
 * gets the same answer — nothing.
 *
 * Every key is a LITERAL in its own `t()` call, for the key sweep's benefit (ruling C10).
 */
function roleLabel() {
  if (getOrganization() !== null) return t('one.role.administrator');
  const key = editionMessageKey();
  if (key === null) return null;
  return key === 'one.edition.personal' ? t('one.role.personalUser') : t('one.role.teamMember');
}

/**
 * The tab strip. `settingsNav()` returned '' when only one tab existed (:1094), so a non-
 * administrator saw no nav bar at all; gating the `<nav>` itself on `admin` reproduces exactly
 * that, and is the case ruling C4 names as a legitimate HIDE — the whole surface is absent for
 * this user, and 403 on the organization read is the ORDINARY answer, not an error (F3).
 */
function nav(ctx) {
  // Resolved here, not carried as keys: the guard greps `t('…')` literals (ruling C10).
  const tabs = [
    ['account', t('navigation.settings'), ''],
    ['organization', t('organization.title'), ' data-requires="admin"'],
    ['team', t('one.org.teamManagement'), ' data-requires="admin"'],
  ];
  const buttons = tabs.map(([id, label, gate]) => `<button data-settings-tab="${id}"
    class="${ctx.route.tab === id ? 'on' : ''}"${gate}>${esc(label)}</button>`).join('');
  return `<nav class="settings-nav" data-requires="admin">${buttons}</nav>`;
}

function tabBody(ctx) {
  if (ctx.route.tab === 'organization') return organizationTab();
  if (ctx.route.tab === 'team') return teamTab();
  return accountTab();
}

/* ------------------------------------------------------------------ *
 * 4. Account tab (S1-S14)
 * ------------------------------------------------------------------ */

function accountTab() {
  return `<section class="settings-section">
    <div class="settings-heading"><div><h2>${tx('user.settings.title')}</h2></div></div>
    <div class="settings-grid">
      ${profileCard()}
      ${connectedAccountsCard()}
      ${emailNotificationsCard()}
      ${otherCard()}
      ${subscriptionCard()}
      ${dataCard()}
      ${dangerZone()}
    </div>
  </section>`;
}

/**
 * BRA-1468 Issue 3: reminder toggles + activity-paused note on the ONE settings
 * surface. Restricted UI never reaches Vue General, so AC3 ("a person can tell")
 * has to live here.
 */
function emailNotificationsCard() {
  const settings = getSettings() ?? {};
  const remindersOn = settings.email_reminders_enabled === true;
  const overdueOn = settings.overdue_tasks_reminders_enabled === true;
  return `<div class="card settings-card">
    <div class="card-title">${tx('one.settings.emailNotifications')}</div>
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('user.settings.general.emailReminders')}</div>
      </div>
      <input type="checkbox" id="emailRemindersEnabled" data-requires="write"
        ${remindersOn ? 'checked' : ''}>
    </div>
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('user.settings.general.overdueReminders')}</div>
      </div>
      <input type="checkbox" id="overdueRemindersEnabled" data-requires="write"
        ${overdueOn ? 'checked' : ''}>
    </div>
    <p class="setting-desc" style="margin:8px 0 0">${tx('user.settings.general.activityEmailsPaused')}</p>
  </div>`;
}

/**
 * Sign-in method — lets a customer who registered with a password SWITCH to
 * Google afterward. This is the missing half of the refusal a password
 * account gets when it first tries "Sign in with Google" on the same email
 * ("you can add Google to your account afterwards"): that promise had no
 * implementation anywhere until this card and its backend route.
 *
 * SWITCH, NOT ADD — read before changing any copy here. The backend
 * (linkIdentity, pkg/modules/auth/openid/openid.go) has one Issuer/Subject
 * slot per account and no schema for holding a password and an external
 * identity at once, so connecting Google permanently ends password sign-in
 * on this account. `confirm-connect-google`'s modal exists because of this,
 * not as ordinary confirm-before-write caution — never turn this back into a
 * bare click-to-redirect without also removing the confirmation copy that
 * warns about it.
 *
 * NO `data-requires="write"`, matching the email/password rows immediately
 * above (see profileCard's own comment): the connect route is classified
 * `write: "credentials"` in route-classification.json, so it already
 * survives the server's write-restricted overlay under managed mode, and
 * gating it client-side the way avatar/edit-profile are would hide a control
 * the server would still accept.
 */
function connectedAccountsCard() {
  const user = getUser();
  const isLocal = user?.is_local_user ?? true;
  return `<div class="card settings-card">
    <div class="card-title">${tx('one.settings.connectedAccounts.title')}</div>
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('one.settings.connectedAccounts.google')}</div>
        <div class="setting-desc">${isLocal
          ? tx('one.settings.connectedAccounts.notConnected')
          : tx('one.settings.connectedAccounts.connected')}</div>
      </div>
      ${isLocal
        ? `<button class="btn small" data-action="connect-google">${tx('one.settings.connectedAccounts.connect')}</button>`
        : ''}
    </div>
  </div>`;
}

/**
 * `sessionStorage`, not the Vue app's own `localStorage` key
 * (`redirectToProvider.ts`) — a normal sign-in redirect and a connect-from-
 * settings redirect must never be able to collide mid-flight, and the two
 * pages already keep separate storage areas for everything else (bar 1).
 *
 * MUST MATCH `LINK_STATE_KEY`/`LINK_PROVIDER_KEY`/`LINK_RETURN_KEY` in
 * frontend/src/views/user/OpenIdAuth.vue BYTE FOR BYTE. The two files are
 * separate bundles (bar 1 forbids importing between them), so there is no
 * shared constant and no test that would catch a drift — grep for the
 * literal string in that file before ever renaming any of these here.
 *
 * Three flat keys, not one JSON-encoded blob: state and provider are always
 * written and read together, but a plain string needs no encode/decode/
 * validate step on the read side, where a malformed value must fail closed
 * (see readLinkRequest in OpenIdAuth.vue) rather than throw mid-parse.
 */
// Hyphenated, not dotted: any quoted string under this directory that looks
// like a dotted one-namespace path reads as an i18n key to the "Fork guards"
// CI check and gets checked against en.json, which is exactly wrong for a
// sessionStorage key that no translation call ever resolves.
const OIDC_LINK_STATE_KEY = 'one-settings-oidc-link-state';
const OIDC_LINK_PROVIDER_KEY = 'one-settings-oidc-link-provider';
const OIDC_LINK_RETURN_KEY = 'one-settings-oidc-link-return-to';

/**
 * The one-shot flash message for a completed (or failed) Google connect.
 * `OpenIdAuth.vue`, the unavoidable landing point for the OAuth redirect
 * (Google's registered redirect_uri never changes, and it is the Vue app's
 * route — see the plan doc), appends `openid_linked=1` or
 * `openid_link_error=<message>` to the URL it sends the browser back to.
 *
 * Read directly off `window.location.search` rather than through
 * `parseRoute`/`navigate()`: those only ever know `task`/`view`/`tab` and
 * rebuild the URL from that fixed set on every call, so an ad-hoc flag would
 * not survive a single round trip through them. This reads it once, toasts,
 * and strips ONLY these two params via `history.replaceState` — `task`,
 * `view` and `tab` are left exactly as they were in the address bar.
 *
 * Idempotent by construction: the params are gone from the URL before this
 * function returns, so mount()'s next call (every re-render on this tab)
 * finds nothing and does nothing.
 */
function consumeOpenIdLinkResult() {
  const url = new URL(window.location.href);
  const linked = url.searchParams.get('openid_linked');
  const error = url.searchParams.get('openid_link_error');
  if (linked === null && error === null) return;

  url.searchParams.delete('openid_linked');
  url.searchParams.delete('openid_link_error');
  history.replaceState(null, '', `${url.pathname}${url.search}${url.hash}`);

  if (error !== null) {
    // The provider/server's own sentence, verbatim (ruling C4) — the same
    // convention reportModalFailure follows for every other write on this tab.
    toast(error);
    return;
  }
  toast(tx('one.settings.connectedAccounts.connectSuccess'));
  reloadUser().then(() => requestRender());
}

/**
 * S4/S5/S6/S7. Email and Password are VISIBLE under managed mode (brief; commit f203aae6) and
 * survive the write-restricted overlay because their routes are marked `write:"credentials"` —
 * so neither carries the `write` gate that avatar and display name do.
 *
 * THE AVATAR CIRCLE SHOWS THE REAL AVATAR (PM finding 1). `§1c` reads
 * `GET /api/v2/avatar/{username}` authenticated and hands back an object URL; the initials are the
 * fallback for before it arrives and for whenever it does not. The `<img>` is sized inline because
 * one.css gives `.profile-avatar` no `img` rule and this file may not edit that stylesheet —
 * `.task-user-avatar img` (one.css:323) is the shape being reproduced. `border-radius:50%` on the
 * image itself rather than `overflow:hidden` on the circle, for the same reason.
 *
 * The email row renders `accountEmail()`, which is empty on every instance today for a reason that
 * is not this file's (see `accountEmail`), so the row says why instead of rendering nothing.
 */
function profileCard() {
  const user = getUser();
  const email = accountEmail();
  const avatarUrl = scratch().avatarKey === avatarKey(user) ? scratch().avatarUrl ?? null : null;
  const face = typeof avatarUrl === 'string' && avatarUrl !== ''
    ? `<img src="${esc(avatarUrl)}" alt="" aria-hidden="true"
        style="inline-size:100%;block-size:100%;object-fit:cover;border-radius:50%;display:block">`
    : esc(initials(user));
  return `<div class="card settings-card">
    <div class="card-title">${tx('user.settings.sections.personalInformation')}</div>
    <div class="profile-line" style="margin-top:16px">
      <div class="profile-avatar" id="profileAvatar">${face}</div>
      <div>
        <strong style="font-size:13px">${esc(displayName(user))}</strong>
        <div class="help">${tx('one.common.atUsername', {username: user?.username ?? ''})}</div>
        <div class="profile-actions">
          <button class="btn small" data-action="avatar" data-requires="write">
            ${ic('image')} ${tx('user.settings.avatar.uploadAvatar')}</button>
          <button class="btn small" data-action="edit-profile" data-requires="write">
            ${ic('edit')} ${tx('one.settings.editName')}</button>
        </div>
      </div>
    </div>
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('user.auth.email')}</div>
        <div class="setting-desc" id="accountEmailValue">${
          email === '' ? tx('one.settings.emailUnavailable') : esc(email)}</div>
      </div>
      <button class="btn small" data-action="change-email">${tx('one.common.change')}</button>
    </div>
    <div class="setting-row">
      <div><div class="setting-name">${tx('user.auth.password')}</div></div>
      <button class="btn small" data-action="change-password">${tx('one.common.change')}</button>
    </div>
    <!-- THE SIGN-OUT CONTROL (BRA-1475, acceptance criterion 16). There was no way to leave
         this page: the settings page is where the lockout lands everybody, and until now the
         only way out of a session was to clear the browser's cookies. It declares no gate,
         deliberately - every gate on this page can refuse a control, and a person whose plan
         has lapsed, whose writes are restricted or whose edition is wrong must still be able
         to sign out. It is the one control that must never be gated. -->
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('one.settings.signOut.title')}</div>
        <div class="setting-desc">${tx('one.settings.signOut.help')}</div>
      </div>
      <button class="btn small" data-action="sign-out">${tx('one.settings.signOut.action')}</button>
    </div>
  </div>`;
}

/**
 * S8/S9. The timezone list is fetched once and sorted in api.js (the route documents itself as
 * unsorted). Until it arrives the select holds the stored zone alone, so it never shows a value
 * the account does not have.
 *
 * `getSettings()` IS THE FRESH COPY NOW (PM finding 4, and §1b). It used to be the body `boot()`
 * took and never refreshed, so after a successful save this markup re-emitted the OLD zone as the
 * only `selected` option and `fillTimezones` then re-`selected` it in the rebuilt list — the value
 * the user chose was gone from the screen while being correct on the server. `saveTimezone` awaits
 * `reloadUser()` before it toasts, so by the time this runs again app.js's copy IS the saved one.
 *
 * The subscription row that used to sit here has moved to `subscriptionCard()` (PM finding 6): the
 * PM asked for a subscription SECTION, and a badge in the "Other" card is not one.
 */
function otherCard() {
  const timezone = getSettings()?.timezone ?? '';
  return `<div class="card settings-card">
    <div class="card-title">${tx('one.settings.other')}</div>
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('user.settings.general.timezone')}</div>
        <div class="setting-desc">${tx('one.settings.timezoneHelp')}</div>
      </div>
      <select class="select setting-control" id="timezone" data-requires="write">
        <option value="${esc(timezone)}" selected>${esc(timezone === '' ? '' : zoneLabel(timezone, new Date()))}</option>
      </select>
    </div>
  </div>`;
}

/**
 * PM FINDING 6 — the subscription section, and it is deliberately one fact wide.
 *
 * The edition comes from the `brazn_edition` JWT claim through app.js's `editionMessageKey()`
 * (ruling C1): `personal-cloud` is the only defined constant and anything else, INCLUDING ABSENT,
 * is the Teams shape. The wire strings are identifiers and are never displayed — the mapping is a
 * lookup, and both branches are written as `t()` LITERALS so the fork-guards key sweep can see
 * them (ruling C10), exactly as `editionLabel()` does.
 *
 * NO GATE ON THIS CARD. `data-requires="edition"` is one of `GATES_THAT_HIDE` (app.js:93), so
 * gating it would delete the section the PM asked to exist for every session with no claim — which
 * is every CI run and every unentitled account. The card is emitted unconditionally and the
 * no-claim case states itself; that is the same choice `membersCard` makes for an organization
 * with no team, and for the same reason (an absent fact and an unreadable one are different).
 *
 * A RENEWAL DATE, A SEAT TOTAL AND A PRICE ARE STILL OMITTED, and that stands for the reason
 * above: each would have to come from a `/v1` body whose shape is not among the extracted
 * commercial sources — `GET /v1/entitlements` exists and api.js exports it, but no field of its
 * response is documented at the verified commit, and bar 7's discipline covers response fields as
 * much as routes. They are listed in the report instead. A restricted view showing the edition
 * truthfully beats a billing dashboard showing a guess.
 *
 * THE CANCEL CONTROL (BRA-1140) IS THE ONE ADDITION, and it does not reopen that restriction: it
 * acts through `POST /v1/subscription/cancellation`, whose request and response shapes ARE
 * documented at the verified commit (`api.cancelSubscription`; `CancellationResult` at
 * client-service-27c95232:740-746), and it reads nothing back from `/v1/entitlements`. It is
 * drawn only for a Personal Cloud subscription: `cancelSubscription`'s own ladder answers 403 for
 * a Teams member or administrator and 409 for `community` (`http.ts` :3088, :3105), and
 * acceptance point 4 asks that an account the route would refuse be told why rather than shown a
 * control built to refuse it — so the row is omitted rather than offered and left to fail. Teams
 * is left to the product decision the ticket itself leaves open.
 */
function subscriptionCard() {
  const key = editionMessageKey();
  const edition = subscriptionLabel();
  const cancelRow = key === 'one.edition.personal' ? `
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('one.settings.cancelSubscription.title')}</div>
        <div class="setting-desc">${tx('one.settings.cancelSubscription.help')}</div>
      </div>
      <button class="btn small danger" data-action="cancel-subscription" data-requires="write">
        ${tx('one.settings.cancelSubscription.title')}</button>
    </div>` : '';
  return `<div class="card settings-card wide">
    <div class="card-title">${tx('one.settings.subscription')}</div>
    <div class="setting-row">
      <div>
        <div class="setting-name" id="subscriptionEdition">${
          edition === null ? tx('one.subscription.unknown') : esc(edition)}</div>
        <div class="setting-desc">${tx('one.subscription.help')}</div>
      </div>
    </div>${cancelRow}
  </div>`;
}

/**
 * The subscription wording, which is NOT the header line's wording: the hero says what edition the
 * session is running under ("ONE Team Edition · Administrator") and this says what the account is
 * subscribed to ("ONE Teams Subscription", the PM's own example). Two sentences about one claim,
 * so they get two keys rather than one key used in two voices.
 */
function subscriptionLabel() {
  const key = editionMessageKey();
  if (key === null) return null;
  return key === 'one.edition.personal'
    ? t('one.subscription.personal')
    : t('one.subscription.teams');
}

/**
 * S10/S11. ONE tile, not two: the Import card is deleted whole. `csv/detect` and `csv/preview` are
 * `ordinary` and SUCCEED, and only `csv/migrate` is `managed:"disabled"` — two working steps
 * followed by a bare 404 is the worst outcome, so the card goes rather than the button (brief).
 */
function dataCard() {
  return `<div class="card settings-card wide">
    <div class="card-title">${tx('one.settings.dataTitle')}</div>
    <div class="data-actions">
      <div class="data-tile">
        <h4>${tx('one.settings.export.title')}</h4>
        <p>${tx('one.settings.export.text')}</p>
        <button class="btn small" data-action="export-data">
          ${ic('download')} ${tx('one.settings.export.action')}</button>
      </div>
    </div>
  </div>`;
}

/**
 * S12. Survives the write-restricted overlay (`write:"deletion"`).
 *
 * PM FINDING 5 — "Cancel scheduled deletion" IS GONE, control, modal and handler. What it did, for
 * the record and for whoever reinstates it: it opened a one-field modal asking for the current
 * password and posted it to `POST /api/v2/user/deletion/cancel`, which clears a deletion that had
 * already been scheduled against the account and re-enables it; the server's own message was
 * toasted verbatim because `DeletionScheduledAt` is `json:"-"` (pkg/user/user.go:122) and the
 * browser therefore cannot know whether a deletion was pending, which is exactly why the control
 * was unconditional and why the PM did not recognise it — it was offered to every account,
 * including the overwhelming majority with nothing scheduled.
 *
 * `api.cancelAccountDeletion()` is UNTOUCHED in api.js and the route still works, so reinstating
 * this is a markup row plus the two handlers and nothing more. If billing turns out to need it,
 * the honest shape is to render it only when a scheduled deletion is readable — which needs
 * `DeletionScheduledAt` on the user body, a fork change, not a change here.
 */
function dangerZone() {
  return `<div class="card settings-card wide danger-zone">
    <div class="setting-row">
      <div>
        <div class="setting-name">${tx('one.settings.deleteAccount.title')}</div>
        <div class="setting-desc">${tx('user.deletion.text1')}</div>
      </div>
      <button class="btn small danger" data-action="delete-account">
        ${tx('one.settings.deleteAccount.title')}</button>
    </div>
  </div>`;
}

/* ------------------------------------------------------------------ *
 * 5. Organization tab (O1-O5)
 * ------------------------------------------------------------------ */

function organizationTab() {
  const teams = organizationTeams();
  const organization = getOrganization();
  return `<section class="settings-section" data-requires="admin">
    <div class="settings-heading"><div><h2>${tx('organization.title')}</h2></div></div>
    <div class="settings-grid"><div class="card settings-card wide">
      <div class="org-identity-row">
        <div class="org-identity">
          ${teams.length > 1 ? teamListBlock(teams) : teamIdentityBlock(teams[0] ?? null)}
          ${organizationIdentityBlock(organization)}
        </div>
        <span class="role-badge admin">${tx('organization.members.roleAdministrator')}</span>
      </div>
      <div class="card-title">${tx('one.org.yourProjects')}</div>
      <div class="org-map">
        <div class="org-tile">
          <div class="k">${tx('one.org.tile.privateKind')}</div>
          <div class="v">${tx('one.org.tile.privateName')}</div>
          <div class="d">${tx('one.org.tile.privateDesc')}</div>
        </div>
        ${teams.map(teamTile).join('')}
        <div class="org-tile">
          <div class="k">${tx('one.org.tile.publicKind')}</div>
          <div class="v">${tx('one.org.tile.publicName')}</div>
          <div class="d">${tx('one.org.tile.publicDesc')}</div>
        </div>
      </div>
    </div></div>
  </section>`;
}

/**
 * O1/O2. The registered name, from the fork organization read (`organization_name` — carried on
 * the administrator's projection, BRA-1439 Story 2). NULL gets its own sentence and NEVER the
 * `org_` identifier: the name is the customer's own wording, stored by the commercial service at
 * sign-up and already used by the invitation mail, so anything invented here — the identifier,
 * a username — would disagree with mail already sent.
 *
 * THE PENCIL IS LIVE. Ruling C8.1 held it read-only "until POST /v1/organizations/rename lands",
 * and that route landed with BRA-1439's commercial half, so the ruling's own condition is met.
 * The negative test that pinned api.js exporting no rename call is replaced by its positive
 * counterpart in api.commercial.test.ts. After a successful rename the name is re-read from the
 * FORK — the rename re-delivers the administrator's projection, and the fork read is what proves
 * the change reached this instance (bar 8, the same discipline as the seat numbers).
 */
function organizationIdentityBlock(organization) {
  const name = organization?.organization_name ?? null;
  return `<div class="org-identity-item">
    <div class="meta">
      <span>${tx('organization.general.name')}</span>
      <strong id="orgNameValue">${name === null ? tx('one.org.nameUnknown') : esc(name)}</strong>
    </div>
    <button class="mini-edit" data-action="rename-org" data-requires="admin write"
      aria-label="${tx('one.org.renameOrgAria')}">${ic('edit')}</button>
  </div>`;
}

/** O3/O4, single-team shape (:1114). */
function teamIdentityBlock(team) {
  if (team === null) return '';
  return `<div class="org-identity-item">
    <div class="meta">
      <span>${tx('one.org.teamLabel')}</span>
      <strong>${esc(team.name ?? '')}</strong>
    </div>
    ${renameTeamButton(team)}
  </div>`;
}

/** O3/O4, multi-team shape (:1113). The membership badge is real — see §2.5 of SPEC-ROLES. */
function teamListBlock(teams) {
  const lines = teams.map((team) => `<div class="org-team-line">
    <div class="team-meta">
      <span>${tx('one.org.teamLabel')}</span>
      <strong>${esc(team.name ?? '')}</strong>
    </div>
    ${isTeamMember(team.team_id)
      ? `<span class="role-badge">${tx('one.org.youAreMemberBadge')}</span>`
      : '<span></span>'}
    ${renameTeamButton(team)}
  </div>`).join('');
  return `<div class="org-team-list">${lines}</div>`;
}

/**
 * Renaming is gated on the acting user's `admin` bit IN THAT TEAM, not on organization
 * administration: `Team.CanUpdate` is `IsAdmin` → `team_members.admin = true`
 * (pkg/models/teams_permissions.go:34-64). An organization administrator with no admin row on
 * team X cannot rename X, and the entitlement claim does not help — which is the difference
 * between a Rename button that works and one that 403s after the user has typed a name.
 */
function renameTeamButton(team) {
  return `<button class="mini-edit" data-action="rename-team"
    data-team="${esc(team.team_id)}" data-requires="team-admin write"
    aria-label="${tx('one.org.renameTeamAria', {team: team.name ?? ''})}">${ic('edit')}</button>`;
}

function teamTile(team) {
  const membership = isTeamMember(team.team_id) ? ` ${t('one.org.tile.youAreMember')}` : '';
  return `<div class="org-tile">
    <div class="k">${tx('one.org.teamLabel')}</div>
    <div class="v">${esc(team.name ?? '')}</div>
    <div class="d">${tx('one.org.tile.teamDesc')}${esc(membership)}</div>
  </div>`;
}

/* ------------------------------------------------------------------ *
 * 6. Team management tab (M1-M15)
 * ------------------------------------------------------------------ */

function teamTab() {
  const team = selectedTeam();
  // Read once: `readSeatMeter` warns when `seats_per_team` has drifted from the page's copy of the
  // constant, and three reads per render would print that warning three times.
  const meter = readSeatMeter(getOrganization());
  return `<section class="settings-section" data-requires="admin">
    <div class="settings-heading" style="flex-wrap:wrap;gap:12px">
      <div style="min-width:0">
        <h2>${tx('one.org.teamManagement')}</h2>
        <p>${tx('one.org.teamManagementSubtitle')}</p>
      </div>
      ${addTeamButton(meter)}
    </div>
    <div class="settings-grid">
      ${seatsCard(meter)}
      ${administratorCard()}
      ${membersCard(team)}
      ${pendingInvitationsCard()}
    </div>
  </section>`;
}

/**
 * M5. `can_create_team` is the SERVER'S OWN DECISION and is rendered, never recomputed
 * (pkg/models/brazn_organization.go:126-131). When it is false the button is refused in markup
 * rather than gated, because no gate token can express it and a gate that passes would release
 * the control (file header).
 *
 * `seats_purchased: null` is neither 0 nor unlimited — it is "this instance cannot answer" — so
 * the refusal names that case with its own sentence instead of quoting a seat count.
 */
function addTeamButton(meter) {
  if (meter.canCreateTeam) {
    return `<button class="btn small primary team-action-btn" data-action="add-team"
      data-requires="admin write">${ic('plus')} ${tx('organization.teams.create')}</button>`;
  }
  const sentence = meter.purchased === null || meter.requiredForNextTeam === null
    ? t('organization.teams.capped.unknown')
    : `${t('organization.teams.capped.title')} ${t('organization.teams.capped.text', {seats: meter.requiredForNextTeam})}`;
  return `<div ${refusedGroup(DENY.SERVER)} style="display:flex;flex-wrap:wrap;justify-content:flex-end">
    <button class="btn small primary team-action-btn" data-action="add-team" aria-disabled="true">
      ${ic('plus')} ${tx('organization.teams.create')}</button>
    ${refusalNote(sentence)}
  </div>`;
}

/**
 * M1/M2. Every number here comes from the fork organization endpoint — the brief is explicit that
 * the commercial service is not the source for the seat meter.
 *
 * THE "SEATS REQUIRED" LINE IS GONE, and its removal is BRA-1439 Story 9: since Sebastian's
 * decision of 2026-08-26 nothing requires seats for a team — creating one raises the purchased
 * count automatically instead — so a line stating the next team's seat cost as a requirement
 * asserted a rule the server no longer enforces. What remains is what is still true in the
 * present tense: seats purchased, members holding one, invitations pending, teams in use. The
 * risen figure after a creation arrives through `reloadOrganization()`, the same way every other
 * number on this card moves. (The prototype's `requiredSeats()` (:603), which also folded
 * members and pending invitations into a requirement, stays deleted.)
 */
function seatsCard(meter) {
  const pending = scratch().pendingInvites?.length ?? 0;
  const help = joinParts([
    meter.occupied === null ? '' : t('one.org.seats.members', {count: meter.occupied}),
    pending === 0 ? '' : t('one.org.seats.pending', {count: pending}),
    meter.teamsUsed === null ? '' : t('one.org.seats.teams', {count: meter.teamsUsed}),
  ]);
  const subtitle = meter.purchased === null
    ? t('organization.teams.capped.unknown')
    : t('one.org.seats.inSubscription', {count: meter.purchased});

  return `<div class="card settings-card">
    <div class="card-title">${tx('organization.seats.title')}</div>
    <div class="card-sub">${esc(subtitle)}</div>
    <div class="seat-meter"><span id="seatMeterFill"></span></div>
    <div class="help">${esc(help)}</div>
    ${meter.purchased === null
      ? `<div class="profile-actions"><div ${refusedGroup(DENY.SERVER)} style="display:flex;flex-wrap:wrap">
           <button class="btn small" data-action="adapt-seats" aria-disabled="true">${
             tx('organization.seats.adapt')}</button>
           ${refusalNote(t('organization.teams.capped.unknown'))}
         </div></div>`
      : seatAdapter(meter)}
    ${seatCostBlock(meter)}
    ${billingLink()}
  </div>`;
}

/**
 * BRA-2033 story 1, the second fix: the administrator reaches billing (invoices, the payment
 * method, the payment provider's customer page) in one click from the Team management tab.
 *
 * THE ADDRESS IS `brazn_account_url`, published by the fork (`brazn.accounturl`) and read through
 * `publishedAddress`, the same one the administrator's grace and locked notices link to. Nothing
 * is written down here. When the instance publishes none (a self-hosted install), there is no
 * link, rather than an address that goes nowhere. The whole tab is `data-requires="admin"`, and
 * the link carries the gate too, so a member never sees it.
 */
function billingLink() {
  const url = publishedAddress('account');
  if (url === null) return '';
  return `<div class="profile-actions">
    <a class="btn small" href="${esc(url)}" target="_blank" rel="noopener noreferrer"
      data-requires="admin">${tx('one.org.billing')}</a>
  </div>`;
}

/*
 * BRA-1636 item 4 — the "Adapt seats" control.
 *
 * THE LIMITS ARE THE SERVER'S RULES, READ FROM THE FORK ORGANIZATION READ. The commercial service
 * refuses a seat count below 3 or above 100 (`seat_count_out_of_range`, Commercial-Rules §3.1 and
 * §3.4), below the people already seated (`below_users`, §3.3), and below what the existing teams
 * need (`below_active_teams`, §3.2: `seats_per_team × teams`). The fork read carries the people
 * (`seats_occupied`), the teams (`teams_used`) and the ratio (`seats_per_team`); it carries no
 * floor or ceiling, so those two are the contract literals below. A refusal the page did not
 * foresee still arrives from the server and is shown with its own sentence.
 */
const SEAT_FLOOR = 3;
const SEAT_CEILING = 100;

/** The sentence that says why − cannot go lower, by the rule that sets the lowest number. */
const LOWEST_SEATS_KEY = Object.freeze({
  floor: 'organization.seats.lowestFloor',
  teams: 'organization.seats.lowestTeams',
  members: 'organization.seats.lowestMembers',
});

/**
 * The lowest and highest seat count the server accepts. On a tie the rule listed first names the
 * reason: the floor first, because nothing lowers it, then the teams, because removing members
 * does not lower what a team needs. An unreadable number drops out and the server stays the judge.
 */
function seatLimits(meter) {
  const rules = [
    ['floor', SEAT_FLOOR],
    ['teams', meter.teamsUsed === null || meter.seatsPerTeam === null
      ? null
      : requiredSeatsForTeams(meter.teamsUsed, meter.seatsPerTeam)],
    ['members', meter.occupied],
  ];
  let lowest = {reason: 'floor', seats: SEAT_FLOOR};
  for (const [reason, seats] of rules) {
    if (seats !== null && seats > lowest.seats) lowest = {reason, seats};
  }
  return {lowest, highest: SEAT_CEILING};
}

/** The number on screen: the administrator's unconfirmed choice, or the seats purchased today. */
function draftSeats(meter) {
  return scratch().seatDraft ?? meter.purchased;
}

/**
 * − / the number / +, then one "Adapt seats" button that opens the confirm step. A press on − or +
 * changes only the number on screen. Nothing is quoted or bought until the confirm step.
 *
 * `disabled`, not `aria-disabled`, on the buttons at a limit: `applyGates` releases a gated group by
 * clearing `aria-disabled` and `.is-refused` on its children, and must not release a limit.
 *
 * BRA-1636 item 5 (the total cost and the next invoice) is `seatCostBlock`, directly under this
 * control. Nothing here shows a price.
 */
function seatAdapter(meter) {
  const {lowest, highest} = seatLimits(meter);
  const seats = draftSeats(meter);
  const atLowest = seats <= lowest.seats;
  const atHighest = seats >= highest;
  const limits = [
    atLowest ? t(LOWEST_SEATS_KEY[lowest.reason], {count: lowest.seats}) : '',
    atHighest ? t('organization.seats.highest', {count: highest}) : '',
  ].filter(Boolean).map((sentence) => `<p class="help seat-limit">${esc(sentence)}</p>`).join('');
  return `<div data-requires="admin write">
    <div class="profile-actions" role="group" aria-label="${tx('organization.seats.adapt')}">
      <button class="btn small" data-action="seat-step" data-step="-1"
        aria-label="${tx('organization.seats.fewer')}"${atLowest ? ' disabled' : ''}>−</button>
      <strong class="seat-draft" aria-live="polite"
        style="align-self:center;min-inline-size:3ch;text-align:center">${esc(seats)}</strong>
      <button class="btn small" data-action="seat-step" data-step="1"
        aria-label="${tx('organization.seats.more')}"${atHighest ? ' disabled' : ''}>+</button>
      <button class="btn small primary" data-action="adapt-seats"${seats === meter.purchased ? ' disabled' : ''}>${
        tx('organization.seats.adapt')}</button>
    </div>
    ${limits}
  </div>`;
}

/**
 * BRA-1636 item 5 — the total cost and "Next invoice", under the Adapt seats control.
 *
 * THE PRICE IS THE SERVER'S, READ NOW. `GET /v1/organizations/seats/cost` answers the per-seat price
 * for the organization's own billing period from the payment provider's catalogue. The page writes
 * no price and never turns a yearly price into a monthly one. The total is that price × the billed
 * seats for the number on screen (`max(3, seats)`, Commercial-Rules §3.1), so it moves with − and +
 * before anything is confirmed. "Next invoice" is for the seats held today, because the number on
 * screen is not held until it is confirmed; `ensureSeatCost` reads again when the seats change.
 *
 * AN ORGANIZATION THAT IS NOT CHARGED (BRA-1672) IS SHOWN NO TOTAL. The service still answers a
 * catalogue price for it, but nothing will ever be billed, and the ticket's rule is that the amount
 * shown is what the organization will actually be charged. It sees only that it is not charged.
 *
 * NEVER A ZERO OR A GUESS. While the read is under way the block is empty. A failed read, or a body
 * `readSeatCost` cannot read whole, shows one sentence saying the figures cannot be read. A 403 is
 * a non-administrator, who sees neither figure (Commercial-Rules §2.6) and no sentence either.
 *
 * WHEN TAX IS ADDED ON TOP (`tax_inclusive: false`, the dollar prices), the amounts are before tax,
 * so the block says tax is added rather than presenting them as what the invoice will total.
 */
function seatCostBlock(meter) {
  const {seatCostStatus: status, seatCost: cost, seatCostFor} = scratch();
  if (status === undefined || status === 'loading' || status === 'forbidden') return '';
  // An answer read for another seat count is about to be read again (`ensureSeatCost`): drawing it
  // would put the new total beside the old "Next invoice" until the new answer lands.
  if (seatCostFor !== meter.purchased) return '';
  const unreadable = `<div class="seat-cost" data-requires="admin" style="margin-top:12px">
    <p class="help">${tx('one.org.seats.costUnreadable')}</p></div>`;
  if (status !== 'ready' || cost === null || cost === undefined) return unreadable;

  const seats = meter.purchased === null ? cost.seats : draftSeats(meter);
  const total = formatMinor(cost.perSeatMinor * Math.max(SEAT_FLOOR, seats), cost.currency);
  const invoiceAmount = formatMinor(cost.totalMinor, cost.currency);
  if (total === null || invoiceAmount === null) return unreadable;

  const totalLine = cost.cadence === 'annual'
    ? t('one.org.seats.costAnnual', {amount: total})
    : t('one.org.seats.costMonthly', {amount: total});
  const next = cost.nextInvoice;
  if (next.status === 'not_charged') {
    return `<div class="seat-cost" data-requires="admin" style="margin-top:12px">
    <div class="setting-name">${tx('one.org.seats.nextInvoice')}</div>
    <div class="help" id="seatNextInvoice">${tx('one.org.seats.nextInvoiceNotCharged')}</div>
  </div>`;
  }
  const nextLine = {
    scheduled: () => t('one.org.seats.nextInvoiceOn', {date: formatDate(next.date), amount: invoiceAmount}),
    not_scheduled_beta: () => t('one.org.seats.nextInvoiceBeta', {amount: invoiceAmount}),
    awaiting_purchase: () => t('one.org.seats.nextInvoiceAwaiting', {amount: invoiceAmount}),
  }[next.status]();
  return `<div class="seat-cost" data-requires="admin" style="margin-top:12px">
    <div class="setting-name" id="seatTotal" aria-live="polite">${esc(totalLine)}</div>
    ${cost.taxInclusive ? '' : `<div class="help">${tx('one.org.seats.taxAdded')}</div>`}
    <div class="setting-name" style="margin-top:8px">${tx('one.org.seats.nextInvoice')}</div>
    <div class="help" id="seatNextInvoice">${esc(nextLine)}</div>
  </div>`;
}

/** M3/M4. `administrator` comes from the fork read; the transfer itself is commercial. */
function administratorCard() {
  const administrator = getOrganization()?.administrator ?? {};
  return `<div class="card settings-card">
    <div class="card-title">${tx('organization.administration.current')}</div>
    <div class="card-sub">${tx('one.org.administratorText')}</div>
    <div class="profile-line" style="margin-top:14px">
      <div class="avatar">${esc(initials(administrator))}</div>
      <div>
        <strong style="font-size:12px">${esc(displayName(administrator))}</strong>
        <div class="help">${esc(administrator.email ?? '')}</div>
      </div>
    </div>
    <div class="profile-actions">
      <button class="btn small" data-action="transfer-admin" data-requires="admin">
        ${tx('organization.administration.transfer.action')}</button>
    </div>
  </div>`;
}

/**
 * M6/M7/M8. The roster is per-team and can be legitimately unreadable: `Team.CanRead` requires
 * membership and the administrator is commonly not a member of the commercially provisioned
 * primary team (ruling C11). An unreadable roster renders as an explicit unavailable state — the
 * prototype rendered an empty list, which is a fake fact ("this team has nobody in it").
 */
function membersCard(team) {
  const teams = organizationTeams();
  const teamId = team === null ? '' : String(team.team_id);
  const state = team === null ? null : getTeamState(teamId);
  const selector = teams.length > 1
    // `.team-selector` (one.css) sizes the picker: no floor, so a long team name never widens the
    // page on a phone (BRA-2033). A physical `min-width` here would duplicate it in the property
    // family the page converted away from.
    ? `<select class="select team-selector" id="teamSelector">${teams.map((entry) =>
        `<option value="${esc(entry.team_id)}"${String(entry.team_id) === teamId ? ' selected' : ''}>${esc(entry.name ?? '')}</option>`).join('')}</select>`
    : '';

  const rows = state?.readable
    ? (teamMembers(teamId).length === 0
      ? `<div class="empty-state">${tx('one.org.membersEmpty')}</div>`
      : teamMembers(teamId).map((member) => memberRow(member, teamId)).join(''))
    : '';

  return `<div class="card settings-card wide">
    <div class="section-head" style="flex-wrap:wrap">
      <div>
        <div class="card-title">${tx('team.edit.members')}</div>
        <div class="card-sub">${tx('one.org.membersSubtitle')}</div>
      </div>
      <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
        ${selector}
        <button class="btn small primary team-action-btn" data-action="invite"
          data-requires="admin">${ic('plus')} ${tx('one.org.addMember')}</button>
      </div>
    </div>
    ${teamId === ''
      // AN ABSENT TEAM AND AN UNREADABLE ONE ARE DIFFERENT FACTS. `decideGate` resolves a `team`
      // token with an empty `data-team` to `UNREADABLE_TEAM` (app.js `teamFact`), which is the
      // right answer for a team we could not READ and the wrong one for an organization that
      // simply has none — it printed "We cannot read this team's members right now" about a team
      // that does not exist, and offered a retry for a read that was never attempted. The gate is
      // therefore not declared here at all; the true sentence is stated directly and it names the
      // cure, which is the Create a team button already in this tab's heading.
      ? `<div class="member-list">${refusalNote(t('one.deny.noTeams'), {notice: true})}</div>`
      : `<div class="member-list" data-requires="team" data-team="${esc(teamId)}">${rows}</div>`}
  </div>`;
}

/**
 * Two Remove controls, kept visibly apart. "Remove from team" is TEAM-SCOPED — the modal says so
 * and the route is `DELETE /api/v2/teams/{team}/members/{username}`. "Remove from organization"
 * (BRA-2033) is `POST /v1/organizations/members/removal`: it withdraws the seat, and the fork then
 * takes the person out of every team of the organization. Only the organization administrator
 * sees it, and not on an external member's row, who holds no seat to withdraw. The administrator's
 * own row carries neither, as in the prototype (:1133).
 */
function memberRow(member, teamId) {
  const role = memberRoleBadge(member);
  const me = currentUserId();
  const suffix = me !== null && memberUserId(member) !== null
    && String(memberUserId(member)) === String(me) ? ` ${t('one.common.you')}` : '';
  const isAdministrator = isOrganizationAdministrator(member);
  return `<div class="member-row">
    <div class="avatar">${esc(initials(member))}</div>
    <div class="member-meta">
      <strong>${esc(displayName(member))}${esc(suffix)}</strong>
      <span>${esc(member?.email ?? '')}</span>
    </div>
    <div class="member-actions" style="flex-wrap:wrap">
      <span class="role-badge ${role.className}">${role.label}</span>
      ${isAdministrator ? '' : `<button class="btn small ghost" data-action="remove-member"
        data-username="${esc(member?.username ?? '')}" data-team="${esc(teamId)}"
        data-requires="team-admin write">${tx('one.org.removeFromTeam')}</button>
      ${role.className === 'external' ? '' : `<button class="btn small ghost danger" data-action="remove-org-member"
        data-user="${esc(memberUserId(member) ?? '')}" data-username="${esc(member?.username ?? '')}"
        data-team="${esc(teamId)}" data-requires="admin write">${tx('one.org.removeFromOrganization')}</button>`}`}
    </div>
  </div>`;
}

/**
 * M13 / BRA-1469. Card title is **Pending New Members**: new-user invites still
 * need acceptance before membership. Loaded from GET /v1/organizations/invitations
 * when available; emails known from this visit are merged onto matching rows.
 *
 * `one.org.seatReserved` IS NOT EMITTED — a pending invitation reserves nothing.
 */
function pendingInvitationsCard() {
  const invites = scratch().pendingInvites ?? [];
  const status = scratch().pendingInvitesStatus;
  const rows = invites.map((invite, index) => `<div class="member-row">
    <div class="avatar">?</div>
    <div class="member-meta">
      <strong>${esc(invite.email)}</strong>
      <span>${tx('one.org.invitePending')}</span>
    </div>
    <div class="member-actions" style="flex-wrap:wrap">
      ${invite.invitationId
        ? `<button class="btn small ghost" data-action="revoke-invite" data-index="${index}"
             data-requires="admin write">${tx('one.org.revoke')}</button>`
        : ''}
    </div>
  </div>`).join('');

  let body;
  if (status === 'loading') {
    body = `<div class="empty-state">${tx('one.common.searching')}</div>`;
  } else if (invites.length === 0) {
    body = `<div class="empty-state">${tx('one.org.noPendingInvitations')}</div>`;
  } else {
    body = rows;
  }

  const notice = status === 'ready'
    ? tx('one.org.pendingInvitationsListed')
    : tx('one.org.pendingInvitationsVisitOnly');

  return `<div class="card settings-card wide">
    <div class="card-title">${tx('one.org.pendingInvitations')}</div>
    <div class="info-label">${ic('info')}<span>${notice}</span></div>
    ${seatNoticeLine()}
    <div class="member-list" style="margin-top:12px">${body}</div>
  </div>`;
}

/**
 * The seat position the commercial service composed on the last successful invite, as it composed
 * it. This is the ONE place a `/v1` number is rendered, and it is not the seat meter: the meter's
 * source is the fork organization endpoint and stays that way (brief, "Mis-wired calls"). What
 * this line says is narrower and is what `SeatNotice` is for — the position at the moment that
 * invitation was sent, which the service itself calls "ADVISORY, like the eligibility check beside
 * it, and for the same reason" (client-service-27c95232:606-617).
 *
 * Only the two counts that are true in the PRESENT tense are rendered: `seats` is "Seats PURCHASED
 * today" (:620-621) and `users` is "People holding one today" (:622-623). `seats_after` and
 * `proration` are held back for the reasons `confirm-invite` sets out; both need catalogue keys
 * this page does not have, and approximating them with the keys it does have would state a future
 * purchase as a present one.
 *
 * THAT IT ECHOES THE SEATS CARD IS THE POINT, NOT A DUPLICATION BUG. The seats card counts the
 * fork's entitlement projections; this counts what the commercial service itself holds. In the
 * ordinary case the two agree and the line reads as confirmation. When they DISAGREE the
 * projection has lagged the purchase, and an administrator who has just been told an invitation
 * was sent is exactly the person who needs to see it — silently preferring one number would hide
 * the only symptom of that lag this page can show. Neither number moves the meter: the meter's
 * source is unchanged.
 */
function seatNoticeLine() {
  const notice = scratch().seatNotice;
  if (notice === null || typeof notice !== 'object') return '';
  const parts = joinParts([
    Number.isInteger(notice.seats) ? t('one.org.seats.inSubscription', {count: notice.seats}) : '',
    Number.isInteger(notice.users) ? t('one.org.seats.members', {count: notice.users}) : '',
  ]);
  return parts === '' ? '' : `<div class="help">${esc(parts)}</div>`;
}

/* ------------------------------------------------------------------ *
 * 7. Mount — everything that cannot be a template string
 * ------------------------------------------------------------------ */

function mount(root, ctx) {
  installChangeListeners();

  if (ctx.route.tab === 'account') {
    consumeOpenIdLinkResult();
    ensureTimezones();
    fillTimezones(root);
    // After the select, not before: `ensureAvatar` may call `requestRender()` when the bytes land,
    // and the render it triggers re-enters this function from the top.
    ensureAvatar();
    return;
  }

  if (ctx.route.tab === 'team') {
    ensurePendingInvitations();
    if (ctx.facts?.orgAdmin === true) ensureSeatCost();
    const meter = readSeatMeter(getOrganization());
    const fill = root.querySelector('#seatMeterFill');
    // A null denominator gets a zero-width bar, never a full one: "we cannot read how many seats
    // you bought" must not paint as "every seat is taken".
    if (fill !== null) fill.style.inlineSize = `${Math.round((meter.fillRatio ?? 0) * 100)}%`;
  }
}

/**
 * BRA-1469: load pending invitations from GET /v1/organizations/invitations.
 * Merges server rows with any email remembered from this visit's sends.
 */
function ensurePendingInvitations() {
  const state = scratch();
  if (state.pendingInvitesStatus === 'loading' || state.pendingInvitesStatus === 'ready') return;
  const organization = getOrganization();
  if (organization === null) return;
  setViewState(NS, {pendingInvitesStatus: 'loading'});
  api.listOrganizationInvitations(organization.id).then((result) => {
    if (!result.ok) {
      // Keep session-only rows; mark failed so the visit-only notice stays honest.
      setViewState(NS, {pendingInvitesStatus: 'failed'});
      requestRender();
      return;
    }
    const remote = Array.isArray(result.body?.invitations) ? result.body.invitations : [];
    const prior = scratch().pendingInvites ?? [];
    const emailById = new Map(
      prior.filter((row) => row?.invitationId).map((row) => [String(row.invitationId), row.email]),
    );
    const invites = remote.map((row) => ({
      email: emailById.get(String(row.invitation_id))
        ?? t('one.org.invitePendingAnonymous', {id: String(row.invitation_id ?? '').slice(0, 8)}),
      invitationId: row.invitation_id ?? null,
      expiresAt: row.expires_at ?? null,
    }));
    setViewState(NS, {pendingInvites: invites, pendingInvitesStatus: 'ready'});
    requestRender();
  }).catch((err) => {
    if (err instanceof api.SessionLostError) throw err;
    console.error('[one/settings] pending invitations list failed', err);
    setViewState(NS, {pendingInvitesStatus: 'failed'});
    requestRender();
  });
}

/**
 * BRA-1636 item 5: read the seat cost for the administrator only — a member is refused by the
 * server and would see nothing anyway.
 *
 * ONE READ PER SEAT COUNT, NOT PER VISIT. The read is remembered with the fork's purchased seats
 * it was made for (`seatCostFor`), and a render that finds a different count reads again. Every
 * path that moves the seats ends in `reloadOrganization()` and its render — Adapt seats, and a
 * team creation that raises them (BRA-1439 Story 9) — so "Next invoice" never keeps the amount
 * of a seat count the organization no longer holds while the total shows the new one.
 */
function ensureSeatCost() {
  const organization = getOrganization();
  if (organization === null) return;
  const state = scratch();
  const purchased = readSeatMeter(organization).purchased;
  if (state.seatCostStatus === 'loading') return;
  if (state.seatCostStatus !== undefined && state.seatCostFor === purchased) return;
  setViewState(NS, {seatCostStatus: 'loading', seatCost: null, seatCostFor: purchased});
  api.seatCost(organization.id).then((result) => {
    const cost = api.readSeatCost(result);
    const status = cost !== null ? 'ready' : result.status === 403 ? 'forbidden' : 'failed';
    setViewState(NS, {seatCostStatus: status, seatCost: cost});
    requestRender();
  }).catch((err) => {
    if (err instanceof api.SessionLostError) throw err;
    console.error('[one/settings] seat cost read failed', err);
    setViewState(NS, {seatCostStatus: 'failed', seatCost: null});
    requestRender();
  });
}

function ensureTimezones() {
  const state = scratch();
  if (state.timezonesStatus !== undefined) return;
  setViewState(NS, {timezonesStatus: 'loading'});
  api.listTimezones().then((zones) => {
    setViewState(NS, {timezones: zones, timezonesStatus: 'ready'});
    requestRender();
  }).catch((err) => {
    // Not fatal: the stored zone still shows, and the select simply cannot offer alternatives.
    console.error('[one/settings] timezone list failed', err);
    setViewState(NS, {timezonesStatus: 'failed'});
  });
}

/**
 * THE SECOND HALF OF PM FINDING 4. The list is rebuilt on every render, so whichever zone this
 * function calls `current` is the one the select ends up showing — reading a copy taken before the
 * write is what put the pre-save value back under the user's cursor every time and made a saved
 * zone look like a rejected one. `getSettings()` is now re-read by `reloadUser()`, which
 * `saveTimezone` awaits before anything renders, so the copy this reads is the saved one (§1b).
 */
function fillTimezones(root) {
  const select = root.querySelector('#timezone');
  const zones = scratch().timezones;
  if (select === null || !Array.isArray(zones) || zones.length === 0) return;
  const current = getSettings()?.timezone ?? '';
  // BRA-1636 item 2: the standard list, "(UTC+01:00) Berlin", sorted by today's offset. The value
  // stays the zone id. A stored zone outside the list is kept as an option rather than dropped:
  // without it the select would silently display someone else's first zone as if it were this
  // account's.
  select.innerHTML = timezoneOptions(zones, current, new Date()).map(({id, label}) =>
    `<option value="${esc(id)}"${id === current ? ' selected' : ''}>${esc(label)}</option>`).join('');
}

/**
 * `change` is not delegated by app.js — its registry is click-only — and the prototype keyed every
 * change handler on element id from one document listener (:1488-1517). Same shape here, and
 * installed ONCE: `#avatarInput` lives in the shell and is never replaced, so binding it inside
 * `mount` would stack a listener per render.
 */
let changeListenersInstalled = false;

function installChangeListeners() {
  if (changeListenersInstalled || typeof document === 'undefined') return;
  changeListenersInstalled = true;

  document.addEventListener('change', (event) => {
    const target = event.target;
    if (target === null || target === undefined) return;

    if (target.id === 'timezone') {
      saveTimezone(target.value);
      return;
    }
    if (target.id === 'emailRemindersEnabled') {
      saveEmailNotificationFlag('email_reminders_enabled', target.checked);
      return;
    }
    if (target.id === 'overdueRemindersEnabled') {
      saveEmailNotificationFlag('overdue_tasks_reminders_enabled', target.checked);
      return;
    }
    if (target.id === 'teamSelector') {
      setViewState(NS, {selectedTeamId: target.value});
      requestRender();
      return;
    }
    if (target.name === 'deleteSuccessor') {
      // The prototype's :1489 — the confirm button stays disabled until a successor is chosen.
      const button = document.getElementById('confirmDeleteAccountBtn');
      if (button !== null) button.disabled = target.value === '';
      return;
    }
    if (target.name === 'newAdmin') {
      // The same guard on the other irreversible handover. Both pickers open with nobody
      // chosen, so neither confirm button can fire against a successor nobody chose.
      const button = document.getElementById('confirmTransferBtn');
      if (button !== null) button.disabled = target.value === '';
      return;
    }
    if (target.id === 'avatarInput') {
      const file = target.files?.[0];
      target.value = '';
      if (file !== undefined) saveAvatar(file);
    }
  });
}

/* ------------------------------------------------------------------ *
 * 8. Writes — account
 * ------------------------------------------------------------------ */

/**
 * S8. `PUT /api/v2/user/settings/general` REPLACES, destructively; api.js does the GET, the merge
 * and the write in one call so no caller can forget the read half.
 */
async function saveEmailNotificationFlag(field, enabled) {
  try {
    await api.saveGeneralSettings({[field]: enabled});
    await reloadUser();
    toast(t('user.settings.general.savedSuccess'));
    requestRender();
  } catch (err) {
    console.error('[one/settings] email notification save failed', err);
    toast(refusalText(describeForkError(err)));
    requestRender();
  }
}

async function saveTimezone(timezone) {
  // Its own try/catch: this runs from the raw `change` listener below, not through app.js's
  // `dispatch`, so nothing else would catch the rejection or report the refusal.
  try {
    await api.saveGeneralSettings({timezone});
    // THE RE-READ IS THE FIX, and it is awaited BEFORE the toast and before the render (PM
    // finding 4). Without it the render below redrew boot's zone over the one just saved.
    //
    // AND IT IS `reloadUser()`, NOT A LOCAL COPY, FOR THIS FIELD ABOVE ALL OTHERS: the private
    // overlay that used to sit here could correct the select and nothing else, because the `Intl`
    // formatters are built by app.js's `adoptAccount` from the body it holds. A zone saved through
    // the overlay therefore left every date on the task view formatted in the OLD zone until a
    // page reload. `reloadUser()` re-adopts the body, so the formatters are rebuilt with it and
    // the saved zone actually takes effect.
    await reloadUser();
    toast(t('user.settings.general.savedSuccess'));
    requestRender();
  } catch (err) {
    console.error('[one/settings] timezone save failed', err);
    toast(refusalText(describeForkError(err)));
  }
}

/**
 * S4 / PM FINDING 1. Two calls — upload, then set the provider — kept per the brief. Ruling C12
 * forbids a test asserting the second is REQUIRED (the upload alone already persists the provider
 * today); it is idempotent, costs one request on a rare action, and keeps this page correct if
 * `baseUserUpdateColumns` ever changes upstream.
 *
 * THE SEQUENCE WAS ALREADY CORRECT AND IS VERIFIED HERE: `api.saveAvatar` awaits
 * `PUT /api/v2/user/settings/avatar` and only then `PUT /api/v2/user/settings/avatar/provider`
 * (api.js:1470-1474), and this `await` covers BOTH — so everything below runs after the second
 * call, never after the first. What was missing was anything to refresh: the circle drew initials
 * and no avatar was ever read, so there was nothing for a successful upload to change.
 *
 * `avatarVersion` is bumped FIRST. It is the identity of the image wanted (`avatarKey`), so the
 * bump is what makes the next `ensureAvatar` treat the picture on screen as the wrong one and
 * re-read it — and the re-read goes out with `cache: 'reload'`, so the browser cannot answer it
 * with the bytes it already has for that URL, which is the cache the PM identified.
 */
async function saveAvatar(file) {
  try {
    await api.saveAvatar(file);
  } catch (err) {
    console.error('[one/settings] avatar save failed', err);
    toast(refusalText(describeForkError(err)));
    return;
  }
  setViewState(NS, {avatarVersion: (scratch().avatarVersion ?? 0) + 1});
  // Caught rather than propagated: this runs from the raw `change` listener, so a rethrown
  // SessionLostError becomes an unhandled rejection. app.js already draws the terminal surface
  // from its own `onSessionLost` subscription, so there is nothing for this path to add.
  try {
    await reloadUser();
  } catch (err) {
    console.error('[one/settings] account re-read after avatar upload failed', err);
    return;
  }
  toast(t('user.settings.avatar.setSuccess'));
  requestRender();
}

/* ------------------------------------------------------------------ *
 * 9. Modals
 * ------------------------------------------------------------------ */

/**
 * The prototype's `modal(title, body, foot)` factory (:629), with one difference: the title
 * arrives ALREADY TRANSLATED. Taking a key here would put every modal title behind a variable and
 * out of reach of the key guard, which greps for `t('…')` literals (ruling C10).
 */
function modal(title, body, foot = '') {
  return openModal(`<div class="modal-scrim" data-modal-scrim="true"><div class="modal">
    <div class="modal-head">
      <h3>${esc(title)}</h3>
      <button class="icon-btn" data-action="modal-close"
        aria-label="${tx('misc.closeDialog')}">${ic('close')}</button>
    </div>
    <div class="modal-body">${body}</div>
    ${foot === '' ? '' : `<div class="modal-foot" style="flex-wrap:wrap">${foot}</div>`}
  </div></div>`);
}

function footCancel() {
  return `<button class="btn" data-action="modal-close">${tx('misc.cancel')}</button>`;
}

function fieldValue(id) {
  return String(document.getElementById(id)?.value ?? '').trim();
}

/**
 * NEVER trimmed. A password may legitimately begin or end with a space, and trimming one silently
 * turns a correct credential into a wrong one — which surfaces as an unexplainable 412 from the
 * server rather than as a bug here.
 */
function secretValue(id) {
  return String(document.getElementById(id)?.value ?? '');
}

/*
 * NO LOCAL COMMERCIAL-REFUSAL TABLE LIVES HERE, and that is a decision rather than an omission.
 *
 * Every `/v1` refusal in this file goes through `app.js`'s `describeCommercialRefusal`, which now
 * owns three tables: the service's own sentence first (ruling C4), then
 * `COMMERCIAL_OUTCOME_MESSAGE_KEY` for a refused `outcome` — including `not_invitable`, the only
 * refusal `POST /v1/organizations/invitations` can return — and then
 * `COMMERCIAL_STATUS_MESSAGE_KEY` for the bare statuses `bare()` writes with no body at all
 * (client-http-27c95232:728-731). Nothing here needs to know which operation was refused: a
 * bare 403 is `not_administrator` on every route that sends one, and a bare 404 is "the
 * subscription service does not have that", which is true both for a handle it does not know and
 * for a §16 route that has not landed — a distinction the status alone cannot support, so the
 * shared sentence deliberately does not claim it.
 *
 * A second copy of that policy in this view is how the two would drift, and the one thing a view
 * could add — per-operation context — is precisely the thing the shared table is careful not to
 * assert. So the call sites below pass the result straight through.
 */

/**
 * BRA-1636 item 4. The one confirm step for a seat change: the number the subscription holds now and
 * the number it will hold (BRA-2033), and one sentence on what the change costs or does. `confirm-seats` sends `seats`.
 */
function openSeatConfirm(from, seats, sentence) {
  setViewState(NS, {seatPurchase: {seats}});
  modal(t('organization.seats.adapt'),
    `<div class="notice">${tx('one.org.seats.changeFromTo', {from, to: seats})}</div>
     <div class="notice">${esc(sentence)}</div>`,
    `${footCancel()}<button class="btn primary" data-action="confirm-seats">${
      tx('organization.seats.adapt')}</button>`);
}

/**
 * Put a refusal on the modal's footer so the numbers and the sentence stay on screen with the
 * form still filled in — the 409 case depends on it (F5).
 */
function refuseModal(refusal) {
  const foot = document.querySelector('#modalRoot .modal-foot');
  if (foot === null) {
    toast(refusalText(refusal));
    return;
  }
  let node = foot.querySelector(':scope > .refusal-text');
  if (node === null) {
    node = document.createElement('p');
    node.className = 'refusal-text';
    foot.appendChild(node);
  }
  renderRefusal(node, {...refusal, source: 'server'});
}

/**
 * THE FAILURE PATH FOR EVERY MODAL WRITE ON THIS TAB, fork and commercial alike.
 *
 * Without it a refused write fell through to app.js's `dispatch`, which toasts and nothing more —
 * so a wrong current password on Update email or Update password left the user staring at a modal
 * still full of their own typing with the only explanation already faded away. Ruling C4 is
 * explicit that a refusal belongs ON the control with the server's own sentence; a toast alone is
 * the "missing affordance reads as a bug" case it was written against.
 *
 * The modal is NOT closed and the sentence is NOT paraphrased. The toast is kept alongside it
 * because `toast()` is the only path into `#a11yLive` — a refusal a screen reader never hears is
 * the same defect one screen. `view-task.js` `reportModalFailure` is the same shape for the same
 * reason; these two are the page's one modal-failure convention.
 *
 * A lost session is rethrown, never rendered: app.js owns a terminal surface for it and a second
 * report of the same fact reads as retryable.
 */
function reportModalFailure(err) {
  if (err instanceof api.SessionLostError) throw err;
  console.error('[one/settings] modal write failed', err);
  const refusal = describeForkError(err);
  refuseModal(refusal);
  toast(refusalText(refusal));
}

/* ------------------------------------------------------------------ *
 * 10. Actions
 * ------------------------------------------------------------------ */

registerActions({
  /* --- account ---------------------------------------------------- */

  avatar: () => {
    document.getElementById('avatarInput')?.click();
  },

  /**
   * Sign out (BRA-1475, acceptance criterion 16).
   *
   * ONE PRESS, NO CONFIRMATION MODAL. Signing out destroys nothing and is undone
   * by signing in again, so a confirmation would be ceremony in front of the one
   * control on this page a person may be pressing because something is wrong.
   *
   * THE LOCAL SESSION IS DROPPED WHATEVER THE SERVER ANSWERS — `api.signOut`
   * guarantees that in a `finally` — because a logout that failed on the server
   * and left this tab signed in is a person pressing a button and watching
   * nothing happen. The navigation to the sign-in page is what they see instead.
   *
   * A session opened through an identity provider comes back with the provider's
   * own logout address, and the browser is sent there so that session ends too;
   * the provider returns the person to its own configured destination, which is
   * why this branch does not also navigate.
   */
  'sign-out': async () => {
    let providerLogout = null;
    try {
      providerLogout = await api.signOut();
    } catch {
      // Nothing to report: the local session is gone either way, and the next
      // line is what the person is waiting for.
    }
    if (providerLogout !== null) {
      location.assign(providerLogout);
      return;
    }
    location.assign(oneUrl('signin', api.forkAppUrl('')));
  },

  'edit-profile': () => {
    modal(t('one.settings.editProfile'), `<label class="label">${tx('user.settings.general.newName')}</label>
      <input class="input" id="profileName" value="${esc(displayName(getUser()))}">`,
      `${footCancel()}<button class="btn primary" data-action="save-profile">${tx('misc.save')}</button>`);
  },

  'save-profile': async () => {
    try {
      await api.saveGeneralSettings({name: fieldValue('profileName')});
      // Awaited before the toast, so the card behind the closing modal already carries the new
      // name. `requestRender()` alone redrew boot's copy — the same defect as finding 4, one
      // field over, and invisible only because the modal covers the card while it happens.
      // `reloadUser()` renders by itself when the body changed; the modal lives in `#modalRoot`,
      // which `render()` does not touch, so that render cannot pull the form out from under a
      // failed write.
      await reloadUser();
    } catch (err) {
      reportModalFailure(err);
      return;
    }
    closeModal();
    toast(t('user.settings.general.savedSuccess'));
    requestRender();
  },

  /**
   * PM FINDING 3 — the modal was wrong in three ways and is rebuilt.
   *
   * WAS: one field labelled "New email address", PREFILLED, and a current-password field.
   * NOW: the old address, read-only, above an EMPTY new-address field, and the password field
   * kept — because the route requires it (see `save-email`).
   *
   * WHY THE OLD FIELD PREFILLED WITH THE USER'S NAME. Nothing in this file put it there:
   * `getUser()?.email` is `undefined` on every instance (see `accountEmail`), so the value
   * attribute rendered empty. What filled it was the BROWSER. A bare `<input type="email">`
   * immediately above `<input type="password" autocomplete="current-password">` is the exact
   * shape of a sign-in form, so password managers and Chrome's own autofill treated it as the
   * username slot and wrote the stored account identity into it. Two attributes break that, and
   * they work as a pair: the read-only field now claims `autocomplete="username"`, which gives the
   * manager the designated slot it was looking for AND one it will not write to (browsers do not
   * autofill a readonly input), while the new address claims `autocomplete="off"` so it is no
   * longer the best candidate for that role. The password field keeps `current-password`, which is
   * correct and is what lets a manager offer the right secret.
   *
   * The read-only field is a real, focusable `<input>` rather than static text on purpose: the
   * PM's requirement is that the user can SEE what they are changing, and an input is what a
   * screen reader announces alongside its label. `readonly` (not `disabled`) keeps it in the
   * accessibility tree and selectable, so the address can still be copied.
   */
  'change-email': () => {
    const current = accountEmail();
    modal(t('user.settings.updateEmailTitle'), `
      <label class="label" for="currentEmail">${tx('one.settings.currentEmail')}</label>
      <input class="input" id="currentEmail" type="email" readonly aria-readonly="true"
        autocomplete="username" value="${esc(current)}">
      ${current === '' ? `<div class="help">${tx('one.settings.emailUnavailable')}</div>` : ''}
      <label class="label" for="newEmail">${tx('user.settings.updateEmailNew')}</label>
      <input class="input" id="newEmail" type="email" autocomplete="off">
      <label class="label" for="emailPassword">${tx('user.settings.currentPassword')}</label>
      <input class="input" id="emailPassword" type="password" autocomplete="current-password">`,
      `${footCancel()}<button class="btn primary" data-action="save-email">${tx('one.settings.updateEmail')}</button>`);
  },

  /**
   * A WRONG CURRENT PASSWORD IS A 412 HERE, and it is the single most likely failure on this tab.
   * It must land next to the field that caused it, not in a toast that fades off a modal the user
   * is still looking at.
   *
   * THE PASSWORD FIELD STAYS BECAUSE THE ROUTE REQUIRES IT, checked rather than assumed:
   * `PUT /api/v2/user/settings/email` binds `{new_email, password}`
   * (pkg/routes/api/v2/user_settings.go:191-195) and hands both to
   * `user.ChangeUserEmail(ctx, s, doer, in.Body.Password, in.Body.NewEmail)` (:209), whose first
   * act is `CheckPasswordForOwnAccount(ctx, s, u, password)` (pkg/user/update_email.go:43). An
   * empty password is a refusal, not an omission. `new_email` additionally carries
   * `valid:"email,length(0|250),required"`, which v2 answers as a 422 (see
   * pkg/webtests/huma_user_settings_test.go:103-104) — which is why an empty new address is
   * stopped here rather than sent.
   */
  'save-email': async () => {
    const next = fieldValue('newEmail');
    // Not sent empty: the server would answer 422 for a field the user simply has not filled in,
    // and `required` is a validator message, not an explanation.
    if (next === '') return;
    try {
      await api.changeEmail(next, secretValue('emailPassword'));
      // The address will NOT come back changed today — no route returns it (see `accountEmail`) —
      // but `status` moves to email-confirmation-required when the mailer is on
      // (pkg/user/update_email.go:82), so the account is re-read rather than assumed unchanged.
      await reloadUser();
    } catch (err) {
      reportModalFailure(err);
      return;
    }
    closeModal();
    toast(t('user.settings.updateEmailSuccess'));
    requestRender();
  },

  'change-password': () => {
    modal(t('user.settings.newPasswordTitle'), `
      <label class="label">${tx('user.settings.currentPassword')}</label>
      <input class="input" id="pwCurrent" type="password" autocomplete="current-password">
      <label class="label">${tx('user.settings.newPassword')}</label>
      <input class="input" id="pwNew" type="password" autocomplete="new-password">`,
      `${footCancel()}<button class="btn primary" data-action="save-password">${tx('one.settings.updatePassword')}</button>`);
  },

  'save-password': async () => {
    try {
      await api.changePassword(secretValue('pwCurrent'), secretValue('pwNew'));
    } catch (err) {
      reportModalFailure(err);
      return;
    }
    closeModal();
    // Every other session is invalidated by this route; this one keeps its access token.
    toast(t('user.settings.passwordUpdateSuccess'));
  },

  /**
   * Fetches the provider config, then opens a confirmation modal — this is a
   * ONE-WAY SWITCH (the backend refuses to reverse it: linkIdentity requires
   * the account be local), not an addition, so it gets the same
   * confirm-before-acting shape delete-account uses, not a bare redirect.
   * `pendingGoogleProvider` carries the resolved provider to
   * `confirm-connect-google` the same way `deleteTransfer` carries its own
   * decision to `confirm-delete-account` — a modal action handler has no
   * closure over this one's locals.
   */
  'connect-google': async () => {
    let provider;
    try {
      const info = await api.getInfo();
      provider = (info?.auth?.openid_connect?.providers ?? [])[0];
    } catch (err) {
      console.error('[one/settings] could not read openid provider config', err);
      toast(refusalText(describeForkError(err)));
      return;
    }
    if (!provider) {
      toast(tx('one.settings.connectedAccounts.unavailable'));
      return;
    }

    setViewState(NS, {pendingGoogleProvider: provider});
    modal(t('one.settings.connectedAccounts.confirmTitle'), `<div class="notice">
      <strong>${tx('one.settings.connectedAccounts.confirmText')}</strong></div>`,
      `${footCancel()}<button class="btn danger" data-action="confirm-connect-google">${
        tx('one.settings.connectedAccounts.confirmAction')}</button>`);
  },

  'confirm-connect-google': () => {
    const provider = scratch().pendingGoogleProvider;
    if (!provider) {
      // The modal cannot have reached this button without it — defensive only.
      closeModal();
      toast(tx('one.settings.connectedAccounts.unavailable'));
      return;
    }

    const state = crypto.randomUUID();
    sessionStorage.setItem(OIDC_LINK_STATE_KEY, state);
    sessionStorage.setItem(OIDC_LINK_PROVIDER_KEY, provider.key);
    sessionStorage.setItem(OIDC_LINK_RETURN_KEY, '/one/settings.html?tab=account');

    window.location.href = api.buildOpenIdAuthorizeUrl(provider, state);
  },

  /**
   * S10. The prototype read `GET /api/v2/user/export` first to decide whether "Download current"
   * was enabled (:1219). api.js exposes no export-status read, and bar 7 forbids adding one here,
   * so the modal makes NO readiness claim and lets the download report the server's own answer.
   * `one.settings.export.ready` / `.notReady` are consequently unused — recorded, not silently
   * dropped.
   */
  'export-data': () => {
    modal(t('one.settings.export.title'), `
      <div class="card-sub">${tx('one.settings.export.modalText')}</div>
      <label class="label">${tx('user.settings.currentPassword')}</label>
      <input class="input" id="exportPassword" type="password" autocomplete="current-password">`,
      `${footCancel()}
       <button class="btn" data-action="download-export">${tx('one.settings.export.download')}</button>
       <button class="btn primary" data-action="request-export">${tx('one.settings.export.request')}</button>`);
  },

  'request-export': async () => {
    try {
      await api.requestExport(secretValue('exportPassword'));
    } catch (err) {
      reportModalFailure(err);
      return;
    }
    closeModal();
    toast(t('user.export.success'));
  },

  /**
   * The link is APPENDED before it is clicked and removed afterwards. A programmatic click on a
   * detached `<a download>` is ignored outright by some engines, which would have made this button
   * do nothing at all while still toasting "The export was downloaded" — a fake success with no
   * server involved.
   */
  'download-export': async () => {
    let blob;
    try {
      blob = await api.downloadExport(secretValue('exportPassword'));
    } catch (err) {
      reportModalFailure(err);
      return;
    }
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = 'one-tasks-export.zip';
    link.hidden = true;
    document.body.appendChild(link);
    link.click();
    link.remove();
    // Revoked on the next turn, not inline: revoking the URL in the same task cancels the download
    // in some browsers, and the prototype's inline revoke (:1409) is the shape that bug wears.
    setTimeout(() => {URL.revokeObjectURL(url);}, 0);
    closeModal();
    toast(t('one.toast.exportDownloaded'));
  },

  'delete-account': () => {
    modal(t('user.deletion.title'), `<div class="notice">
      <strong>${tx('one.settings.deleteAccount.confirmText')}</strong>${tx('user.deletion.text1')}
      </div><div class="help">${tx('misc.cannotBeUndone')}</div>`,
      `${footCancel()}<button class="btn danger" data-action="delete-account-second">${tx('one.common.continue')}</button>`);
  },

  /**
   * S13. Only the organization administrator must hand over first. The successor list is
   * commercial (`GET /v1/account/successor-candidates`); when it cannot be read — which is exactly
   * what CI looks like — the confirm button is refused with that reason rather than sending a
   * guessed `to_user_id`.
   *
   * THREE ANSWERS, NOT TWO, and collapsing the last two is what trapped the sole-member
   * administrator behind a permanently disabled button:
   *
   *   * not an administrator            → no handover exists; confirm straight away.
   *   * `ok` with candidates            → offer the picker; the transfer runs first.
   *   * `ok` with an EMPTY list         → **also confirm straight away.** An empty list is a real
   *     answer, not a refusal: `listSuccessorCandidates` "returns [] for a missing account, a
   *     non-administrator and an organization of one alike, because the question is 'must I offer
   *     a choice' and the true answer to all three is no" (client-http-27c95232:2979-2984), and
   *     `parseErasure` names the case in as many words — "'nobody' is a real, common and lawful
   *     answer — it is what the sole-member administrator has" (:1745-1746). api.js says the same
   *     at its `listSuccessorCandidates` export: `ok` and `candidates.length === 0` are two
   *     different facts and must not be collapsed.
   *   * `!ok`                           → the picker with the refusal on it, confirm disabled.
   *
   * `deleteTransfer` carries the decision to `confirm-delete-account`, which must not re-derive it
   * from the picker: an absent picker and an unanswered one look identical in the DOM.
   */
  'delete-account-second': async () => {
    if (getOrganization() === null) {
      renderErasureConfirmModal();
      return;
    }

    const result = await api.listSuccessorCandidates();
    const candidates = result.ok ? readCandidates(result.body) : [];

    if (result.ok && candidates.length === 0) {
      renderErasureConfirmModal();
      return;
    }

    setViewState(NS, {deleteTransfer: 'required'});

    modal(t('one.settings.deleteAccount.confirmTitle'), `<div class="notice">
      <strong>${tx('one.settings.deleteAccount.successorTitle')}</strong>${
        tx('one.settings.deleteAccount.successorText')}</div>
      <label class="label">${tx('one.org.newAdministrator')}</label>
      ${successorPicker('deleteSuccessor', candidates)}`,
      `${footCancel()}<button class="btn danger" id="confirmDeleteAccountBtn"
        data-action="confirm-delete-account" disabled>${tx('one.settings.deleteAccount.title')}</button>`);

    if (!result.ok) refuseModal(describeCommercialRefusal(result));
  },

  /**
   * J11. Transfer first, and STOP on a failed transfer: an organization with no administrator is
   * the state `OrganizationFor` refuses to serve, and every organization surface would 403
   * afterwards.
   *
   * `POST /v1/account/erasure` is sent with NO BODY. Its body is not documented anywhere
   * (SPEC-BACKEND §"commercial /v1": "not stated"), and ruling C17 makes inventing a field the
   * same defect as inventing a route — so the modal also collects no password it could not send.
   */
  'confirm-delete-account': async () => {
    const organization = getOrganization();
    // `deleteTransfer === 'none'` is the sole-member administrator and the non-administrator
    // alike: there is nobody to hand over to, which is a lawful state and not a missing step.
    //
    // The test is `!== 'none'` and NOT `=== 'required'`, so an unset flag still demands the
    // handover. Failing the other way would erase an administrator's account without transferring
    // the role — the state `OrganizationFor` refuses to serve, and irreversible.
    if (organization !== null && scratch().deleteTransfer !== 'none') {
      const successor = chosenSuccessor('deleteSuccessor');
      if (successor === '') return;
      // A STRING, and deliberately so: `to_user_id` is declared `string`
      // (client-service-27c95232:537) and `isId` rejects anything that is not one
      // (client-http-27c95232:1448-1450), so coercing it to a number would be a 400.
      const transfer = await api.transferAdministrator(organization.id, successor);
      if (!transfer.ok) {
        refuseModal(describeCommercialRefusal(transfer));
        return;
      }
    }

    // `POST /v1/account/erasure` is LIVE, and its 404 is a real answer about a real account —
    // "eraseAccount raises for a missing account, because 'destroy this' has no honest answer when
    // there is nothing there" (client-http-27c95232:2981-2984). `one.commercial.notFound` says
    // exactly that and claims nothing about a missing route, which is why one shared sentence
    // serves both this call and the §16 ones.
    const erasure = await api.eraseAccount();
    if (!erasure.ok) {
      refuseModal(describeCommercialRefusal(erasure));
      return;
    }

    modal(t('one.settings.deleteAccount.requestedTitle'), `<div class="notice">
      <strong>${tx('one.settings.deleteAccount.requestedTitle')}</strong>${
        tx('one.settings.deleteAccount.requestedText')}</div>`,
      `<button class="btn primary" data-action="modal-close">${tx('misc.close')}</button>`);
    toast(t('user.deletion.requestSuccess'));
  },

  /*
   * S14 IS DELETED — `cancel-deletion` and `confirm-cancel-deletion` are both gone (PM finding 5).
   * `dangerZone()` records what they did and what reinstating them would take; the route and
   * `api.cancelAccountDeletion()` are both untouched. No handler is registered, so the delegated
   * listener has nothing to dispatch even if a stale `data-action="cancel-deletion"` survived a
   * cache.
   */

  /**
   * BRA-1140. `subscriptionCard()` draws this control only for a Personal Cloud subscription, so
   * reaching this handler at all already implies the one edition `cancelSubscription` can succeed
   * against — but the button's own visibility is not the guard; the ladder inside the confirmed
   * handler below is.
   */
  'cancel-subscription': () => {
    modal(t('one.settings.cancelSubscription.confirmTitle'), `<div class="notice">
      <strong>${tx('one.settings.cancelSubscription.confirmText')}</strong>${
        tx('one.settings.cancelSubscription.confirmHelp')}</div><div class="help">${
        tx('misc.cannotBeUndone')}</div>`,
      `${footCancel()}<button class="btn danger" data-action="confirm-cancel-subscription">${
        tx('one.settings.cancelSubscription.title')}</button>`);
  },

  /**
   * `POST /v1/subscription/cancellation` answers ok:true with NO `outcome` field — `res.ok` is the
   * whole guard (http.ts :1074-1075) — so the ladder here is only `result.ok`, exactly as
   * `confirm-delete-account` reads `api.eraseAccount()` above. `access_ends_at` is the STORED date
   * the service already committed to (http.ts :396), read directly off this call's own documented
   * response rather than re-fetched from `/v1/entitlements` — see the doc comment on
   * `subscriptionCard` for why that is not the same thing bar 7 forbids.
   */
  'confirm-cancel-subscription': async () => {
    const result = await api.cancelSubscription();
    if (!result.ok) {
      refuseModal(describeCommercialRefusal(result));
      return;
    }

    const accessEndsAt = formatDate(result.body?.access_ends_at);
    modal(t('one.settings.cancelSubscription.successTitle'), `<div class="notice">
      <strong>${tx('one.settings.cancelSubscription.successTitle')}</strong>${
        accessEndsAt === ''
          ? tx('one.settings.cancelSubscription.successTextUnknown')
          : tx('one.settings.cancelSubscription.successText', {date: accessEndsAt})}</div>`,
      `<button class="btn primary" data-action="modal-close">${tx('misc.close')}</button>`);
    toast(t('one.settings.cancelSubscription.toast'));
  },

  /* --- organization ------------------------------------------------ */

  /** Opens the rename modal; save goes through `save-org-name` → `api.renameOrganization`. */
  'rename-org': () => {
    renderRenameOrgModal(getOrganization()?.organization_name ?? '');
  },

  /**
   * O2. `POST /v1/organizations/rename` with `{organization_id, organization_name}`; api.js
   * defaults the required `idempotency_key`. The commercial guard decides `ok` (bar 8), and the
   * name on screen comes from `reloadOrganization()` — the FORK read — never from the commercial
   * response: success re-delivers the administrator's projection, so the fork re-read is the
   * proof the change reached this instance. If the projection lags the rename, the card honestly
   * shows the old name until it arrives, which is the same behaviour the seat meter has.
   */
  'save-org-name': async () => {
    const organization = getOrganization();
    const name = fieldValue('orgName');
    if (organization === null || name === '') return;

    const result = await api.renameOrganization({
      organization_id: organization.id,
      organization_name: name,
    });
    if (!result.ok) {
      refuseModal(describeCommercialRefusal(result));
      return;
    }
    closeModal();
    toast(t('one.toast.organizationRenamed'));
    await reloadOrganization();
  },

  'rename-team': (event, el) => {
    const teamId = el.getAttribute('data-team');
    const team = organizationTeams().find((entry) => String(entry.team_id) === String(teamId));
    if (team === undefined) return;
    setViewState(NS, {rename: {teamId: String(team.team_id), projectId: team.project_id, teamDone: false}});
    renderRenameTeamModal(team.name ?? '');
  },

  /**
   * J7. TWO WRITES: the team and its root project. One alone drifts, because creation set both
   * names from the same string and links them nowhere.
   *
   * They are issued separately rather than through `api.renameTeamEverywhere` for one reason: that
   * helper cannot report WHICH half failed, and a half-rename reported as "Team updated" is a fake
   * success. On a failed second write the modal stays open with the server's own sentence and
   * retries only the project write.
   */
  'save-team': async () => {
    const rename = scratch().rename;
    if (rename === undefined || rename === null) return;
    const name = fieldValue('teamName');
    if (name === '') return;

    try {
      if (!rename.teamDone) {
        await api.renameTeam(rename.teamId, name);
        setViewState(NS, {rename: {...rename, teamDone: true}});
      }
      await api.renameTeamRootProject(rename.projectId, name);
    } catch (err) {
      if (err instanceof api.SessionLostError) throw err;
      // Re-opened with the typed name intact: unsaved form state is never thrown away to make a
      // retry simpler (F2). `rename.teamDone` decides whether the retry re-issues write 1.
      renderRenameTeamModal(name);
      refuseModal(describeForkError(err));
      return;
    }

    setViewState(NS, {rename: null});
    closeModal();
    toast(t('team.edit.success'));
    await reloadOrganization();
  },

  /* --- team management --------------------------------------------- */

  'add-team': () => {
    modal(t('organization.teams.create'), `
      <label class="label">${tx('team.attributes.name')}</label>
      <input class="input" id="newTeamName" placeholder="${tx('one.org.teamNameExample')}">
      <div id="addTeamError"></div>`,
      `${footCancel()}<button class="btn primary" data-action="confirm-add-team">${
        tx('organization.teams.create')}</button>`);
  },

  /**
   * M5/F5. `PUT /api/v1/brazn/organization/teams` is the ONLY working create route — the v1 and v2
   * team routes are `service-managed` and 403 for everyone, instance admins included.
   *
   * The 409 body is rendered VERBATIM: `message` as returned and its four numbers as returned.
   * `describeForkError` already prefers `serverMessage`, so nothing here paraphrases it, nothing
   * recomputes `seats_needed`, and the modal stays open so the numbers are still on screen when
   * the user goes to buy seats.
   */
  'confirm-add-team': async () => {
    const name = fieldValue('newTeamName');
    if (name === '') return;
    try {
      const team = await api.createOrganizationTeam(name);
      closeModal();
      toast(t('team.create.success'));
      if (team?.id != null) setViewState(NS, {selectedTeamId: String(team.id)});
      await reloadOrganization();
    } catch (err) {
      // A lost session has its own terminal surface; app.js's dispatch swallows it deliberately.
      if (err instanceof api.SessionLostError) throw err;
      // Handled HERE and not rethrown: rethrowing would add a toast saying the same thing as the
      // sentence now sitting in the modal, and the modal is where the numbers have to stay (F5).
      const refusal = describeForkError(err);
      const slot = document.getElementById('addTeamError');
      if (slot !== null) renderRefusal(slot, {...refusal, source: 'server'});
      else refuseModal(refusal);
    }
  },

  /**
   * BRA-1636 item 4. − and + change only the number on screen. Nothing is quoted or bought here.
   * The limit is checked again on the press, so a stale button cannot step past it.
   */
  'seat-step': (event, el) => {
    const meter = readSeatMeter(getOrganization());
    if (meter.purchased === null) return;
    const {lowest, highest} = seatLimits(meter);
    const step = Number(el.getAttribute('data-step'));
    const seats = draftSeats(meter) + step;
    if (!Number.isInteger(seats) || seats < lowest.seats || seats > highest) return;
    setViewState(NS, {seatDraft: seats});
    requestRender();
    // The render replaced the button, so focus goes back to its replacement for the next press.
    document.querySelector(`[data-action="seat-step"][data-step="${step}"]`)?.focus();
  },

  /**
   * M2 / BRA-1636 item 4. Opens the one confirm step for the number on screen.
   *
   * AN INCREASE IS QUOTED FIRST, then bought. Both routes are contract-only and answer today with
   * the SPA's index.html at HTTP 200 — which `readCommercialResult` refuses as `not-json` rather
   * than treating as success (ruling C14, bar 8), so the purchase never fires behind a quote that
   * did not arrive. Where the commercial service IS routed but does not yet serve these, the 404
   * reaches `one.commercial.notFound` through app.js's status table rather than a status code.
   *
   * A DECREASE IS NOT QUOTED. It moves no money (Commercial-Rules §3.3: nothing is refunded, no
   * invoice is restated, nobody loses access, and the next invoice reads the new number), so there
   * is no figure to ask for. Its confirm step says those facts instead. A decrease the service
   * refuses (`below_users`, `below_active_teams`) is refused at `confirm-seats`, with its sentence.
   */
  'adapt-seats': async (event, el) => {
    const organization = getOrganization();
    const meter = readSeatMeter(organization);
    if (organization === null || meter.purchased === null) return;
    const seats = draftSeats(meter);
    if (seats === meter.purchased) return;
    if (seats < meter.purchased) {
      openSeatConfirm(meter.purchased, seats, t('one.org.seats.decrease'));
      return;
    }

    const quote = await api.quoteSeats(organization.id, seats);
    if (!quote.ok) {
      renderRefusal(el, {...describeCommercialRefusal(quote), source: 'server'});
      return;
    }

    // THE QUOTE HAS NO `message` FIELD, and reading one was inventing a response field — the
    // mirror of ruling C17's request-field discipline. `SeatIncreaseQuote` is
    // `{organization_id, seats, seats_after, proration}` and nothing else
    // (client-service-27c95232:895-912); api.js:2019-2021 already said so in its own words.
    //
    // `seats_after` is the SERVER'S echo of what the purchase becomes (:899-900) and is what
    // `confirm-seats` now sends, rather than the number this page computed a moment earlier:
    // `SeatPurchaseRequest.seats` is "ABSOLUTE, never a delta, and bounded 3-100" (:854-855), so
    // the server is the authority on the figure the administrator is about to agree to.
    //
    // `proration` is rendered from `base_minor` + `currency` (BRA-1442) via Intl — the same
    // fields `SeatProration` declares in the commercial billing module. `null` remains an
    // ordinary "costs nothing now" answer (a trial, an exempt organization, no invoiced period)
    // and is never treated as a failure. The confirm step says so in words.
    const body = quote.body ?? {};
    const seatsAfter = Number.isInteger(body.seats_after) ? body.seats_after : seats;
    const due = formatSeatProrationDue(body.proration);
    openSeatConfirm(meter.purchased, seatsAfter, due === null
      ? t('one.org.seats.nothingNow')
      : t('one.org.seats.prorationDue', {amount: due}));
  },

  'confirm-seats': async () => {
    const organization = getOrganization();
    const purchase = scratch().seatPurchase;
    if (organization === null || purchase === undefined || purchase === null) return;

    const result = await api.purchaseSeats(organization.id, purchase.seats);
    if (!result.ok) {
      refuseModal(describeCommercialRefusal(result));
      return;
    }
    setViewState(NS, {seatDraft: null, seatPurchase: null});
    closeModal();
    toast(t('one.toast.seatsChanged'));
    // The meter's source is the FORK endpoint, never the commercial response (brief).
    await reloadOrganization();
  },

  /**
   * M4. `from_user_id` is the resolved bearer and is NEVER a body field —
   * `api.transferAdministrator` has no parameter for it, so it cannot be sent.
   *
   * THREE ANSWERS, NOT TWO — the same distinction `delete-account-second` documents, on the same
   * commercial read, and this handler was still collapsing the last two. `ok` with an empty
   * candidate list is an ORDINARY answer and not a refusal: `listSuccessorCandidates` "returns []
   * for a missing account, a non-administrator and an organization of one alike, because the
   * question is 'must I offer a choice' and the true answer to all three is no"
   * (client-http-27c95232:2979-2984). Rendering it as `commercial-unavailable` behind a dead
   * button told the sole-member administrator that the subscription service could not be reached,
   * which is a machine reason that is simply false — the service answered, and its answer was
   * "there is nobody to hand over to". That one gets its own shape: the fact, and a Close.
   *
   * THE PICKER OPENS UNANSWERED, AND CONFIRM STARTS DISABLED. This modal's own copy is
   * `organization.administration.transfer.text` — "You lose every administrative control the
   * moment it completes and cannot take the role back yourself" — so a picker that opens on a real
   * person, under an enabled Transfer, hands the organization to whoever `readCandidates` happened
   * to order first. Both handovers draw `successorPicker`, which opens with nobody chosen, under a
   * disabled button that only the `change` listener releases.
   */
  'transfer-admin': async () => {
    const result = await api.listSuccessorCandidates();
    const candidates = result.ok ? readCandidates(result.body) : [];

    if (result.ok && candidates.length === 0) {
      // `one.org.noOrganizationMembers` ("No organization members available") is a STAND-IN and is
      // reported as one: the precise sentence is "there is nobody to hand over to", and it has no
      // key yet. This one is true of the successor list, which is what the modal is asking about,
      // and it is not a refusal — which is the property that matters and the one the old markup
      // got wrong. No Cancel/Confirm pair, because there is nothing to confirm.
      modal(t('organization.administration.transfer.action'), `<div class="notice">${
        tx('organization.administration.transfer.text')}</div>
        <div class="empty-state">${tx('one.org.noOrganizationMembers')}</div>`,
        `<button class="btn" data-action="modal-close">${tx('misc.close')}</button>`);
      return;
    }

    modal(t('organization.administration.transfer.action'), `<div class="notice">${
      tx('organization.administration.transfer.text')}</div>
      <label class="label">${tx('one.org.newAdministrator')}</label>
      ${successorPicker('newAdmin', candidates)}`,
      `${footCancel()}<button class="btn primary" id="confirmTransferBtn"
        data-action="confirm-transfer" disabled>${
        tx('organization.administration.transfer.action')}</button>`);

    // A real `disabled`, not `aria-disabled`: the sentence lives in the footer as its own
    // paragraph, so it is reachable whether or not the button is focusable, and an
    // `aria-disabled` button still dispatches its click. On `!ok` the select holds the
    // placeholder alone, so the listener below can never enable it — which is the state the old
    // markup was trying to express, without asserting a reason it had not read.
    if (!result.ok) refuseModal(describeCommercialRefusal(result));
  },

  'confirm-transfer': async () => {
    const organization = getOrganization();
    const successor = chosenSuccessor('newAdmin');
    if (organization === null || successor === '') return;

    const result = await api.transferAdministrator(organization.id, successor);
    if (!result.ok) {
      refuseModal(describeCommercialRefusal(result));
      return;
    }
    closeModal();
    toast(t('one.toast.adminTransferSubmitted'));
    await reloadOrganization();
  },

  invite: () => {
    // `memberSearch: null` so a freshly opened modal never shows the results of
    // a search somebody ran the last time it was open (M12).
    setViewState(NS, {memberAddMode: 'new', memberSearch: null, existingInvitee: null});
    renderInviteModal();
  },

  'member-mode': (event, el) => {
    const mode = el.getAttribute('data-mode');
    setViewState(NS, {
      memberAddMode: mode === 'existing' ? 'existing' : 'new',
      existingInvitee: null,
    });
    renderInviteModal();
  },

  'clear-existing-invitee': () => {
    setViewState(NS, {existingInvitee: null});
    renderInviteModal();
  },

  /**
   * M10 / BRA-1469. New-user tab: exact-email lookup first. If a task-server
   * account already exists, divert to Add (external member on the selected
   * team) — do not send an invitation bound to a provisional key they can
   * never present. Brand-new addresses keep `POST /v1/organizations/invitations`.
   *
   * NO `team_id` on the invite body (prototype has no team picker). Add uses
   * the Team-management tab's selected team.
   */
  'confirm-invite': async () => {
    const organization = getOrganization();
    const email = fieldValue('inviteEmail');
    if (organization === null || email === '') return;

    if (looksLikeFullEmail(email)) {
      let lookup = null;
      try {
        lookup = await api.lookupUserByEmail(email);
      } catch (err) {
        if (err instanceof api.SessionLostError) throw err;
        // Lookup is an enhancement (BRA-1469). A missing route (pre-deploy),
        // network blip, or 5xx must NOT block the classic invite for brand-new
        // addresses — fall through and send the invitation.
        console.warn('[one/settings] invite email lookup failed; continuing with invite', err);
      }
      if (lookup?.user?.username) {
        setViewState(NS, {
          memberAddMode: 'new',
          existingInvitee: {
            email,
            id: lookup.user.id,
            username: lookup.user.username,
            name: lookup.user.name ?? '',
          },
        });
        renderInviteModal();
        return;
      }
    }

    const result = await api.inviteOrganizationMember({organization_id: organization.id, email});
    if (!result.ok) {
      refuseModal(describeCommercialRefusal(result));
      return;
    }

    if (String(result.body?.outcome ?? '') !== 'invited') {
      closeModal();
      toast(t('one.toast.alreadyMember'));
      await reloadOrganization();
      return;
    }

    const invitationId = result.body?.invitation?.invitation_id ?? null;
    const invites = [...(scratch().pendingInvites ?? []), {email, invitationId}];
    const seatNotice = result.body?.seat_notice ?? null;
    setViewState(NS, {
      pendingInvites: invites,
      seatNotice,
      existingInvitee: null,
      // Force a re-fetch so the server list converges with this send.
      pendingInvitesStatus: undefined,
    });
    closeModal();
    toast(t('one.toast.invitationSent'));
    await reloadOrganization();
  },

  /**
   * M14. `invitation_id` can only come from the create response, so a row without one carries no
   * Revoke button at all: a Revoke that cannot name its invitation is a button that lies.
   */
  'revoke-invite': async (event, el) => {
    const organization = getOrganization();
    const index = Number(el.getAttribute('data-index'));
    const invites = [...(scratch().pendingInvites ?? [])];
    const invite = invites[index];
    if (organization === null || invite === undefined || !invite.invitationId) return;

    const result = await api.revokeOrganizationInvitation(organization.id, invite.invitationId);
    if (!result.ok) {
      renderRefusal(el, {...describeCommercialRefusal(result), source: 'server'});
      return;
    }
    invites.splice(index, 1);
    setViewState(NS, {pendingInvites: invites, pendingInvitesStatus: undefined});
    toast(t('one.toast.invitationRevoked'));
    await reloadOrganization();
  },

  /**
   * M11/J9. The roster is already loaded, so adding an organization member needs no search call.
   * `POST /api/v2/teams/{team}/members` is `teams-only`, not service-managed
   * (route-classification.json:387), so it works for the users who see it (ruling C8.3) — hence
   * the `teams` gate rather than a removal.
   */
  'add-existing-member': async (event, el) => {
    const username = el.getAttribute('data-username');
    const teamId = el.getAttribute('data-team');
    if (!username || !teamId) return;
    try {
      await api.addTeamMember(teamId, username);
    } catch (err) {
      if (err instanceof api.SessionLostError) throw err;
      console.error('[one/settings] add team member failed', err);
      // On the ROW, not in the footer: this modal lists many people and a footer sentence would
      // not say which one was refused. The modal is not re-rendered afterwards, so it survives.
      const refusal = describeForkError(err);
      renderRefusal(el, {...refusal, source: 'server'});
      toast(refusalText(refusal));
      return;
    }
    toast(t('team.edit.userAddedSuccess'));
    setViewState(NS, {existingInvitee: null});
    await reloadOrganization();
    closeModal();
  },

  /**
   * M12 / BRA-1469. "Find someone outside your organization". Full emails go
   * through the org-admin exact lookup (no discoverability gate). Other terms
   * keep `GET /api/v2/users?q=` (username / discoverable name).
   */
  'search-existing-member': async () => {
    const term = fieldValue('existingMemberSearch');
    if (term === '') return;

    setViewState(NS, {memberSearch: {term, status: 'searching'}});
    renderInviteModal();

    try {
      if (looksLikeFullEmail(term)) {
        try {
          const lookup = await api.lookupUserByEmail(term);
          const items = lookup?.user ? [lookup.user] : [];
          setViewState(NS, {memberSearch: {term, status: 'done', items}});
          renderInviteModal();
          return;
        } catch (err) {
          if (err instanceof api.SessionLostError) throw err;
          // Fall through to public search if the admin lookup is unavailable.
          console.warn('[one/settings] email lookup failed; falling back to searchUsers', err);
        }
      }
      const found = await api.searchUsers(term);
      const items = Array.isArray(found?.items) ? found.items : [];
      setViewState(NS, {memberSearch: {term, status: 'done', items}});
      renderInviteModal();
    } catch (err) {
      if (err instanceof api.SessionLostError) throw err;
      console.error('[one/settings] user search failed', err);
      setViewState(NS, {memberSearch: {term, status: 'failed', refusal: describeForkError(err)}});
      renderInviteModal();
    }
  },

  'remove-member': (event, el) => {
    const username = el.getAttribute('data-username');
    const teamId = el.getAttribute('data-team');
    const team = organizationTeams().find((entry) => String(entry.team_id) === String(teamId));
    const member = teamMembers(teamId).find((entry) => entry?.username === username);
    const title = t('one.org.removeMemberTitle', {
      name: displayName(member ?? {username}),
      team: team?.name ?? '',
    });
    modal(title, `<div class="notice">
      <strong>${tx('one.org.removeMemberLead')}</strong>${tx('one.org.removeMemberText')}</div>`,
      `${footCancel()}<button class="btn danger" data-action="confirm-remove"
        data-username="${esc(username)}" data-team="${esc(teamId)}">${tx('one.org.removeFromTeam')}</button>`);
  },

  /**
   * M8/J10. TEAM-SCOPED, and a USERNAME in the path — not a numeric id. The modal's promise (the
   * person remains in the organization) is exactly what this route does; the organization-level
   * removal is the separate `confirm-remove-org-member` below.
   */
  'confirm-remove': async (event, el) => {
    const username = el.getAttribute('data-username');
    const teamId = el.getAttribute('data-team');
    if (!username || !teamId) return;
    try {
      await api.removeTeamMember(teamId, username);
    } catch (err) {
      reportModalFailure(err);
      return;
    }
    closeModal();
    toast(t('team.edit.deleteUser.success'));
    await reloadOrganization();
  },

  'remove-org-member': (event, el) => {
    const userId = el.getAttribute('data-user');
    const username = el.getAttribute('data-username');
    const member = teamMembers(el.getAttribute('data-team')).find((entry) => entry?.username === username);
    modal(t('one.org.removeOrgMemberTitle', {name: displayName(member ?? {username})}),
      `<div class="notice"><strong>${tx('one.org.removeOrgMemberLead')}</strong>${
        tx('one.org.removeOrgMemberText')}</div>`,
      `${footCancel()}<button class="btn danger" data-action="confirm-remove-org-member"
        data-user="${esc(userId)}">${tx('one.org.removeFromOrganization')}</button>`);
  },

  /**
   * BRA-2033. `{organization_id, member_user_id}`, both strings and nothing else (see api.js). The
   * commercial service withdraws the seat and the fork takes the person out of the organization's
   * teams when the projection arrives, so the roster comes from `reloadOrganization()` — the FORK
   * read — and never from this response.
   */
  'confirm-remove-org-member': async (event, el) => {
    const organization = getOrganization();
    const userId = el.getAttribute('data-user');
    if (organization === null || !userId) return;
    let result;
    try {
      result = await api.removeOrganizationMember({
        organization_id: organization.id,
        member_user_id: String(userId),
      });
    } catch (err) {
      reportModalFailure(err);
      return;
    }
    if (!result.ok) {
      refuseModal(describeCommercialRefusal(result));
      return;
    }
    closeModal();
    toast(t('one.toast.memberRemovedFromOrganization'));
    await reloadOrganization();
  },
});

/* ------------------------------------------------------------------ *
 * 11. Modal bodies that re-render themselves
 * ------------------------------------------------------------------ */

/**
 * The erasure confirmation with NO successor step — the shape for everyone who has nobody to hand
 * over to: the non-administrator, and the sole-member administrator whose candidate list is a
 * lawful empty one. `deleteTransfer: 'none'` is what tells `confirm-delete-account` to skip the
 * transfer instead of returning early on an unanswered picker that was never drawn.
 */
function renderErasureConfirmModal() {
  setViewState(NS, {deleteTransfer: 'none'});
  modal(t('one.settings.deleteAccount.confirmTitle'), `<div class="notice">
    <strong>${tx('one.settings.deleteAccount.confirmText')}</strong>${tx('user.deletion.text1')}</div>`,
    `${footCancel()}<button class="btn danger" data-action="confirm-delete-account">${
      tx('one.settings.deleteAccount.title')}</button>`);
}

function renderRenameTeamModal(name) {
  // After a successful team write only the root-project write is left, so the button says so (J7).
  const label = scratch().rename?.teamDone === true ? tx('organization.retry') : tx('misc.save');
  modal(t('team.attributes.name'), `
    <label class="label">${tx('team.attributes.name')}</label>
    <input class="input" id="teamName" value="${esc(name)}">`,
    `${footCancel()}<button class="btn primary" data-action="save-team">${label}</button>`);
}

/**
 * The organization rename (BRA-1439 Story 2) — ONE write, unlike the team rename's two: the name
 * lives on the commercial service alone, and the fork's copy arrives by projection re-delivery
 * rather than by a second write from here.
 */
function renderRenameOrgModal(name) {
  modal(t('one.org.renameOrgTitle'), `
    <label class="label">${tx('organization.general.name')}</label>
    <input class="input" id="orgName" value="${esc(name)}">`,
    `${footCancel()}<button class="btn primary" data-action="save-org-name">${tx('misc.save')}</button>`);
}

/**
 * The two-tab Add-member modal (:1150-1161), rebuilt on every tab switch as the prototype does.
 *
 * DELIBERATE COPY CHANGE, reported rather than smuggled: the prototype's seat notice reads "The
 * invitation reserves one seat immediately for {team}" (`one.org.inviteSeatNotice`, :1154). This
 * modal has no team picker (bar 10 — the prototype has none either), so the invite this page sends
 * carries no `team_id` and the service reads that as the organization's PRIMARY team, which is not
 * necessarily the team the Team-management tab is pointed at (client-http-27c95232:1603-1606).
 * Naming a team in the sentence would therefore be a promise the request does not make. The
 * organization-scoped seat sentence is the true one.
 */
function renderInviteModal() {
  const team = selectedTeam();
  const teamId = team === null ? '' : String(team.team_id);
  const mode = scratch().memberAddMode === 'existing' ? 'existing' : 'new';
  const tabs = `<div class="member-add-tabs" style="flex-wrap:wrap">
    <button class="${mode === 'new' ? 'on' : ''}" data-action="member-mode" data-mode="new"
      >${tx('one.org.inviteNewUser')}</button>
    <button class="${mode === 'existing' ? 'on' : ''}" data-action="member-mode" data-mode="existing"
      >${tx('one.org.addExisting')}</button>
  </div>`;

  if (mode === 'new') {
    const existing = scratch().existingInvitee ?? null;
    if (existing !== null) {
      const roster = teamMembers(teamId);
      const alreadyInTeam = roster.some((member) => member?.username === existing.username);
      const person = {
        id: existing.id,
        username: existing.username,
        name: existing.name,
        email: existing.email,
      };
      modal(t('one.org.addMember'), `${tabs}
        <div class="notice">
          <strong>${tx('one.org.existingUserLead')}</strong>
          ${tx('one.org.existingUserText')}
        </div>
        <div class="member-picker" style="margin-top:12px">
          ${memberPickerRow(person, teamId, alreadyInTeam)}
        </div>
        <div class="help">${tx('one.org.existingUserExternalNote')}</div>`,
        `${footCancel()}<button class="btn" data-action="clear-existing-invitee">${
          tx('one.org.inviteDifferentEmail')}</button>`);
      return;
    }
    modal(t('one.org.addMember'), `${tabs}
      <label class="label">${tx('user.auth.email')}</label>
      <input class="input" id="inviteEmail" type="email" placeholder="${tx('one.org.inviteEmailPlaceholder')}">
      <div class="help">${tx('organization.seats.explanation')}</div>`,
      `${footCancel()}<button class="btn primary" data-action="confirm-invite">${
        tx('one.org.sendInvitation')}</button>`);
    return;
  }

  const roster = teamMembers(teamId);
  const inTeam = new Set(roster.map((member) => member?.username));
  const members = organizationMembers();
  const picker = members.length === 0
    ? `<div class="empty-state">${tx('one.org.noOrganizationMembers')}</div>`
    : members.map((member) => memberPickerRow(member, teamId, inTeam.has(member?.username))).join('');

  modal(t('one.org.addMember'), `${tabs}
    <div>
      <label class="label">${tx('one.org.organizationMembers')}</label>
      <div class="member-picker">${picker}</div>
    </div>
    <div>
      <label class="label">${tx('one.org.findExternal')}</label>
      <div class="member-search-row">
        <input class="input" id="existingMemberSearch" value="${esc(scratch().memberSearch?.term ?? '')}"
          placeholder="${tx('one.org.searchPlaceholder')}">
        <button class="btn" data-action="search-existing-member">${tx('one.common.search')}</button>
      </div>
      <div class="info-label">${ic('info')}<span>${tx('one.org.findExternalHint')}</span></div>
      ${externalSearchResults(teamId, inTeam)}
    </div>`,
    `<button class="btn" data-action="modal-close">${tx('misc.close')}</button>`);
}

/**
 * The external-search results, rendered from view scratch so the whole modal can be re-rendered
 * through `openModal` — which is what applies the gates to the Add buttons on the rows. Writing
 * rows straight into the open modal's DOM would skip `applyGates`, and an Add button that was
 * never gated is a control the gating engine has not decided (file header).
 *
 * Four states, each its own true sentence: nothing yet (no markup at all), in flight, a refusal
 * (the server's own sentence through the shared describers), no match (a plain sentence — an
 * empty result is an answer, not an error), and the matches. Matches reuse `memberPickerRow`,
 * so the Add button, the in-team badge and the no-team refusal are byte-identical to the
 * organization-members picker above — one row shape, one set of rules. The search route never
 * returns email addresses (api.js `searchUsers`), so the row's email line is simply empty.
 */
function externalSearchResults(teamId, inTeam) {
  const search = scratch().memberSearch ?? null;
  if (search === null || search.status === undefined) return '';
  if (search.status === 'searching') {
    return `<div class="member-picker"><div class="empty-state">${tx('one.common.searching')}</div></div>`;
  }
  if (search.status === 'failed') {
    return `<div class="member-picker">${refusalNote(refusalText(search.refusal))}</div>`;
  }
  const rows = Array.isArray(search.items) ? search.items : [];
  if (rows.length === 0) {
    return `<div class="member-picker"><div class="empty-state">${tx('one.org.noExternalMatch')}</div></div>`;
  }
  return `<div class="member-picker">${
    rows.map((person) => memberPickerRow(person, teamId, inTeam.has(person?.username))).join('')}</div>`;
}

/**
 * `teamId === ''` — an organization with no team at all — refuses the Add button in MARKUP rather
 * than through the `team-admin` gate, for `membersCard`'s reason: an empty `data-team` resolves to
 * `UNREADABLE_TEAM` and would tell the administrator their roster could not be read, when the
 * truth is that there is no team to add anybody to. Refused in markup carries no `data-requires`
 * on purpose — `applyGates` releases any node whose gate passes (file header).
 */
function memberPickerRow(member, teamId, alreadyInTeam) {
  const addButton = teamId === ''
    // A `<div>`, not a `<span>`: `refusalNote` emits a `<p>`, and a `<p>` inside a `<span>` is
    // reparented by the parser — the sentence would land outside the group `isRefused` walks.
    ? `<div ${refusedGroup(DENY.NO_ROUTE)}>
        <button class="btn small primary" data-action="add-existing-member" aria-disabled="true"
          >${tx('one.common.add')}</button>
        ${refusalNote(t('one.deny.noTeams'))}
      </div>`
    : `<button class="btn small primary" data-action="add-existing-member"
        data-username="${esc(member?.username ?? '')}" data-team="${esc(teamId)}"
        data-requires="teams team-admin write">${tx('one.common.add')}</button>`;
  return `<div class="member-picker-row">
    <div class="avatar">${esc(initials(member))}</div>
    <div class="member-picker-meta">
      <strong>${esc(displayName(member))}</strong>
      <span>${esc(joinParts([
        t('one.common.atUsername', {username: member?.username ?? ''}),
        member?.email ?? '',
      ]))}</span>
    </div>
    ${alreadyInTeam ? `<span class="role-badge">${tx('one.org.inTeam')}</span>` : addButton}
  </div>`;
}

/**
 * The successor candidates, as the service sends them. The list is read tolerantly and every
 * unusable row is dropped rather than guessed at. Reading a response defensively is not the same
 * as inventing a request field (ruling C17): nothing here is sent.
 *
 * Only the id is read here. The name comes from the organization's own roster, in
 * `successorPicker` below.
 */
function readCandidates(body) {
  // `{candidates: [{user_id}]}` is the documented shape; the two array fallbacks cost nothing and
  // keep a shape change from emptying the picker silently.
  const list = Array.isArray(body) ? body
    : Array.isArray(body?.candidates) ? body.candidates
    : Array.isArray(body?.items) ? body.items
    : [];
  return list.map((entry) => {
    const id = entry?.user_id ?? entry?.id ?? null;
    if (id === null || id === undefined || id === '') return null;
    // `user_id` AND NOTHING ELSE is projected (client-http-27c95232:2986-2988) — `AccountRecord`
    // carries no name and no mailbox, which is also why erasure genuinely destroys an address
    // rather than leaving a copy there. There is nothing else on the row to label it with.
    return {id};
  }).filter(Boolean);
}

/**
 * The successor list for both irreversible handovers, administrator transfer and pre-erasure
 * handover (BRA-1636 item 1): each person as "Full name (email)", the email in grey.
 *
 * THE COMMERCIAL ID AND THE ROSTER'S `user_id` ARE ONE VALUE for every registered member. The
 * commercial service opens an account under a provisional `acct_…` key and REKEYS it to the fork's
 * `users.id` when the person registers (`adoptAccountUserId`, one-apps
 * cloud/service/src/postgres-repository.ts), and the roster's `user_id` is that same `users.id`
 * (pkg/models/brazn_organization.go). An earlier revision of this file held that the two were
 * different id spaces and printed the bare id instead, which is the number BRA-1636 reports. A
 * provisional key begins `acct_` and can never equal a numeric `users.id`, so it matches nobody.
 *
 * A candidate the roster cannot name is shown and NOT selectable. It never falls back to its id:
 * the person choosing has nothing to recognise in a number, and the handover cannot be undone.
 *
 * A list the page draws, not a `<select>`: an `<option>` cannot colour half of its own text. It
 * opens with nothing chosen, like the placeholder it replaces, so the confirm button stays
 * disabled until somebody picks (the `change` listener in `mount`).
 */
function successorPicker(name, candidates) {
  const members = organizationMembers();
  const rows = candidates.map((candidate) => {
    const member = members.find((row) => String(memberUserId(row) ?? '') === String(candidate.id));
    const label = member === undefined ? '' : displayName(member);
    if (label === '') {
      return `<div class="handover-choice unnamed">${tx('one.org.successorUnnamed')}</div>`;
    }
    const email = member.email ? ` <span class="handover-email">(${esc(member.email)})</span>` : '';
    return `<label class="handover-choice">
      <input type="radio" name="${name}" value="${esc(candidate.id)}">
      <span><strong>${esc(label)}</strong>${email}</span></label>`;
  }).join('');
  return `<div class="handover-list" role="radiogroup" aria-label="${tx('one.org.newAdministrator')}">${rows}</div>`;
}

/** The id of the successor chosen in a `successorPicker`, or '' while nobody is. */
function chosenSuccessor(name) {
  return String(document.querySelector(`input[name="${name}"]:checked`)?.value ?? '');
}

/* ------------------------------------------------------------------ *
 * 12. Registration
 * ------------------------------------------------------------------ */

registerView('settings', {render, mount});
