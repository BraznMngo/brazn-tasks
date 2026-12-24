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
	"net/http/httptest"
	"testing"

	"code.vikunja.io/api/pkg/config"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The document Apple fetches, written out here as the iPhone app needs it (BRA-2284).
func TestBraznAppleAppSiteAssociation(t *testing.T) {
	config.ServiceAppleSignInTeamID.Set("YKKPW8P669")
	config.ServiceAppleSignInClientID.Set("com.braznmngo.one.assistant")
	config.ServicePublicURL.Set("https://dev.tasks.brazn.one/")
	config.ServiceOAuthHTTPSRedirectURIs.Set([]string{"https://dev.brazn.one/runtime/v1/web/", "https://dev.tasks.brazn.one/ios/auth/callback"})
	defer config.ServicePublicURL.Set("")
	defer config.ServiceOAuthHTTPSRedirectURIs.Set([]string{})
	defer config.ServiceAppleSignInTeamID.Set("")
	defer config.ServiceAppleSignInClientID.Set("")

	e := echo.New()
	e.Use(static())
	e.GET("/.well-known/apple-app-site-association", appleSiteAssociation)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/apple-app-site-association", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	assert.JSONEq(t, `{"applinks":{"details":[{"appIDs":["YKKPW8P669.com.braznmngo.one.assistant"],"components":[{"/":"/ios/auth/callback"}]}]},"webcredentials":{"apps":["YKKPW8P669.com.braznmngo.one.assistant"]}}`, rec.Body.String())
}
