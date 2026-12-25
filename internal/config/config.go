// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads Selfcloud's configuration from defaults, an optional YAML file and
// environment variables, in that order of precedence (environment wins). A setting that neither the
// file nor the environment writes may be set in the settings table, through the settings API; see
// settings.go.
//
// Every setting has an environment variable named SELFCLOUD_ followed by its YAML path in upper
// case, joined by underscores: upload.max_chunk_size is SELFCLOUD_UPLOAD_MAX_CHUNK_SIZE. Lists
// are comma-separated.
package config

import (
	"bytes"
	"encoding"
	"errors"
	"fmt"
	"io"
	netmail "net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/shukiv/selfcloud/internal/thumb"
)

// EnvPrefix starts every environment variable name.
const EnvPrefix = "SELFCLOUD"

// Config is the whole configuration.
type Config struct {
	// Listen is the address the server listens on, e.g. ":8080".
	Listen string `yaml:"listen"`
	// MetricsListen, when set, serves /metrics on its own address instead of Listen.
	MetricsListen string `yaml:"metrics_listen"`
	// MetricsOnMain serves /metrics on the main listener. It is off by default, since /metrics shows storage totals,
	// route counts and the webhook queue to anyone who can reach the listener (sec1, decision 84). It has no effect
	// when metrics_listen is set, which serves /metrics on its own address.
	MetricsOnMain bool `yaml:"metrics_on_main"`
	// PublicURL is the address clients reach this server at. Links, upload locations and
	// emails are built from it.
	PublicURL string `yaml:"public_url"`
	// ContentURL optionally serves file contents from a separate origin.
	ContentURL string `yaml:"content_url"`
	// DataDir holds the metadata database (by default) and all file contents.
	DataDir string `yaml:"data_dir"`
	// TrustedProxies lists the addresses or CIDRs of proxies whose ClientIPHeader is believed.
	TrustedProxies []string `yaml:"trusted_proxies"`
	// ClientIPHeader carries the client address when the peer is a trusted proxy:
	// "X-Forwarded-For", or a single-address header such as "CF-Connecting-IP".
	ClientIPHeader string `yaml:"client_ip_header"`
	// ShutdownTimeout is how long in-flight requests get to finish on shutdown.
	ShutdownTimeout Duration `yaml:"shutdown_timeout"`
	// AdminKeyFile names a file holding an installation admin key (from `selfcloud admin
	// generate-key`). On start the key is added if it is not known yet, so automated
	// deployments can provision the first admin key as a secret.
	AdminKeyFile string `yaml:"admin_key_file"`

	Log         LogConfig         `yaml:"log"`
	Store       StoreConfig       `yaml:"store"`
	Storage     StorageConfig     `yaml:"storage"`
	Blobs       BlobsConfig       `yaml:"blobs"`
	Derived     DerivedConfig     `yaml:"derived"`
	Zip         ZipConfig         `yaml:"zip"`
	Search      SearchConfig      `yaml:"search"`
	Copy        CopyConfig        `yaml:"copy"`
	Imports     ImportsConfig     `yaml:"imports"`
	Bundle      BundleConfig      `yaml:"bundle"`
	Sharing     SharingConfig     `yaml:"sharing"`
	Trash       TrashConfig       `yaml:"trash"`
	Audit       AuditConfig       `yaml:"audit"`
	Changes     ChangesConfig     `yaml:"changes"`
	Versions    VersionsConfig    `yaml:"versions"`
	Upload      UploadConfig      `yaml:"upload"`
	Links       LinksConfig       `yaml:"links"`
	Tokens      TokensConfig      `yaml:"tokens"`
	CLI         CLIConfig         `yaml:"cli"`
	Desktop     DesktopConfig     `yaml:"desktop"`
	Dav         DavConfig         `yaml:"dav"`
	Opds        OpdsConfig        `yaml:"opds"`
	Offline     OfflineConfig     `yaml:"offline"`
	Webhooks    WebhooksConfig    `yaml:"webhooks"`
	AlbumCovers AlbumCoversConfig `yaml:"album_covers"`
	Media       MediaConfig       `yaml:"media"`
	CORS        CORSConfig        `yaml:"cors"`
	Embed       EmbedConfig       `yaml:"embed"`
	UI          UIConfig          `yaml:"ui"`
	Office      OfficeConfig      `yaml:"office"`
	Users       UsersConfig       `yaml:"users"`
	Sessions    SessionsConfig    `yaml:"sessions"`
	Download    DownloadConfig    `yaml:"download"`
	Admin       AdminConfig       `yaml:"admin"`
	Mail        MailConfig        `yaml:"mail"`
	RateLimit   RateLimitConfig   `yaml:"rate_limit"`

	// BrowserDecoder is the in-browser decoder for videos the browser cannot play (decision 269).
	BrowserDecoder BrowserDecoderConfig `yaml:"browser_decoder"`

	// present names the keys the file or the environment writes, by YAML path, with where each comes from. Such a key is
	// locked against the settings API (decision 139). Load records it; Defaults leaves it empty, so nothing is locked.
	present map[string]Source
	// stored holds the settings table's values this configuration applies, by YAML path, as their stored text.
	stored map[string]string
	// applied is true once ApplyStored has run on this configuration, so a server given it does not apply the table
	// again.
	applied bool
}

// UsersConfig controls users, verification and password reset.
type UsersConfig struct {
	// VerificationTTL is how long a verification link works.
	VerificationTTL Duration `yaml:"verification_ttl"`
	// ResetTTL is how long a password-reset link works.
	ResetTTL Duration `yaml:"reset_ttl"`
	// VerifyURLTemplate builds the verification link. {public_url} and {token} are replaced;
	// the token is URL-escaped and sits in the fragment, so it stays out of server logs.
	VerifyURLTemplate string `yaml:"verify_url_template"`
	// ProveURLTemplate builds the link that proves control of an address (decision 187), with the same
	// placeholders. The token sits in the fragment, as the verification link's does.
	ProveURLTemplate string `yaml:"prove_url_template"`
	// ResetURLTemplate builds the password-reset link, with the same placeholders.
	ResetURLTemplate string `yaml:"reset_url_template"`
	// EmailChangeURLTemplate builds the link that confirms a new address (decision 89), with the same placeholders.
	EmailChangeURLTemplate string `yaml:"email_change_url_template"`
	// SignInLinkTTL is how long a sign-in link works. At most 10 minutes.
	SignInLinkTTL Duration `yaml:"sign_in_link_ttl"`
	// SignInURLTemplate builds the sign-in link, with {public_url} and {token} replaced. The token
	// goes in the fragment, so it never reaches a server log or a Referer.
	SignInURLTemplate string `yaml:"sign_in_url_template"`
	// DeviceConfirmTTL is how long the link that confirms a new browser works, after the email's sign-in cap is spent
	// (sec2, decision 86). At most 30 minutes.
	DeviceConfirmTTL Duration `yaml:"device_confirm_ttl"`
	// DeviceConfirmURLTemplate builds that confirmation link, with {public_url} and {token} replaced. The token goes in
	// the fragment, as the other links' do.
	DeviceConfirmURLTemplate string `yaml:"device_confirm_url_template"`
	ExternalSignInURL        string `yaml:"external_sign_in_url"`
	ExternalSignedOutURL     string `yaml:"external_signed_out_url"`
	PasswordSignIn           bool   `yaml:"password_sign_in"`
}

// AdminConfig controls what an installation admin may do to tenant users (decision 41).
type AdminConfig struct {
	// TenantAccess turns on three ways for an installation admin to get into a tenant user's account:
	// a one-time password-reset link shown to the admin, a password the admin types (the user must
	// change it at the next sign-in), and sign-in-as (the admin uses the user's session, for an hour).
	// Off by default. It does not turn off the reset email, which reaches the user. An admin can
	// already reach a tenant's files by creating an audited account key, whatever this is set to.
	TenantAccess bool `yaml:"tenant_access"`
}

// DownloadConfig bounds how long a download may take to be read (sec1, decision 84). A download's write deadline is
// timeout plus its bytes divided by min_rate, set once before the copy, so a reader that stops is cut off and a reader
// that keeps up at min_rate is not.
type DownloadConfig struct {
	// Timeout is the base time a download may take, whatever its size.
	Timeout Duration `yaml:"timeout"`
	// MinRate is the slowest rate, in bytes a second, at which a reader is expected to take a download.
	MinRate ByteSize `yaml:"min_rate"`
}

// SessionsConfig controls web sessions.
type SessionsConfig struct {
	// IdleTimeout ends a session that has not been used for this long.
	IdleTimeout Duration `yaml:"idle_timeout"`
	// MaxAge ends a session this long after it began, however busy it is.
	MaxAge Duration `yaml:"max_age"`
	// ShortIdleTimeout ends a session the browser did not keep ("Keep me signed in" unticked) after this long unused.
	// Zero means unset: ShortIdle then gives the shorter of 12 hours and IdleTimeout.
	ShortIdleTimeout Duration `yaml:"short_idle_timeout"`
	// DeviceCookieLifetime is how long the device cookie a successful sign-in or password reset sets lasts. A
	// sign-in from a device with a valid cookie is not refused by the email's failed-sign-in cap (sec1, decision 84).
	DeviceCookieLifetime Duration `yaml:"device_cookie_lifetime"`
	// AdminIdleTimeout and AdminMaxAge are the idle timeout and the maximum age of an installation admin's session, which
	// are shorter than a user's by default (sec1, decision 84). A session of an admin ends at the shorter of these and
	// the user limits above.
	AdminIdleTimeout Duration `yaml:"admin_idle_timeout"`
	AdminMaxAge      Duration `yaml:"admin_max_age"`
}

// defaultShortIdle is the longest a session the browser did not keep may go unused, when the setting is unset.
const defaultShortIdle = Duration(12 * time.Hour)

// ShortIdle is the effective sessions.short_idle_timeout. Every reader uses this one value: the setting when it is
// set, else the shorter of 12 hours and sessions.idle_timeout, so an installation with a shorter idle timeout starts
// (decision 75).
func (c SessionsConfig) ShortIdle() Duration {
	if c.ShortIdleTimeout > 0 {
		return c.ShortIdleTimeout
	}
	if c.IdleTimeout > 0 && c.IdleTimeout < defaultShortIdle {
		return c.IdleTimeout
	}
	return defaultShortIdle
}

// MailConfig controls outgoing mail. Mail is configured when smtp_host and from are set.
type MailConfig struct {
	SMTPHost string `yaml:"smtp_host"`
	SMTPPort int    `yaml:"smtp_port"`
	// SMTPUsername and SMTPPasswordFile authenticate to the SMTP server. The password is read
	// from the file, never from the configuration, so it stays out of YAML and the environment.
	SMTPUsername     string `yaml:"smtp_username"`
	SMTPPasswordFile string `yaml:"smtp_password_file"`
	// SMTPTLS is starttls (the default), tls (implicit TLS, usually port 465) or none.
	SMTPTLS string `yaml:"smtp_tls"`
	// From is the sender address, optionally with a name: "Drive <drive@example.com>".
	From string `yaml:"from"`
	// TemplatesDir optionally overrides the built-in mail templates. Its files are named like
	// the built-in ones, for example verify.en.txt.
	TemplatesDir string `yaml:"templates_dir"`
}

