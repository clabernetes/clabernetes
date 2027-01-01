package manager

import claberneteslogging "github.com/clabernetes/clabernetes/logging"

// CreateNewKlogLogger exposes createNewKlogLogger to the tests.
func CreateNewKlogLogger(logManager claberneteslogging.Manager) error {
	return createNewKlogLogger(logManager)
}
