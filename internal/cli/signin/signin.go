// SPDX-License-Identifier: AGPL-3.0-or-later

// Package signin is the command-line client's device sign-in (decision 125): `login`, `logout` and
// `whoami`. The client never takes a password. `login` asks the server for a sign-in, prints the code and the approval
// page, polls until a person approves it in the browser, and saves the device token in a profile. The token never goes to
// standard output, to standard error, into an error, or into a --json document.
package signin

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/cli/progress"
)

const (
	// defaultProfile names the profile `login` saves when no --profile is given.
	defaultProfile = "default"
	// slowDownStep is how much a slow_down answer adds to the poll interval (RFC 8628, and the server's own step).
	slowDownStep = 5 * time.Second
	// The paths of the three routes, as the server mounts them.
	startPath  = "/api/v1/auth/cli/start"
	pollPath   = "/api/v1/auth/cli/poll"
	revokePath = "/api/v1/auth/cli/revoke"
	foldersURL = "/api/v1/folders"
)

// sleep waits between polls. It stops with the context. Tests replace it.
var sleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// waitForApproval is Wait; a test replaces it to stand for the person's approval.
var waitForApproval = Wait

// startAnswer is what POST /api/v1/auth/cli/start answers. The device code is secret; the user code is for the person.
type startAnswer struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	Interval        int    `json:"interval"`
	ExpiresIn       int    `json:"expires_in"`
}

// tokenAnswer is the poll's answer once the sign-in is approved. Its token is never printed.
type tokenAnswer struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Started is a device sign-in that is waiting for approval. DeviceCode is secret and must never be displayed.
type Started struct {
	DeviceCode, UserCode, VerificationURL string
	Interval, ExpiresIn                   int
}

// Begin starts a device sign-in without printing any of its fields.
func Begin(ctx context.Context, cl *client.Client, clientName string) (Started, error) {
	body, err := json.Marshal(map[string]string{"client_name": clientName})
	if err != nil {
		return Started{}, fmt.Errorf("encode sign-in request: %w", err)
	}
	resp, err := cl.Do(ctx, client.Request{Method: http.MethodPost, Path: startPath, Accept: "application/json",
		ContentType: "application/json", Body: body})
	if err != nil {
		return Started{}, err
	}
	var st startAnswer
	if err := json.Unmarshal(resp.Body, &st); err != nil || st.DeviceCode == "" || st.UserCode == "" {
		return Started{}, errors.New("the server's answer is not a sign-in start")
	}
	return Started{DeviceCode: st.DeviceCode, UserCode: st.UserCode, VerificationURL: st.VerificationURL,
		Interval: st.Interval, ExpiresIn: st.ExpiresIn}, nil
}

// Wait polls until approval, expiry, refusal, or cancellation. The returned token must be stored securely.
func Wait(ctx context.Context, cl *client.Client, st Started) (string, time.Time, error) {
	t, err := poll(ctx, cl, startAnswer{DeviceCode: st.DeviceCode, Interval: st.Interval, ExpiresIn: st.ExpiresIn})
	if err != nil {
		return "", time.Time{}, err
	}
	return t.Token, t.ExpiresAt, nil
}

// Revoke ends a device token on the server. An already-invalid token is treated as revoked.
func Revoke(ctx context.Context, cl *client.Client) (bool, error) {
	_, err := cl.Do(ctx, client.Request{Method: http.MethodPost, Path: revokePath, Accept: "application/json"})
	if err == nil {
		return true, nil
	}
	var ae *client.APIError
	if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
		return false, nil
	}
	return false, err
}