// Configured reports whether outgoing mail is set up.
func (m MailConfig) Configured() bool { return m.SMTPHost != "" && m.From != "" }

// RateLimitConfig limits attempts at sign-in, verification and password reset.
type RateLimitConfig struct {
	// PerIPPerMinute limits each client address. Verification and reset are limited only this way.
	PerIPPerMinute int `yaml:"per_ip_per_minute"`
	// PerEmailPerMinute limits each email address at sign-in and password-reset requests, per client
	// address: one address's tries never use up another address's budget (sec1). Failed sign-ins to an
	// email from all addresses together are capped at 30 an hour, a fixed limit.
	PerEmailPerMinute int `yaml:"per_email_per_minute"`
	// CappedPerEmailPerHour limits the password checks made for one email from one client address, while the email's cap
	// on failed sign-ins is spent (sec2, decision 86, per address). Past it, an attempt is
	// answered without a password check and sends no mail. At least 1.
	CappedPerEmailPerHour int `yaml:"capped_per_email_per_hour"`
	// CappedEmailPerHour is the ceiling on password checks for one email from all addresses together, while its cap on
	// failed sign-ins is spent. It bounds the hashing an attacker with many addresses can make, and it is the
	// price of the per-address budget: an attacker with enough addresses spends it and blocks the real user's mail for
	// the hour. The device cookie still works meanwhile. At least 1.
	CappedEmailPerHour int `yaml:"capped_email_per_hour"`
}

// LogConfig controls logging.
type LogConfig struct {
	Level  string `yaml:"level"`  // debug, info, warn, error
	Format string `yaml:"format"` // json, text
}

// StoreConfig controls the metadata database.
type StoreConfig struct {
	Driver string `yaml:"driver"` // sqlite
	// Path is the SQLite file; empty means <data_dir>/selfcloud.db.
	Path string `yaml:"path"`
	// AllowNetworkFS lets the database sit on NFS, SMB or FUSE. Unsafe; for experts only.
	AllowNetworkFS bool `yaml:"allow_network_fs"`
}

// StorageConfig controls file storage.
type StorageConfig struct {
	// MinFree is the free disk below which the server reports not ready.
	MinFree ByteSize `yaml:"min_free"`
}

// CopyConfig controls copying folders.
// ZipConfig is the stored zip download (design section 14, slice s2, decision 35). A zip is made as a job and kept
// for TTL. The limits are checked before the first byte is written.
type ZipConfig struct {
	// MaxEntries is the most entries (files and folders) one zip may hold. The default, 100,000, is a placeholder: the
	// owner's figure for a typical folder is not known.
	MaxEntries int `yaml:"max_entries"`
	// MaxBytes is the most bytes of files one zip may hold, counted on the tree as it was read. Larger zips are refused.
	MaxBytes ByteSize `yaml:"max_bytes"`
	// MaxDisk is the disk for all stored zips together: the ready ones and the bytes the unfinished ones reserve.
	// A zip that would pass it is refused before it writes anything. It is separate from derived.max_bytes, so
	// thumbnails are never evicted for a zip.
	MaxDisk ByteSize `yaml:"max_disk"`
	// MaxDiskPerAccount is the share of MaxDisk one account's zips may hold, ready and reserved together, so one
	// account cannot use the whole budget and starve the others. It is enforced in the same write as MaxDisk.
	MaxDiskPerAccount ByteSize `yaml:"max_disk_per_account"`
	// TTL is how long a finished zip is kept. The sweep removes it after that.
	TTL Duration `yaml:"ttl"`
	// MaxPerPrincipal is how many unfinished zips one caller may have at once.
	MaxPerPrincipal int `yaml:"max_per_principal"`
	// MaxPerAccount is how many unfinished zips an account may have at once, across its callers.
	MaxPerAccount int `yaml:"max_per_account"`
	// MaxUnfinished is how many unfinished zips the installation may have at once. Each one holds its open file and
	// its entry list in memory until it finishes, so this bounds the memory.
	MaxUnfinished int `yaml:"max_unfinished"`
	// VisitorMaxPerAccount is how many live zips (pending, or ready and not expired) the visitors of one account's
	// links may have at once, counted apart from the signed-in callers' MaxPerAccount so a busy link cannot spend a
	// member's budget (decision 192).
	VisitorMaxPerAccount int `yaml:"visitor_max_per_account"`
	// VisitorMaxBytes is the most bytes of files a link visitor's zip may hold. It is the visitor's own cap, refused
	// as MaxBytes is, and a visitor's zip also keeps to half the disk budgets a signed-in caller may use in full.
	VisitorMaxBytes ByteSize `yaml:"visitor_max_bytes"`
}

// validateZip checks the zip block.
func validateZip(z ZipConfig, bad func(string, ...any)) {
	if z.MaxEntries < 1 || z.MaxEntries > 1_000_000 {
		bad("zip.max_entries must be between 1 and 1,000,000")
	}
	if z.MaxBytes <= 0 || z.MaxDisk < z.MaxBytes {
		bad("zip.max_bytes must be positive, and zip.max_disk must be at least zip.max_bytes")
	}
	if z.MaxDiskPerAccount <= 0 || z.MaxDiskPerAccount > z.MaxDisk {
		bad("zip.max_disk_per_account must be positive and at most zip.max_disk")
	}
	if z.TTL < Duration(time.Minute) {
		bad("zip.ttl must be at least one minute")
	}
	if z.MaxPerPrincipal < 1 || z.MaxPerAccount < z.MaxPerPrincipal || z.MaxUnfinished < z.MaxPerAccount {
		bad("zip.max_per_principal, zip.max_per_account and zip.max_unfinished must be 1 or more, each at least the one before")
	}
	if z.VisitorMaxPerAccount < 1 {
		bad("zip.visitor_max_per_account must be 1 or more")
	}
	if z.VisitorMaxBytes <= 0 {
		bad("zip.visitor_max_bytes must be positive")
	}
}

type CopyConfig struct {
	// MaxNodes is the most nodes one copy may make. Larger copies are refused with too_large. The default, 50,000, is
	// the largest measured size (20,000, 50,000, 100,000) whose longest write of a chunked copy is at most 5 s, worst of
	// three runs on the measured machine: 1.6 s at 50,000 and 7.9 s at 100,000 (design.md decision 34, section 8). The
	// copy's batches are bounded separately. A higher value makes the publish hold the writer longer: other writers
	// wait, and one that waits past busy_timeout fails with SQLITE_BUSY. Raise it only with that cost in mind.
	MaxNodes int `yaml:"max_nodes"`
}

// SharingConfig controls how sharing works.
type SharingConfig struct {
	// MaxExpiry is the longest a permission may run from the moment it is set: a permission's
	// expires_at may be at most this far ahead. Zero means no cap.
	MaxExpiry Duration `yaml:"max_expiry"`
}

// TrashConfig controls the trash: deleted items wait here before they are purged.
type TrashConfig struct {
	// Retention is how long a deleted item stays in the trash. The retention sweep purges it after that,
	// and the listing shows that time as purge_at. It must be positive.
	Retention Duration `yaml:"retention"`
}

// AuditConfig controls the audit log (decision 48). Deleting an account deletes its entries; this setting is the
// retention of the rest.
type AuditConfig struct {
	// RetentionDays is how many days an audit entry is kept, installation-wide entries included. Older entries are
	// deleted by the sweep, for good. Zero keeps every entry for ever. An operator with legal retention duties must set
	// this period to what the law requires.
	RetentionDays int `yaml:"retention_days"`
}

// ChangesConfig controls the changes feed (slice cf1, decision 235): the journal a client reads to learn what changed
// in a space since a token, and the long polls that wait for the next change.
type ChangesConfig struct {
	// Retention is how long a journal row is kept. The sweep removes rows older than this, and rows whose account is
	// gone, and raises the mark a cursor below which is refused with gone. It may not be shorter than an hour.
	Retention Duration `yaml:"retention"`
	// MaxWaiters is the most long polls the server holds at once across all callers. A wait beyond it answers at once.
	// Zero answers every wait at once. A caller holds at most four waits of its own regardless.
	MaxWaiters int `yaml:"max_waiters"`
}

// DerivedDir is the directory the derived files are kept in: derived.dir, or data_dir/derived when that is empty. The
// server and selfcloud fsck both use it, so they cannot disagree about where the files are.
func (c *Config) DerivedDir() string {
	if c.Derived.Dir != "" {
		return c.Derived.Dir
	}
	return filepath.Join(c.DataDir, "derived")
}

// DerivedConfig controls the files made from file contents, such as thumbnails (design section 14, slice s1).
// They are kept apart from the blobs, have their own budget, and do not count toward any quota.
type DerivedConfig struct {
	// FFmpeg and FFprobe are absolute executable paths; empty resolves them from PATH, then /usr/local/bin.
	FFmpeg  string `yaml:"ffmpeg"`
	FFprobe string `yaml:"ffprobe"`
	// VideoMemoryBytes and VideoCPUSeconds bound each ffmpeg process.
	VideoMemoryBytes ByteSize `yaml:"video_memory_bytes"`
	VideoCPUSeconds  int      `yaml:"video_cpu_seconds"`
	// VideoMaxSourceBytes is the largest video or WebP/HEIC source thumbnailing accepts.
	VideoMaxSourceBytes ByteSize `yaml:"video_max_source_bytes"`
	// VideoThumbnails is the live admin switch for ffmpeg thumbnails.
	VideoThumbnails bool `yaml:"video_thumbnails"`
	// Dir holds the derived files. Empty means data_dir/derived.
	Dir string `yaml:"dir"`
	// MaxBytes is the budget for the derived files of all accounts together. Past it, the least recently
	// used files are removed.
	MaxBytes ByteSize `yaml:"max_bytes"`
	// ThumbSizes are the longer edges, in pixels, that thumbnails are made at. The smallest is the size
	// has_thumbnail refers to, and the size a thumbnail request takes by default.
	ThumbSizes []int `yaml:"thumb_sizes"`
	// MaxSourceBytes is the largest source a thumbnail is made from.
	MaxSourceBytes ByteSize `yaml:"max_source_bytes"`
	// AudioMaxSourceBytes is the largest audio file whose cover and tags are read (decision 56). The reader takes the head and
	// the tail of the file, not all of it, so this limit is the size of a file that is read at all, and it is far larger than
	// an image's.
	AudioMaxSourceBytes ByteSize `yaml:"audio_max_source_bytes"`
	// MaxPixels is the most pixels a source image may have. The header is read first, so a larger image is
	// refused before any of its pixels are allocated.
	MaxPixels int64 `yaml:"max_pixels"`
	// Timeout is how long one decode may take.
	Timeout Duration `yaml:"timeout"`
	// Workers is how many decodes run at once. Each runs in a child process.
	Workers int `yaml:"workers"`
	// Queue is how many thumbnails may wait for a worker. A request past it is refused with a retry-later.
	Queue int `yaml:"queue"`
	// MemoryBytes is how much memory one decode may map beyond what the runtime holds at start (the child's
	// address-space limit). It must hold the pixels of max_pixels: see validateDerived.
	MemoryBytes ByteSize `yaml:"memory"`
	// CPUSeconds is the CPU time one decode may use.
	CPUSeconds int `yaml:"cpu_seconds"`
	// ConvertWorkers is how many conversions run at once through Collabora (design decision 37). It is separate from
	// Workers: a conversion waits on the network, not the CPU. It needs office.enabled.
	ConvertWorkers int `yaml:"convert_workers"`
	// ConvertQueue is how many conversions may wait, over all accounts. A request past it is refused with a retry-later.
	ConvertQueue int `yaml:"convert_queue"`
	// ConvertAccountQueue is how many of those places one account may hold, so one account cannot fill the queue (decision 37).
	ConvertAccountQueue int `yaml:"convert_account_queue"`
	// MaxConvertBytes is the largest file one conversion may return. A larger answer fails the conversion.
	MaxConvertBytes ByteSize `yaml:"max_convert_bytes"`
}

