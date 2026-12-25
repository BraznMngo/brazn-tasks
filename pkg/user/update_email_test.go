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
	"testing"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateEmailStatusPersistence(t *testing.T) {
	t.Run("mailer enabled", func(t *testing.T) {
		db.LoadAndAssertFixtures(t)
		s := db.NewSession()
		defer s.Close()

		config.MailerEnabled.Set(true)
		defer config.MailerEnabled.Set(false)

		err := UpdateEmail(s, &EmailUpdate{User: &User{ID: 1}, NewEmail: "new1@example.com"})
		require.NoError(t, err)

		err = s.Commit()
		require.NoError(t, err)

		s2 := db.NewSession()
		defer s2.Close()
		updated, err := GetUserWithEmail(s2, &User{ID: 1})
		require.NoError(t, err)
		// Nothing changes until the link mailed to the new address is opened.
		assert.Equal(t, StatusActive, updated.Status)
		assert.Equal(t, "user1@example.com", updated.Email)
	})

	t.Run("mailer disabled", func(t *testing.T) {
		db.LoadAndAssertFixtures(t)
		s := db.NewSession()
		defer s.Close()

		config.MailerEnabled.Set(false)

		err := UpdateEmail(s, &EmailUpdate{User: &User{ID: 2}, NewEmail: "new2@example.com"})
		require.NoError(t, err)

		err = s.Commit()
		require.NoError(t, err)

		s2 := db.NewSession()
		defer s2.Close()
		updated, err := GetUserWithEmail(s2, &User{ID: 2})
		require.NoError(t, err)
		assert.Equal(t, StatusActive, updated.Status)
		assert.Equal(t, "new2@example.com", updated.Email)
	})
}

// A change of address waits for the link mailed to the new one. Until then the
// account is as it was, so links requested before the change have nothing on the
// new address to open.
func TestUpdateEmailTakesEffectFromTheNewMailbox(t *testing.T) {
	db.LoadAndAssertFixtures(t)
	s := db.NewSession()
	defer s.Close()

	// Notifications faked: the real mail path reads users on a second connection,
	// which the in-memory test database refuses while this session holds a write.
	bra1475Mailable(t)

	account := func() *User {
		u, err := GetUserWithEmail(s, &User{ID: 1})
		require.NoError(t, err)
		return u
	}
	before := account()

	reset, err := generateToken(s, before, TokenPasswordReset)
	require.NoError(t, err)
	older, err := generateToken(s, before, TokenEmailConfirm)
	require.NoError(t, err)

	require.NoError(t, UpdateEmail(s, &EmailUpdate{User: &User{ID: 1}, NewEmail: "moved@example.com"}))
	assert.Equal(t, before.Email, account().Email)
	assert.Equal(t, before.Password, account().Password)
	assert.Equal(t, StatusActive, account().Status)

	// The old steps: the reset link still resets the password, on the old
	// address, and the older confirmation link is superseded.
	_, err = ResetPassword(s, &PasswordReset{Token: reset.ClearTextToken, NewPassword: "another-password"})
	require.NoError(t, err)
	assert.Equal(t, before.Email, account().Email)
	_, err = ConfirmEmail(s, &EmailConfirm{Token: older.ClearTextToken})
	assert.True(t, IsErrInvalidEmailConfirmToken(err), "got %v", err)

	// The link in the mail to the new address. Only its hash is stored, so the
	// test puts a known one in its place.
	_, err = s.Where("user_id = ? AND email = ?", 1, "moved@example.com").
		Cols("token").
		Update(&Token{Token: utils.Sha256Hex("mailed")})
	require.NoError(t, err)

	// Somebody else took the address in the meantime.
	_, err = s.ID(2).Cols("email").Update(&User{Email: "moved@example.com"})
	require.NoError(t, err)
	_, err = ConfirmEmail(s, &EmailConfirm{Token: "mailed"})
	assert.True(t, IsErrUserEmailExists(err), "got %v", err)
	assert.Equal(t, before.Email, account().Email)

	_, err = s.ID(2).Cols("email").Update(&User{Email: "user2@example.com"})
	require.NoError(t, err)
	// Mailed to the old address while the change was waiting.
	lateReset, err := generateToken(s, before, TokenPasswordReset)
	require.NoError(t, err)
	apple, err := generateToken(s, before, TokenAppleLink)
	require.NoError(t, err)

	_, err = ConfirmEmail(s, &EmailConfirm{Token: "mailed"})
	require.NoError(t, err)
	assert.Equal(t, "moved@example.com", account().Email)
	assert.Equal(t, StatusActive, account().Status)

	_, err = ResetPassword(s, &PasswordReset{Token: lateReset.ClearTextToken, NewPassword: "a-third-password"})
	assert.True(t, IsErrInvalidPasswordResetToken(err), "got %v", err)
	_, err = ConfirmEmail(s, &EmailConfirm{Token: apple.ClearTextToken})
	assert.True(t, IsErrInvalidEmailConfirmToken(err), "got %v", err)
}
