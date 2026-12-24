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

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/i18n"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/modules/brazn/apple"
	"code.vikunja.io/api/pkg/notifications"
	"xorm.io/builder"
	"xorm.io/xorm"
)

// AppleLink connects an account to an Apple ID (BRA-2284). It signs nobody in
// until Confirmed, which only the link mailed to the account's address sets. It
// is not the issuer and subject columns of the account, because those turn the
// password login off.
type AppleLink struct {
	ID           int64  `xorm:"bigint autoincr not null unique pk"`
	UserID       int64  `xorm:"bigint not null index"`
	Subject      string `xorm:"varchar(250) not null index"`
	RefreshToken string `xorm:"text not null"`
	Confirmed    bool   `xorm:"not null default false"`
}

// TableName returns the table name of Apple links
func (*AppleLink) TableName() string {
	return "apple_links"
}

// RemoveAppleLinks disconnects the Apple IDs that match cond: Apple's token is
// revoked and the row goes. A refused revocation is logged and the row goes all
// the same, so that nothing keeps an Apple ID connected.
//
// It takes no context on purpose: the row goes also when the request that asked is gone.
//
//nolint:contextcheck
func RemoveAppleLinks(s *xorm.Session, cond builder.Cond) error {
	links := []*AppleLink{}
	if err := s.Where(cond).Find(&links); err != nil {
		return err
	}
	for _, link := range links {
		if err := apple.Revoke(context.Background(), link.RefreshToken); err != nil {
			log.Errorf("Could not revoke Apple's token of user %d: %s", link.UserID, err)
		}
		if _, err := s.ID(link.ID).Delete(&AppleLink{}); err != nil {
			return err
		}
	}
	return nil
}

// RequestAppleLink stores an unconfirmed link and mails the account the link
// that confirms it. An earlier unconfirmed one stops working.
func RequestAppleLink(s *xorm.Session, u *User, subject, refreshToken string) error {
	replaced := builder.And(builder.Eq{"confirmed": false}, builder.Or(builder.Eq{"user_id": u.ID}, builder.Eq{"subject": subject}))
	if err := RemoveAppleLinks(s, replaced); err != nil {
		return err
	}
	if _, err := s.Insert(&AppleLink{UserID: u.ID, Subject: subject, RefreshToken: refreshToken}); err != nil {
		return err
	}
	if err := removeTokens(s, u, TokenAppleLink); err != nil {
		return err
	}
	token, err := generateToken(s, u, TokenAppleLink)
	if err != nil {
		return err
	}
	if !config.MailerEnabled.GetBool() {
		return nil
	}
	return notifications.Notify(u, &AppleLinkNotification{User: u, ConfirmToken: token.ClearTextToken}, s)
}

// AppleLinkNotification asks the holder of an account to confirm an Apple ID
type AppleLinkNotification struct {
	User         *User
	ConfirmToken string
}

// ToMail returns the mail notification for AppleLinkNotification
func (n *AppleLinkNotification) ToMail(lang string) *notifications.Mail {
	return notifications.NewMail().
		Subject(i18n.T(lang, "notifications.apple_link.subject")).
		Greeting(i18n.T(lang, "notifications.greeting", n.User.GetName())).
		Line(i18n.T(lang, "notifications.apple_link.confirm")).
		Action(i18n.T(lang, "notifications.apple_link.action"), config.ServicePublicURL.GetString()+"one/confirmed.html?appleLinkConfirm="+n.ConfirmToken).
		Line(i18n.T(lang, "notifications.apple_link.footer"))
}

// ToDB returns nil, the mail is not kept
func (n *AppleLinkNotification) ToDB() interface{} {
	return nil
}

// Name returns the name of the notification
func (n *AppleLinkNotification) Name() string {
	return ""
}
