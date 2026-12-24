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

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/modules/brazn/apple"
	"code.vikunja.io/api/pkg/user"

	"xorm.io/xorm"
)

// GrantTypeApple is the extension grant of Sign in with Apple (BRA-2284). It is
// off until the four service.applesignin* settings are set. It creates no account.
const GrantTypeApple = "urn:brazn:params:oauth:grant-type:apple"

func exchangeApple(ctx context.Context, req *TokenRequest, deviceInfo, ipAddress string) (*TokenResponse, error) {
	if !apple.Configured() {
		return nil, &models.ErrOAuthInvalidGrantType{}
	}

	identity, err := apple.Verify(ctx, req.IdentityToken)
	if err != nil {
		log.Debugf("Sign in with Apple: identity token refused: %s", err)
		return nil, models.ErrAppleInvalid
	}

	s := db.NewSession()
	defer s.Close()

	link := &user.AppleLink{}
	linked, err := s.Where("subject = ? AND confirmed = ?", identity.Subject, true).Get(link)
	if err != nil {
		return nil, err
	}

	// The address to link: the one the person names, or else the one Apple vouches for.
	address := req.Email
	if !linked && address == "" {
		if bool(identity.PrivateEmail) || !bool(identity.EmailVerified) || identity.Email == "" {
			// Before the code is redeemed, so the app can send it again with the address.
			return nil, models.ErrAppleEmailHidden
		}
		address = identity.Email
	}

	// Redeeming the code, which Apple accepts once, is what stops a replayed
	// identity token. It happens before any account is looked up, so that no
	// answer depends on whether a named address has one.
	refreshToken, err := apple.RefreshToken(ctx, req.AuthorizationCode, identity.Subject)
	if err != nil {
		log.Errorf("Sign in with Apple: authorization code refused: %s", err)
		return nil, models.ErrAppleInvalid
	}

	if !linked {
		return nil, requestAppleLink(s, address, identity.Subject, refreshToken, req.Email != "")
	}

	u, err := user.GetUserByID(s, link.UserID)
	if err != nil {
		return nil, err
	}
	if u.Status == user.StatusEmailConfirmationRequired {
		return nil, user.ErrEmailNotConfirmed{UserID: u.ID}
	}
	// The grant has no passcode, so an account with two-factor sign-in uses the browser.
	totp, err := user.TOTPEnabledForUser(s, u)
	if err != nil {
		return nil, err
	}
	if totp {
		return nil, user.ErrInvalidTOTPPasscode{}
	}

	link.RefreshToken = refreshToken
	if _, err := s.ID(link.ID).Cols("refresh_token").Update(link); err != nil {
		_ = s.Rollback()
		return nil, err
	}
	return signIn(ctx, s, u, deviceInfo, ipAddress)
}

// requestAppleLink asks the account at address to confirm the Apple ID, and
// returns the refusal that tells the app so. named says the person typed the
// address: the answer is then the same whether or not an account has it.
func requestAppleLink(s *xorm.Session, address, subject, refreshToken string, named bool) error {
	// Whatever the letters' case: people type their address as they like.
	account, err := user.LookupByExactEmail(s, address)
	if err == nil && account != nil {
		// Refuses a disabled or locked account.
		account, err = user.GetUserWithEmail(s, &user.User{ID: account.ID})
	}
	if account == nil || user.IsErrUserStatusError(err) {
		if named {
			return models.ErrAppleConfirmationSent
		}
		return models.ErrAppleNoAccount
	}
	if err != nil {
		return err
	}
	if err := user.RequestAppleLink(s, account, subject, refreshToken); err != nil {
		_ = s.Rollback()
		return err
	}
	if err := s.Commit(); err != nil {
		return err
	}
	return models.ErrAppleConfirmationSent
}
