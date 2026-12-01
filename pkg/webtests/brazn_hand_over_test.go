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

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/auth"
	"code.vikunja.io/api/pkg/modules/auth/oauth2server"
	"code.vikunja.io/api/pkg/user"

	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// BRA-2121 2.1, milestone M3: the hand-over grant. Given a valid access token
// of a signed-in person and the hand-over secret, the token endpoint gives a
// client named in service.oauthhandoverclients a token pair for a new sign-in
// of the same person. Everything else is refused, and the grant is off while
// the client list is empty (its default).
//
// Written by QA from the ticket and the build plan, before the grant existed.
// Every refusal test sends the refused request and then the same request with
// only the refused part put right, in the same environment, and requires that
// one to work. That control is what shows the refusal came from the part the
// test names and not from some other guard, and it is also why every test here
// fails while the grant does not exist.

// The setting names come from the approved build plan (M3).
const (
	handOverClientsKey config.Key = "service.oauthhandoverclients"
	handOverSecretKey  config.Key = "service.oauthhandoversecret"

	handOverClient = "one-web"
	handOverSecret = "bra-2121-qa-hand-over-secret"

	// The refusal the token endpoint gives a grant_type it does not know
	// (models.ErrCodeOAuthInvalidGrantType). While the grant is on, a refusal
	// with this code means the request never reached the grant.
	unknownGrantCode = 17007
)

// handOverRequest is the one place that knows how the grant is asked for.
//
// Written before the grant existed, then set to the grant's real names at the
// handover: a JSON POST to /api/v1/oauth/token with
//
//	grant_type       = "urn:brazn:params:oauth:grant-type:hand-over"
//	client_id        = the client asking
//	hand_over_secret = the hand-over secret
//	access_token     = the access token being handed over
//
// An empty argument leaves its field out of the request.
func handOverRequest(e http.Handler, clientID, secret, accessToken string) *httptest.ResponseRecorder {
	params := map[string]string{"grant_type": "urn:brazn:params:oauth:grant-type:hand-over"}
	if clientID != "" {
		params["client_id"] = clientID
	}
	if secret != "" {
		params["hand_over_secret"] = secret
	}
	if accessToken != "" {
		params["access_token"] = accessToken
	}
	return doTokenRequest(e, params)
}

// configureHandOver sets the two settings for this test. A nil value leaves the
// setting at its default. Cleanup puts both back to their defaults (a nil
// override falls through to the default in viper), so no test inherits them.
func configureHandOver(t *testing.T, clients []string, secret any) {
	t.Helper()

	if clients != nil {
		handOverClientsKey.Set(clients)
	}
	if secret != nil {
		handOverSecretKey.Set(secret)
	}
	t.Cleanup(func() {
		handOverClientsKey.Set(nil)
		handOverSecretKey.Set(nil)
	})
}

// signedIn is a sign-in of one person, as ONE on the computer holds it.
type signedIn struct {
	accessToken  string
	refreshToken string
}

// computerSignIn signs a person in with a long session, the kind ONE on the
// computer holds, through the same issuing code every login path uses.
func computerSignIn(t *testing.T, u *user.User) signedIn {
	t.Helper()

	issued, err := auth.IssueUserToken(t.Context(), u, "ONE on the computer", "127.0.0.1", true, nil)
	require.NoError(t, err)
	require.NotEmpty(t, issued.AccessToken)
	require.NotEmpty(t, issued.RefreshToken)
	return signedIn{accessToken: issued.AccessToken, refreshToken: issued.RefreshToken}
}

// mustHandOver asks for a hand-over and requires a token pair.
func mustHandOver(t *testing.T, e http.Handler, accessToken string) oauth2server.TokenResponse {
	t.Helper()

	rec := handOverRequest(e, handOverClient, handOverSecret, accessToken)
	require.Equal(t, http.StatusOK, rec.Code, "the hand-over must work here: %s", rec.Body.String())

	var resp oauth2server.TokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.AccessToken)
	require.NotEmpty(t, resp.RefreshToken, "a hand-over answers a token pair")
	return resp
}

// sessionCount counts every session row, whoever it belongs to, so a refused
// hand-over that wrote a session under any person or id is caught.
func sessionCount(t *testing.T) int64 {
	t.Helper()

	// Closed at once: db.NewSession opens a transaction, and one left open
	// locks the sessions table against the request under test.
	s := db.NewSession()
	defer s.Close()
	n, err := s.Count(&models.Session{})
	require.NoError(t, err)
	return n
}

// sessionByID reads one session row.
func sessionByID(t *testing.T, id string) *models.Session {
	t.Helper()

	s := db.NewSession()
	defer s.Close()
	session, err := models.GetSessionByID(s, id)
	require.NoError(t, err)
	return session
}

