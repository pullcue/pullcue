package githubapp

import (
	"context"
	"net/http"
)

// AppCheck is what GitHub says about the app's credentials and registration,
// as Check found it. Its errors never hold a credential.
type AppCheck struct {
	// Err is why the registration could not be read: GitHub refused the
	// credentials (see Refused), or could not be asked. It is nil when GitHub
	// accepted them.
	Err error
	// Registration is the app as GitHub has it registered. It is set only
	// when GitHub accepted the credentials.
	Registration Registration
	// Differences are the ways the registration falls short of the spec, in
	// a stable order.
	Differences []string
	// Installations are the app's installations, with their repositories
	// counted. InstallationsErr is why they could not be listed.
	Installations    []InstallationCheck
	InstallationsErr error
}

// InstallationCheck is one installation of the app, as Check found it.
type InstallationCheck struct {
	Installation
	// Repositories is how many repositories the installation covers. It is
	// not counted for a suspended installation, for which GitHub gives no
	// token. RepositoriesErr is why it could not be counted.
	Repositories    int
	RepositoriesErr error
}

// Accepted reports whether GitHub accepted the app's ID and private key.
func (c AppCheck) Accepted() bool { return c.Err == nil }

// Refused reports whether GitHub refused the app's ID and private key, as
// opposed to not being reached.
func (c AppCheck) Refused() bool { return IsUnauthorized(c.Err) }

// Check reads the app's registration, compares it with spec, lists the
// installations and counts each one's repositories. It stops after the
// registration if GitHub does not accept the app's credentials. A failure
// to list or count is kept in the value, and the rest is still checked.
func (a *App) Check(ctx context.Context, spec Spec) AppCheck {
	c := a.CheckRegistration(ctx, spec)
	if c.Err != nil {
		return c
	}
	insts, err := a.Installations(ctx)
	if err != nil {
		c.InstallationsErr = err
		return c
	}
	c.Installations = make([]InstallationCheck, 0, len(insts))
	for _, inst := range insts {
		ic := InstallationCheck{Installation: inst}
		if !inst.Suspended() {
			ic.Repositories, ic.RepositoriesErr = a.Client(inst.ID).RepositoryCount(ctx)
		}
		c.Installations = append(c.Installations, ic)
	}
	return c
}

// CheckRegistration is the first part of Check: it reads the app's
// registration and compares it with spec, with one call. It leaves the
// installations out.
func (a *App) CheckRegistration(ctx context.Context, spec Spec) AppCheck {
	var c AppCheck
	c.Registration, c.Err = a.Registration(ctx)
	if c.Err != nil {
		c.Registration = Registration{}
		return c
	}
	c.Differences = spec.Diff(c.Registration)
	return c
}

// RepositoryCount returns how many repositories the installation covers,
// from one short page of the list.
func (c *Client) RepositoryCount(ctx context.Context) (int, error) {
	var page struct {
		TotalCount int `json:"total_count"`
	}
	if _, err := c.call(ctx, http.MethodGet, "/installation/repositories?per_page=1", nil, &page); err != nil {
		return 0, err
	}
	return page.TotalCount, nil
}
