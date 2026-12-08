// SPDX-License-Identifier: AGPL-3.0-or-later

package files

// The large-file commands (decision 142, slice cli6): put sends a file by tus in checked pieces and
// resumes from the offset the server holds; get reads a file in ranges into a part file, and resumes from the part
// file's size with If-Range, so a file that changed is never mixed; upload ls and upload cancel manage the uploads this
// client began. A transfer is bounded by a stall limit, not by the whole-request timeout, because a large piece on a
// slow link may take longer than any fixed limit.

import (
	"context"
	"errors"
	"flag"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/config"
	"golang.org/x/time/rate"
)

const (
	// defaultPieceSize fits under a proxy that caps a request at 100 MB.
	defaultPieceSize = 64 << 20
	minPieceSize     = 1 << 20
	envPieceSize     = "SELFCLOUD_PIECE_SIZE"
	defaultStall     = time.Minute
	// maxTries is how many failures in a row, with nothing gained between them, a transfer takes before it gives up.
	maxTries = 9
	// createWaitMax is the longest one wait after the server refused to start an upload.
	createWaitMax = 30 * time.Second
	// createRateTotal and createTooManyTotal are how long one file may wait, in all, after each refusal.
	createRateTotal    = 10 * time.Minute
	createTooManyTotal = 60 * time.Second
	// createOutageTotal is how long one file may wait, in all, for a server that does not answer.
	createOutageTotal = 2 * time.Minute
)