// MediaConfig controls optional media features that can be changed while the server runs.
type MediaConfig struct {
	Chromecast     bool `yaml:"chromecast"`
	EmbeddedTracks bool `yaml:"embedded_tracks"`
	LibraryScan    bool `yaml:"library_scan"`
}

// SearchConfig controls search by name and label values (design section 9, slice q, decision 40). Off, the route answers
// not_found; the index is still kept, so turning it back on needs no backfill.
type SearchConfig struct {
	Enabled bool `yaml:"enabled"`
	// MaxQueryBytes is the longest q, in bytes.
	MaxQueryBytes int `yaml:"max_query_bytes"`
	// MaxTerms is the most terms one q may have.
	MaxTerms int `yaml:"max_terms"`
	// Timeout is the longest one request may take.
	Timeout Duration `yaml:"timeout"`
	// RatePerMinute is the searches one caller may start a minute.
	RatePerMinute int `yaml:"rate_per_minute"`
	// FullTextMaxBytes is the largest file whose text is read, plain or converted (decision 13: 50 MiB). A larger file is
	// not read: its content row is skipped as too large, and its name stays searchable (decision 46).
	FullTextMaxBytes ByteSize `yaml:"fulltext_max_bytes"`
	// TextMaxBytes is the text kept for each file (decision 13: 1 MiB). A longer text is cut at a character boundary and
	// marked truncated, so a word past the cut is not found.
	TextMaxBytes ByteSize `yaml:"text_max_bytes"`
	// OfficeText is whether documents (Word, spreadsheets, presentations, PDFs) are sent to the converter for their text
	// It is off by default: a converter run for previews has not been agreed for every tenant's documents.
	// With it off, no document is sent, and document files have no content search.
	OfficeText bool `yaml:"office_text"`
	// MaxTextPerAccount is the stored text one account may hold, in bytes of extracted text, and MaxTextTotal the text of
	// the whole installation (decision 46). A file that would pass a cap is skipped with the cap's reason, and nothing is
	// read for it. 0 means no cap. The text is not charged to the tenant's quota.
	MaxTextPerAccount ByteSize `yaml:"max_text_per_account"`
	MaxTextTotal      ByteSize `yaml:"max_text_total"`
}

// BundleConfig is the disk for bundles (decision 120). A bundle's zip is kept until its owner deletes it, so its disk is
// a budget of its own: one budget shared with the stored zips, which expire, would let the two crowd each other. The caps on a bundle's entries and bytes are the import's (imports.archive).
type BundleConfig struct {
	// MaxDisk is the disk for all bundles together: the ready ones and the bytes the unfinished ones reserve. A bundle that
	// would pass it is refused before it writes anything. The default, 30 GiB, is a placeholder.
	MaxDisk ByteSize `yaml:"max_disk"`
	// MaxDiskPerAccount is the share of MaxDisk one account's bundles may hold, ready and reserved together. The default,
	// 10 GiB, is a placeholder.
	MaxDiskPerAccount ByteSize `yaml:"max_disk_per_account"`
}

// validateBundle checks the bundle block. A zero budget would refuse every bundle, and a share above the budget could
// never be used in full, so each must be positive and the share at most the budget.
func validateBundle(b BundleConfig, bad func(string, ...any)) {
	if b.MaxDisk <= 0 {
		bad("bundle.max_disk must be positive")
	}
	if b.MaxDiskPerAccount <= 0 || b.MaxDiskPerAccount > b.MaxDisk {
		bad("bundle.max_disk_per_account must be positive and at most bundle.max_disk")
	}
}

// validateImports checks the imports block (decision 92). A zero or negative cap would refuse every archive, so each cap
// must be positive; the job pool and the retention must be positive too.
func validateImports(i ImportsConfig, bad func(string, ...any)) {
	if i.MaxConcurrentJobs < 1 || i.MaxConcurrentJobs > 32 {
		bad("imports.max_concurrent_jobs must be from 1 to 32")
	}
	if i.JobRetentionDays < 1 {
		bad("imports.job_retention_days must be at least 1")
	}
	if i.MaxUnfinishedPerUser < 1 || i.MaxUnfinishedPerUser > 100 {
		bad("imports.max_unfinished_per_user must be from 1 to 100")
	}
	if i.MaxArchiveUploadsPerUser < 1 || i.MaxArchiveUploadsPerUser > 100 {
		bad("imports.max_archive_uploads_per_user must be from 1 to 100")
	}
	if i.UnclaimedExpiryHours < 1 {
		bad("imports.unclaimed_expiry_hours must be at least 1")
	}
	if i.PausedExpiryDays < 1 {
		bad("imports.paused_expiry_days must be at least 1")
	}
	a := i.Archive
	if a.MaxEntries < 1 || a.MaxEntries > 1_000_000 {
		bad("imports.archive.max_entries must be from 1 to 1000000")
	}
	if a.MaxDepth < 1 || a.MaxDepth > 256 {
		bad("imports.archive.max_depth must be from 1 to 256")
	}
	if a.MaxRatio < 1 {
		bad("imports.archive.max_ratio must be at least 1")
	}
	if a.MaxTotalBytes <= 0 {
		bad("imports.archive.max_total_bytes must be positive")
	}
	if a.MaxPathBytes <= 0 {
		bad("imports.archive.max_path_bytes must be positive")
	}
}

// validateSearch checks the search block.
func validateSearch(s SearchConfig, bad func(string, ...any)) {
	if s.TextMaxBytes < 1024 {
		bad("search.text_max_bytes must be at least 1 KiB, got %d", s.TextMaxBytes)
	}
	if s.MaxTextPerAccount != 0 && s.MaxTextPerAccount < s.TextMaxBytes {
		bad("search.max_text_per_account (%d) must be 0 or at least search.text_max_bytes (%d), or no file fits", s.MaxTextPerAccount, s.TextMaxBytes)
	}
	if s.MaxTextTotal != 0 && s.MaxTextPerAccount != 0 && s.MaxTextTotal < s.MaxTextPerAccount {
		bad("search.max_text_total (%d) must be 0 or at least search.max_text_per_account (%d)", s.MaxTextTotal, s.MaxTextPerAccount)
	}
	if s.FullTextMaxBytes < s.TextMaxBytes {
		bad("search.fulltext_max_bytes (%d) must not be below search.text_max_bytes (%d)", s.FullTextMaxBytes, s.TextMaxBytes)
	}
	if s.MaxQueryBytes < 1 || s.MaxQueryBytes > 1000 {
		bad("search.max_query_bytes must be between 1 and 1000, got %d", s.MaxQueryBytes)
	}
	if s.MaxTerms < 1 || s.MaxTerms > 16 {
		bad("search.max_terms must be between 1 and 16, got %d", s.MaxTerms)
	}
	if s.Timeout.D() <= 0 {
		bad("search.timeout must be positive")
	}
	if s.RatePerMinute < 1 {
		bad("search.rate_per_minute must be at least 1, got %d", s.RatePerMinute)
	}
}

// validateDerived checks the derived block. The memory must hold a decode of the largest image the pixel cap allows,
// read at the source size cap, and a thumbnail at each configured size: see thumb.MemoryFloor.
func validateDerived(d DerivedConfig, bad func(string, ...any)) {
	for _, binary := range []struct{ key, path string }{{"derived.ffmpeg", d.FFmpeg}, {"derived.ffprobe", d.FFprobe}} {
		if binary.path != "" && !filepath.IsAbs(binary.path) {
			bad("%s must be an absolute path", binary.key)
		}
	}
	if d.VideoMemoryBytes <= 0 {
		bad("derived.video_memory_bytes must be positive")
	}
	if d.VideoCPUSeconds <= 0 {
		bad("derived.video_cpu_seconds must be positive")
	}
	if d.VideoMaxSourceBytes <= 0 {
		bad("derived.video_max_source_bytes must be positive")
	}
	if d.MaxBytes <= 0 {
		bad("derived.max_bytes must be positive")
	}
	if len(d.ThumbSizes) == 0 || len(d.ThumbSizes) > 4 {
		bad("derived.thumb_sizes must name one to four sizes")
	}
	seen := map[int]bool{}
	for _, s := range d.ThumbSizes {
		switch {
		case s < 32 || s > 4096:
			bad("derived.thumb_sizes: %d is outside 32 to 4096", s)
		case seen[s]:
			bad("derived.thumb_sizes: %d is listed twice", s)
		}
		seen[s] = true
	}
	if d.MaxSourceBytes <= 0 || d.MaxSourceBytes > 1*GiB {
		bad("derived.max_source_bytes must be positive and at most 1GiB")
	}
	// An audio file is read at its head and tail, so its limit is the size a file may be, not a memory bound: up to 1 TiB.
	if d.AudioMaxSourceBytes <= 0 || d.AudioMaxSourceBytes > 1024*GiB {
		bad("derived.audio_max_source_bytes must be positive and at most 1TiB")
	}
	if d.MaxPixels <= 0 {
		bad("derived.max_pixels must be positive")
	}
	for _, s := range d.ThumbSizes {
		if floor := thumb.MemoryFloor(d.MaxPixels, int64(d.MaxSourceBytes), s); int64(d.MemoryBytes) < floor {
			bad("derived.memory is %d bytes, below %d, the floor for derived.max_pixels, max_source_bytes and the "+
				"thumb_sizes entry %d", d.MemoryBytes, floor, s)
		}
	}
	if d.Timeout <= 0 {
		bad("derived.timeout must be positive")
	}
	if d.Workers < 1 || d.Workers > 64 {
		bad("derived.workers must be between 1 and 64")
	}
	if d.Queue < 1 {
		bad("derived.queue must be positive")
	}
	if d.CPUSeconds < 1 {
		bad("derived.cpu_seconds must be at least 1")
	}
	if d.ConvertWorkers < 1 || d.ConvertWorkers > 16 {
		bad("derived.convert_workers must be between 1 and 16")
	}
	if d.ConvertQueue < 1 || d.ConvertQueue > 1024 {
		bad("derived.convert_queue must be between 1 and 1024")
	}
	if d.ConvertAccountQueue < 1 || d.ConvertAccountQueue > d.ConvertQueue {
		bad("derived.convert_account_queue must be between 1 and derived.convert_queue")
	}
	if d.MaxConvertBytes <= 0 || d.MaxConvertBytes > 4*GiB {
		bad("derived.max_convert_bytes must be positive and at most 4GiB")
	}
	// A converted file is kept in the budget, and one larger than the budget could never be kept: the budget must hold the
	// largest file a conversion may return (decision 37).
	if d.MaxBytes < d.MaxConvertBytes {
		bad("derived.max_bytes must be at least derived.max_convert_bytes, so one conversion's output fits the budget")
	}
}

