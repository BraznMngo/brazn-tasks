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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/apple"
	"code.vikunja.io/api/pkg/notifications"
	"code.vikunja.io/api/pkg/user"
	"code.vikunja.io/api/pkg/utils"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// BRA-2284 3.2 and 3.3 against a stand-in for appleid.apple.com: an Apple ID is
// connected to an existing account only by the mailed link, then signs that
// account in, and its token is revoked when the account is deleted. No second
// account appears.
func TestBraznAppleSignIn(t *testing.T) {
	e, err := setupTestEnv()
	require.NoError(t, err)

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var server *httptest.Server
	identity := func(sub, email string, hidden bool) string {
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": server.URL, "aud": "com.example.app", "exp": time.Now().Add(time.Hour).Unix(),
			"sub": sub, "email": email, "email_verified": "true", "is_private_email": hidden,
		})
		token.Header["kid"] = "k"
		signed, err := token.SignedString(rsaKey)
		require.NoError(t, err)
		return signed
	}
	revoked := []string{}
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{
				"kty": "RSA", "kid": "k", "alg": "RS256", "use": "sig",
				"n": base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes()),
			}}})
		case "/auth/token":
			// The stand-in's codes name the subject they belong to.
			_ = json.NewEncoder(w).Encode(map[string]string{
				"refresh_token": "apple-refresh", "id_token": identity(r.PostFormValue("code"), "", false),
			})
		case "/auth/revoke":
			revoked = append(revoked, r.PostFormValue("token"))
		}
	}))
	defer server.Close()

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(ecKey)
	require.NoError(t, err)
	issuer := apple.Issuer
	apple.Issuer = server.URL
	mailer := config.MailerEnabled.GetBool()
	config.MailerEnabled.Set(true)
	notifications.Fake()
	config.ServiceAppleSignInTeamID.Set("TEAM")
	config.ServiceAppleSignInClientID.Set("com.example.app")
	config.ServiceAppleSignInKeyID.Set("KEY")
	config.ServiceAppleSignInPrivateKey.Set(base64.StdEncoding.EncodeToString(
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	defer func() {
		apple.Issuer = issuer
		config.MailerEnabled.Set(mailer)
		notifications.Unfake()
		config.ServiceAppleSignInTeamID.Set("")
		config.ServiceAppleSignInClientID.Set("")
		config.ServiceAppleSignInKeyID.Set("")
		config.ServiceAppleSignInPrivateKey.Set("")
	}()

	ask := func(sub, appleEmail string, hidden bool, typed string) (int, map[string]any) {
		rec := doTokenRequest(e, map[string]string{
			"grant_type":     "urn:brazn:params:oauth:grant-type:apple",
			"identity_token": identity(sub, appleEmail, hidden), "authorization_code": sub, "email": typed,
		})
		body := map[string]any{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body
	}
	refusal := func(sub, appleEmail string, hidden bool, typed string) int {
		_, body := ask(sub, appleEmail, hidden, typed)
		code, _ := body["code"].(float64)
		return int(code)
	}
	users := func() int64 {
		s := db.NewSession()
		defer s.Close()
		n, err := s.Count(&user.User{})
		require.NoError(t, err)
		return n
	}
	before := users()

	assert.Equal(t, 17008, refusal("a", "nobody@example.com", false, ""), "no account")
	assert.Equal(t, 17010, refusal("a", "x@privaterelay.appleid.com", true, ""), "hidden address")
	assert.Equal(t, 17009, refusal("a", "x@privaterelay.appleid.com", true, "nobody@example.com"), "a typed address says nothing")
	assert.Equal(t, 17009, refusal("a", "x@privaterelay.appleid.com", true, "User1@Example.com"), "mail sent")
	assert.Equal(t, 17010, refusal("a", "x@privaterelay.appleid.com", true, ""), "an unconfirmed link signs nobody in")
	// An identity token Apple did not sign.
	forged := doTokenRequest(e, map[string]string{
		"grant_type": "urn:brazn:params:oauth:grant-type:apple", "identity_token": "forged", "authorization_code": "a",
	})
	assert.Contains(t, forged.Body.String(), "17011")

	s := db.NewSession()
	_, err = s.Where("kind = ?", user.TokenAppleLink).Cols("token").Update(&user.Token{Token: utils.Sha256Hex("known")})
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	s = db.NewSession()
	_, err = user.ConfirmEmail(s, &user.EmailConfirm{Token: "known"})
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()

	status, body := ask("a", "x@privaterelay.appleid.com", true, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.NotEmpty(t, body["access_token"])
	assert.NotEmpty(t, body["refresh_token"])
	assert.Equal(t, before, users(), "no second account")

	s = db.NewSession()
	defer s.Close()
	require.NoError(t, models.DeleteUser(s, &user.User{ID: 1}))
	require.NoError(t, s.Commit())
	assert.Equal(t, []string{"apple-refresh"}, revoked)
}
