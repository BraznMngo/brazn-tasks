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

package migration

import (
	"src.techknowlogick.com/xormigrate"
	"xorm.io/xorm"
)

// Mirrors user.AppleLink (BRA-2284).
type appleLink20261224120000 struct {
	ID           int64  `xorm:"bigint autoincr not null unique pk"`
	UserID       int64  `xorm:"bigint not null index"`
	Subject      string `xorm:"varchar(250) not null index"`
	RefreshToken string `xorm:"text not null"`
	Confirmed    bool   `xorm:"not null default false"`
}

func (appleLink20261224120000) TableName() string {
	return "apple_links"
}

func init() {
	migrations = append(migrations, &xormigrate.Migration{
		ID:          "20261224120000",
		Description: "Add apple_links for Sign in with Apple",
		Migrate: func(tx *xorm.Engine) error {
			return tx.Sync(appleLink20261224120000{})
		},
		Rollback: func(tx *xorm.Engine) error {
			return tx.DropTables(appleLink20261224120000{})
		},
	})
}
