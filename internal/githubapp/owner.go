package githubapp

import "context"

// Serves reports whether PullCue serves an installation of the app on the
// account with the given ID. An app owned by an organization or a personal
// account is for that account alone. GitHub enforces that while the app is
// private, but a public app can be installed by anyone, and what comes from
// anyone else's installation is ignored. An enterprise's app, whose owner
// has no type, can be installed only on that enterprise's organizations, so
// GitHub's limit is enough.
func (r Registration) Serves(account int64) bool {
	switch r.Owner.Type {
	case "Organization", "User":
		return account == r.Owner.ID
	}
	return true
}

// Serves is Registration.Serves for the app as it was last read. The
// registration is read at startup. If that failed, it is read here, and an
// error means that GitHub could not say who owns the app.
func (a *App) Serves(ctx context.Context, account int64) (bool, error) {
	a.mu.Lock()
	reg := a.registration
	a.mu.Unlock()
	if reg == nil {
		r, err := a.Registration(ctx)
		if err != nil {
			return false, err
		}
		reg = &r
	}
	return reg.Serves(account), nil
}
