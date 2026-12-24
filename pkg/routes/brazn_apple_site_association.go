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

package routes

import (
	"net/http"
	"net/url"

	"code.vikunja.io/api/pkg/config"

	"github.com/labstack/echo/v5"
)

// appleSiteAssociation is the file iOS reads to open this host's sign-in callback
// in the app (BRA-2284). It is built from the settings that already name the app
// and the callbacks: the paths are those of service.oauthhttpsredirecturis on
// the host of service.publicurl.
func appleSiteAssociation(c *echo.Context) error {
	team := config.ServiceAppleSignInTeamID.GetString()
	app := config.ServiceAppleSignInClientID.GetString()
	if team == "" || app == "" {
		return echo.ErrNotFound
	}
	public, err := url.Parse(config.ServicePublicURL.GetString())
	if err != nil {
		return err
	}
	components := []map[string]string{}
	for _, uri := range config.ServiceOAuthHTTPSRedirectURIs.GetStringSlice() {
		if callback, err := url.Parse(uri); err == nil && callback.Host == public.Host {
			components = append(components, map[string]string{"/": callback.Path})
		}
	}
	apps := []string{team + "." + app}
	return c.JSON(http.StatusOK, map[string]any{
		"applinks":       map[string]any{"details": []any{map[string]any{"appIDs": apps, "components": components}}},
		"webcredentials": map[string]any{"apps": apps},
	})
}