// VersionsConfig controls the version history of files: the earlier contents kept when a file's content
// is replaced.
type VersionsConfig struct {
	// MaxCount is the most versions a file keeps that are not kept forever. Older ones go first. Zero means
	// no count limit.
	MaxCount int `yaml:"max_count"`
	// MaxAge is how long a version that is not kept forever is kept after its content was replaced. Zero
	// means no age limit.
	MaxAge Duration `yaml:"max_age"`
	// MaxKept is the most versions of one file that may be kept forever. Marking another is refused.
	MaxKept int `yaml:"max_kept"`
}

// BlobsConfig controls the removal of file contents that nothing refers to any more.
type BlobsConfig struct {
	// DeleteGrace is how long an unreferenced blob is kept before its file is removed. It is the
	// window in which a backup taken before the removal still has the file.
	DeleteGrace Duration `yaml:"delete_grace"`
}

// ImportsConfig controls background imports (decision 92). The archive source is the first one; the others are added
// by later slices, each with its own switch.
type ImportsConfig struct {
	// Enabled turns imports on. Off, no import can be started and the source list is empty.
	Enabled bool `yaml:"enabled"`
	// MaxConcurrentJobs is how many import jobs run at once, across the installation. Each runs in a worker of its own,
	// apart from the other background jobs.
	MaxConcurrentJobs int `yaml:"max_concurrent_jobs"`
	// JobRetentionDays is how long a finished import's job record (its state and item rows) is kept. The sweep removes
	// older records. The files it imported stay.
	JobRetentionDays int `yaml:"job_retention_days"`
	// MaxUnfinishedPerUser caps the imports a user has queued, running or paused at once. A paused import holds its
	// archive, so without the cap a user could hold any number of them.
	MaxUnfinishedPerUser int `yaml:"max_unfinished_per_user"`
	// MaxArchiveUploadsPerUser caps the import archives a user holds as uploads that no import has claimed yet. Each one
	// reserves its length against the quota, so the cap bounds what an unclaimed archive can hold.
	MaxArchiveUploadsPerUser int `yaml:"max_archive_uploads_per_user"`
	// UnclaimedExpiryHours is how long an import archive that no import claimed lives after it was uploaded. Its
	// reservation goes with it.
	UnclaimedExpiryHours int `yaml:"unclaimed_expiry_hours"`
	// PausedExpiryDays is how long an import may stay paused. Then it is cancelled and what it staged is removed.
	PausedExpiryDays int                 `yaml:"paused_expiry_days"`
	Archive          ArchiveImportConfig `yaml:"archive"`
}

// ArchiveImportConfig caps what an archive (zip or tar, with gzip for tar) may hold. A cap refused on the archive's
// headers stops the job before any entry is written; a cap refused on the bytes stops it at that entry, and what was
// staged is removed. Each cap is checked again as the bytes are written.
type ArchiveImportConfig struct {
	// Enabled turns the archive source on for the installation. An account owner may turn it off for one account.
	Enabled bool `yaml:"enabled"`
	// MaxEntries is the most entries (files, folders and links) one archive may hold.
	MaxEntries int `yaml:"max_entries"`
	// MaxDepth is the most folders an entry may sit below the archive's root.
	MaxDepth int `yaml:"max_depth"`
	// MaxRatio is the most a file may expand: its uncompressed size over its compressed size, per zip entry, and over
	// the whole stream for a tar. A file that expands more is refused, as a zip bomb is.
	MaxRatio int `yaml:"max_ratio"`
	// MaxTotalBytes is the most uncompressed bytes all the files of one archive may hold.
	MaxTotalBytes ByteSize `yaml:"max_total_bytes"`
	// MaxPathBytes is the most bytes the entries' full paths of one archive may hold, summed over the entries. It bounds the
	// memory a scan keeps to find the names that clash.
	MaxPathBytes ByteSize `yaml:"max_path_bytes"`
}

// UploadConfig controls uploads.
type UploadConfig struct {
	MaxFileSize ByteSize `yaml:"max_file_size"`
	// MaxChunkSize caps one upload request. Behind a proxy with a 100 MB request cap, keep it at
	// or under 90MiB.
	MaxChunkSize ByteSize `yaml:"max_chunk_size"`
	// MaxSmallFileSize caps a file written in one request (a create or an edit of a file under
	// it). Larger files go through resumable uploads. A PUT of a text file is checked for UTF-8 after the
	// body is spooled (decision 113), so a larger cap makes a large refused text PUT take longer.
	MaxSmallFileSize ByteSize `yaml:"max_small_file_size"`
	// BodyTimeout is the time a request body's first bytes may take to arrive, and the longest gap after 64 KiB
	// of progress; a body must still end within BodyTimeout plus its size cap at 32 KiB/s, so a slow client
	// cannot hold a write open for ever (setBodyDeadline in internal/api).
	BodyTimeout Duration `yaml:"body_timeout"`
	Expiry      Duration `yaml:"expiry"`
	// MaxOpenPerPrincipal is how many unfinished uploads one caller (key or user) may hold.
	MaxOpenPerPrincipal int `yaml:"max_open_per_principal"`
	// MaxOpenPerAccount is how many unfinished uploads an account may hold.
	MaxOpenPerAccount int `yaml:"max_open_per_account"`
	// CreatePerMinute is how many upload starts one caller may make a minute. Open uploads are already capped per
	// caller and per account, and quota, free disk and the reservation are checked in the transaction that inserts
	// the upload row, so this only limits how fast new rows are tried.
	CreatePerMinute int `yaml:"create_per_minute"`
	// MaxLifetime ends an upload this long after it was created, however often it is written to.
	// upload.expiry still applies between writes.
	MaxLifetime Duration `yaml:"max_lifetime"`
	// MaxReservedPerAccount caps the bytes that unfinished uploads may reserve in an account that
	// has no quota. An account with a quota is held to the quota instead.
	MaxReservedPerAccount ByteSize `yaml:"max_reserved_per_account"`
	// MaxDiskSharePercent caps the unwritten bytes of one account's uploads, as a percentage of
	// the disk space that uploads may use (free space less storage.min_free). It is checked when
	// an upload is created, so no single account can take the whole pool; 1 to 100.
	MaxDiskSharePercent int `yaml:"max_disk_share_percent"`
}

// LinksConfig controls signed download links.
type LinksConfig struct {
	// DefaultTTL is a link's lifetime when a request names none.
	DefaultTTL Duration `yaml:"default_ttl"`
	// MaxTTL is the longest lifetime a link may be asked for. A longer request is refused.
	MaxTTL Duration `yaml:"max_ttl"`
	// SigningKeyFile names the file holding the current signing key: 32 raw bytes, mode 0600.
	// Empty means data_dir/keys/signing.key, which is made on first start if it is missing.
	SigningKeyFile string `yaml:"signing_key_file"`
	// PreviousKeyFile names the key that links signed before the last rotation still verify
	// with. Empty means data_dir/keys/signing.prev.key, used when that file exists.
	PreviousKeyFile string `yaml:"previous_key_file"`
}

// WebhooksConfig controls webhook endpoints (design section 10).
type WebhooksConfig struct {
	// AllowHTTP admits http:// endpoint URLs. Off by default: an endpoint must be HTTPS. For development only.
	AllowHTTP bool `yaml:"allow_http"`
	// AllowNetworks are the networks (CIDRs, or single addresses) a webhook may connect to even though the deny table
	// refuses them, such as a same-host application on a private Docker network. Empty by default, so a fresh install
	// refuses private addresses (decision 28).
	AllowNetworks []string `yaml:"allow_networks"`
}

// BrowserDecoderConfig controls the in-browser decoder (decision 269): a video the browser cannot play is decoded in the
// browser, inside a sandboxed frame, by the vendored WebAssembly decoders. On by default. Turning it off makes every
// /player/ path answer 404 and drops the browser_decoder feature, so an admin can shut the decoders off at once.
type BrowserDecoderConfig struct {
	// Enabled offers the decoder. It is an admin setting, read while the server runs.
	Enabled bool `yaml:"enabled"`
}

// AlbumCoversConfig controls finding album covers online (decision 257, slice ac1). Off by default: while it is off,
// the server never calls the music services and the cover route answers not_found.
type AlbumCoversConfig struct {
	// Enabled turns the search for album covers on. It is an admin setting, read while the server runs.
	Enabled bool `yaml:"enabled"`
	// MusicBrainzURL is the MusicBrainz base URL, such as https://musicbrainz.org. It is the only host searched.
	MusicBrainzURL string `yaml:"musicbrainz_url"`
	// CoverArtURL is the Cover Art Archive base URL, such as https://coverartarchive.org. It is the host a front image
	// is fetched from.
	CoverArtURL string `yaml:"cover_art_url"`
	// AllowHTTP admits http:// service URLs and redirects. Off by default: both services are https. For development
	// only, with a local fake.
	AllowHTTP bool `yaml:"allow_http"`
	// AllowNetworks are the networks (CIDRs, or single addresses) a connection may reach even though the deny table
	// refuses them, such as a local fake in a test. Empty by default, so a fresh install refuses private addresses.
	AllowNetworks []string `yaml:"allow_networks"`
}

