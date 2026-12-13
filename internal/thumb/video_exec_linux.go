// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
)

type codecStartError struct{ reason string }

func (e *codecStartError) Error() string { return "codec start: " + e.reason }
func isCodecStartError(err error) bool   { var target *codecStartError; return errors.As(err, &target) }

// runVideoCommand starts the selfcloud trampoline. The codec receives fd 0 and an empty environment.
func runVideoCommand(cmd *exec.Cmd, memory int64, trampoline string) error {
	codec, codecArgs := cmd.Path, append([]string(nil), cmd.Args[1:]...)
	readReady, writeReady, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create codec ready pipe: %w", err)
	}
	defer readReady.Close()
	trampolineCmd := exec.Command(trampoline, "thumb-exec", "-as="+strconv.FormatInt(memory, 10), "-ready-fd=3", "--", codec)
	trampolineCmd.Args = append(trampolineCmd.Args, codecArgs...)
	// Disable async preemption in the trampoline's raw-syscall window; it still execs the codec with an empty envp.
	trampolineCmd.Env = []string{"GODEBUG=asyncpreemptoff=1"}
	trampolineCmd.Dir = cmd.Dir
	trampolineCmd.Stdin, trampolineCmd.Stdout, trampolineCmd.Stderr = cmd.Stdin, cmd.Stdout, cmd.Stderr
	trampolineCmd.ExtraFiles = append([]*os.File{writeReady}, cmd.ExtraFiles...)
	trampolineCmd.SysProcAttr = cmd.SysProcAttr
	if err := trampolineCmd.Start(); err != nil {
		_ = writeReady.Close()
		return err
	}
	_ = writeReady.Close()
	ready := []byte{0}
	n, readErr := io.ReadFull(readReady, ready)
	if readErr != nil || n != 1 || (ready[0] != 'x' && ready[0] != 'e') {
		waitErr := trampolineCmd.Wait()
		return &codecStartError{reason: fmt.Sprintf("trampoline did not reach exec: %v", waitErr)}
	}
	if ready[0] == 'e' {
		_ = trampolineCmd.Wait()
		return &codecStartError{reason: "execve failed"}
	}
	return trampolineCmd.Wait()
}
