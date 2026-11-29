package verify

import (
	"errors"
	"os"
	"os/exec"
	"time"
)

// runCompilerProcess applies the platform cleanup policy. On Unix a surviving
// group invalidates a successful parent exit. Windows tracks the direct process.
func runCompilerProcess(command *exec.Cmd) error {
	configureCompilerProcess(command)
	command.Cancel = func() error {
		if command.Process == nil {
			return os.ErrProcessDone
		}
		return killCompilerProcessGroup(command.Process)
	}
	command.WaitDelay = 2 * time.Second
	runErr := command.Run()
	if compilerProcessGroupTerminated(command.Process) {
		return runErr
	}

	_ = killCompilerProcessGroup(command.Process)
	deadline := time.Now().Add(2 * time.Second)
	for !compilerProcessGroupTerminated(command.Process) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !compilerProcessGroupTerminated(command.Process) {
		return ErrCompilerCleanup
	}
	if runErr != nil {
		return runErr
	}
	return errors.New("compiler left a process running")
}
