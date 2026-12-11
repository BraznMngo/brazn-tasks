import {describe, it, expect, beforeAll, beforeEach, vi} from 'vitest'

import {init as initI18n} from '../../../public/one/i18n.js'
import enRaw from '../../../public/one/i18n/en.json?raw'

/*
 * BRA-2033 story 1, the second fix — the Billing link on the Team management tab.
 *
 * What a person relies on: an organization administrator reaches billing in one click, at the
 * address this instance publishes as `brazn_account_url`, and a page with no such address draws
 * no link rather than one that goes nowhere.
 */

type Handler = (event: Event, el: Element) => void | Promise<void>

const captured: {render: ((ctx: unknown) => string) | null} = {render: null}
const published: {account: string | null} = {account: null}

const ORGANIZATION = {
	id: 'org-1',
	organization_name: 'Brazn GmbH',
	administrator: {user_id: 1},
	members: [{user_id: 1}],
	teams: [{team_id: 5, name: 'Core', primary: true}],
}

vi.mock('../../../public/one/app.js', async (importOriginal) => {
	const real = await importOriginal<typeof import('../../../public/one/app.js')>()
	return {
		...real,
		getOrganization: () => ORGANIZATION,
		getTeamState: () => ({readable: true, team: {members: []}}),
		publishedAddress: (name: string) => (name === 'account' ? published.account : null),
		registerView: (name: string, view: {render: (ctx: unknown) => string}) => {
			if (name === 'settings') captured.render = view.render
		},
		registerActions: (_map: Record<string, Handler>) => {},
	}
})

beforeAll(async () => {
	vi.stubGlobal('fetch', async (input: string) => (
		String(input).includes('/en.json')
			? new Response(enRaw, {headers: {'content-type': 'application/json'}})
			: new Response('not found', {status: 404})
	))
	await initI18n('en', ['en'])
	// @ts-expect-error view-settings.js ships no .d.ts; the import registers the view.
	await import('../../../public/one/view-settings.js')
	vi.unstubAllGlobals()
})

beforeEach(() => {
	published.account = null
})

function billingLinks(): HTMLAnchorElement[] {
	if (captured.render === null) throw new Error('view-settings.js registered no settings view')
	const host = document.createElement('div')
	host.innerHTML = captured.render({route: {view: 'settings', tab: 'team'}, facts: {orgAdmin: true}})
	return [...host.querySelectorAll<HTMLAnchorElement>('a')]
		.filter((a) => a.textContent?.trim() === 'Billing')
}

describe('BRA-2033 — the Billing link', () => {
	it('opens the published billing address in a new tab, for the administrator only', () => {
		published.account = 'https://brazn.one/billing'
		const links = billingLinks()
		// MUTATION: dropping billingLink() from seatsCard() makes this red.
		expect(links).toHaveLength(1)
		expect(links[0].getAttribute('href')).toBe('https://brazn.one/billing')
		expect(links[0].getAttribute('target')).toBe('_blank')
		expect(links[0].getAttribute('rel')).toContain('noopener')
		expect(links[0].getAttribute('data-requires')).toBe('admin')
	})

	it('draws no link when this instance publishes no billing address', () => {
		// MUTATION: removing the `url === null` return draws a link with an empty href, and this goes red.
		expect(billingLinks()).toHaveLength(0)
	})
})
