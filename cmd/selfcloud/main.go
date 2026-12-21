// SPDX-License-Identifier: AGPL-3.0-or-later

// Command selfcloud is a self-hosted drive server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/shukiv/selfcloud/internal/api"
	"github.com/shukiv/selfcloud/internal/cli/shell"
	"github.com/shukiv/selfcloud/internal/cli/tui"
	"github.com/shukiv/selfcloud/internal/cli/update"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/fsutil"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
	"github.com/shukiv/selfcloud/internal/thumb"
	"github.com/shukiv/selfcloud/internal/version"
)

const usage = `Usage: selfcloud <command> [arguments]

Start here:
  shell                   a prompt for browsing and moving files
                          (selfcloud alone at a terminal opens it)
  tui                     two-pane browser for this computer and the drive
  login --url ADDRESS     sign this terminal in (you confirm it in the browser)
  folder ls --mine        the folders you can reach, with their ids
  ls /                    what your own files hold (--folder FOLDER for another)

Files (your sign-in or an account key):
  ls, stat                list a directory; show one file or directory
  put, get                upload a file; download a file (-r: a whole directory)
  mkdir, touch            make a directory; make an empty file
  mv, cp                  move or rename; copy
  rm, trash               move to the trash; list, restore or empty the trash
  edit                    open a text file in your editor; it is saved back
  mount, umount           mount FUSE drive (writable by default); unmount
  zip                     pack several items into one zip to download
  version ls|get|restore|rm   a file's earlier versions
  upload                  uploads you can resume (ls, cancel)
  shortcut                add a shortcut to a file or directory
  thumbnail, export       a file's preview picture; a document in another format
  doc new, template ls    start a new document; the templates to start from

Find (your sign-in or an account key):
  search                  search names and contents
  changes                 what changed in a folder since last time
  activity, comment       a file's history; its comments
  label show|set|clear    a file's label values
  tag                     an audio file's tags

Yours (your sign-in only):
  recent, starred         recently changed; starred (mark with star, unstar)
  shared                  what other people shared with you
  folder hide|show-again  take a team space off your list; put it back
  import show|items|pause   your imports (start them in the browser)
  job show                a background job you started

Sharing and account management (an account key; a terminal sign-in can't,
not even an owner's, so use the browser for these):
  share, link, access     who has access; links; requests for access
  people find             find people and groups to share with
  unlock                  break a file's editing lock
  folder                  team spaces: create, show, rename, rm, settings
  user, group             people and groups
  account                 usage, audit log, quota warning, details
  storage, sharing        the account's storage and sharing rules
  label field             the account's label fields
  embed                   the sites that may show the drive in a frame
  webhook                 calls to another service (an account key only)
  import archive set      allow or stop archive imports for the account
  template folder         the account's templates folder

Installation admins (an admin key):
  settings                the server's settings, logo and icons
  admin ls|add|rm         installation admins
  account create|ls|rm    accounts; account key: their keys

Connection:
  logout, whoami          sign out; who this terminal is signed in as
  profile                 saved servers and sign-ins (add, use, ls, rm)
  info, api spec          the server's description; its API document
  version                 this program's version
  update                  get this program from the server again
  release verify DIR      check a signed client or desktop release set
                          (keys built in, or --keys FILE; --desktop X.Y.Z)

On the server's own machine (with -config FILE):
  serve, migrate          run the server; apply database migrations
  healthcheck             exit 0 when the local server is ready
  fsck, backup            check files against the database; snapshot it
  admin ...               create admin keys and accounts (selfcloud admin help)

More:
  selfcloud help COMMAND      every form of a command, e.g. selfcloud help share
  selfcloud COMMAND ... -h    a command's flags
`

var (
	bothTerminals = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	}
	runShell = shell.Run
)

