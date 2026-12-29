// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package app

import (
	"context"

	"github.com/pullcue/pullcue/internal/records"
	"github.com/pullcue/pullcue/internal/settings"
	"github.com/pullcue/pullcue/internal/slackapp"
)

// SlackDelivery is what Slack is stored as in people's settings.
const SlackDelivery records.DeliveryName = "slack"

// deliveryLabels are the deliveries' names as people see them.
var deliveryLabels = map[records.DeliveryName]string{SlackDelivery: "Slack"}

// deliveries are the places this deployment sends a person's notifications.
// Slack is the only one. It is connected while the GitHub account has a link.
// The first delivery a person connects starts with every box ticked.
func deliveries(db *records.DB) settings.Deliveries {
	first := records.Boxes{}
	for _, k := range settings.Kinds() {
		first[k] = true
	}
	return settings.Deliveries{
		All: []settings.Delivery{{
			Name:         SlackDelivery,
			Label:        deliveryLabels[SlackDelivery],
			HowToConnect: "Run " + slackapp.CurrentSpec().Command + " connect in Slack.",
			Connected: func(ctx context.Context, id records.GitHubUserID) (bool, error) {
				_, found, err := db.Link(ctx, id)
				return found, err
			},
		}},
		First: first,
	}
}
