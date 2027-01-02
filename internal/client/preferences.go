// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
)

// Preferences returns what the user who is signed in set for their own view.
func (c *Client) Preferences(ctx context.Context) (*uplinkv1.UserPreferences, error) {
	return ask[uplinkv1.UserPreferences](ctx, c, "GET", nil, nil, "preferences")
}

// UpdatePreferences replaces all that they set.
func (c *Client) UpdatePreferences(ctx context.Context, in *uplinkv1.UpdateUserPreferencesRequest) (*uplinkv1.UserPreferences, error) {
	return ask[uplinkv1.UserPreferences](ctx, c, "PUT", nil, in, "preferences")
}
