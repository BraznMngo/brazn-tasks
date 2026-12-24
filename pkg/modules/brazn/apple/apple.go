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

// Package apple is what this service asks Apple about Sign in with Apple (BRA-2284):
// whether an identity token is genuine, the refresh token behind an authorization
// code, and the revocation of that refresh token.
package apple

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/utils"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/golang-jwt/jwt/v5"
)

// Issuer is Apple's sign-in host. Every Apple address below starts with it.
var Issuer = "https://appleid.apple.com"

var client = &http.Client{Timeout: 10 * time.Second}

// Identity is what a verified identity token says about the person.
type Identity struct {
	Subject       string        `json:"sub"`
	Email         string        `json:"email"`
	EmailVerified utils.Boolish `json:"email_verified"`
	PrivateEmail  utils.Boolish `json:"is_private_email"`
}

// Configured says whether all four service.applesignin* settings are set.
func Configured() bool {
	return config.ServiceAppleSignInTeamID.GetString() != "" &&
		config.ServiceAppleSignInClientID.GetString() != "" &&
		config.ServiceAppleSignInKeyID.GetString() != "" &&
		config.ServiceAppleSignInPrivateKey.GetString() != ""
}

// Verify checks the signature, issuer, audience and expiry of an identity token.
func Verify(ctx context.Context, identityToken string) (*Identity, error) {
	ctx = oidc.ClientContext(ctx, client)
	verifier := oidc.NewVerifier(Issuer, oidc.NewRemoteKeySet(ctx, Issuer+"/auth/keys"),
		&oidc.Config{ClientID: config.ServiceAppleSignInClientID.GetString()})
	token, err := verifier.Verify(ctx, identityToken)
	if err != nil {
		return nil, err
	}
	identity := &Identity{}
	return identity, token.Claims(identity)
}

// RefreshToken redeems an authorization code, which Apple accepts once, and
// returns the refresh token. The code must belong to subject.
func RefreshToken(ctx context.Context, code, subject string) (string, error) {
	answer := struct {
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}{}
	err := post(ctx, "/auth/token", url.Values{"grant_type": {"authorization_code"}, "code": {code}}, &answer)
	if err != nil {
		return "", err
	}
	identity, err := Verify(ctx, answer.IDToken)
	if err != nil {
		return "", err
	}
	if identity.Subject != subject || answer.RefreshToken == "" {
		return "", errors.New("apple: the authorization code is not the identity token's")
	}
	return answer.RefreshToken, nil
}

// Revoke ends the refresh token at Apple.
func Revoke(ctx context.Context, refreshToken string) error {
	return post(ctx, "/auth/revoke", url.Values{"token": {refreshToken}, "token_type_hint": {"refresh_token"}}, nil)
}

// post sends a form that authenticates this service with its client secret.
func post(ctx context.Context, path string, form url.Values, answer any) error {
	secret, err := clientSecret()
	if err != nil {
		return err
	}
	form.Set("client_id", config.ServiceAppleSignInClientID.GetString())
	form.Set("client_secret", secret)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, Issuer+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("apple: %s answered %d", path, res.StatusCode)
	}
	if answer == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(answer)
}

// clientSecret is the short-lived JWT Apple takes as client_secret, signed with
// the .p8 key, which service.applesigninprivatekey holds in base64.
func clientSecret() (string, error) {
	pemKey, err := base64.StdEncoding.DecodeString(config.ServiceAppleSignInPrivateKey.GetString())
	if err != nil {
		return "", errors.New("apple: service.applesigninprivatekey is not base64")
	}
	key, err := jwt.ParseECPrivateKeyFromPEM(pemKey)
	if err != nil {
		return "", errors.New("apple: service.applesigninprivatekey is not a .p8 key")
	}
	now := time.Now()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.RegisteredClaims{
		Issuer:    config.ServiceAppleSignInTeamID.GetString(),
		Subject:   config.ServiceAppleSignInClientID.GetString(),
		Audience:  jwt.ClaimStrings{Issuer},
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)),
	})
	token.Header["kid"] = config.ServiceAppleSignInKeyID.GetString()
	return token.SignedString(key)
}
