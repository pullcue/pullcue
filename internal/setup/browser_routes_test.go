package setup_test

import (
	"github.com/pullcue/pullcue/internal/app"
	"github.com/pullcue/pullcue/internal/setup"
)

// The browser tests are in package setup, for its stand-ins, and cannot
// import app, which imports setup. This package can, and hands them the
// route table.
func init() { setup.SetupMux = app.SetupMux }
