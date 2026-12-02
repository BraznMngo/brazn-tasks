# BRA-2121 ONE Web after registering: test gate (task server part)

**Tickets:** BRA-2121 in Linear.
**Pull request:** (link, once it is open).

This file holds the test gate for the part of BRA-2121 that lives in this repository: milestone M3,
the hand-over grant of the task server. The ONE Apps repository holds the gate for the other
milestones. The end-to-end hand-over, from ONE on the computer to a signed-in ONE Web, is tested
there in M4.

## M3. The hand-over grant

### The core of the change

Assertion 2.1, in the ticket's words: "When I open ONE Web from ONE on my computer, ONE Web opens in
the browser ONE opens, signed in to the same ONE account as ONE on my computer, with no button to
press and no form to fill."

The task server's part of that outcome:

1. The task server takes the sign-in that ONE on the computer holds and gives a new sign-in of the
   same ONE account. Only a client named in `service.oauthhandoverclients` can ask, and only with
   the secret in `service.oauthhandoversecret`. The client list is empty by default, so the grant
   is off until somebody sets it.
2. The new sign-in is separate from the old one. Signing out of one leaves the other signed in.

### End-to-end tests

All tests are in `pkg/webtests/brazn_hand_over_test.go`. They send real requests to the task
server's token endpoint and read the result from the server's answers and from the sessions table.
Each refusal test also sends the same request with only the refused part put right, and requires
that one to work. That shows the refusal came from the part the test names.

| Core outcome | Test | What it proves | Suite | Runs in CI |
| --- | --- | --- | --- | --- |
| 1 | `TestBraznHandOverGivesANewSignInOfTheSamePerson` (user1, user2) | An allowed client with the right secret and a valid access token gets a token pair. The access token works as the same person. The pair is one new long session of that person, and its refresh token renews it. | Go web tests (`pkg/webtests`) | Yes: `mage test:web` in the `test-api` job of the `Test` workflow, which `ci` calls, on six databases |
| 1 | `TestBraznHandOverRefusesTheCaller` | Refused, with no session written, for: a client not in the list, a missing secret, a wrong secret, and no secret configured. | same | same |
| 1 | `TestBraznHandOverRefusesTheToken` | Refused, with no session written, for: an expired access token, an invalid access token (wrong signature, none, not a token), an access token whose sign-in was ended, and an API token. | same | same |
| 1 | `TestBraznHandOverIsOffWhileTheClientListIsEmpty` | Refused for every client while the list is empty, by default and when set to an empty list. | same | same |
| 2 | `TestBraznHandOverSignInIsSeparate` | Signing out of the old sign-in leaves the new one working, and the other way round. | same | same |

**How the request is built.** The function `handOverRequest` in the test file is the only place
that knows the grant's request. Its parameter names were assumed before the grant existed and
set to the real names at the handover: `grant_type=urn:brazn:params:oauth:grant-type:hand-over`,
`client_id`, `hand_over_secret`, `access_token`, sent as JSON to `/api/v1/oauth/token`.

### Manual tests

**Before you start.** Run each test once. Write green or red with your name and the date. When a
test is red, write what you saw instead.

#### M3-1. On DEV, the grant reads its settings from the deployed configuration

The tests above set the two settings in code. This test shows that the DEV task server reads them
from its real configuration, which no automated test reaches.

- **Runs:** on DEV only, after the merge and the DEV deploy.
- **You need:** the DEV hand-over secret, and a ONE account on the DEV task server.
- **Starting state:** the DEV task server has `service.oauthhandoverclients` set to `one-web` and
  `service.oauthhandoversecret` set to the DEV hand-over secret.
- **Steps:**
  1. Sign in to the DEV task server in a browser. Open the browser's developer tools, then
     Application, then Local Storage, and copy the value of the key `token`. This is your access
     token.
  2. Run this, with the DEV task server's address, the secret and the token in place:
     ```
     curl -s -X POST "<DEV task server address>/api/v1/oauth/token" \
       -H "Content-Type: application/json" \
       -d '{"grant_type":"urn:brazn:params:oauth:grant-type:hand-over","client_id":"one-web","hand_over_secret":"<secret>","access_token":"<token>"}'
     ```
     Use the real parameter names from the pull request if they differ from these.
  3. Copy the `access_token` from the answer, and run
     `curl -s "<DEV task server address>/api/v1/user" -H "Authorization: Bearer <new access token>"`.
  4. Run the command of step 2 again without `"hand_over_secret":"<secret>",`.
- **Expected result:** step 2 answers an `access_token` and a `refresh_token`. Step 3 shows your own
  username. Step 4 is refused and answers no token.

### Local results

| | Local |
| --- | --- |
| Commit | Base `bfde30613` (before the grant). The developer's branch head goes here at stage 3. |
| QA reviewer's verdict (date of the ledger entry) | |
| The new tests at the base, before the grant exists | Red, as expected. All 5 tests and 14 cases fail, each on the token endpoint's "unsupported grant_type" refusal (code 17007), because the grant does not exist yet. |
| The new tests against the developer's grant | |
| `go test ./pkg/modules/auth/...` and the web tests | |
| M3-1 | DEV only. |

### DEV results

The Lead developer posts these as a comment on the ticket in Linear, in this shape:

> **Test gate on DEV (M3):** green, or red with the test that failed.
> **DEV build:** version and commit of the task server.
> **Release-morning CI run:** link.
> **M3-1:** green or red, what you saw when red.

## Story 3. One name for the sign-in on the task server's pages

The ticket's assertion 3.3: "Every text about signing in calls it my 'ONE account', ... on the pages of
the task server. 'ONE Tasks' stays only where it means the task list or the task server." And 3.4:
"'Cloud ONE' appears in no text I read." The texts are the six catalogues under
`frontend/public/one/i18n/`.

| Test | What it proves | Suite | Runs in CI |
| --- | --- | --- | --- |
| `frontend/src/brazn/one/qa2121-one-names.test.ts`, all three tests | No text in any of the six languages says "Cloud ONE". No text about the account or the sign-in names "ONE Tasks". The texts that name the account name the ONE account in every language. | Frontend unit tests (`pnpm test:unit` in `frontend/`) | Yes: the `test-frontend-unit` job of the `Test` workflow, which `ci` calls |

The check is red against the catalogues at `bfde30613`, before the rename ("Delete your ONE Tasks
Account"), and green against `25ac740ad`.