func main() {
	args := os.Args[1:]
	finish := update.StartNotice(args, os.Stdout, os.Stderr, isRemoteCommand(args))
	code := run(args, os.Stdout, os.Stderr)
	finish()
	os.Exit(code)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		if bothTerminals() {
			return runShell(nil, stdout, stderr)
		}
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "shell":
		return shell.Run(args[1:], stdout, stderr)
	case "tui":
		return tui.Run(args[1:], stdout, stderr)
	case "serve":
		return serve(args[1:], stdout, stderr)
	case "migrate":
		return migrate(args[1:], stdout, stderr)
	case "admin":
		if len(args) > 1 {
			switch args[1] {
			case "ls", "add", "rm":
				if code, ok := remote(args, stdout, stderr); ok {
					return code
				}
			}
		}
		return admin(args[1:], stdout, stderr)
	case "healthcheck":
		return healthcheck(args[1:], stderr)
	case "fsck":
		return fsckCommand(args[1:], stdout, stderr)
	case "backup":
		return backupCommand(args[1:], stdout, stderr)
	case "mount":
		return mountCommand(args[1:], stdout, stderr)
	case "umount":
		return umountCommand(args[1:], stdout, stderr)
	case "release":
		return releaseCommand(args[1:], stdout, stderr)
	case "info", "api", "profile", "login", "logout", "whoami",
		"ls", "stat", "mkdir", "touch", "mv", "cp", "rm", "trash", "shortcut", "unlock", "put", "get", "edit", "upload", "settings",
		"folder", "group", "user", "share", "link", "access", "shared", "webhook", "import", "job", "zip",
		"account", "storage", "label", "sharing", "embed",
		"star", "unstar", "starred", "recent", "changes", "comment", "activity", "search", "people", "tag", "doc", "template", "thumbnail", "export",
		"update":
		if code, ok := remote(args, stdout, stderr); ok {
			return code
		}
		words := args[0]
		if len(args) > 1 {
			words += " " + args[1]
		}
		fmt.Fprintf(stderr, "selfcloud: %s: no such command. Run selfcloud help %s for its forms.\n",
			sanitizeCommandWord(words), sanitizeCommandWord(args[0]))
		return 2
	case "thumb":
		// The decoder's child process (internal/thumb). It is started by the server, with limits, and reads no config.
		return thumb.Child(args[1:], os.Stdin, stdout, stderr)
	case "thumb-exec":
		return thumb.Trampoline(args[1:])
	case "version", "-version", "--version":
		if len(args) > 1 && args[0] == "version" {
			if code, ok := remote(args, stdout, stderr); ok {
				return code
			}
		}
		fmt.Fprintln(stdout, version.String())
		return 0
	case "help", "-h", "-help", "--help":
		if args[0] == "help" && len(args) > 1 {
			return helpCommand(args[1], stdout, stderr)
		}
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "selfcloud: %s: no such command. Run selfcloud help for the list.\n",
		sanitizeCommandWord(args[0]))
	return 2
}

// loadConfig parses the command's flags (-config, plus any that setup adds), checks that
// exactly nargs positional arguments follow, and loads the configuration. It reports errors
// itself; when cfg is nil the caller exits with code.
func loadConfig(name string, args []string, stderr io.Writer, nargs int, setup func(*flag.FlagSet)) (
	cfg *config.Config, rest []string, code int) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", os.Getenv("SELFCLOUD_CONFIG"), "configuration `file` (YAML)")
	if setup != nil {
		setup(fs)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil, 0
		}
		return nil, nil, 2
	}
	if fs.NArg() != nargs {
		fmt.Fprintf(stderr, "selfcloud %s: expected %d argument(s), got %d\n", name, nargs, fs.NArg())
		return nil, nil, 2
	}
	cfg, err := config.Load(*path, os.LookupEnv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return nil, nil, 2
	}
	return cfg, fs.Args(), 0
}

func newLogger(c config.LogConfig, w io.Writer) *slog.Logger {
	var level slog.Level
	_ = level.UnmarshalText([]byte(c.Level)) // validated by config.Load
	opts := &slog.HandlerOptions{Level: level}
	if c.Format == "text" {
		return slog.New(slog.NewTextHandler(w, opts))
	}
	return slog.New(slog.NewJSONHandler(w, opts))
}