// Login is `selfcloud login --url ADDRESS [--profile NAME]`.
func Login(args []string, stdout, stderr io.Writer) int {
	set := conn.NewFlagSet("login")
	var g conn.Global
	g.Register(set)
	pos, err := conn.Parse(set, args, stdout)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitcode.OK
		}
		return output.Fail(stderr, g.JSON, err)
	}
	if len(pos) != 0 {
		return output.Fail(stderr, g.JSON, exitcode.Usagef("login takes no arguments"))
	}
	if g.URL == "" {
		return output.Fail(stderr, g.JSON, exitcode.Usagef("login needs --url, the server's address"))
	}
	name := g.Profile
	if name == "" {
		name = defaultProfile
	}
	if err := profile.ValidName(name); err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	store, err := openStore()
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	f, err := store.Load()
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	if _, ok := f.Profiles[name]; ok {
		return output.Fail(stderr, g.JSON, exitcode.Usagef("profile %s exists; remove it with profile rm first", profile.Shown(name)))
	}
	// The name is where the token is saved; the connection itself names no profile and sends no credential.
	g.Profile = ""
	c, err := anonymousConn(g, stderr)
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	ctx := context.Background()
	st, err := Begin(ctx, c.Client, "selfcloud command-line client on "+runtime.GOOS)
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	fmt.Fprintf(stderr, "To sign in, open this page in a browser: %s\nThen enter the code: %s\n", output.Clean(st.VerificationURL), output.Clean(st.UserCode))
	fmt.Fprintf(stderr, "Waiting for the approval; the code ends in %d minutes.\n", st.ExpiresIn/60)
	token, expiresAt, err := waitForApproval(ctx, c.Client, st)
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	kind, err := profile.KindOf(token)
	if err != nil || kind != profile.KindDevice {
		return output.Fail(stderr, g.JSON, errors.New("the server's token is not a device token"))
	}
	// The wait may have lasted minutes, and other commands may have changed the file since the early check. Reload under
	// the lock and change only this profile.
	var current string
	taken := false
	err = store.Update(func(f *profile.File) error {
		if _, ok := f.Profiles[name]; ok {
			taken = true
			return exitcode.Usagef("profile %s was created while you were signing in; it was left as it is", profile.Shown(name))
		}
		f.Profiles[name] = profile.Profile{URL: c.URL, Kind: kind, Token: token}
		if f.Current == "" {
			f.Current = name
		}
		current = f.Current
		return nil
	})
	if err != nil {
		if taken {
			err = endUnsavedToken(ctx, g, c, token, err)
		}
		return output.Fail(stderr, g.JSON, err)
	}
	if g.JSON {
		if err := output.JSON(stdout, map[string]any{"profile": name, "url": c.URL, "kind": kind,
			"expires_at": expiresAt.UTC().Format(time.RFC3339)}); err != nil {
			return output.Fail(stderr, g.JSON, err)
		}
		return exitcode.OK
	}
	if _, err := fmt.Fprintf(stdout, "signed in: profile %s (kind %s) until %s\n", name, kind,
		expiresAt.UTC().Format(time.RFC3339)); err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	nextSteps(stdout, name, current)
	return exitcode.OK
}

// endUnsavedToken revokes a device token that no profile holds, so it does not stay valid on the server. When that
// fails, the error says so and how to end the token by hand.
func endUnsavedToken(ctx context.Context, g conn.Global, c *conn.Conn, token string, cause error) error {
	cl, err := client.New(client.Options{BaseURL: c.URL, Credential: token, CAFile: g.CAFile,
		InsecureSkipVerify: g.InsecureSkipVerify, InsecureHTTP: g.InsecureHTTP, ConnectTimeout: g.ConnectTimeout,
		HeaderTimeout: g.HeaderTimeout, Timeout: g.Timeout})
	if err == nil {
		_, err = Revoke(ctx, cl)
	}
	if err != nil {
		return fmt.Errorf("%w; the new sign-in's token could not be ended and stays valid until it expires: "+
			"end it from your devices list in the web interface", cause)
	}
	return cause
}

// nextSteps prints the commands to try after a sign-in, aligned in one column. A profile that is not the current one
// is named on the two commands that read and write its folders.
func nextSteps(w io.Writer, name, current string) {
	steps := []struct{ command, description string }{
		{"selfcloud folder ls --mine", "the folders you can reach, with their ids"},
		{"selfcloud ls /", "what your own files hold"},
		{"selfcloud help", "every command"},
	}
	suffix := ""
	if current != name {
		suffix = " --profile " + name
	}
	width := 0
	for i := range steps {
		if i < 2 {
			steps[i].command += suffix
		}
		if len(steps[i].command) > width {
			width = len(steps[i].command)
		}
	}
	width += 2
	fmt.Fprintln(w, "Next:")
	for _, s := range steps {
		fmt.Fprintf(w, "  %-*s  %s\n", width, s.command, s.description)
	}
}