// OfficeConfig controls office editing through WOPI with Collabora Online (design section 10, decision 31). Off by
// default: while it is off, every /wopi route and the office route answer not_found, and nothing is fetched.
type OfficeConfig struct {
	// Enabled turns the WOPI host and the office route on.
	Enabled bool `yaml:"enabled"`
	// DiscoveryURL is Collabora's WOPI discovery URL, such as https://office.example.com/hosting/discovery. It is
	// operator configuration and the only address this server fetches for office editing.
	DiscoveryURL string `yaml:"discovery_url"`
	// WOPIURL is the address Collabora uses to reach Selfcloud, with no path, when it differs from public_url. The
	// proof-key check signs the URL built from it, so it must be the address Collabora actually calls.
	WOPIURL string `yaml:"wopi_url"`
	// LockMinutes is how long a WOPI lock lasts without a refresh. The WOPI specification says 30, and Validate
	// refuses more.
	LockMinutes int `yaml:"lock_minutes"`
	// MaxFileBytes is the largest file that may be opened for editing, and the largest one PutFile may write.
	MaxFileBytes ByteSize `yaml:"max_file_bytes"`
	// TokenMinutes is how long an access token lives. A token never outlives the delegated token it came from.
	TokenMinutes int `yaml:"token_minutes"`
}

// TokensConfig controls delegated tokens, the short-lived credentials an account key mints for a
// browser.
type TokensConfig struct {
	// MaxTTL is the longest lifetime a delegated token may be minted with. A longer request is
	// refused, not shortened, as for signed links.
	MaxTTL Duration `yaml:"max_ttl"`
}

// CLIConfig holds the settings of the command-line client's sign-in (decision 125) and the binaries the server
// offers for download (decision 243).
type CLIConfig struct {
	// DeviceTokenTTL is how long a device token lasts from its sign-in. It is not bounded by tokens.max_ttl, which is for
	// the delegated tokens the API mints. Revoking a device, or a password change, ends it sooner.
	DeviceTokenTTL Duration `yaml:"device_token_ttl"`
	// Dir optionally holds the client binaries the server offers beside its own: selfcloud_linux_amd64 and
	// selfcloud_linux_arm64. Empty means none. Changing it needs a restart.
	Dir string `yaml:"dir"`
}

// DesktopConfig holds the signed desktop app release the server carries (decision 282). The server hosts only the two
// small files: SHA256SUMS and its signature. The packages are never hosted.
type DesktopConfig struct {
	// Dir optionally holds the desktop release's SHA256SUMS and SHA256SUMS.sig. Empty means no desktop release. Changing
	// it needs a restart.
	Dir string `yaml:"dir"`
	// DownloadURL is where the app's "available" notice links. Empty means the app uses the release page. It is a live
	// admin setting and must be an https URL.
	DownloadURL string `yaml:"download_url"`
}

// DavConfig controls the read-only WebDAV mount at /dav/ (decision 236). Off by default: while it is off, the mount
// and the app-password routes answer not_found.
type DavConfig struct {
	// Enabled turns the WebDAV mount and the app-password routes on.
	Enabled bool `yaml:"enabled"`
}

// OpdsConfig controls the read-only OPDS catalog at /opds/. Off by default.
type OpdsConfig struct {
	// Enabled turns the OPDS catalog on.
	Enabled bool `yaml:"enabled"`
}

// OfflineConfig controls keeping files offline in the installed web app (decision 280). Off by default: an installation
// opts in.
type OfflineConfig struct {
	// Enabled lets people keep audio, video, PDFs and ebooks on their device in the installed web app.
	Enabled bool `yaml:"enabled"`
	// MaxDays is how many days a kept copy lasts without a check with the server, 1 to 365. The web app deletes a copy
	// that has not been checked for longer.
	MaxDays int `yaml:"max_days"`
}

// CORSConfig controls cross-origin requests from browser applications.
type CORSConfig struct {
	// AllowedOrigins lists the origins (scheme, host and port, such as https://app.example.com)
	// whose pages may call the API. Empty turns CORS off. Cookies are never accepted on
	// cross-origin requests, so these origins use delegated tokens.
	AllowedOrigins []string `yaml:"allowed_origins"`
}

// EmbedConfig lists the host origins the installation allows to frame its pages (decision 197). Each
// account adds its own list through the embed routes; the two are unioned. Empty allows no host: a frame
// sign-in link is then refused, and every page keeps frame-ancestors 'none'.
type EmbedConfig struct {
	// Origins are the allowed host origins: https on any host, or http on localhost and 127.0.0.1. At most
	// MaxEmbedOrigins, each at most 255 bytes, normalised and deduplicated.
	Origins []string `yaml:"origins"`
}

// MaxEmbedOrigins is the most origins one embed list holds, the installation's and each account's alike
// (decision 197).
const MaxEmbedOrigins = 10

// UIConfig controls the web interface.
type UIConfig struct {
	// Enabled serves the web interface at /. The API is unaffected either way.
	Enabled bool `yaml:"enabled"`
	// Brand is the installation's look. It is the same for every user; per-tenant branding is
	// not built.
	Brand BrandConfig `yaml:"brand"`
	// Scripts are the installation's page scripts (decision 219): each is added to every app page as a script tag.
	// An https URL with a host, an http URL on loopback, or a same-origin absolute path. At most MaxUIScripts, each
	// 1 to 2048 bytes, no exact duplicate. A listed script runs with the full power of the page.
	Scripts []string `yaml:"scripts"`
}

// MaxUIScripts is the most entries ui.scripts holds (decision 219).
const MaxUIScripts = 10

// maxUIScriptBytes is the longest one ui.scripts entry, in bytes (decision 219).
const maxUIScriptBytes = 2048

// DefaultBrandName is the name of a new installation (decision 109).
const DefaultBrandName = "SelfCloud"

// BrandConfig is the installation-wide name, accent colour and logo of the web interface.
type BrandConfig struct {
	// Name is shown in the header and the page title.
	Name string `yaml:"name"`
	// Accent is the primary colour as #rrggbb.
	Accent string `yaml:"accent"`
	// LogoFile optionally names a PNG or SVG file, read at start (at most 256 KiB). Its path is
	// never sent to clients; they get the URL /brand/logo instead.
	LogoFile string `yaml:"logo_file"`
	// IconFile optionally names a square PNG of 512 to 2048 pixels on a side, or an SVG file, read at start (at most 256 KiB).
	// It is used for the app icons and the browser's tab icon, and for nothing else (decision 119). Its path is never sent to
	// clients.
	IconFile string `yaml:"icon_file"`
	// AppIconFile optionally names a square PNG of 512 to 2048 pixels on a side, read at start (at most 256 KiB). It is
	// used for the app icons alone, never the favicon (decision 220). Its path is never sent to clients.
	AppIconFile string `yaml:"app_icon_file"`
	// Palette overrides colour tokens of the default look, one set per theme. An unset token keeps
	// the default; the interface derives the rest of the accent family from Accent.
	Palette BrandPalette `yaml:"palette"`
	// Sidebar overrides the sidebar's colours. An unset token keeps the default.
	Sidebar BrandSidebar `yaml:"sidebar"`
}

// BrandPalette holds the token overrides for each theme.
type BrandPalette struct {
	Light BrandTokens `yaml:"light"`
	Dark  BrandTokens `yaml:"dark"`
}

// BrandTokens are the accent tokens one theme may override, each as #rrggbb. Their names are the
// token names of the web interface's design system, in snake case.
type BrandTokens struct {
	Accent           string `yaml:"accent"`
	AccentFill       string `yaml:"accent_fill"`
	AccentFillHover  string `yaml:"accent_fill_hover"`
	AccentFillActive string `yaml:"accent_fill_active"`
	AccentText       string `yaml:"accent_text"`
	AccentSoft       string `yaml:"accent_soft"`
	AccentBorder     string `yaml:"accent_border"`
}

// BrandSidebar holds the sidebar's colour overrides, each as #rrggbb.
type BrandSidebar struct {
	Bg       string `yaml:"bg"`
	Text     string `yaml:"text"`
	Caption  string `yaml:"caption"`
	Active   string `yaml:"active"`
	OnActive string `yaml:"on_active"`
}

// Defaults returns the configuration used when nothing is set.
func Defaults() *Config {
	return &Config{
		Listen:          ":8080",
		PublicURL:       "http://localhost:8080",
		DataDir:         "data",
		ClientIPHeader:  "X-Forwarded-For",
		ShutdownTimeout: Duration(30 * time.Second),
		Log:             LogConfig{Level: "info", Format: "json"},
		Store:           StoreConfig{Driver: "sqlite"},
		Storage:         StorageConfig{MinFree: 1 * GiB},
		Blobs:           BlobsConfig{DeleteGrace: Duration(7 * 24 * time.Hour)},
		Derived: DerivedConfig{MaxBytes: 10 * GiB, ThumbSizes: []int{256, 1024}, MaxSourceBytes: 50 * MiB, AudioMaxSourceBytes: 100 * GiB,
			MaxPixels: 50_000_000, Timeout: Duration(60 * time.Second), Workers: 2, Queue: 256,
			MemoryBytes: 1 * GiB, CPUSeconds: 30, VideoMemoryBytes: 1 * GiB, VideoCPUSeconds: 30, VideoMaxSourceBytes: 100 * GiB, VideoThumbnails: true, ConvertWorkers: 2, ConvertQueue: 32, ConvertAccountQueue: 8,
			MaxConvertBytes: 500 * MiB},
		Zip: ZipConfig{MaxEntries: 100_000, MaxBytes: 10 * GiB, MaxDisk: 30 * GiB, MaxDiskPerAccount: 10 * GiB,
			TTL:             Duration(24 * time.Hour),
			MaxPerPrincipal: 2, MaxPerAccount: 4, MaxUnfinished: 8,
			VisitorMaxPerAccount: 3, VisitorMaxBytes: 10 * GiB},
		Search: SearchConfig{Enabled: true, MaxQueryBytes: 200, MaxTerms: 8,
			Timeout: Duration(2 * time.Second), RatePerMinute: 60,
			FullTextMaxBytes: ByteSize(50 << 20), TextMaxBytes: ByteSize(1 << 20),
			MaxTextPerAccount: ByteSize(64 << 20), MaxTextTotal: ByteSize(1 << 30)},
		Copy:   CopyConfig{MaxNodes: 50000},
		Bundle: BundleConfig{MaxDisk: 30 * GiB, MaxDiskPerAccount: 10 * GiB},
		Imports: ImportsConfig{Enabled: true, MaxConcurrentJobs: 2, JobRetentionDays: 30,
			MaxUnfinishedPerUser: 3, PausedExpiryDays: 14, MaxArchiveUploadsPerUser: 3, UnclaimedExpiryHours: 24,
			Archive: ArchiveImportConfig{Enabled: true, MaxEntries: 50000, MaxDepth: 32, MaxRatio: 100,
				MaxTotalBytes: 100 * GiB, MaxPathBytes: 64 * MiB}},
		Sharing:  SharingConfig{MaxExpiry: Duration(365 * 24 * time.Hour)},
		Trash:    TrashConfig{Retention: Duration(30 * 24 * time.Hour)},
		Audit:    AuditConfig{RetentionDays: 365},
		Changes:  ChangesConfig{Retention: Duration(720 * time.Hour), MaxWaiters: 1000},
		Versions: VersionsConfig{MaxCount: 100, MaxAge: Duration(30 * 24 * time.Hour), MaxKept: 200},
		Links:    LinksConfig{DefaultTTL: Duration(5 * time.Minute), MaxTTL: Duration(24 * time.Hour)},
		Tokens:   TokensConfig{MaxTTL: Duration(time.Hour)},
		CLI:      CLIConfig{DeviceTokenTTL: Duration(720 * time.Hour)},
		Upload: UploadConfig{
			MaxFileSize:           100 * GiB,
			MaxChunkSize:          64 * MiB,
			MaxSmallFileSize:      16 * MiB,
			BodyTimeout:           Duration(30 * time.Second),
			Expiry:                Duration(24 * time.Hour),
			MaxOpenPerPrincipal:   100,
			MaxOpenPerAccount:     1000,
			CreatePerMinute:       600,
			MaxLifetime:           Duration(168 * time.Hour),
			MaxReservedPerAccount: 1 * TiB,
			MaxDiskSharePercent:   50,
		},
		Users: UsersConfig{
			VerificationTTL:          Duration(72 * time.Hour),
			ResetTTL:                 Duration(time.Hour),
			VerifyURLTemplate:        "{public_url}/verify#token={token}",
			ProveURLTemplate:         "{public_url}/prove#token={token}",
			ResetURLTemplate:         "{public_url}/reset#token={token}",
			EmailChangeURLTemplate:   "{public_url}/email-change#token={token}",
			SignInLinkTTL:            Duration(60 * time.Second),
			SignInURLTemplate:        "{public_url}/sign-in#token={token}",
			DeviceConfirmTTL:         Duration(15 * time.Minute),
			DeviceConfirmURLTemplate: "{public_url}/confirm-device#token={token}",
			PasswordSignIn:           true,
		},
		Download: DownloadConfig{Timeout: Duration(30 * time.Second), MinRate: ByteSize(64 << 10)},
		Sessions: SessionsConfig{
			IdleTimeout:          Duration(168 * time.Hour),
			MaxAge:               Duration(720 * time.Hour),
			DeviceCookieLifetime: Duration(4320 * time.Hour),
			AdminIdleTimeout:     Duration(12 * time.Hour),
			AdminMaxAge:          Duration(168 * time.Hour),
		},
		UI: UIConfig{Enabled: true, Brand: BrandConfig{Name: DefaultBrandName, Accent: "#053D8E"}},
		AlbumCovers: AlbumCoversConfig{
			MusicBrainzURL: "https://musicbrainz.org",
			CoverArtURL:    "https://coverartarchive.org",
		},
		Media:   MediaConfig{EmbeddedTracks: true, LibraryScan: true},
		Office:  OfficeConfig{LockMinutes: 30, MaxFileBytes: 50 * MiB, TokenMinutes: 600},
		Offline: OfflineConfig{MaxDays: 30},
		Mail:    MailConfig{SMTPPort: 587, SMTPTLS: "starttls"},
		RateLimit: RateLimitConfig{
			PerIPPerMinute:        10,
			PerEmailPerMinute:     5,
			CappedPerEmailPerHour: 10,
			CappedEmailPerHour:    100,
		},
		BrowserDecoder: BrowserDecoderConfig{Enabled: true},
	}
}

