import {describe, it, expect} from 'vitest'

// The six shipped catalogues of the task server's pages, as TEXT, exactly the bytes the browser
// fetches (the same imports as `i18n.test.ts`).
import enRaw from '../../../public/one/i18n/en.json?raw'
import esRaw from '../../../public/one/i18n/es-ES.json?raw'
import deRaw from '../../../public/one/i18n/de-DE.json?raw'
import frRaw from '../../../public/one/i18n/fr-FR.json?raw'
import zhRaw from '../../../public/one/i18n/zh-CN.json?raw'
import jaRaw from '../../../public/one/i18n/ja-JP.json?raw'

/*
 * BRA-2121 story 3 on the task server's pages. Written by the QA agent from the ticket (decision G4
 * of the independent review of 2 December 2026). The gate records are
 * `docs/qa2121-ONE-Web-Test-Gate.md` in one-apps and `docs/qa2121-ONE-Web-Hand-Over-Test-Gate.md` here.
 *
 * The ticket's words:
 *  - 3.3 "Every text about signing in calls it my 'ONE account', ... on the pages of the task server.
 *    'ONE Tasks' stays only where it means the task list or the task server."
 *  - 3.4 "'Cloud ONE' appears in no text I read."
 *  - 3.6 "Every language a text is written in uses the same names."
 *  - The ticket's test: "a check that no text a person or ONE reads, in any language, says 'Cloud ONE'
 *    or calls the sign-in 'ONE Tasks'".
 *
 * Names only, never the sentence around them. "ONE Tasks" is not banned outright: "Export your ONE
 * Tasks data" names the task server as the place the data is, which the ticket keeps. What is banned is
 * "ONE Tasks" in a text that is about the account or the sign-in.
 *
 * Criterion -> test:
 *  - 3.4 "no text in any language says Cloud ONE"
 *  - 3.3 "no text about the account or the sign-in names ONE Tasks"
 *  - 3.3 and 3.6 "the texts that name the account name the ONE account, in every language"
 *
 * Runs with the frontend's unit tests: `pnpm test:unit` in `frontend/`, the `test-frontend-unit` job of
 * the `Test` workflow.
 */

type Locale = 'en' | 'es-ES' | 'de-DE' | 'fr-FR' | 'zh-CN' | 'ja-JP'

const CATALOGUES: Record<Locale, unknown> = {
	'en': JSON.parse(enRaw),
	'es-ES': JSON.parse(esRaw),
	'de-DE': JSON.parse(deRaw),
	'fr-FR': JSON.parse(frRaw),
	'zh-CN': JSON.parse(zhRaw),
	'ja-JP': JSON.parse(jaRaw),
}

function leaves(value: unknown, path = ''): {path: string, text: string}[] {
	if (typeof value === 'string') return [{path, text: value}]
	if (Array.isArray(value)) return value.flatMap((item, index) => leaves(item, `${path}[${index}]`))
	if (typeof value === 'object' && value !== null) {
		return Object.entries(value).flatMap(([key, child]) => leaves(child, path ? `${path}.${key}` : key))
	}
	return []
}

/** "Cloud ONE", with a space, a no-break space, a hyphen or nothing between the two words. */
const CLOUD_ONE = /Cloud[\s \-‐‑]?ONE/

/** "ONE Tasks", also written together or with a no-break space. */
const ONE_TASKS = /ONE[\s ]?Tasks/

/**
 * The words each language uses for the account and for signing in. A text holding one of them is
 * about the account or the sign-in. Each word is one the catalogues use today.
 */
const ACCOUNT_OR_SIGN_IN: Record<Locale, RegExp> = {
	'en': /\b(account|sign[ -]?in|log[ -]?in|password)/i,
	'de-DE': /(Konto|Kontos|Account|anmeld|Anmeld|Passwort)/,
	'es-ES': /(cuenta|sesión|contraseña)/i,
	'fr-FR': /(compte|connexion|connecter|mot de passe)/i,
	'zh-CN': /(账户|帐户|账号|登录|密码)/,
	'ja-JP': /(アカウント|ログイン|サインイン|パスワード)/,
}

/** The ONE account, as each language names it. Names only. */
const ONE_ACCOUNT: Record<Locale, RegExp> = {
	'en': /\bONE account\b/,
	'de-DE': /ONE-Kont(o|os|en)\b/,
	'es-ES': /cuenta de ONE\b/,
	'fr-FR': /compte ONE\b/,
	'zh-CN': /ONE\s?(账户|帐户|账号)/,
	'ja-JP': /ONE\s?アカウント/,
}

/**
 * The texts that name the account, written here by key so that a text that stops naming it is caught:
 * the deletion page's title, the confirmation of a deletion, and the two lines of the add-member screen
 * that the ticket changed. Any further English text that names the ONE account is added below.
 */
const NAMES_THE_ACCOUNT = [
	'user.deletion.title',
	'one.settings.deleteAccount.confirmText',
	'one.org.existingUserLead',
	'one.org.existingUserText',
]

function textAt(locale: Locale, path: string): string | undefined {
	return leaves(CATALOGUES[locale]).find((leaf) => leaf.path === path)?.text
}

describe('BRA-2121 one name for ONE Web and one name for the sign-in, on the task server\'s pages', () => {
	// Fails if: any text of any of the six catalogues says "Cloud ONE".
	it('3.4 no text in any language says Cloud ONE', () => {
		for (const [locale, catalogue] of Object.entries(CATALOGUES)) {
			const found = leaves(catalogue).filter((leaf) => CLOUD_ONE.test(leaf.text))
			expect(found.map((leaf) => leaf.path), locale).toEqual([])
		}
	})

	// Fails if: a text about the account or the sign-in calls it a ONE Tasks account or a ONE Tasks
	// sign-in, in any language ("your ONE Tasks account", "Sign in to ONE Tasks").
	it('3.3 no text about the account or the sign-in names ONE Tasks', () => {
		for (const locale of Object.keys(CATALOGUES) as Locale[]) {
			const found = leaves(CATALOGUES[locale])
				.filter((leaf) => ONE_TASKS.test(leaf.text) && ACCOUNT_OR_SIGN_IN[locale].test(leaf.text))
			expect(found.map((leaf) => `${leaf.path}: ${leaf.text}`), locale).toEqual([])
		}
	})

	// Fails if: a text that names the account names it otherwise than the ONE account in any of the six
	// languages, or is missing from a language. The texts are the ones listed above and every English
	// text that names the ONE account.
	it('3.3 and 3.6 the texts that name the account name the ONE account, in every language', () => {
		const fromEnglish = leaves(CATALOGUES.en).filter((leaf) => ONE_ACCOUNT.en.test(leaf.text)).map((leaf) => leaf.path)
		const paths = [...new Set([...NAMES_THE_ACCOUNT, ...fromEnglish])]
		for (const locale of Object.keys(CATALOGUES) as Locale[]) {
			for (const path of paths) {
				const text = textAt(locale, path)
				expect(text, `${locale} ${path} is missing`).toBeTypeOf('string')
				expect(text, `${locale} ${path} does not name the ONE account`).toMatch(ONE_ACCOUNT[locale])
			}
		}
	})
})
