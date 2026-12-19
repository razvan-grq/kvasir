//go:build windows

package watch

import (
	"os/exec"
	"syscall"
)

const createNewProcessGroup = 0x00000200

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}

func platformWatchWarning() string {
	return "watch: WARNING — Windows Process.Kill terminates only the direct wrapper process, not descendants (GR-56); unattended takeover on Windows is not guaranteed safe until Job Object support lands."
}
