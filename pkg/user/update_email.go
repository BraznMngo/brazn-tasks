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

package user

import (
	"context"
	"errors"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/notifications"
	"xorm.io/xorm"
)

// EmailUpdate is the data structure to update a user's email address
type EmailUpdate struct {
	User *User `json:"-"`
	// The new email address. Needs to be a valid email address.
	NewEmail string `json:"new_email" valid:"email,length(0|250),required"`
	// The password of the user for confirmation.
	Password string `json:"password"`
}

// ChangeUserEmail verifies the user's password, then sets a new email address
// (kicking off confirmation when the mailer is enabled). Shared by the v1 and
// v2 email-update handlers; only HTTP input binding stays in the handlers.
func ChangeUserEmail(ctx context.Context, s *xorm.Session, u *User, password, newEmail string) error {
	// BRA-1101: the authenticated check, not the sign-in one. An account that
	// signs in with Google has no password to confirm with and must be told so
	// (1021), rather than told its own owner got their password wrong.
	verified, err := CheckPasswordForOwnAccount(ctx, s, u, password)
	if err != nil {
		return err
	}
	return UpdateEmail(s, &EmailUpdate{User: verified, NewEmail: newEmail})
}

// UpdateEmail asks for a new email address. An account never holds an address
// nobody has proven, so nothing on it changes until the link mailed to the new
// address is opened (ConfirmEmail).
func UpdateEmail(s *xorm.Session, update *EmailUpdate) (err error) {

	// Check the email is not already used
	user := &User{}
	has, err := s.Where("email = ?", update.NewEmail).Get(user)
	if err != nil {
		return
	}

	if has {
		return ErrUserEmailExists{UserID: user.ID, Email: update.NewEmail}
	}

	update.User, err = GetUserWithEmail(s, &User{ID: update.User.ID})
	if err != nil {
		return
	}

	// Without a mailer nothing can prove the new address. A self-hosted
	// instance takes it at once, as it always has.
	if !config.MailerEnabled.GetBool() {
		if config.BraznManagedMode.GetBool() {
			return errors.New("a managed instance cannot change an email address without a mailer")
		}
		update.User.Email = update.NewEmail
		update.User.Status = StatusActive
		_, err = s.
			Where("id = ?", update.User.ID).
			Cols("email", "status").
			Update(update.User)
		return
	}

	// Only the newest request stays open: an earlier one may name a mistyped
	// address.
	if err = removeTokens(s, update.User, TokenEmailConfirm); err != nil {
		return
	}

	token, err := generateToken(s, update.User, TokenEmailConfirm)
	if err != nil {
		return
	}
	if _, err = s.ID(token.ID).Cols("email").Update(&Token{Email: update.NewEmail}); err != nil {
		return
	}

	// Send the link to the new address
	recipient := *update.User
	recipient.Email = update.NewEmail
	n := &EmailConfirmNotification{
		User:         &recipient,
		IsNew:        false,
		ConfirmToken: token.ClearTextToken,
	}

	err = notifications.Notify(&recipient, n, s)
	return
}
