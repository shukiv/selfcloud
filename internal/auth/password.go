// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters: the second recommended option in RFC 9106, section 4. A hash costs
// 64 MiB, so the number running at once is capped (see hashSlots). They are variables only so
// that UseTestHashCost can lower them under `go test`; nothing else changes them.
var (
	argonTime    uint32 = 3
	argonMemory  uint32 = 64 * 1024 // KiB
	argonThreads uint8  = 4
)

const (
	argonKeyLen  = 32
	argonSaltLen = 16
)

// UseTestHashCost makes new password hashes cost as little as argon2id allows, so the test suites that create many
// accounts do not spend their time hashing. It panics outside a test binary, so no production process can lower the
// cost: there is no configuration value and no environment variable for it. A hash made before the call, or one
// stored with other parameters, still verifies, because a stored hash carries its own parameters.
func UseTestHashCost() {
	if !testing.Testing() {
		panic("auth: UseTestHashCost may only be called from a test")
	}
	argonTime, argonMemory, argonThreads = 1, 8, 1
}

// Limits on the parameters read back from a stored hash. They are generous, so any hash this
// package wrote verifies, but a corrupt or hostile value cannot make verification exhaust memory.
const (
	maxArgonTime    = 10
	maxArgonMemory  = 1 << 20 // KiB, 1 GiB
	maxArgonThreads = 16
)

// Password length limits, in characters.
const (
	MinPasswordLen = 8
	MaxPasswordLen = 256
)

// hashSlots caps how many argon2 computations run at once, so a burst of sign-ins cannot use
// up memory.
var hashSlots = make(chan struct{}, 4)

// ValidPassword reports whether p is an acceptable new password.
func ValidPassword(p string) error {
	n := utf8.RuneCountInString(p)
	switch {
	case n < MinPasswordLen:
		return fmt.Errorf("the password must be at least %d characters", MinPasswordLen)
	case n > MaxPasswordLen:
		return fmt.Errorf("the password may be at most %d characters", MaxPasswordLen)
	}
	return nil
}

// HashPassword returns the argon2id hash of password as a PHC string:
// $argon2id$v=19$m=65536,t=3,p=4$<salt>$<key>, with unpadded base64 for salt and key.
func HashPassword(ctx context.Context, password string) (string, error) {
	if err := acquireSlot(ctx); err != nil {
		return "", err
	}
	defer releaseSlot()
	return hashNow(password), nil
}

// hashNow computes the PHC string without taking a slot.
func hashNow(password string) string {
	hashRuns.Add(1)
	salt := make([]byte, argonSaltLen)
	rand.Read(salt) // crypto/rand.Read never returns an error.
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory,
		argonTime, argonThreads, base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key))
}

// VerifyPassword reports whether password matches the stored PHC string. The parameters come
// from the string, so hashes made with other settings still verify. An error means the stored
// string is malformed, not that the password is wrong.
func VerifyPassword(ctx context.Context, encoded, password string) (bool, error) {
	p, err := parsePHC(encoded)
	if err != nil {
		return false, err
	}
	if err := acquireSlot(ctx); err != nil {
		return false, err
	}
	defer releaseSlot()
	hashRuns.Add(1)
	got := argon2.IDKey([]byte(password), p.salt, p.time, p.memory, p.threads, uint32(len(p.key)))
	return subtle.ConstantTimeCompare(got, p.key) == 1, nil
}

// dummyHash is a hash of a password nobody knows. Sign-in checks against it when there is no
// password to check, so an unknown email takes as long to answer as a known one.
var dummyHash = sync.OnceValues(func() (string, error) {
	// Made once, outside the slots: a first sign-in for an unknown address must not wait behind busy slots, and the
	// Once must not hold every later caller while it does.
	return hashNow("no password matches this hash"), nil
})

// DummyVerify does the work of VerifyPassword for a password that has nothing to be checked
// against. Its result is ignored.
func DummyVerify(ctx context.Context, password string) error {
	h, err := dummyHash()
	if err != nil {
		return err
	}
	_, err = VerifyPassword(ctx, h, password)
	return err
}

type phc struct {
	time, memory uint32
	threads      uint8
	salt, key    []byte
}

func parsePHC(s string) (phc, error) {
	bad := errors.New("auth: stored password hash is malformed")
	// "", "argon2id", "v=19", "m=..,t=..,p=..", salt, key
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return phc{}, bad
	}
	var p phc
	for _, kv := range strings.Split(parts[3], ",") {
		name, value, ok := strings.Cut(kv, "=")
		n, err := strconv.ParseUint(value, 10, 32)
		if !ok || err != nil {
			return phc{}, bad
		}
		switch name {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.time = uint32(n)
		case "p":
			p.threads = uint8(min(n, 255))
		default:
			return phc{}, bad
		}
	}
	if p.time < 1 || p.time > maxArgonTime || p.threads < 1 || p.threads > maxArgonThreads ||
		p.memory < 8*uint32(p.threads) || p.memory > maxArgonMemory {
		return phc{}, bad
	}
	var err error
	if p.salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil || len(p.salt) < 8 || len(p.salt) > 64 {
		return phc{}, bad
	}
	if p.key, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil || len(p.key) < 16 || len(p.key) > 64 {
		return phc{}, bad
	}
	return p, nil
}

// ErrBusy is what a hash call returns when its context carries WithSlotWait and no hash slot freed in time.
var ErrBusy = errors.New("auth: all hash slots are busy")

type slotWaitKey struct{}

// WithSlotWait marks ctx so that a hash call made with it waits at most d for a slot and then returns ErrBusy. Only
// routes an anonymous caller can reach use it: such a caller must not be able to queue every slot's work behind it.
func WithSlotWait(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, slotWaitKey{}, d)
}

func acquireSlot(ctx context.Context) error {
	select {
	case hashSlots <- struct{}{}:
		return nil
	default:
	}
	var timeout <-chan time.Time
	if d, ok := ctx.Value(slotWaitKey{}).(time.Duration); ok {
		t := time.NewTimer(d)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case hashSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timeout:
		return ErrBusy
	}
}

// hashRuns counts the argon2 computations started. Tests read it through HashCount.
var hashRuns atomic.Int64

// HashCount returns how many argon2 computations have started in this process. It panics outside a test binary.
func HashCount() int64 {
	if !testing.Testing() {
		panic("auth: HashCount may only be called from a test")
	}
	return hashRuns.Load()
}

// HoldSlots takes every hash slot until the returned function is called, so a test can make the slots busy. It panics
// outside a test binary.
func HoldSlots() (release func()) {
	if !testing.Testing() {
		panic("auth: HoldSlots may only be called from a test")
	}
	n := cap(hashSlots)
	for range n {
		hashSlots <- struct{}{}
	}
	return sync.OnceFunc(func() {
		for range n {
			<-hashSlots
		}
	})
}

// FreeSlots returns how many hash slots are free right now. It panics outside a test binary.
func FreeSlots() int {
	if !testing.Testing() {
		panic("auth: FreeSlots may only be called from a test")
	}
	return cap(hashSlots) - len(hashSlots)
}

func releaseSlot() { <-hashSlots }
