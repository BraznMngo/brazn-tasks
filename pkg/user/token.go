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
	"time"

	"code.vikunja.io/api/pkg/cron"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/utils"
	"xorm.io/builder"
	"xorm.io/xorm"
)

// TokenKind represents a user token kind
type TokenKind int

const (
	TokenUnknown TokenKind = iota
	TokenPasswordReset
	TokenEmailConfirm
	TokenAccountDeletion
	TokenCaldavAuth

	// TokenEmailConfirmed is a confirmation token that has already been spent.
	//
	// A used token is not deleted; its kind is changed to this one. Nothing
	// accepts it - ConfirmEmail only ever looks up TokenEmailConfirm - so it
	// confirms nothing and is exactly as dead as a deleted row was. What it can
	// still do is answer a question a deleted row cannot: whether the link now
	// being clicked is one we issued and it was already used, or one we never
	// issued at all. Percy-Account-Path.md §3 shows those as two different
	// screens, and the second click is deliberately the green one.
	//
	// It is removed with everything else by CleanupOldTokens after 24 hours.
	TokenEmailConfirmed
	// TokenAppleLink confirms an AppleLink (BRA-2284).
	TokenAppleLink

	tokenSize = 64
)

// Token is a token a user can use to do things like verify their email or resetting their password
type Token struct {
	ID             int64     `xorm:"bigint autoincr not null unique pk" json:"id" readOnly:"true" doc:"The unique, numeric id of this token."`
	UserID         int64     `xorm:"not null" json:"-"`
	Token          string    `xorm:"varchar(450) not null index" json:"-"`
	ClearTextToken string    `xorm:"-" json:"token" readOnly:"true" doc:"The token in clear text. Only returned once when the token is created; never on subsequent reads."`
	Kind           TokenKind `xorm:"not null" json:"-"`
	Created        time.Time `xorm:"created not null" json:"created" readOnly:"true" doc:"A timestamp when this token was created. You cannot change this value."`
	// Email is the new address a TokenEmailConfirm was mailed to when it asks
	// for a change of address, and empty on every other token.
	Email string `xorm:"varchar(250) null" json:"-"`
}

// TableName returns the real table name for user tokens
func (t *Token) TableName() string {
	return "user_tokens"
}

func genToken(u *User, kind TokenKind) (*Token, error) {
	tokenStr, err := utils.CryptoRandomString(tokenSize)
	if err != nil {
		return nil, err
	}
	return &Token{
		UserID: u.ID,
		Kind:   kind,
		Token:  tokenStr,
	}, nil
}

func generateToken(s *xorm.Session, u *User, kind TokenKind) (token *Token, err error) {
	token, err = genToken(u, kind)
	if err != nil {
		return nil, err
	}

	token.ClearTextToken = token.Token
	token.Token = utils.Sha256Hex(token.ClearTextToken)

	_, err = s.Insert(token)
	return
}

func generateHashedToken(s *xorm.Session, u *User, kind TokenKind) (token *Token, err error) {
	token, err = genToken(u, kind)
	if err != nil {
		return nil, err
	}
	token.ClearTextToken = token.Token
	token.Token, err = HashPassword(token.ClearTextToken)
	if err != nil {
		return nil, err
	}

	_, err = s.Insert(token)
	return
}

func getToken(s *xorm.Session, token string, kind TokenKind) (t *Token, err error) {
	t = &Token{}
	has, err := s.Where("kind = ? AND token = ?", kind, utils.Sha256Hex(token)).
		Get(t)
	if err != nil || !has {
		return nil, err
	}

	return
}

func getTokensForKind(s *xorm.Session, u *User, kind TokenKind) (tokens []*Token, err error) {
	tokens = []*Token{}

	err = s.Where("kind = ? AND user_id = ?", kind, u.ID).
		Find(&tokens)
	return
}

func removeTokens(s *xorm.Session, u *User, kind TokenKind) (err error) {
	_, err = s.Where("user_id = ? AND kind = ?", u.ID, kind).
		Delete(&Token{})
	return
}

func removeTokenByID(s *xorm.Session, u *User, kind TokenKind, id int64) (err error) {
	_, err = s.Where("id = ? AND user_id = ? AND kind = ?", id, u.ID, kind).
		Delete(&Token{})
	return
}

// removeTokensExcept deletes every token of a kind for a user apart from one.
// Used when a confirmation link is spent: the sibling links issued by earlier
// resends must stop working, and the one that was just used has to survive
// long enough to say so.
func removeTokensExcept(s *xorm.Session, u *User, kind TokenKind, keepID int64) (err error) {
	_, err = s.Where("user_id = ? AND kind = ? AND id != ?", u.ID, kind, keepID).
		Delete(&Token{})
	return
}

// changeTokenKind rewrites a token's kind in place.
func changeTokenKind(s *xorm.Session, id int64, kind TokenKind) (err error) {
	_, err = s.Where("id = ?", id).
		Cols("kind").
		Update(&Token{Kind: kind})
	return
}

// CleanupOldTokens removes password reset, account deletion and email
// confirmation tokens older than 24 hours.
//
// Email confirmation tokens were previously kept forever, which contradicted
// the 24-hour link lifetime this product states on screen as fact
// (Percy-Account-Path.md §6, decision 5b). ConfirmEmail enforces the same
// deadline itself, because this runs hourly and a link must not be usable for
// the fraction of an hour between expiring and being swept.
func CleanupOldTokens(s *xorm.Session) (deleted int64, err error) {
	deleted, err = s.
		Where("created < ?", time.Now().Add(time.Hour*24*-1)).
		In("kind", TokenPasswordReset, TokenAccountDeletion, TokenEmailConfirm, TokenEmailConfirmed, TokenAppleLink).
		Delete(&Token{})
	if err != nil {
		return
	}
	// Brazn fork (BRA-2284). An Apple link nobody can confirm any more goes too.
	err = RemoveAppleLinks(s, builder.And(builder.Eq{"confirmed": false},
		builder.NotIn("user_id", builder.Select("user_id").From("user_tokens").Where(builder.Eq{"kind": TokenAppleLink}))))
	return
}

// RegisterTokenCleanupCron registers a cron function to clean up all password reset tokens older than 24 hours
func RegisterTokenCleanupCron() {
	const logPrefix = "[User Token Cleanup Cron] "

	err := cron.Schedule("0 * * * *", func() {
		s := db.NewSession()
		defer s.Close()

		deleted, err := CleanupOldTokens(s)
		if err != nil {
			log.Errorf(logPrefix+"Error removing old password reset tokens: %s", err)
			return
		}
		if deleted > 0 {
			log.Debugf(logPrefix+"Deleted %d old password reset tokens", deleted)
		}

		if err := s.Commit(); err != nil {
			log.Errorf(logPrefix+"Error committing token cleanup: %s", err)
		}
	})
	if err != nil {
		log.Fatalf("Could not register token cleanup cron: %s", err)
	}
}
