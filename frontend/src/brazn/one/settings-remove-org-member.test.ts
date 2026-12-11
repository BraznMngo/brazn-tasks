import {describe, it, expect, beforeAll, beforeEach, afterEach, vi} from 'vitest'

import {init as initI18n} from '../../../public/one/i18n.js'
import enRaw from '../../../public/one/i18n/en.json?raw'
import {ORIGIN, enqueue, fetchStub, json, requests, resetHarness, settle} from './auth-page-harness'

/*
 * BRA-2033 — "Remove from organization" on the team management tab.
 *
 * The outcome a person relies on: the organization administrator can remove a member from the
 * whole organization, is told what that does before it happens, and the page asks the commercial
 * service with exactly the two fields its closed grammar accepts. Taking the person out of the
 * teams is the fork's half and is tested in pkg/models/brazn_team_join_test.go.
 */

type Handler = (event: Event, el: Element) => void | Promise<void>

const captured: {render: ((ctx: unknown) => string) | null, actions: Record<string, Handler>} = {
	render: null,
	actions: {},
}

const ADMIN = {id: 1, name: 'Ada Admin', username: 'ada', email: 'ada@brazn.one'}
const MEMBER = {id: 7, name: 'Sebastian Schnur', username: 'sschnur', email: 'sebastian@brazn.one'}
// On the team roster without an organization seat, so there is no seat to withdraw.
const EXTERNAL = {id: 9, name: 'Erik Extern', username: 'erik', email: 'erik@example.com'}

const ORGANIZATION = {
	id: 'org-1',
	organization_name: 'Brazn GmbH',
	administrator: {user_id: 1},
	members: [{user_id: 1}, {user_id: 7}],
	teams: [{team_id: 5, name: 'Core', primary: true}],
}

const reloadOrganization = vi.fn(async () => {})

vi.mock('../../../public/one/app.js', async (importOriginal) => {
	const real = await importOriginal<typeof import('../../../public/one/app.js')>()
	return {
		...real,
		getOrganization: () => ORGANIZATION,
		getTeamState: () => ({readable: true, team: {members: [ADMIN, MEMBER, EXTERNAL]}}),
		reloadOrganization,
		registerView: (name: string, view: {render: (ctx: unknown) => string}) => {
			if (name === 'settings') captured.render = view.render
		},
		registerActions: (map: Record<string, Handler>) => {
			Object.assign(captured.actions, map)
		},
	}
})

beforeAll(async () => {
	vi.stubGlobal('fetch', async (input: string) => (
		String(input).includes('/en.json')
			? new Response(enRaw, {headers: {'content-type': 'application/json'}})
			: new Response('not found', {status: 404})
	))
	await initI18n('en', ['en'])
	// @ts-expect-error view-settings.js ships no .d.ts; the import registers the view and actions.
	await import('../../../public/one/view-settings.js')
	vi.unstubAllGlobals()
})

beforeEach(async () => {
	resetHarness()
	reloadOrganization.mockClear()
	document.body.innerHTML = '<div id="modalRoot"></div>'
	const api = await import('../../../public/one/api.js')
	api.resetSession()
	api.configure({fetch: fetchStub as unknown as typeof fetch, origin: ORIGIN, randomUUID: () => 'idem-1'})
	api.setToken('access-1')
})

afterEach(async () => {
	document.body.innerHTML = ''
	const api = await import('../../../public/one/api.js')
	api.configure({fetch: null, origin: null, randomUUID: null})
})

function teamTab(): HTMLElement {
	if (captured.render === null) throw new Error('view-settings.js registered no settings view')
	const host = document.createElement('div')
	host.innerHTML = captured.render({route: {view: 'settings', tab: 'team'}, facts: {orgAdmin: true}})
	return host
}

function norm(text: string | null | undefined): string {
	return (text ?? '').replace(/\s+/g, ' ').trim()
}

function removeButtons(host: HTMLElement): HTMLElement[] {
	return [...host.querySelectorAll<HTMLElement>('[data-action="remove-org-member"]')]
}

describe('BRA-2033 — Remove from organization', () => {
	it('is offered on a member row, for the organization administrator only, never on their own row or an external one', () => {
		const buttons = removeButtons(teamTab())
		// MUTATION: dropping the button from memberRow(), or its external-row check, makes this red.
		expect(buttons).toHaveLength(1)
		expect(norm(buttons[0].textContent)).toBe('Remove from organization')
		expect(buttons[0].getAttribute('data-user')).toBe('7')
		// The team admin gate would let a team admin remove people from the whole organization.
		expect(buttons[0].getAttribute('data-requires')).toBe('admin write')
	})

	it('says what the removal does before it happens', async () => {
		const [button] = removeButtons(teamTab())
		await captured.actions['remove-org-member'](new Event('click'), button)

		const text = norm(document.getElementById('modalRoot')?.textContent)
		expect(text).toContain('Remove Sebastian Schnur from the organization?')
		expect(text).toContain("This removes the person from every team of the organization and from those teams' projects.")
		expect(text).toContain('The seat stays paid for this period')
	})

	it('asks the commercial service with exactly its two fields, then re-reads the organization', async () => {
		const [button] = removeButtons(teamTab())
		await captured.actions['remove-org-member'](new Event('click'), button)
		const confirm = document.querySelector<HTMLElement>('[data-action="confirm-remove-org-member"]')
		if (confirm === null) throw new Error('the modal draws no confirm button')

		enqueue(json({outcome: 'removed', organization_id: 'org-1', member_user_id: '7'}))
		await captured.actions['confirm-remove-org-member'](new Event('click'), confirm)
		await settle()

		expect(requests()).toHaveLength(1)
		expect(requests()[0].url).toMatch(/\/v1\/organizations\/members\/removal$/)
		// MUTATION: adding an idempotency key (or any third field) to the call in
		// confirm-remove-org-member makes this red; the route's closed grammar answers it with a 400.
		expect(requests()[0].body).toEqual({organization_id: 'org-1', member_user_id: '7'})
		expect(reloadOrganization).toHaveBeenCalledTimes(1)
	})

	it('keeps the roster as it was when the service does not answer "removed"', async () => {
		const [button] = removeButtons(teamTab())
		await captured.actions['remove-org-member'](new Event('click'), button)
		const confirm = document.querySelector<HTMLElement>('[data-action="confirm-remove-org-member"]')
		if (confirm === null) throw new Error('the modal draws no confirm button')

		enqueue(json({outcome: 'not_a_member', organization_id: 'org-1', member_user_id: '7'}))
		await captured.actions['confirm-remove-org-member'](new Event('click'), confirm)
		await settle()

		expect(reloadOrganization).not.toHaveBeenCalled()
	})
})
