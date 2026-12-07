package runtime

import "errors"

func inspectWorkspaceProcesses(directory string, recorded []Process) error {
	return errors.New("complete workspace process inspection is unavailable on this platform; defer cleanup for repair")
}