// poll asks until the sign-in is approved. authorization_pending means keep waiting; slow_down adds the step to the
// interval; expired_token, or the request's own end, means the sign-in is over, and the person must start again.
func poll(ctx context.Context, cl *client.Client, st startAnswer) (tokenAnswer, error) {
	interval := time.Duration(st.Interval) * time.Second
	if interval <= 0 {
		interval = slowDownStep
	}
	deadline := time.Now().Add(time.Duration(st.ExpiresIn) * time.Second)
	body, err := json.Marshal(map[string]string{"device_code": st.DeviceCode})
	if err != nil {
		return tokenAnswer{}, err
	}
	for {
		if err := sleep(ctx, interval); err != nil {
			return tokenAnswer{}, err
		}
		if time.Now().After(deadline) {
			return tokenAnswer{}, ended()
		}
		resp, err := cl.Do(ctx, client.Request{Method: http.MethodPost, Path: pollPath, Accept: "application/json",
			ContentType: "application/json", Body: body})
		if err == nil {
			var t tokenAnswer
			if json.Unmarshal(resp.Body, &t) != nil || t.Token == "" {
				return tokenAnswer{}, errors.New("the server's answer is not a token")
			}
			return t, nil
		}
		var ae *client.APIError
		if !errors.As(err, &ae) {
			return tokenAnswer{}, err
		}
		switch ae.Code {
		case "authorization_pending":
		case "slow_down":
			interval += slowDownStep
		case "expired_token":
			return tokenAnswer{}, ended()
		default:
			return tokenAnswer{}, err
		}
	}
}

// ended is the refusal of a sign-in that is over: it is an exit 3, and it names no code that could be a secret.
func ended() error {
	return &exitcode.Error{Exit: exitcode.Refused, Name: "expired_token",
		Message: "the sign-in has ended; run login again"}
}

// Logout is `selfcloud logout [--profile NAME]`. It ends the device token on the server and removes the profile. A token
// the server already refuses is removed too; a server that cannot be reached keeps the token, so logout can run again.
func Logout(args []string, stdout, stderr io.Writer) int {
	set := conn.NewFlagSet("logout")
	var g conn.Global
	g.Register(set)
	pos, err := conn.Parse(set, args, stdout)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitcode.OK
		}
		return output.Fail(stderr, g.JSON, err)
	}
	if len(pos) != 0 {
		return output.Fail(stderr, g.JSON, exitcode.Usagef("logout takes no arguments"))
	}
	c, err := profileConn(g)
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	// Only a device token is signed out here. An account key or an admin key is not a sign-in, and is not revoked by logout.
	if c.Kind != profile.KindDevice {
		return output.Fail(stderr, g.JSON, exitcode.Usagef("logout signs out a terminal sign-in (a device token); "+
			"the credential in use is not one, so nothing was changed"))
	}
	revoked, err := Revoke(context.Background(), c.Client)
	if err != nil {
		return output.Fail(stderr, g.JSON, fmt.Errorf("the server could not be asked to end the token; the token is kept, so logout can run again: %w", err))
	}
	name := c.Profile
	if name != "" {
		if err := removeProfile(name); err != nil {
			return output.Fail(stderr, g.JSON, err)
		}
	}
	if g.JSON {
		if err := output.JSON(stdout, map[string]any{"profile": name, "revoked": revoked}); err != nil {
			return output.Fail(stderr, g.JSON, err)
		}
		return exitcode.OK
	}
	msg := "signed out"
	if !revoked {
		msg = "signed out; the server had already ended the token"
	}
	if name != "" {
		msg += fmt.Sprintf(": profile %s removed", profile.Shown(name))
	}
	if _, err := fmt.Fprintln(stdout, msg); err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	return exitcode.OK
}

// removeProfile deletes the profile name from the profiles file, with its token. A profile that is already gone is not an error.
func removeProfile(name string) error {
	store, err := openStore()
	if err != nil {
		return err
	}
	return store.Update(func(f *profile.File) error {
		delete(f.Profiles, name)
		if f.Current == name {
			f.Current = ""
		}
		return nil
	})
}