// requireRefused checks a hand-over was refused and left nothing behind.
// grantOn says whether the grant is on for this request's environment: while
// it is on, a refusal as an unknown grant_type means the request never reached
// the grant, so it is not the refusal under test.
func requireRefused(t *testing.T, rec *httptest.ResponseRecorder, sessionsBefore int64, grantOn bool) {
	t.Helper()

	assert.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
	assert.Less(t, rec.Code, 500, "a refusal is the caller's error, not a server fault: %s", rec.Body.String())
	// Read the fields, not the text: the refusal messages name the grant types
	// in prose, "refresh_token" among them.
	var body struct {
		Code         int    `json:"code"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	assert.Empty(t, body.AccessToken, "a refusal carries no access token")
	assert.Empty(t, body.RefreshToken, "a refusal carries no refresh token")
	if grantOn {
		assert.NotEqual(t, unknownGrantCode, body.Code,
			"refused as an unknown grant_type, so the request never reached the grant: %s", rec.Body.String())
	}
	assert.Equal(t, sessionsBefore, sessionCount(t), "a refused hand-over must not create a session")
}

// personOf asks the task server who the access token belongs to.
func personOf(t *testing.T, e http.Handler, accessToken string) (id int64, username string) {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/user", nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body.ID, body.Username
}

// signOut ends the session the access token names, the way a person signs out.
func signOut(t *testing.T, e http.Handler, accessToken string) {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/user/logout", nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

// resigned returns the access token with its claims changed by edit and signed
// with key. Only what edit changes differs from the original token.
func resigned(t *testing.T, accessToken string, key []byte, edit func(jwt.MapClaims)) string {
	t.Helper()

	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(accessToken, claims)
	require.NoError(t, err)
	edit(claims)
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(key)
	require.NoError(t, err)
	return signed
}

func TestBraznHandOverGivesANewSignInOfTheSamePerson(t *testing.T) {
	// Two people, so the person in the answer is shown to come from the token
	// handed over and not from anything fixed. Expected ids and names are the
	// fixture's, written out here.
	for _, tc := range []struct {
		person   *user.User
		id       int64
		username string
	}{
		{&testuser1, 1, "user1"},
		{&testuser2, 2, "user2"},
	} {
		t.Run(tc.username, func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			configureHandOver(t, []string{handOverClient}, handOverSecret)

			computer := computerSignIn(t, tc.person)
			before := sessionCount(t)

			got := mustHandOver(t, e, computer.accessToken)

			assert.Equal(t, "bearer", got.TokenType)
			assert.Positive(t, got.ExpiresIn)

			// The access token works, as the same person.
			id, username := personOf(t, e, got.AccessToken)
			assert.Equal(t, tc.id, id)
			assert.Equal(t, tc.username, username)

			// It is a new sign-in: one new session, of this person, long, and
			// not the computer's.
			assert.Equal(t, before+1, sessionCount(t))
			newSID := sessionOf(t, got.AccessToken)
			assert.NotEqual(t, sessionOf(t, computer.accessToken), newSID)
			session := sessionByID(t, newSID)
			assert.Equal(t, tc.id, session.UserID)
			assert.True(t, session.IsLongSession, "the plan's hand-over creates a long session")

			// The refresh token of the pair renews that session.
			renewed := mustOAuthRefresh(t, e, got.RefreshToken)
			assert.Equal(t, newSID, sessionOf(t, renewed.AccessToken))
			id, _ = personOf(t, e, renewed.AccessToken)
			assert.Equal(t, tc.id, id)
		})
	}
}

func TestBraznHandOverRefusesTheCaller(t *testing.T) {
	t.Run("a client not in the list", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)

		// "vikunja" is a client the token endpoint serves for the code exchange.
		for _, client := range []string{"vikunja", "one-windows", "ONE-WEB", "one-web ", ""} {
			before := sessionCount(t)
			requireRefused(t, handOverRequest(e, client, handOverSecret, computer.accessToken), before, true)
		}

		mustHandOver(t, e, computer.accessToken) // control: the listed client
	})

	t.Run("a missing secret", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)

		before := sessionCount(t)
		requireRefused(t, handOverRequest(e, handOverClient, "", computer.accessToken), before, true)

		mustHandOver(t, e, computer.accessToken) // control: the secret given
	})

	t.Run("a wrong secret", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)

		for _, wrong := range []string{"not-the-secret", handOverSecret[:len(handOverSecret)-1], handOverSecret + "x"} {
			before := sessionCount(t)
			requireRefused(t, handOverRequest(e, handOverClient, wrong, computer.accessToken), before, true)
		}

		mustHandOver(t, e, computer.accessToken) // control: the right secret
	})

	// The secret setting left empty must not let an empty or missing secret
	// match it: both settings are needed for the grant to work, so with the
	// secret empty the grant is off and answers as an unknown grant_type. The
	// control below shows the refusal came from the missing secret setting.
	t.Run("no secret configured", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, nil)
		computer := computerSignIn(t, &testuser1)

		before := sessionCount(t)
		requireRefused(t, handOverRequest(e, handOverClient, "", computer.accessToken), before, false)
		requireRefused(t, handOverRequest(e, handOverClient, handOverSecret, computer.accessToken), before, false)

		handOverSecretKey.Set(handOverSecret)
		mustHandOver(t, e, computer.accessToken) // control: the secret configured
	})
}

func TestBraznHandOverRefusesTheToken(t *testing.T) {
	t.Run("an ended (expired) access token", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)

		// The same token, signed with the right key, ended a minute ago.
		ended := resigned(t, computer.accessToken, []byte(config.ServiceSecret.GetString()), func(c jwt.MapClaims) {
			c["exp"] = time.Now().Add(-time.Minute).Unix()
		})

		before := sessionCount(t)
		requireRefused(t, handOverRequest(e, handOverClient, handOverSecret, ended), before, true)

		mustHandOver(t, e, computer.accessToken) // control: the same token before it ended
	})

	t.Run("an invalid access token", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)

		// The same claims signed with another key, then no token, then not a token.
		forged := resigned(t, computer.accessToken, []byte("not-the-service-secret"), func(jwt.MapClaims) {})
		for _, token := range []string{forged, "", "not-a-token"} {
			before := sessionCount(t)
			requireRefused(t, handOverRequest(e, handOverClient, handOverSecret, token), before, true)
		}

		mustHandOver(t, e, computer.accessToken) // control: the real token
	})

	// QA's reading of "an ended token": the sign-in behind it was ended. An
	// access token keeps passing the signature and expiry checks for up to its
	// short lifetime after its session is gone, and a hand-over must not turn
	// that into a new long sign-in. Not named word for word in the plan.
	t.Run("an access token whose sign-in was ended", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)

		// Control first, with a second access token of the same session, so
		// the refused token was never used for a hand-over before.
		second := mustOAuthRefresh(t, e, computer.refreshToken)
		mustHandOver(t, e, second.AccessToken)

		signOut(t, e, computer.accessToken)

		before := sessionCount(t)
		requireRefused(t, handOverRequest(e, handOverClient, handOverSecret, computer.accessToken), before, true)
	})

	// Beyond the plan's list, added by QA: an API token is the person's own
	// credential but not a sign-in. Turning one into a session is the hole
	// GHSA-v3p6-34mc-hj7v closed on the authorize endpoint.
	t.Run("an API token", func(t *testing.T) {
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)

		apiToken := insertLegacyOAuthScopedToken(t) // owned by user 1, not expired
		before := sessionCount(t)
		requireRefused(t, handOverRequest(e, handOverClient, handOverSecret, apiToken), before, true)

		mustHandOver(t, e, computer.accessToken) // control: user 1's sign-in token
	})
}

func TestBraznHandOverIsOffWhileTheClientListIsEmpty(t *testing.T) {
	everyone := []string{handOverClient, "vikunja", "one-windows", ""}

	for _, tc := range []struct {
		name    string
		clients []string
	}{
		{"by default", nil},
		{"set to an empty list", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := setupTestEnv()
			require.NoError(t, err)
			configureHandOver(t, tc.clients, handOverSecret)
			computer := computerSignIn(t, &testuser1)

			assert.Empty(t, handOverClientsKey.GetStringSlice(), "the list must be empty here")

			for _, client := range everyone {
				before := sessionCount(t)
				requireRefused(t, handOverRequest(e, client, handOverSecret, computer.accessToken), before, false)
			}

			handOverClientsKey.Set([]string{handOverClient})
			mustHandOver(t, e, computer.accessToken) // control: the client listed
		})
	}
}

func TestBraznHandOverSignInIsSeparate(t *testing.T) {
	setup := func(t *testing.T) (*echo.Echo, signedIn, oauth2server.TokenResponse) {
		t.Helper()
		e, err := setupTestEnv()
		require.NoError(t, err)
		configureHandOver(t, []string{handOverClient}, handOverSecret)
		computer := computerSignIn(t, &testuser1)
		web := mustHandOver(t, e, computer.accessToken)
		require.NotEqual(t, sessionOf(t, computer.accessToken), sessionOf(t, web.AccessToken))
		return e, computer, web
	}

	t.Run("ending the old sign-in leaves the new one working", func(t *testing.T) {
		e, computer, web := setup(t)

		signOut(t, e, computer.accessToken)
		// The old sign-in really ended: its refresh token is refused.
		assert.Equal(t, http.StatusUnauthorized, oauthRefresh(e, computer.refreshToken).Code)

		renewed := mustOAuthRefresh(t, e, web.RefreshToken)
		assert.Equal(t, sessionOf(t, web.AccessToken), sessionOf(t, renewed.AccessToken))
		id, _ := personOf(t, e, renewed.AccessToken)
		assert.Equal(t, int64(1), id)
	})

	t.Run("ending the new sign-in leaves the old one working", func(t *testing.T) {
		e, computer, web := setup(t)

		signOut(t, e, web.AccessToken)
		// The new sign-in really ended: its refresh token is refused.
		assert.Equal(t, http.StatusUnauthorized, oauthRefresh(e, web.RefreshToken).Code)

		renewed := mustOAuthRefresh(t, e, computer.refreshToken)
		assert.Equal(t, sessionOf(t, computer.accessToken), sessionOf(t, renewed.AccessToken))
		id, _ := personOf(t, e, renewed.AccessToken)
		assert.Equal(t, int64(1), id)
	})
}