// Load builds the configuration: defaults, then the YAML file at path (if path is not empty),
// then environment variables found through lookup (normally os.LookupEnv). The result is
// validated. It records which keys the file and the environment write, which locks them against the settings API.
func Load(path string, lookup func(string) (string, bool)) (*Config, error) {
	cfg := Defaults()
	cfg.present = map[string]Source{}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("config: %s: %w", path, err)
		}
		// The same bytes as a node tree say which keys the file writes. The decode above has checked them.
		var root yaml.Node
		if err := yaml.Unmarshal(data, &root); err != nil {
			return nil, fmt.Errorf("config: %s: %w", path, err)
		}
		walkYAML(&root, "", 0, func(p string) { cfg.present[p] = SourceFile })
	}
	if lookup != nil {
		if err := applyEnv(reflect.ValueOf(cfg).Elem(), EnvPrefix, "", lookup,
			func(p string) { cfg.present[p] = SourceEnv }); err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
	}
	cfg.normalize()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) normalize() {
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	c.ContentURL = strings.TrimRight(c.ContentURL, "/")
	// Browsers send origins in lower case, so the configured ones are compared that way too.
	for i, o := range c.CORS.AllowedOrigins {
		c.CORS.AllowedOrigins[i] = strings.ToLower(strings.TrimSpace(o))
	}
	for i, o := range c.Embed.Origins {
		if n, err := normalizeOrigin(o); err == nil {
			c.Embed.Origins[i] = n
		}
	}
	if c.Store.Path == "" && c.DataDir != "" {
		c.Store.Path = filepath.Join(c.DataDir, "selfcloud.db")
	}
}

// Validate reports every invalid setting at once.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("config: "+format, args...)) }

	if c.Listen == "" {
		bad("listen is empty")
	}
	if err := checkBaseURL(c.PublicURL); err != nil {
		bad("public_url: %v", err)
	}
	if c.ContentURL != "" {
		if err := checkBaseURL(c.ContentURL); err != nil {
			bad("content_url: %v", err)
		}
	}
	if c.DataDir == "" {
		bad("data_dir is empty")
	}
	if c.CLI.Dir != "" {
		if err := checkReadableDir(c.CLI.Dir); err != nil {
			bad("cli.dir: %v", err)
		}
	}
	if c.Desktop.Dir != "" {
		if err := checkReadableDir(c.Desktop.Dir); err != nil {
			bad("desktop.dir: %v", err)
		}
	}
	if err := checkDesktopDownloadURL(c.Desktop.DownloadURL); err != nil {
		bad("desktop.download_url: %v", err)
	}
	if _, err := ParsePrefixes(c.TrustedProxies); err != nil {
		bad("trusted_proxies: %v", err)
	}
	if _, err := ParsePrefixes(c.Webhooks.AllowNetworks); err != nil {
		bad("webhooks.allow_networks: %v", err)
	}
	if _, err := ParsePrefixes(c.AlbumCovers.AllowNetworks); err != nil {
		bad("album_covers.allow_networks: %v", err)
	}
	checkAlbumCovers(c.AlbumCovers, bad)
	checkOffice(c.Office, bad)
	if c.Offline.MaxDays < 1 || c.Offline.MaxDays > 365 {
		bad("offline.max_days must be between 1 and 365")
	}
	if c.ShutdownTimeout <= 0 {
		bad("shutdown_timeout must be positive")
	}
	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		bad("log.level %q is not debug, info, warn or error", c.Log.Level)
	}
	switch c.Log.Format {
	case "json", "text":
	default:
		bad("log.format %q is not json or text", c.Log.Format)
	}
	if c.Store.Driver != "sqlite" {
		bad("store.driver %q is not supported (only sqlite so far)", c.Store.Driver)
	}
	if strings.ContainsAny(c.Store.Path, "?#") {
		bad("store.path may not contain ? or #")
	}
	if c.Storage.MinFree < 0 {
		bad("storage.min_free is negative")
	}
	if c.Upload.MaxFileSize <= 0 {
		bad("upload.max_file_size must be positive")
	}
	if c.Upload.MaxChunkSize <= 0 || c.Upload.MaxChunkSize > c.Upload.MaxFileSize {
		bad("upload.max_chunk_size must be positive and at most upload.max_file_size")
	}
	if c.Upload.MaxSmallFileSize <= 0 || c.Upload.MaxSmallFileSize > c.Upload.MaxFileSize {
		bad("upload.max_small_file_size must be positive and at most upload.max_file_size")
	}
	if c.Blobs.DeleteGrace < 0 {
		bad("blobs.delete_grace is negative")
	}
	validateDerived(c.Derived, bad)
	validateSearch(c.Search, bad)
	validateZip(c.Zip, bad)
	if c.Copy.MaxNodes <= 0 {
		bad("copy.max_nodes must be positive")
	}
	validateImports(c.Imports, bad)
	validateBundle(c.Bundle, bad)
	if c.Sharing.MaxExpiry < 0 {
		bad("sharing.max_expiry is negative; use 0 for no cap")
	}
	if c.Trash.Retention <= 0 {
		bad("trash.retention must be positive")
	}
	if c.Audit.RetentionDays < 0 {
		bad("audit.retention_days is negative; use 0 to keep audit entries for ever")
	}
	// Past this many days the retention would overflow a time.Duration (about 270 years).
	if c.Audit.RetentionDays > 100_000 {
		bad("audit.retention_days is more than 100,000 days")
	}
	if c.Changes.Retention.D() < time.Hour {
		bad("changes.retention must be at least 1h")
	}
	if c.Changes.MaxWaiters < 0 {
		bad("changes.max_waiters is negative; use 0 to answer every wait at once")
	}
	if c.Versions.MaxCount < 0 {
		bad("versions.max_count is negative; use 0 for no count limit")
	}
	if c.Versions.MaxAge < 0 {
		bad("versions.max_age is negative; use 0 for no age limit")
	}
	if c.Versions.MaxKept <= 0 {
		bad("versions.max_kept must be positive")
	}
	if c.Upload.BodyTimeout <= 0 {
		bad("upload.body_timeout must be positive")
	}
	if c.Upload.Expiry <= 0 {
		bad("upload.expiry must be positive")
	}
	if c.Upload.MaxOpenPerPrincipal <= 0 || c.Upload.MaxOpenPerAccount <= 0 {
		bad("upload.max_open_per_principal and upload.max_open_per_account must be positive")
	}
	if c.Upload.CreatePerMinute < 1 {
		bad("upload.create_per_minute must be at least 1")
	}
	if c.Upload.MaxLifetime <= 0 {
		bad("upload.max_lifetime must be positive")
	}
	if c.Upload.MaxReservedPerAccount <= 0 {
		bad("upload.max_reserved_per_account must be positive")
	}
	if c.Upload.MaxDiskSharePercent < 1 || c.Upload.MaxDiskSharePercent > 100 {
		bad("upload.max_disk_share_percent must be from 1 to 100")
	}
	if c.Links.DefaultTTL <= 0 || c.Links.MaxTTL <= 0 || c.Links.DefaultTTL > c.Links.MaxTTL {
		bad("links.default_ttl and links.max_ttl must be positive, and default_ttl at most max_ttl")
	}
	if c.Tokens.MaxTTL < Duration(time.Minute) {
		bad("tokens.max_ttl must be at least one minute")
	}
	if c.CLI.DeviceTokenTTL < Duration(time.Minute) {
		bad("cli.device_token_ttl must be at least one minute")
	}
	for _, o := range c.CORS.AllowedOrigins {
		if err := checkOrigin(o); err != nil {
			bad("cors.allowed_origins: %v", err)
		}
	}
	if len(c.Embed.Origins) > MaxEmbedOrigins {
		bad("embed.origins holds more than %d origins", MaxEmbedOrigins)
	}
	for _, o := range c.Embed.Origins {
		if _, err := normalizeOrigin(o); err != nil {
			bad("embed.origins: %v", err)
		}
	}
	if len(c.UI.Scripts) > MaxUIScripts {
		bad("ui.scripts holds more than %d entries", MaxUIScripts)
	}
	listed := make(map[string]bool, len(c.UI.Scripts))
	for _, s := range c.UI.Scripts {
		if err := checkUIScript(s); err != nil {
			bad("ui.scripts: %v", err)
		}
		if listed[s] {
			bad("ui.scripts: %q is listed twice", s)
		}
		listed[s] = true
	}
	if c.Users.VerificationTTL <= 0 || c.Users.ResetTTL <= 0 {
		bad("users.verification_ttl and users.reset_ttl must be positive")
	}
	if c.Users.SignInLinkTTL <= 0 || c.Users.SignInLinkTTL > Duration(10*time.Minute) {
		bad("users.sign_in_link_ttl must be positive and at most 10m")
	}
	if c.Users.DeviceConfirmTTL <= 0 || c.Users.DeviceConfirmTTL > Duration(30*time.Minute) {
		bad("users.device_confirm_ttl must be positive and at most 30m")
	}
	for name, tmpl := range map[string]string{
		"users.verify_url_template":         c.Users.VerifyURLTemplate,
		"users.prove_url_template":          c.Users.ProveURLTemplate,
		"users.reset_url_template":          c.Users.ResetURLTemplate,
		"users.email_change_url_template":   c.Users.EmailChangeURLTemplate,
		"users.sign_in_url_template":        c.Users.SignInURLTemplate,
		"users.device_confirm_url_template": c.Users.DeviceConfirmURLTemplate,
	} {
		if !strings.Contains(tmpl, "{token}") {
			bad("%s must contain {token}", name)
		}
	}
	// A sign-in link signs a browser in, and so does a device confirmation, so their tokens must stay in the fragment,
	// which never reaches a server, a proxy's log or a Referer header.
	for name, tmpl := range map[string]string{
		"users.sign_in_url_template":        c.Users.SignInURLTemplate,
		"users.device_confirm_url_template": c.Users.DeviceConfirmURLTemplate,
	} {
		if i := strings.Index(tmpl, "{token}"); i >= 0 && !strings.Contains(tmpl[:i], "#") {
			bad("%s must carry {token} in the fragment, after #", name)
		}
	}
	if err := checkExternalURL(c.Users.ExternalSignInURL, true); err != nil {
		bad("users.external_sign_in_url: %v", err)
	}
	if err := checkExternalURL(c.Users.ExternalSignedOutURL, false); err != nil {
		bad("users.external_signed_out_url: %v", err)
	}
	if c.Sessions.IdleTimeout <= 0 || c.Sessions.MaxAge <= 0 {
		bad("sessions.idle_timeout and sessions.max_age must be positive")
	}
	if c.Download.Timeout <= 0 || c.Download.MinRate <= 0 {
		bad("download.timeout and download.min_rate must be positive")
	}
	if c.Sessions.DeviceCookieLifetime <= 0 {
		bad("sessions.device_cookie_lifetime must be positive")
	}
	if c.Sessions.AdminIdleTimeout <= 0 || c.Sessions.AdminMaxAge <= 0 {
		bad("sessions.admin_idle_timeout and sessions.admin_max_age must be positive")
	}
	if s := c.Sessions.ShortIdleTimeout; s < 0 || s > c.Sessions.IdleTimeout {
		bad("sessions.short_idle_timeout must be unset or positive, and not more than sessions.idle_timeout")
	}
	if c.RateLimit.CappedPerEmailPerHour <= 0 {
		bad("rate_limit.capped_per_email_per_hour must be at least 1")
	}
	if c.RateLimit.CappedEmailPerHour <= 0 {
		bad("rate_limit.capped_email_per_hour must be at least 1")
	}
	if c.RateLimit.PerIPPerMinute <= 0 || c.RateLimit.PerEmailPerMinute <= 0 {
		bad("rate_limit values must be positive")
	}
	if c.Mail.Configured() {
		if c.Mail.SMTPPort < 1 || c.Mail.SMTPPort > 65535 {
			bad("mail.smtp_port %d is not a port number", c.Mail.SMTPPort)
		}
		switch c.Mail.SMTPTLS {
		case "starttls", "tls", "none":
		default:
			bad("mail.smtp_tls %q is not starttls, tls or none", c.Mail.SMTPTLS)
		}
		if _, err := netmail.ParseAddress(c.Mail.From); err != nil {
			bad("mail.from %q is not an address: %v", c.Mail.From, err)
		}
	}
	// Each wrong value of the brand is its own error, naming its whole key, so the settings API names every one (decision 141).
	if err := c.UI.Brand.validate(); err != nil {
		for _, e := range unjoin(err) {
			bad("%v", e)
		}
	}
	return errors.Join(errs...)
}

