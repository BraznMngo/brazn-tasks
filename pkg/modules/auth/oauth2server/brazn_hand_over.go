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

package oauth2server

import (
	"context"
	"crypto/subtle"
	"net/http"
	"slices"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/events"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/auth"
	"code.vikunja.io/api/pkg/user"

	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v5"
	"xorm.io/xorm"
)

// GrantTypeHandOver is the extension grant (RFC 6749 §4.5) that turns a
// person's valid access token into a new, separate long sign-in for another
// client of theirs. The Runtime API uses it to hand the sign-in ONE holds on the
// computer over to ONE Web, so the person does not type their password again
// (BRA-2121, story 2.1).
const GrantTypeHandOver = "urn:brazn:params:oauth:grant-type:hand-over"

// exchangeHandOver runs the hand-over grant. It is off until both
// service.oauthhandoverclients and service.oauthhandoversecret are set.
//
// The secret is checked before anything else, so a caller without it learns
// nothing about the token or the client list. Only the Runtime API holds it:
// without it, anybody holding a ten-minute access token could turn it into a
// thirty-day sign-in.
//
// The new session is created exactly as the code exchange creates one: long,
// entitled, recorded as a login. It shares nothing with the session of the token
// it was given, so ending either one leaves the other signed in.
func exchangeHandOver(ctx context.Context, req *TokenRequest, deviceInfo, ipAddress string) (*TokenResponse, error) {
	clients := config.ServiceOAuthHandOverClients.GetStringSlice()
	secret := config.ServiceOAuthHandOverSecret.GetString()
	if len(clients) == 0 || secret == "" {
		if len(clients) > 0 {
			log.Errorf("OAuth hand-over grant refused: service.oauthhandoverclients is set but service.oauthhandoversecret is empty, so the grant stays off")
		}
		return nil, &models.ErrOAuthInvalidGrantType{}
	}

	if subtle.ConstantTimeCompare([]byte(req.HandOverSecret), []byte(secret)) != 1 {
		return nil, echo.NewHTTPError(http.StatusUnauthorized, "Invalid hand-over secret.")
	}

	if !slices.Contains(clients, req.ClientID) {
		return nil, &models.ErrOAuthClientNotFound{}
	}

	s := db.NewSession()
	defer s.Close()

	u, err := handOverUser(s, req.AccessToken)
	if err != nil {
		_ = s.Rollback()
		return nil, err
	}

	session, err := models.CreateSession(s, u.ID, deviceInfo, ipAddress, true, nil)
	if err != nil {
		_ = s.Rollback()
		return nil, err
	}

	accessToken, err := auth.NewEntitledUserJWTAuthtoken(s, u, session.ID)
	if err != nil {
		_ = s.Rollback()
		return nil, err
	}

	if err := s.Commit(); err != nil {
		return nil, err
	}

	if err := events.DispatchWithContext(ctx, &user.LoginSucceededEvent{User: u}); err != nil {
		log.Errorf("Could not dispatch login succeeded event: %s", err)
	}

	return &TokenResponse{
		AccessToken:  accessToken,
		TokenType:    "bearer",
		ExpiresIn:    config.ServiceJWTTTLShort.GetInt64(),
		RefreshToken: session.RefreshToken,
	}, nil
}

// handOverUser returns the person a handed-over access token belongs to. The
// token must be a user token this instance signed, not yet expired, and its
// session must still exist: a token whose session was signed out or removed on
// the Sessions page is refused, although its signature is still good.
func handOverUser(s *xorm.Session, rawToken string) (*user.User, error) {
	refused := echo.NewHTTPError(http.StatusUnauthorized, "Invalid or expired access token.")

	token, err := jwt.Parse(rawToken, func(_ *jwt.Token) (any, error) {
		return []byte(config.ServiceSecret.GetString()), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired())
	if err != nil {
		return nil, refused
	}
	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, refused
	}
	typ, _ := claims["type"].(float64)
	userID, _ := claims["id"].(float64)
	sid, _ := claims["sid"].(string)
	if int(typ) != auth.AuthTypeUser || sid == "" {
		return nil, refused
	}

	session, err := models.GetSessionByID(s, sid)
	if err != nil {
		if models.IsErrSessionNotFound(err) {
			return nil, refused
		}
		return nil, err
	}
	if session.UserID != int64(userID) {
		return nil, refused
	}

	return user.GetUserByID(s, session.UserID)
}
