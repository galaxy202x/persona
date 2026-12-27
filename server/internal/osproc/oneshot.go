package osproc

import (
	"os/exec"
	"time"
)

// oneShotSweep bounds the SIGKILLs after a one-shot command (SweepGroup). An empty group costs one signal.
const oneShotSweep = time.Second

// KillGroupOnCancel gives cmd a session of its own (SessionGroupAttr) and, when its context ends, kills everything it
// started (a token script, a hung network call), then stops waiting for its output soon after: killing only the shell
// left Output waiting on the children's open pipe.
func KillGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = SessionGroupAttr()
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return StopGroup(cmd.Process.Pid, true)
	}
	cmd.WaitDelay = 2 * time.Second
}

// OneShot runs a command once for its answer and leaves nobody in its process group, however it returned: a shell's
// startup files can start a worker that outlives it (#42682). Not for a command that may start something others go on
// using, such as a launcher that runs a model.
type OneShot struct{ cmd *exec.Cmd }

// NewOneShot readies cmd with KillGroupOnCancel. The session of its own is what makes the group safe to kill.
func NewOneShot(cmd *exec.Cmd) OneShot {
	KillGroupOnCancel(cmd)
	return OneShot{cmd: cmd}
}

// Run, Output and CombinedOutput are exec.Cmd's, with the same results.
func (o OneShot) Run() error {
	defer o.sweep()
	return o.cmd.Run()
}

func (o OneShot) Output() ([]byte, error) {
	defer o.sweep()
	return o.cmd.Output()
}

func (o OneShot) CombinedOutput() ([]byte, error) {
	defer o.sweep()
	return o.cmd.CombinedOutput()
}

func (o OneShot) sweep() {
	if o.cmd.Process != nil { // nil: it did not start
		SweepGroup(o.cmd.Process.Pid, oneShotSweep)
	}
}