// checkAlbumCovers checks the two service URLs. Each is a scheme_and_host URL: a host, and no user information, query
// or fragment. HTTPS is required unless album_covers.allow_http admits a local fake.
func checkAlbumCovers(a AlbumCoversConfig, bad func(string, ...any)) {
	checkServiceURL("album_covers.musicbrainz_url", a.MusicBrainzURL, a.AllowHTTP, bad)
	checkServiceURL("album_covers.cover_art_url", a.CoverArtURL, a.AllowHTTP, bad)
}

// checkServiceURL validates a scheme-and-host URL without user information, a query, or a fragment.
func checkServiceURL(key, s string, allowHTTP bool, bad func(string, ...any)) {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		bad("%s: %v", key, err)
	case s == "":
		bad("%s is empty", key)
	case u.Scheme != "https" && !(allowHTTP && u.Scheme == "http"):
		bad("%s must be https", key)
	case u.Host == "":
		bad("%s has no host", key)
	case u.User != nil:
		bad("%s must have no user information", key)
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		bad("%s must have no query or fragment", key)
	}
}

// checkOffice validates the office block. The discovery URL must be https, name a host, and have exactly the
// discovery path; the WOPI URL must be https with no path. Both are checked even when office is off, so a typo is
// found at start-up rather than when someone turns the editor on.
func checkOffice(o OfficeConfig, bad func(string, ...any)) {
	if o.Enabled && o.DiscoveryURL == "" {
		bad("office.discovery_url is required when office.enabled is true")
	}
	if o.DiscoveryURL != "" {
		u, err := url.Parse(o.DiscoveryURL)
		switch {
		case err != nil:
			bad("office.discovery_url: %v", err)
		case u.Scheme != "https":
			bad("office.discovery_url must be https")
		case u.Host == "":
			bad("office.discovery_url has no host")
		case u.Path != "/hosting/discovery":
			bad("office.discovery_url must end in /hosting/discovery")
		case u.RawQuery != "" || u.Fragment != "" || u.User != nil:
			bad("office.discovery_url must have no query, fragment or user information")
		}
	}
	if o.WOPIURL != "" {
		if err := checkBaseURL(o.WOPIURL); err != nil {
			bad("office.wopi_url: %v", err)
		} else if !strings.HasPrefix(o.WOPIURL, "https://") {
			bad("office.wopi_url must be https")
		}
	}
	// The WOPI specification fixes a lock at 30 minutes, and an editor may assume it, so a longer lock is refused.
	if o.LockMinutes < 1 || o.LockMinutes > 30 {
		bad("office.lock_minutes must be between 1 and 30, the WOPI lock limit")
	}
	if o.TokenMinutes < 1 || o.TokenMinutes > 1440 {
		bad("office.token_minutes must be between 1 and 1440")
	}
	if o.MaxFileBytes <= 0 {
		bad("office.max_file_bytes must be positive")
	}
}

// checkBaseURL accepts an absolute http or https URL with no path, query or fragment.
// Serving under a sub-path is not supported.
const maxExternalURL = 2048

func checkExternalURL(s string, next bool) error {
	if s == "" {
		return nil
	}
	if len(s) > maxExternalURL {
		return fmt.Errorf("must be at most %d bytes", maxExternalURL)
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return errors.New("may not contain a space or a control character")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")) {
		return errors.New("must be an absolute https URL (http only for localhost or 127.0.0.1)")
	}
	if u.Host == "" {
		return errors.New("has no host")
	}
	if u.User != nil {
		return errors.New("may not carry user info")
	}
	if strings.Contains(s, "#") {
		return errors.New("may not carry a fragment")
	}
	switch n := strings.Count(s, "{next}"); {
	case n > 1:
		return errors.New("may carry {next} at most once")
	case n == 1 && !next:
		return errors.New("may not carry {next}")
	}
	return nil
}

// checkDesktopDownloadURL accepts empty, or an absolute https URL with no user info or fragment. It refuses http even
// on localhost, because the app's notice links people to it.
func checkDesktopDownloadURL(s string) error {
	if err := checkExternalURL(s, false); err != nil {
		return err
	}
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "https" {
		return errors.New("must be an https URL")
	}
	return nil
}

// checkReadableDir reports whether dir is a directory this process may list. A missing path and a file are both
// refused, with the path in the message, so a mistyped cli.dir is found at start rather than at a download.
func checkReadableDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if _, err := os.ReadDir(dir); err != nil {
		return err
	}
	return nil
}

func checkBaseURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q must start with http:// or https://", s)
	}
	if u.Host == "" {
		return fmt.Errorf("%q has no host", s)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%q must be scheme and host only", s)
	}
	return nil
}

