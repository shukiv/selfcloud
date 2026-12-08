// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// newProgress returns the sink a transfer reports to. It draws nothing unless standard error is a terminal and neither
// --json nor --quiet is set. Tests replace it.
var newProgress = func(stderr io.Writer, g conn.Global, tf transferFlags, name string, total int64) progress.Sink {
	if g.JSON || tf.quiet || !isTerminalOutput(stderr) {
		return progress.Off
	}
	return progress.NewBar(stderr, name, total, progress.Options{Limit: tf.limit})
}

// notifyContext is the context a transfer takes its cancellation from. Tests replace it.
var notifyContext = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// transferContext makes the transfer's context and restores the default signal handling as soon as it is cancelled, so
// a second Ctrl-C ends the process at once.
func transferContext() (context.Context, context.CancelFunc) {
	ctx, cancel := notifyContext()
	go func() {
		<-ctx.Done()
		cancel()
	}()
	return ctx, cancel
}

// countingReader reports every byte it hands to its sink.
type countingReader struct {
	r    io.Reader
	sink progress.Sink
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.sink.Add(int64(n))
	}
	return n, err
}

// stoppedUpload is the error of an upload ended by Ctrl-C or SIGTERM.
func stoppedUpload(uplID string) error {
	hint := "the upload is kept"
	if uplID != "" {
		hint += ": run selfcloud put --resume " + uplID + " to go on"
	}
	return &exitcode.Error{Exit: exitcode.Interrupted, Name: "interrupted", Message: "stopped; " + hint}
}

// stoppedDownload is the error of a download ended by Ctrl-C or SIGTERM.
func stoppedDownload() error {
	return &exitcode.Error{Exit: exitcode.Interrupted, Name: "interrupted", Message: "stopped; the part file is kept: " +
		"run the same command again to go on"}
}
