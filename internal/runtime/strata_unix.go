//go:build darwin || linux

package runtime

import "github.com/strigov/strigov-locallm/internal/config"

func prepareStrata(config.Model, Host) (Launch, error) {
	return Launch{}, &Error{Reason: "runtime_unavailable", Message: "Strata requires Windows"}
}