// createSleep is the wait after the server refused to start an upload. Tests replace it.
var createSleep = func(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// uploadLimitReason is why an upload gave up: the server kept refusing its start (rate_limited, too many unfinished
// uploads), or it did not answer.
type uploadLimitReason int

const (
	uploadLimitRate uploadLimitReason = iota
	uploadLimitTooMany
	uploadLimitOutage
)

// uploadLimitText is the one line a repeated failure to start or send an upload prints, from the reason.
func uploadLimitText(reason uploadLimitReason) string {
	switch reason {
	case uploadLimitTooMany:
		return "too many unfinished uploads on the server; list them with `selfcloud upload ls`, cancel old ones " +
			"with `selfcloud upload cancel ID`. The server ends unfinished uploads after a day without activity."
	case uploadLimitOutage:
		return "the server did not answer for 2 minutes; stopped. Run the same command again to continue."
	default:
		return "the server kept refusing new uploads for 10 minutes; stopped. Run the same command again later to " +
			"continue."
	}
}

// uploadLimitError is a file that gave up because the server kept refusing its upload: too many starts a minute
// (rate_limited), too many unfinished uploads (too_many_uploads), or no answer at all. Unwrap is the server's own
// refusal, or the last failure.
type uploadLimitError struct {
	reason uploadLimitReason
	err    error
}

func (e *uploadLimitError) Error() string { return uploadLimitText(e.reason) }
func (e *uploadLimitError) Unwrap() error { return e.err }

// transferWait is the wait before the try-th repeat after a failure: one second, doubling, at most thirty. Tests make it
// zero.
var transferWait = func(try int) time.Duration {
	if try < 1 || try > 5 {
		return 30 * time.Second
	}
	return time.Second << (try - 1)
}

// transferFlags are the flags put and get share.
type transferFlags struct {
	piece   string
	stall   time.Duration
	quiet   bool
	verbose bool
	bwlimit string
	limiter *rate.Limiter
	limit   int64
}

func (f *transferFlags) register(set *flag.FlagSet) {
	set.StringVar(&f.piece, "piece-size", "", "the `size` of each piece, at least 1MiB, such as 32MiB "+
		"(default 64MiB, or "+envPieceSize+")")
	set.DurationVar(&f.stall, "stall-timeout", defaultStall, "end a piece when no byte has moved for this long")
	set.BoolVar(&f.quiet, "quiet", false, "show no progress line")
}

func (f *transferFlags) registerUpload(set *flag.FlagSet) {
	set.StringVar(&f.bwlimit, "bwlimit", "", "limit total upload rate (uploads only; get is not limited)")
}

const envBWLimit = "SELFCLOUD_BWLIMIT"

func (f *transferFlags) uploadLimit(set *flag.FlagSet) error {
	raw, source := f.bwlimit, "--bwlimit"
	setByFlag := false
	set.Visit(func(fl *flag.Flag) {
		if fl.Name == "bwlimit" {
			setByFlag = true
		}
	})
	if !setByFlag {
		raw, source = os.Getenv(envBWLimit), envBWLimit
	}
	if raw == "" {
		if setByFlag {
			return exitcode.Usagef("%s is not a rate, such as 2M", source)
		}
		return nil
	}
	n, err := parseBWLimit(raw)
	if err != nil {
		if err.Error() == "the lowest limit is 32K" {
			return exitcode.Usagef("%s: the lowest limit is 32K", source)
		}
		return exitcode.Usagef("%s is not a valid upload rate", source)
	}
	f.limit = n
	if n > 0 {
		f.limiter = rate.NewLimiter(rate.Limit(n), 32<<10)
	}
	return nil
}

func parseBWLimit(raw string) (int64, error) {
	if strings.HasSuffix(strings.ToLower(raw), "/s") {
		raw = raw[:len(raw)-2]
	}
	if raw == "" {
		return 0, errors.New("empty rate")
	}
	multiplier := uint64(1)
	last := raw[len(raw)-1]
	switch last {
	case 'k', 'K':
		multiplier = 1 << 10
		raw = raw[:len(raw)-1]
	case 'm', 'M':
		multiplier = 1 << 20
		raw = raw[:len(raw)-1]
	case 'g', 'G':
		multiplier = 1 << 30
		raw = raw[:len(raw)-1]
	}
	if raw == "" {
		return 0, errors.New("missing rate")
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || value > uint64(^uint64(0))/multiplier {
		return 0, errors.New("invalid rate")
	}
	bytes := value * multiplier
	if bytes > uint64(^uint64(0)>>1) {
		return 0, errors.New("rate overflow")
	}
	if bytes != 0 && bytes < 32<<10 {
		return 0, errors.New("the lowest limit is 32K")
	}
	return int64(bytes), nil
}

// pieceSize is the piece size: --piece-size, else SELFCLOUD_PIECE_SIZE, else the default. explicit is false for the
// default, which a server with a lower limit may lower. The refusal names the source, never the value.
func (f *transferFlags) pieceSize() (size int64, explicit bool, err error) {
	if f.stall <= 0 {
		return 0, false, exitcode.Usagef("--stall-timeout must be longer than zero")
	}
	v, from := f.piece, "--piece-size"
	if v == "" {
		v, from = os.Getenv(envPieceSize), envPieceSize
	}
	if v == "" {
		return defaultPieceSize, false, nil
	}
	var b config.ByteSize
	if err := b.UnmarshalText([]byte(v)); err != nil {
		return 0, false, exitcode.Usagef("%s is not a size, such as 64MiB", from)
	}
	if int64(b) < minPieceSize {
		return 0, false, exitcode.Usagef("%s must be at least 1MiB (%d bytes)", from, minPieceSize)
	}
	return int64(b), true, nil
}

// pause waits before a repeat: the server's Retry-After when it gave one, up to thirty seconds, else transferWait.
func pause(ctx context.Context, try int, cause error) error {
	d := transferWait(try)
	var ae *client.APIError
	if errors.As(cause, &ae) && ae.RetryAfter > 0 {
		d = min(ae.RetryAfter, 30*time.Second)
	}
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// repeatable reports whether a failed request of a transfer may be made again: a connection that failed or stalled, a
// server error, a server that asks for a wait, or another request holding the upload. A refusal is never repeated.
func repeatable(err error) bool {
	var te *client.TransportError
	if errors.As(err, &te) {
		return true
	}
	var ae *client.APIError
	if !errors.As(err, &ae) {
		return false
	}
	switch {
	case ae.Status >= 500, ae.Status == 429, ae.Code == "locked":
		return true
	}
	return false
}

// isOutage reports whether err is a server that is briefly unreachable: a lost connection, or a proxy's 502, 503 or
// 504. The answer's code does not matter.
func isOutage(err error) bool {
	var te *client.TransportError
	if errors.As(err, &te) {
		return true
	}
	var ae *client.APIError
	if !errors.As(err, &ae) {
		return false
	}
	return ae.Status == http.StatusBadGateway || ae.Status == http.StatusServiceUnavailable ||
		ae.Status == http.StatusGatewayTimeout
}

// uploadGiveUp wraps a last failure that the server did not answer, so put -r's breaker trips on it; any other failure
// is returned as it is. An interrupted transfer is never wrapped, so a Ctrl-C is reported as interrupted, not as an
// outage.
func uploadGiveUp(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	if isOutage(err) {
		return &uploadLimitError{reason: uploadLimitOutage, err: err}
	}
	return err
}

// apiCode is the API's error code of err, or "".
func apiCode(err error) string {
	var ae *client.APIError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// withHint keeps err's exit code and code, and adds a sentence to its message.
func withHint(err error, hint string) error {
	code, name, msg := exitcode.Of(err)
	return &exitcode.Error{Exit: code, Name: name, Message: msg + "; " + hint}
}
