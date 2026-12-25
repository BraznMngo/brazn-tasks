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

// Mirrors the column user.Token gained for a pending change of address.
type userToken20261225120000 struct {
	Email string `xorm:"varchar(250) null"`
}

func (userToken20261225120000) TableName() string {
	return "user_tokens"
}

func init() {
	migrations = append(migrations, &xormigrate.Migration{
		ID:          "20261225120000",
		Description: "Add the new address a change of email is waiting on",
		Migrate: func(tx *xorm.Engine) error {
			return tx.Sync(userToken20261225120000{})
		},
		Rollback: func(_ *xorm.Engine) error {
			return nil
		},
	})
}
