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

package utils

import "encoding/json"

// Boolish decodes a JSON bool or the strings "true"/"false"/"1"/"0" — some
// OpenID providers, Apple among them, send a claim such as email_verified as a string.
type Boolish bool

// UnmarshalJSON implements json.Unmarshaler.
func (b *Boolish) UnmarshalJSON(data []byte) error {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch v := raw.(type) {
	case bool:
		*b = Boolish(v)
	case string:
		*b = Boolish(v == "true" || v == "1")
	default:
		*b = false
	}
	return nil
}