// checkOrigin accepts an exact origin: http or https, a host, and an optional port. A path, a
// query, a fragment, user information and wildcards are refused, because a browser sends only
// the bare origin and a looser entry would match nothing, or match too much.
func checkOrigin(s string) error {
	if s == "" {
		return errors.New("an origin is empty")
	}
	if strings.Contains(s, "*") {
		return fmt.Errorf("%q: wildcards are not allowed; list each origin", s)
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("%q: %w", s, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q must start with http:// or https://", s)
	}
	if u.Host == "" {
		return fmt.Errorf("%q has no host", s)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.HasSuffix(s, "?") || strings.HasSuffix(s, "#") {
		return fmt.Errorf("%q must be the origin only: scheme, host and port, with no path, query or fragment", s)
	}
	return nil
}

// NormalizeOrigin is normalizeOrigin for callers outside config: the embed routes check a host origin
// with the same rules the installation list is checked with (decision 197).
func NormalizeOrigin(s string) (string, error) { return normalizeOrigin(s) }

// normalizeOrigin checks one embed origin and returns it in a canonical form: lower-cased scheme and
// host, the default port and a trailing slash dropped. It accepts https on any host, or http on localhost
// and 127.0.0.1 only; the origin alone, with no path, query, fragment, userinfo or wildcard. The host is
// 127.0.0.1, localhost or an ASCII DNS name (punycode for anything else), and the port, when present, is
// 1 to 65535, so the origin can never carry a CSP separator into frame-ancestors. Every refusal names the
// origin (decision 197).
func normalizeOrigin(s string) (string, error) {
	s = strings.TrimSpace(s)
	bad := func(reason string) (string, error) {
		return "", fmt.Errorf("%q is not an allowed origin: %s", s, reason)
	}
	if s == "" {
		return bad("it is empty")
	}
	if len(s) > 255 {
		return bad("it is longer than 255 bytes")
	}
	if strings.Contains(s, "*") {
		return bad("wildcards are not allowed; list each origin")
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return bad("it holds a space or control character")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return bad(err.Error())
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return bad("only https is allowed, or http on localhost and 127.0.0.1")
	}
	if u.User != nil {
		return bad("it carries userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.HasSuffix(s, "?") || strings.HasSuffix(s, "#") {
		return bad("it carries a query or fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return bad("it carries a path")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return bad("it has no host")
	}
	for i := 0; i < len(host); i++ {
		if host[i] > 0x7f {
			return bad("use the punycode form")
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip != netip.MustParseAddr("127.0.0.1") {
		return bad("an IP literal other than 127.0.0.1 is not allowed")
	}
	if host != "127.0.0.1" && !validEmbedHost(host) {
		return bad("the host is not a valid DNS name")
	}
	if scheme == "http" && host != "localhost" && host != "127.0.0.1" {
		return bad("http is allowed only on localhost and 127.0.0.1")
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || !digitsOnly(port) {
			return bad("the port must be a number from 1 to 65535")
		}
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	out := scheme + "://" + host
	if port != "" {
		out += ":" + port
	}
	return out, nil
}

// checkUIScript checks one ui.scripts entry (decision 219): an https URL with a host, no userinfo and no fragment (a
// path and a query are allowed); an http URL whose host is 127.0.0.1, [::1] or localhost; or a same-origin absolute
// path: one leading slash, no backslash, no .. segment, no space or control character. The entry is served as it is
// written, so nothing is normalised. The host is held to the same form as an embed origin's, so it can never carry a
// CSP separator into script-src, and a host with an IPv6 zone is refused, for the zone can carry one. Every refusal
// names the entry.
func checkUIScript(s string) error {
	bad := func(reason string) error {
		return fmt.Errorf("%q is not an allowed script: %s", s, reason)
	}
	if s == "" {
		return bad("it is empty")
	}
	if len(s) > maxUIScriptBytes {
		return bad(fmt.Sprintf("it is longer than %d bytes", maxUIScriptBytes))
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return bad("it holds a space or control character")
		}
	}
	if strings.Contains(s, `\`) {
		return bad("it holds a backslash")
	}
	if strings.HasPrefix(s, "/") {
		if strings.HasPrefix(s, "//") {
			return bad("a path starts with one slash, not two")
		}
		for _, seg := range strings.Split(s, "/") {
			if seg == ".." {
				return bad("a path holds no .. segment")
			}
		}
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return bad(err.Error())
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return bad("only https is allowed, or http on 127.0.0.1, [::1] and localhost")
	}
	if u.User != nil {
		return bad("it carries userinfo")
	}
	if strings.Contains(s, "#") {
		return bad("it carries a fragment")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return bad("it has no host")
	}
	// A zone follows a '%' in the host (percent-decoded from %25), and can hold a ';', a space or a quote that would
	// end the script-src directive or open a new source. No zone is allowed.
	if strings.Contains(host, "%") {
		return bad("the host carries an IPv6 zone")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return bad("the host carries an IPv6 zone")
		}
	} else if !validEmbedHost(host) {
		return bad("the host is not a valid DNS name or IP address")
	}
	if scheme == "http" && host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return bad("http is allowed only on 127.0.0.1, [::1] and localhost")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || !digitsOnly(port) {
			return bad("the port must be a number from 1 to 65535")
		}
	}
	return nil
}

// validEmbedHost reports whether host is an ASCII DNS name: labels of [a-z0-9-], 1 to 63 bytes, not
// starting or ending with a hyphen, joined by single dots, at most 253 bytes in all. A punycode (xn--)
// label is an ordinary label here. This is the check that keeps a host from carrying a CSP directive
// separator (;) or policy separator (,) into frame-ancestors (decision 197).
func validEmbedHost(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// digitsOnly reports whether s is one or more ASCII digits.
func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ParsePrefixes parses addresses and CIDRs; a bare address becomes a single-host prefix.
func ParsePrefixes(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return nil, err
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, err
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

var textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()

// applyEnv walks the struct and sets each field whose environment variable is present. path is the YAML path of v, and
// seen is told the YAML path of each field it sets.
func applyEnv(v reflect.Value, prefix, path string, lookup func(string) (string, bool), seen func(string)) error {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if tag == "" || tag == "-" {
			continue
		}
		name := prefix + "_" + strings.ToUpper(tag)
		p := joinPath(path, tag)
		fv := v.Field(i)
		if fv.Kind() == reflect.Struct && !fv.Addr().Type().Implements(textUnmarshalerType) {
			if err := applyEnv(fv, name, p, lookup, seen); err != nil {
				return err
			}
			continue
		}
		s, ok := lookup(name)
		if !ok {
			continue
		}
		if err := setFromString(fv, s); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		seen(p)
	}
	return nil
}

// joinPath adds key to the YAML path prefix.
func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// maxYAMLDepth bounds the walk of a file's node tree, so an alias that refers to itself cannot loop.
const maxYAMLDepth = 32

// walkYAML tells seen the YAML path of each value the node n writes. A mapping is walked into, and a scalar or a sequence
// is a value. An alias is followed, and a merge key (<<) adds the keys of the mappings it names at its own level.
func walkYAML(n *yaml.Node, prefix string, depth int, seen func(string)) {
	if n == nil || depth > maxYAMLDepth {
		return
	}
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			walkYAML(c, prefix, depth+1, seen)
		}
	case yaml.AliasNode:
		walkYAML(n.Alias, prefix, depth+1, seen)
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Tag == "!!merge" {
				walkMerge(v, prefix, depth+1, seen)
				continue
			}
			p := joinPath(prefix, k.Value)
			if r := resolveAlias(v); r != nil && r.Kind == yaml.MappingNode {
				walkYAML(r, p, depth+1, seen)
				continue
			}
			seen(p)
		}
	}
}

// walkMerge walks the mappings a merge key names: one mapping, or a sequence of them.
func walkMerge(v *yaml.Node, prefix string, depth int, seen func(string)) {
	v = resolveAlias(v)
	if v == nil || depth > maxYAMLDepth {
		return
	}
	if v.Kind == yaml.SequenceNode {
		for _, c := range v.Content {
			walkYAML(resolveAlias(c), prefix, depth+1, seen)
		}
		return
	}
	walkYAML(v, prefix, depth+1, seen)
}

// resolveAlias follows aliases to the node they name, at most maxYAMLDepth of them.
func resolveAlias(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode; i++ {
		if i == maxYAMLDepth {
			return nil
		}
		n = n.Alias
	}
	return n
}

func setFromString(fv reflect.Value, s string) error {
	if u, ok := fv.Addr().Interface().(encoding.TextUnmarshaler); ok {
		return u.UnmarshalText([]byte(s))
	}
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(s)
	case reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return err
		}
		fv.SetBool(b)
	case reflect.Int, reflect.Int64:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		fv.SetInt(n)
	case reflect.Slice:
		if fv.Type().Elem().Kind() != reflect.String {
			return fmt.Errorf("unsupported list type %s", fv.Type())
		}
		var items []string
		for _, part := range strings.Split(s, ",") {
			if part = strings.TrimSpace(part); part != "" {
				items = append(items, part)
			}
		}
		fv.Set(reflect.ValueOf(items))
	default:
		return fmt.Errorf("unsupported type %s", fv.Type())
	}
	return nil
}

var accentPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// validate checks the brand. The accent is only checked for form: MASTER.md asks the UI to refuse
// a colour that fails contrast, but black or white text always reaches 4.5:1 on any colour, so that
// rule could never refuse anything and is not enforced. Every wrong value is reported, each naming its
// whole key, so the settings API can name each one (decision 141).
func (b BrandConfig) validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf("ui.brand."+format, args...)) }
	n := utf8.RuneCountInString(b.Name)
	switch {
	case n == 0:
		bad("name is empty")
	case n > 64:
		bad("name is longer than 64 characters")
	case strings.IndexFunc(b.Name, unicode.IsControl) >= 0:
		bad("name contains a control character")
	}
	if !accentPattern.MatchString(b.Accent) {
		bad("accent %q is not a colour as #rrggbb", b.Accent)
	}
	colours := []struct{ key, value string }{
		{"palette.light.accent", b.Palette.Light.Accent},
		{"palette.light.accent_fill", b.Palette.Light.AccentFill},
		{"palette.light.accent_fill_hover", b.Palette.Light.AccentFillHover},
		{"palette.light.accent_fill_active", b.Palette.Light.AccentFillActive},
		{"palette.light.accent_text", b.Palette.Light.AccentText},
		{"palette.light.accent_soft", b.Palette.Light.AccentSoft},
		{"palette.light.accent_border", b.Palette.Light.AccentBorder},
		{"palette.dark.accent", b.Palette.Dark.Accent},
		{"palette.dark.accent_fill", b.Palette.Dark.AccentFill},
		{"palette.dark.accent_fill_hover", b.Palette.Dark.AccentFillHover},
		{"palette.dark.accent_fill_active", b.Palette.Dark.AccentFillActive},
		{"palette.dark.accent_text", b.Palette.Dark.AccentText},
		{"palette.dark.accent_soft", b.Palette.Dark.AccentSoft},
		{"palette.dark.accent_border", b.Palette.Dark.AccentBorder},
		{"sidebar.bg", b.Sidebar.Bg},
		{"sidebar.text", b.Sidebar.Text},
		{"sidebar.caption", b.Sidebar.Caption},
		{"sidebar.active", b.Sidebar.Active},
		{"sidebar.on_active", b.Sidebar.OnActive},
	}
	for _, c := range colours {
		// An empty token keeps the default; any other value must be a colour.
		if c.value != "" && !accentPattern.MatchString(c.value) {
			bad("%s %q is not a colour as #rrggbb", c.key, c.value)
		}
	}
	if b.LogoFile != "" {
		switch strings.ToLower(filepath.Ext(b.LogoFile)) {
		case ".png", ".svg":
		default:
			bad("logo_file %q must be a .png or .svg file", b.LogoFile)
		}
	}
	if b.IconFile != "" {
		switch strings.ToLower(filepath.Ext(b.IconFile)) {
		case ".png", ".svg":
		default:
			bad("icon_file %q must be a .png or .svg file", b.IconFile)
		}
	}
	if b.AppIconFile != "" && strings.ToLower(filepath.Ext(b.AppIconFile)) != ".png" {
		bad("app_icon_file %q must be a .png file", b.AppIconFile)
	}
	return errors.Join(errs...)
}