// Whoami is `selfcloud whoami [--profile NAME]`. It reads GET /api/v1/folders, the folders the token reaches, and prints the
// profile, the address, the kind and the count. It never prints the token.
func Whoami(args []string, stdout, stderr io.Writer) int {
	set := conn.NewFlagSet("whoami")
	var g conn.Global
	g.Register(set)
	pos, err := conn.Parse(set, args, stdout)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitcode.OK
		}
		return output.Fail(stderr, g.JSON, err)
	}
	if len(pos) != 0 {
		return output.Fail(stderr, g.JSON, exitcode.Usagef("whoami takes no arguments"))
	}
	c, err := profileConn(g)
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	resp, err := c.Client.Do(context.Background(), client.Request{Method: "GET", Path: foldersURL, Accept: "application/json"})
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		return output.Fail(stderr, g.JSON, errors.New("the server's answer is not a folder list"))
	}
	name := c.Profile
	info, notFound, err := files.Whoami(context.Background(), c)
	if err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	if g.JSON {
		doc := map[string]any{"profile": name, "url": c.URL, "kind": c.Kind, "folders": len(list.Items)}
		if !notFound {
			doc["whoami"] = info
		}
		if err := output.JSON(stdout, doc); err != nil {
			return output.Fail(stderr, g.JSON, err)
		}
		return exitcode.OK
	}
	var pairs []output.KV
	if notFound {
		pairs = []output.KV{
			{Key: "profile", Value: name},
			{Key: "url", Value: c.URL},
			{Key: "kind", Value: c.Kind},
			{Key: "folders", Value: fmt.Sprint(len(list.Items))},
		}
	} else {
		pairs = append(pairs,
			output.KV{Key: "name", Value: progress.Sanitize(info.DisplayName())},
			output.KV{Key: "kind", Value: progress.Sanitize(info.Kind)})
		if info.Account != nil {
			pairs = append(pairs, output.KV{Key: "account", Value: progress.Sanitize(info.Account.Name)})
		}
		pairs = append(pairs,
			output.KV{Key: "profile", Value: progress.Sanitize(name)},
			output.KV{Key: "url", Value: progress.Sanitize(c.URL)},
			output.KV{Key: "folders", Value: fmt.Sprint(len(list.Items))})
	}
	if err := output.KeyValues(stdout, pairs); err != nil {
		return output.Fail(stderr, g.JSON, err)
	}
	return exitcode.OK
}

// anonymousConn is the connection a sign-in uses. It takes the address from the flags and sends no credential at all:
// neither SELFCLOUD_TOKEN nor a profile's key reaches the server, since a sign-in makes a new device rather than using a key
// (decision 125). A token file is refused, for the same reason.
func anonymousConn(g conn.Global, stderr io.Writer) (*conn.Conn, error) {
	if g.TokenFile != "" {
		return nil, exitcode.Usagef("login does not read a credential; remove --token-file")
	}
	if os.Getenv("SELFCLOUD_TOKEN") != "" {
		fmt.Fprintln(stderr, "selfcloud: SELFCLOUD_TOKEN is set; login ignores it")
	}
	u, err := client.ParseBaseURL(g.URL, g.InsecureHTTP)
	if err != nil {
		return nil, exitcode.Usagef("%s", err)
	}
	cl, err := client.New(client.Options{BaseURL: u.String(), CAFile: g.CAFile, InsecureSkipVerify: g.InsecureSkipVerify,
		InsecureHTTP: g.InsecureHTTP, ConnectTimeout: g.ConnectTimeout, HeaderTimeout: g.HeaderTimeout, Timeout: g.Timeout})
	if err != nil {
		return nil, err
	}
	return &conn.Conn{Client: cl, URL: u.String()}, nil
}

// profileConn is the connection of a command that works on a profile (logout, whoami). It uses the profile's own address and
// its own token, and no other: the environment's token and address are not read, and a --url that is not the profile's
// is refused before any request (decision 125).
func profileConn(g conn.Global) (*conn.Conn, error) {
	if g.TokenFile != "" {
		return nil, exitcode.Usagef("this command uses the profile's own token; remove --token-file")
	}
	store, err := openStore()
	if err != nil {
		return nil, err
	}
	f, err := store.Load()
	if err != nil {
		return nil, err
	}
	name := g.Profile
	if name == "" {
		name = f.Current
	}
	p, ok := f.Profiles[name]
	if name == "" || !ok {
		return nil, exitcode.NotFoundf("no profile to use; give --profile NAME, or sign in with login first")
	}
	if g.URL != "" {
		want, err1 := client.ParseBaseURL(p.URL, true)
		got, err2 := client.ParseBaseURL(g.URL, g.InsecureHTTP)
		if err1 != nil || err2 != nil || want.String() != got.String() {
			return nil, exitcode.Usagef("--url names another address than profile %s; run without --url", profile.Shown(name))
		}
	}
	cl, err := client.New(client.Options{BaseURL: p.URL, Credential: p.Token, CAFile: p.CAFile,
		InsecureSkipVerify: g.InsecureSkipVerify, InsecureHTTP: g.InsecureHTTP, ConnectTimeout: g.ConnectTimeout,
		HeaderTimeout: g.HeaderTimeout, Timeout: g.Timeout})
	if err != nil {
		return nil, err
	}
	return &conn.Conn{Client: cl, URL: p.URL, Profile: name, Kind: p.Kind}, nil
}

// openStore opens the profiles file in its directory.
func openStore() (*profile.Store, error) {
	dir, err := profile.DefaultDir()
	if err != nil {
		return nil, err
	}
	return profile.Open(dir), nil
}
