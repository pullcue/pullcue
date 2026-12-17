package setup

import "github.com/pullcue/pullcue/internal/githubapp"

// CreatedPath is where GitHub sends the owner back after creating the app
// from the manifest, with the code to exchange.
const CreatedPath = Path + "/github/created"

// appAddresses are the addresses the GitHub App's registration points at,
// under PullCue's base URL.
func appAddresses(baseURL string, spec githubapp.Spec) githubapp.Addresses {
	return githubapp.Addresses{
		Homepage: githubapp.Homepage,
		Webhook:  baseURL + spec.WebhookPath,
		Callback: baseURL + spec.CallbackPath,
		Redirect: baseURL + CreatedPath,
		Setup:    baseURL + githubapp.InstalledPath,
	}
}
