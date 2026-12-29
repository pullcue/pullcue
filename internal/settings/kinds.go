// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// Package settings holds what a person has chosen to be told: the kinds of
// personal notification, the deliveries they go to, and the decision whether
// one is sent. The settings belong to a GitHub account, and no delivery is
// named here: app says which ones there are.
package settings

import (
	"context"

	"github.com/pullcue/pullcue/internal/records"
)

// The kinds of personal notification.
const (
	ReviewsComplete  records.Kind = "reviews_complete"
	ChangesRequested records.Kind = "changes_requested"
	ChecksFailed     records.Kind = "checks_failed"
	WorkflowFailed   records.Kind = "workflow_failed"
)

// Kinds returns every kind, in the order they are shown.
func Kinds() []records.Kind {
	return []records.Kind{ReviewsComplete, ChangesRequested, ChecksFailed, WorkflowFailed}
}

// Account is the GitHub account whose settings are read or changed.
type Account struct {
	ID records.GitHubUserID
	// Login is the login as last seen.
	Login string
}

// Delivery is a place this deployment can send a person's notifications.
type Delivery struct {
	// Name is what the delivery is stored as.
	Name records.DeliveryName
	// Label heads the delivery's column of boxes.
	Label string
	// HowToConnect tells a person how to connect the delivery, in a sentence.
	HowToConnect string
	// Connected says whether a person has the delivery connected now.
	Connected func(ctx context.Context, id records.GitHubUserID) (bool, error)
}

// Deliveries are the deliveries a deployment has.
type Deliveries struct {
	// All are the deliveries, in the order they are shown.
	All []Delivery
	// First are the boxes that the first delivery a person connects starts
	// with. A kind that is absent starts off, and is shown as new.
	First records.Boxes
}