func openStore(ctx context.Context, cfg *config.Config, log *slog.Logger) (*store.Store, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	if info, err := fsutil.Type(cfg.DataDir); err == nil && info.Network {
		log.Warn("the data directory is on a network file system; uploads will be slower and "+
			"less safe than on a local disk", "dir", cfg.DataDir, "fs", info.Name)
	}
	st, err := store.Open(ctx, store.Options{
		Path:           cfg.Store.Path,
		AllowNetworkFS: cfg.Store.AllowNetworkFS,
		Logger:         log,
	})
	if err != nil {
		return nil, err
	}
	// The settings an admin stored through the settings API apply to every command as they do to the server (decision
	// 139), so an admin command that makes a link gives it the lifetime the settings say. A row that cannot apply is
	// skipped and logged; the config file wins over it.
	rows, err := st.Settings(ctx)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("settings: %w", err)
	}
	cfg.ApplyStored(rows, func(key, reason string) {
		log.Warn("a stored setting is not applied", "key", key, "reason", reason)
	})
	return st, nil
}

// newMailer returns the SMTP sender for the configuration, or nil when mail is not configured. The
// password is read from its file here, so a missing file stops the server at start.
func newMailer(c config.MailConfig) (mail.Sender, error) {
	if !c.Configured() {
		return nil, nil
	}
	pw, err := mail.ReadSecretFile(c.SMTPPasswordFile)
	if err != nil {
		return nil, fmt.Errorf("mail.smtp_password_file: %w", err)
	}
	smtp, err := mail.NewSMTP(mail.SMTPConfig{Host: c.SMTPHost, Port: c.SMTPPort, Username: c.SMTPUsername,
		Password: pw, TLS: c.SMTPTLS, From: c.From})
	if err != nil {
		return nil, err
	}
	return smtp, nil
}

func serve(args []string, stdout, stderr io.Writer) int {
	cfg, _, code := loadConfig("serve", args, stderr, 0, nil)
	if cfg == nil {
		return code
	}
	log := newLogger(cfg.Log, stdout)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Info("starting selfcloud", "version", version.Version)
	st, err := openStore(ctx, cfg, log)
	if err != nil {
		log.Error("cannot open the database", "error", err)
		return 1
	}
	defer st.Close()
	if cfg.AdminKeyFile != "" {
		if err := bootstrapAdminKey(ctx, st, cfg.AdminKeyFile, log); err != nil {
			log.Error("cannot load admin_key_file", "error", err)
			return 1
		}
	}

	mailer, err := newMailer(cfg.Mail)
	if err != nil {
		log.Error("cannot configure mail", "error", err)
		return 1
	}
	srv, err := api.New(api.Options{Config: cfg, Logger: log, Store: st, Mailer: mailer})
	if err != nil {
		log.Error("cannot start", "error", err)
		return 1
	}
	if err := srv.Run(ctx); err != nil {
		log.Error("server failed", "error", err)
		return 1
	}
	log.Info("stopped")
	return 0
}

func migrate(args []string, stdout, stderr io.Writer) int {
	cfg, _, code := loadConfig("migrate", args, stderr, 0, nil)
	if cfg == nil {
		return code
	}
	log := newLogger(cfg.Log, stderr)
	ctx := context.Background()
	st, err := openStore(ctx, cfg, log)
	if err != nil {
		fmt.Fprintln(stderr, "selfcloud migrate:", err)
		return 1
	}
	defer st.Close()
	v, err := st.SchemaVersion(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "selfcloud migrate:", err)
		return 1
	}
	fmt.Fprintf(stdout, "database schema is at version %d\n", v)
	return 0
}

// healthcheck asks the server on this host whether it is ready.
func healthcheck(args []string, stderr io.Writer) int {
	cfg, _, code := loadConfig("healthcheck", args, stderr, 0, nil)
	if cfg == nil {
		return code
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		fmt.Fprintln(stderr, "selfcloud healthcheck: listen:", err)
		return 1
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/readyz")
	if err != nil {
		fmt.Fprintln(stderr, "selfcloud healthcheck:", err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "selfcloud healthcheck:", resp.Status)
		return 1
	}
	return 0
}
