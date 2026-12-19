// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"io"
	"strings"

	"github.com/shukiv/selfcloud/internal/cli/apispec"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/info"
	"github.com/shukiv/selfcloud/internal/cli/manage"
	"github.com/shukiv/selfcloud/internal/cli/ops"
	"github.com/shukiv/selfcloud/internal/cli/profilecmd"
	"github.com/shukiv/selfcloud/internal/cli/settings"
	"github.com/shukiv/selfcloud/internal/cli/sharing"
	"github.com/shukiv/selfcloud/internal/cli/shell"
	"github.com/shukiv/selfcloud/internal/cli/signin"
	"github.com/shukiv/selfcloud/internal/cli/tui"
	"github.com/shukiv/selfcloud/internal/cli/update"
)

// remoteCommand is one command of the remote client. route is the server route it calls, or "" for a command that only
// reads and writes the local profiles file. help is its usage line. docs/cli-parity.tsv holds the row that names it, and
// TestCLIParityCommands checks the two against each other.
type remoteCommand struct {
	name  string
	route string
	// more lists the routes a command calls after route, in order. login calls start and then poll (decision 125).
	more []string
	// notProbed says why TestRemoteCommandsCallTheirRoute does not run the command against the server: the command needs a
	// credential that the test cannot make (a person's approval in the browser, for a device token). Its own package records
	// its calls instead.
	notProbed string
	// reads lists the routes a command calls for a need of its own, which another command owns (decision 118: rm
	// reads a node's name before it asks; put ends an upload it could not record, which upload cancel owns).
	// docs/cli-parity.tsv has a row for each, naming that other command, and the probe checks that a command's calls
	// stay within its routes and these reads.
	reads []string
	help  string
	run   func(args []string, stdout, stderr io.Writer) int
}

// routes returns every route the command calls, route first.
func (c remoteCommand) routes() []string {
	if c.route == "" {
		return nil
	}
	return append([]string{c.route}, c.more...)
}

// remoteCommands lists the remote commands in the order the usage text shows them.
var remoteCommands = []remoteCommand{
	{name: "info", route: "GET /api/v1/info", help: `  info [flags]                   the server's name, version, limits and features (--json: the whole document)
`, run: info.Run},
	{name: "api spec", route: "GET /api/v1/openapi.yaml", help: `  api spec [--out FILE [--overwrite]] [flags]
                                 the server's OpenAPI document, to standard output or to a new file
`, run: apispec.Run},
	{name: "login", route: "POST /api/v1/auth/cli/start", more: []string{"POST /api/v1/auth/cli/poll"},
		notProbed: "needs a person to approve the sign-in in the browser; internal/cli/signin records its calls",
		help: `  login --url ADDRESS [--profile NAME]
                                 sign in at this terminal: prints a code and a page to open, waits for the approval, and
                                 saves the device token in a profile (the password is never typed here)
`, run: signin.Login},
	{name: "logout", route: "POST /api/v1/auth/cli/revoke",
		notProbed: "needs a device token; internal/cli/signin records its calls",
		help: `  logout [--profile NAME]        end this terminal's sign-in on the server and remove its profile
`, run: signin.Logout},
	{name: "whoami", route: "GET /api/v1/folders", more: []string{"GET /api/v1/whoami"},
		notProbed: "needs a device token; internal/cli/signin records its calls",
		help: `  whoami [--profile NAME]        who is signed in, the profile, its address and how many folders its token reaches
`, run: signin.Whoami},
	{name: "profile add", help: `  profile add NAME --url ADDRESS [--token-file FILE] [--ca-file FILE]
                                 save a profile; its key comes from --token-file or standard input, never from argv
`, run: profilecmd.Add},
	{name: "profile use", help: `  profile use NAME               make a profile the current one
`, run: profilecmd.Use},
	{name: "profile ls", help: `  profile ls [--json]            list the profiles with their kind; no key is shown
`, run: profilecmd.List},
	{name: "profile rm", help: `  profile rm NAME                remove a profile's local key (the server's key is not revoked)
`, run: profilecmd.Remove},
	{name: "update", help: `  update [--check] [flags]
                                 get this program from the server again (--check: only say whether there is a newer one)
`, run: update.Run},
	{name: "shell", help: `  shell [flags]                  a prompt for browsing and moving files
                                 (selfcloud alone at a terminal opens it)
`, run: shell.Run},
	{name: "tui", help: `  tui [flags] [DIR]   a full-screen two-pane file manager: this computer and the drive
`, run: tui.Run},
	{name: "ls", route: "GET /api/v1/folders/{fld}/children", more: []string{"GET /api/v1/nodes/{nod}/children"},
		help: `  ls [--folder FOLDER] [--all] [PATH | NODE]
                                 the children of a path in a folder (--folder names it), or of a directory node
`, run: files.Ls},
	{name: "stat", route: "GET /api/v1/nodes/{nod}",
		help: `  stat NODE [--json]             one node: its id, folder, parent, name, kind, size and modified time
`, run: files.Stat},
	{name: "mkdir", route: "POST /api/v1/folders/{fld}/directories",
		help: `  mkdir --folder FOLDER [--parents] PATH
                                 make a directory at a path in a folder (--parents makes the missing ones too)
`, run: files.Mkdir},
	{name: "touch", route: "POST /api/v1/folders/{fld}/files",
		help: `  touch --folder FOLDER [--parents] PATH
                                 make a new, empty file at a path; a name in use is a conflict
`, run: files.Touch},
	{name: "mv", route: "POST /api/v1/nodes/{nod}/move", more: []string{"PATCH /api/v1/nodes/{nod}"},
		help: `  mv NODE DEST [--folder FOLDER] [--name NAME] [--replace [--yes]]
  mv NODE --name NAME
                                 move a node into a directory (DEST is a node id, or a path in --folder), or rename it
`, run: files.Mv},
	{name: "cp", route: "POST /api/v1/nodes/{nod}/copy",
		help: `  cp NODE DEST [--folder FOLDER] [--name NAME] [--replace [--yes]]
                                 copy a node into a directory, as mv does for the destination
`, run: files.Cp},
	{name: "rm", route: "DELETE /api/v1/nodes/{nod}", reads: []string{"GET /api/v1/nodes/{nod}"},
		help: `  rm NODE... [--yes]             move one or more nodes to the Trash (asks first)
`, run: files.Rm},
	{name: "trash ls", route: "GET /api/v1/trash",
		help: `  trash ls [--folder FOLDER] [--all]
                                 the trashed nodes, of every folder or of one
`, run: files.TrashLs},
	{name: "trash restore", route: "POST /api/v1/nodes/{nod}/restore",
		help: `  trash restore NODE...          put one or more trashed nodes back where they were
`, run: files.TrashRestore},
	{name: "trash empty", route: "POST /api/v1/trash/empty",
		help: `  trash empty [--folder FOLDER] [--yes]
                                 purge the trash for good, of every folder or of one (asks first)
`, run: files.TrashEmpty},
	{name: "trash rm", route: "DELETE /api/v1/trash/{nod}", reads: []string{"GET /api/v1/trash"},
		help: `  trash rm NODE... [--yes]       purge one or more trashed nodes for good (asks first)
`, run: files.TrashRm},
	{name: "shortcut add", route: "POST /api/v1/nodes/{nod}/shortcuts",
		help: `  shortcut add DIR TARGET [--name NAME]
                                 a shortcut to TARGET, in the directory DIR (both node ids)
`, run: files.ShortcutAdd},
	{name: "unlock", route: "POST /api/v1/nodes/{nod}/unlock",
		help: `  unlock NODE                    break the editing lock on a file
`, run: files.Unlock},
	// put reads the piece limit from info and the new file from its node, and ends an upload it could not record.
	{name: "put", route: "POST /api/v1/uploads",
		more: []string{"PATCH /api/v1/uploads/{upl}", "HEAD /api/v1/uploads/{upl}", "POST /api/v1/uploads/{upl}/commit"},
		reads: []string{"GET /api/v1/info", "GET /api/v1/nodes/{nod}", "DELETE /api/v1/uploads/{upl}",
			"GET /api/v1/folders/{fld}/children", "POST /api/v1/folders/{fld}/directories"},
		help: `  put LOCAL [--folder FOLDER] [DIR] [--name NAME] [--parents] [--replace | --rename] [--piece-size SIZE]
                                 send a file in checked pieces that resume after a cut (DIR: a path or a node id)
  put -r LOCAL_DIR [DIR] [--folder FOLDER] [--name NAME] [--parents] [--replace | --rename] [-j N] [--checksum] [--verbose] [-v]
                                 send a whole directory, making its directories and skipping what is already there
  put --resume UPLOAD [--name NAME] [--replace | --rename]
                                 go on with an upload this client began
`, run: files.Put},
	// get reads the file's node, and a path's directory to find it; a share link is opened and renewed with no sign-in.
	{name: "get", route: "GET /api/v1/nodes/{nod}/content",
		more: []string{"POST /api/v1/share/open", "POST /api/v1/share/renew"},
		reads: []string{"GET /api/v1/nodes/{nod}", "GET /api/v1/folders/{fld}/children",
			"GET /api/v1/nodes/{nod}/children"},
		help: `  get NODE | --folder FOLDER PATH | SHARE-LINK | - | --link-file FILE [DEST] [--overwrite] [--password-stdin] [--piece-size SIZE]
                                 read a file in ranges into DEST.part, resume after a cut, check it, then name it
  get -r NODE | --folder FOLDER PATH [LOCAL_DIR] [--overwrite] [-j N] [--checksum] [--verbose] [-v]
                                 read a whole directory, making its directories and skipping what is already there
`, run: files.Get},
	// edit reads the file's node, its text (get owns that read), and a path's directory (ls owns that read).
	{name: "edit", route: "PUT /api/v1/nodes/{nod}/content",
		reads: []string{"GET /api/v1/nodes/{nod}", "GET /api/v1/nodes/{nod}/content", "GET /api/v1/folders/{fld}/children"},
		help: `  edit NODE | --folder FOLDER PATH
                                 open a text file in $VISUAL, $EDITOR or vi and save the change; a file that changed on
                                 the server is not overwritten: the text is kept and named (exit 8)
`, run: files.Edit},
	{name: "mount", notProbed: "needs FUSE", help: `  mount [flags] DIR                mount the drive with FUSE; writes by default
`, run: mountCommand},
	{name: "umount", notProbed: "needs FUSE", help: `  umount DIR                       unmount a drive mounted with selfcloud
`, run: umountCommand},
	{name: "settings get", route: "GET /api/v1/settings",
		help: `  settings get [KEY] [--json]    the server's live settings and pictures, or one of them (needs an admin key)
`, run: settings.Get},
	// set reads each key's type first, so it can send the value in the shape the server expects.
	{name: "settings set", route: "PATCH /api/v1/settings", reads: []string{"GET /api/v1/settings"},
		help: `  settings set KEY=VALUE... [--json]
                                 change settings; a key the config file or the environment sets is locked
`, run: settings.Set},
	{name: "settings reset", route: "PATCH /api/v1/settings",
		help: `  settings reset KEY... [--json]
                                 remove stored values, so the defaults apply
`, run: settings.Reset},
	{name: "settings logo set", route: "PUT /api/v1/settings/brand/logo",
		help: `  settings logo set FILE [--json]
                                 upload a PNG or SVG as the web interface's logo (the icon: settings icon set)
`, run: settings.LogoSet},
	{name: "settings logo remove", route: "DELETE /api/v1/settings/brand/logo",
		help: `  settings logo remove [--json]  remove the uploaded logo (the icon: settings icon remove)
`, run: settings.LogoRemove},
	{name: "settings icon set", route: "PUT /api/v1/settings/brand/icon",
		help: `  settings icon set FILE [--json]
                                 upload a PNG (square, 512 to 2048 pixels) or SVG as the icon
`, run: settings.IconSet},
	{name: "settings icon remove", route: "DELETE /api/v1/settings/brand/icon",
		help: `  settings icon remove [--json]  remove the uploaded icon
`, run: settings.IconRemove},
	{name: "settings app-icon set", route: "PUT /api/v1/settings/brand/app-icon",
		help: `  settings app-icon set FILE [--json]
                                 upload a square PNG (512 to 2048 pixels) as the installed app's icons, never the favicon
`, run: settings.AppIconSet},
	{name: "settings app-icon remove", route: "DELETE /api/v1/settings/brand/app-icon",
		help: `  settings app-icon remove [--json]
                                 remove the uploaded app icon
`, run: settings.AppIconRemove},
	{name: "admin ls", route: "GET /api/v1/admins",
		help: `  admin ls [--all] [flags]       the installation admins: their email, name, status and sign-in times
`, run: manage.AdminLs},
	{name: "admin add", route: "POST /api/v1/admins",
		help: `  admin add --verification email|link [--name NAME] EMAIL
                                 make a pending installation admin, and show how it verifies (a link only now)
`, run: manage.AdminAdd},
	{name: "admin rm", route: "DELETE /api/v1/admins/{usr}",
		help: `  admin rm USER [--yes]          remove an installation admin (asks first)
`, run: manage.AdminRm},
	// zip create reads the zip's first byte to follow it with --wait, and a path's directory to find its node; both
	// reads belong to the commands that own those routes.
	{name: "zip create", route: "POST /api/v1/zips",
		reads: []string{"GET /api/v1/zips/{zip}", "GET /api/v1/folders/{fld}/children"},
		help: `  zip create NODE... | --folder FOLDER PATH... [--wait] [--wait-timeout DURATION]
                                 zip nodes (ids, or paths in FOLDER) and print the zip's id; --wait follows it until it is ready
`, run: files.ZipCreate},
	{name: "zip get", route: "GET /api/v1/zips/{zip}",
		help: `  zip get ZIP [DEST] [--overwrite] [--piece-size SIZE]
                                 read a ready zip in ranges into DEST.part, resume after a cut, check it, then name it
`, run: files.ZipGet},
	{name: "zip rm", route: "DELETE /api/v1/zips/{zip}",
		help: `  zip rm ZIP... [--yes]          remove zips from the server now, rather than at their expiry
`, run: files.ZipRm},
	{name: "upload ls", help: `  upload ls [--json]             the uploads this client began and can resume
`, run: files.UploadLs},
	{name: "upload cancel", route: "DELETE /api/v1/uploads/{upl}",
		help: `  upload cancel UPLOAD           end an upload; the server drops the bytes it holds
`, run: files.UploadCancel},
	{name: "folder create", route: "POST /api/v1/accounts/{acc}/folders",
		help: `  folder create [--account ACC] [--external-id ID] NAME
                                 make a team space (ACC: an acc_ id, or SELFCLOUD_ACCOUNT)
`, run: manage.FolderCreate},
	// --mine lists the folders the credential reaches, which whoami's route owns.
	{name: "folder ls", route: "GET /api/v1/accounts/{acc}/folders", reads: []string{"GET /api/v1/folders"},
		help: `  folder ls [--account ACC [--external-id ID] | --mine [--hidden]] [--all]
                                 an account's team spaces, or the folders this credential reaches
`, run: manage.FolderLs},
	{name: "folder show", route: "GET /api/v1/accounts/{acc}/folders/{fld}",
		help: `  folder show [--account ACC] FOLDER
                                 one team space: its id, name, settings and times
`, run: manage.FolderShow},
	{name: "folder rename", route: "PATCH /api/v1/accounts/{acc}/folders/{fld}",
		help: `  folder rename [--account ACC] FOLDER NAME
                                 give a team space a new name
`, run: manage.FolderRename},
	{name: "folder rm", route: "DELETE /api/v1/accounts/{acc}/folders/{fld}", reads: []string{"GET /api/v1/accounts/{acc}/folders/{fld}"},
		help: `  folder rm [--account ACC] FOLDER [--yes]
                                 remove a team space with its files and permissions (asks first)
`, run: manage.FolderRm},
	{name: "folder settings set", route: "PATCH /api/v1/folders/{fld}/settings",
		help: `  folder settings set FOLDER [--members-only=B] [--sharing-managers-only=B] [--no-download-for-viewers=B]
                                 [--allow-links=B]
                                 change a team space's restrictions; a token is refused, so the web interface does it
`, run: manage.FolderSettingsSet},
	{name: "folder hide", route: "PUT /api/v1/folders/{fld}/hidden",
		help: `  folder hide FOLDER             take a team space off this person's own list (access is unchanged)
`, run: manage.FolderHide},
	{name: "folder show-again", route: "DELETE /api/v1/folders/{fld}/hidden",
		help: `  folder show-again FOLDER       put a hidden team space back on this person's list
`, run: manage.FolderShowAgain},
	{name: "group create", route: "POST /api/v1/accounts/{acc}/groups",
		help: `  group create [--account ACC] [--external-id ID] NAME
                                 make a group of people
`, run: manage.GroupCreate},
	{name: "group ls", route: "GET /api/v1/accounts/{acc}/groups",
		help: `  group ls [--account ACC] [--all]
                                 the account's groups
`, run: manage.GroupLs},
	{name: "group show", route: "GET /api/v1/accounts/{acc}/groups/{grp}",
		help: `  group show [--account ACC] GROUP
                                 one group
`, run: manage.GroupShow},
	{name: "group rename", route: "PATCH /api/v1/accounts/{acc}/groups/{grp}",
		help: `  group rename [--account ACC] GROUP NAME
                                 give a group a new name
`, run: manage.GroupRename},
	{name: "group rm", route: "DELETE /api/v1/accounts/{acc}/groups/{grp}", reads: []string{"GET /api/v1/accounts/{acc}/groups/{grp}"},
		help: `  group rm [--account ACC] GROUP [--yes]
                                 remove a group, its members and the permissions it holds (asks first)
`, run: manage.GroupRm},
	{name: "group members", route: "GET /api/v1/accounts/{acc}/groups/{grp}/members",
		help: `  group members [--account ACC] GROUP [--all]
                                 the people in a group
`, run: manage.GroupMembers},
	{name: "group add-member", route: "PUT /api/v1/accounts/{acc}/groups/{grp}/members/{usr}",
		help: `  group add-member [--account ACC] GROUP USER
                                 put a person in a group
`, run: manage.GroupAddMember},
	{name: "group remove-member", route: "DELETE /api/v1/accounts/{acc}/groups/{grp}/members/{usr}",
		help: `  group remove-member [--account ACC] GROUP USER
                                 take a person out of a group
`, run: manage.GroupRemoveMember},
	{name: "user grants", route: "GET /api/v1/accounts/{acc}/users/{usr}/grants",
		help: `  user grants [--account ACC] USER
                                 the team spaces shared with a person, and at what level
`, run: manage.UserGrants},
	{name: "user add", route: "POST /api/v1/accounts/{acc}/users",
		help: `  user add [--account ACC] --verification email|link|none [--name NAME] [--locale TAG]
                                 [--role ROLE] [--external-id ID] EMAIL
                                 add a person to the account, and say how they prove their address
`, run: manage.UserAdd},
	{name: "user ls", route: "GET /api/v1/accounts/{acc}/users",
		help: `  user ls [--account ACC] [--all] [--email EMAIL] [--external-id ID]
                                 the account's people
`, run: manage.UserLs},
	{name: "user show", route: "GET /api/v1/accounts/{acc}/users/{usr}",
		help: `  user show [--account ACC] USER
                                 one person: their role, status and limits
`, run: manage.UserShow},
	{name: "user update", route: "PATCH /api/v1/accounts/{acc}/users/{usr}",
		help: `  user update [--account ACC] USER [--name NAME] [--locale TAG] [--role ROLE] [--external-id ID]
                                 [--status active|disabled] [--quota SIZE|default] [--yes]
                                 [--email EMAIL --verification email|link]
                                 change a person's name, role, status, limit or email
`, run: manage.UserUpdate},
	{name: "user rm", route: "DELETE /api/v1/accounts/{acc}/users/{usr}",
		help: `  user rm [--account ACC] USER [--transfer-to USER2 | --delete-files] [--yes]
                                 remove a person; give their My files to another, or delete them (asks first)
`, run: manage.UserRm},
	{name: "user verify", route: "POST /api/v1/accounts/{acc}/users/{usr}/verification",
		help: `  user verify [--account ACC] USER --method email|link|none
                                 verify a pending person, or send their invitation again
`, run: manage.UserVerify},
	{name: "user reset-password", route: "POST /api/v1/accounts/{acc}/users/{usr}/password-reset",
		help: `  user reset-password [--account ACC] USER --method email|link
                                 start a password reset; the person chooses the new password
`, run: manage.UserResetPassword},
	{name: "user sign-in-link", route: "POST /api/v1/accounts/{acc}/users/{usr}/sign-in-links",
		help: `  user sign-in-link [--account ACC] USER [--next PATH]
                                 make a one-time link that signs the person in
`, run: manage.UserSignInLink},
	{name: "user sessions end", route: "POST /api/v1/accounts/{acc}/users/{usr}/sessions/end",
		help: `  user sessions end [--account ACC] USER [--ref REF]
                                 end the person's web sessions: a sign-in link's, or all of them
`, run: manage.UserSessionsEnd},
	{name: "user revoke-tokens", route: "POST /api/v1/accounts/{acc}/users/{usr}/tokens/revoke",
		help: `  user revoke-tokens [--account ACC] USER [--yes]
                                 end every sign-in of the person on every device (asks first)
`, run: manage.UserRevokeTokens},
	// The sharing commands (cli7). Each acts on a node, or on a team folder or an account with --folder and --account.
	{name: "share ls", route: "GET /api/v1/nodes/{nod}/permissions",
		more: []string{"GET /api/v1/accounts/{acc}/folders/{fld}/grants", "GET /api/v1/nodes/{nod}/external-permissions"},
		help: `  share ls NODE | --folder FOLDER [--account ACCOUNT] [--json]
  share ls NODE --external [--json]
                                 who holds a role on a node, or a grant on a team folder; --external: other accounts' addresses
`, run: sharing.ShareLs},
	{name: "share grant", route: "PUT /api/v1/nodes/{nod}/permissions/{subject}",
		more: []string{"PUT /api/v1/accounts/{acc}/folders/{fld}/grants/{usr}", "POST /api/v1/nodes/{nod}/external-permissions"},
		help: `  share grant NODE USER|GROUP --role ROLE [--expires TIME | --expires-in DURATION] [--message TEXT] [--no-notify]
  share grant NODE --external ADDRESS [--expires TIME | --expires-in DURATION]
  share grant --folder FOLDER [--account ACCOUNT] USER --level read|write
                                 give a person or a group a role on a node, or a person a level on a team folder;
                                 --external shares with another account's address, as a viewer
`, run: sharing.ShareGrant},
	{name: "share revoke", route: "DELETE /api/v1/nodes/{nod}/permissions/{subject}",
		more: []string{"DELETE /api/v1/accounts/{acc}/folders/{fld}/grants/{usr}",
			"DELETE /api/v1/nodes/{nod}/external-permissions/{email}"},
		reads: []string{"GET /api/v1/nodes/{nod}"},
		help: `  share revoke NODE USER|GROUP... [--yes]
  share revoke NODE --external ADDRESS [--yes]
  share revoke --folder FOLDER [--account ACCOUNT] USER... [--yes]
                                 take a role or a grant away (asks first)
`, run: sharing.ShareRevoke},
	{name: "share transfer-ownership", route: "POST /api/v1/nodes/{nod}/transfer-ownership",
		reads: []string{"GET /api/v1/nodes/{nod}"},
		help: `  share transfer-ownership NODE --to USER [--yes]
                                 give a file or folder to another user of the account (asks first)
`, run: sharing.TransferOwnership},
	{name: "share no-download", route: "PATCH /api/v1/nodes/{nod}",
		help: `  share no-download NODE on|off   turn the node's no-download rule on or off (needs editor)
`, run: sharing.ShareNoDownload},
	{name: "share editors-can-share", route: "PATCH /api/v1/nodes/{nod}",
		help: `  share editors-can-share NODE on|off  let editors share the node, or not (needs manager)
`, run: sharing.ShareEditorsCanShare},
	{name: "link ls", route: "GET /api/v1/nodes/{nod}/share-links", more: []string{"GET /api/v1/accounts/{acc}/share-links"},
		help: `  link ls NODE [--json]
  link ls --account ACCOUNT [--audience organisation|anyone] [--kind access|drop] [--all]
                                 the share links on a node, or every live link of an account; no secret is shown
`, run: sharing.LinkLs},
	{name: "link create", route: "POST /api/v1/nodes/{nod}/share-links", more: []string{"POST /api/v1/nodes/{nod}/links"},
		help: `  link create NODE [--audience organisation|anyone] [--role ROLE] [--expires TIME | --expires-in DURATION]
                   [--password-file FILE|-] [--drop [--title T] [--message M] [--ask-name] [--notify]]
  link create NODE --signed [--ttl DURATION] [--inline]
                                 make a share link, or a short-lived download address; its address is shown once
`, run: sharing.LinkCreate},
	{name: "link update", route: "PATCH /api/v1/share-links/{shl}",
		help: `  link update LINK [--audience A] [--role R] [--expires T | --expires-in D | --no-expiry]
                   [--password-file FILE|- | --no-password] [--title T] [--message M] [--ask-name[=false]] [--notify[=false]]
                                 change a link; a field not given keeps its value
`, run: sharing.LinkUpdate},
	{name: "link reset", route: "POST /api/v1/share-links/{shl}/reset",
		help: `  link reset LINK                give a link a new secret; the old address stops working, the new one is shown once
`, run: sharing.LinkReset},
	{name: "link rm", route: "DELETE /api/v1/share-links/{shl}",
		more:  []string{"POST /api/v1/accounts/{acc}/share-links/delete-public"},
		reads: []string{"GET /api/v1/accounts/{acc}/share-links"},
		help: `  link rm LINK... [--yes]
  link rm --public [--account ACCOUNT] [--yes]
                                 remove links, or every link of the account that anyone can open (asks first)
`, run: sharing.LinkRm},
	{name: "access ls", route: "GET /api/v1/nodes/{nod}/access-requests", more: []string{"GET /api/v1/access-requests"},
		help: `  access ls NODE | --pending [--all]
                                 the access requests on a node, or the pending ones the caller may decide
`, run: sharing.AccessLs},
	{name: "access approve", route: "POST /api/v1/access-requests/{arq}/approve",
		help: `  access approve REQUEST... [--role viewer|commenter|editor]
                                 give the people the role they asked for, or another one
`, run: sharing.AccessApprove},
	{name: "access deny", route: "POST /api/v1/access-requests/{arq}/deny",
		help: `  access deny REQUEST...         refuse the requests
`, run: sharing.AccessDeny},
	{name: "shared", route: "GET /api/v1/shared",
		more:      []string{"GET /api/v1/shared/external"},
		notProbed: "needs a device token (an account key has no shared items); internal/cli/sharing records its calls",
		help: `  shared [--recent] [--all]      what other people shared with the signed-in person
  shared --external              what other accounts shared with your email address (one page; a terminal's device token reads it like a session)
`, run: sharing.Shared},
	{name: "webhook add", route: "POST /api/v1/accounts/{acc}/webhooks",
		help: `  webhook add --account ACC --endpoint ADDRESS --event TYPE... [--description TEXT]
                                 add a webhook; its signing secret is printed once
`, run: ops.WebhookAdd},
	{name: "webhook ls", route: "GET /api/v1/accounts/{acc}/webhooks",
		help: `  webhook ls --account ACC [--all]
                                 the account's webhooks
`, run: ops.WebhookLs},
	{name: "webhook show", route: "GET /api/v1/accounts/{acc}/webhooks/{hook}",
		help: `  webhook show --account ACC HOOK
                                 one webhook and its newest deliveries (never its secret)
`, run: ops.WebhookShow},
	{name: "webhook update", route: "PATCH /api/v1/accounts/{acc}/webhooks/{hook}",
		help: `  webhook update --account ACC HOOK [--endpoint ADDRESS] [--event TYPE...] [--description TEXT] [--state active|paused]
                                 change what is given
`, run: ops.WebhookUpdate},
	{name: "webhook rm", route: "DELETE /api/v1/accounts/{acc}/webhooks/{hook}",
		help: `  webhook rm --account ACC HOOK [--yes]
                                 remove a webhook and its delivery log (asks first)
`, run: ops.WebhookRm},
	{name: "webhook rotate-secret", route: "POST /api/v1/accounts/{acc}/webhooks/{hook}/secret",
		help: `  webhook rotate-secret --account ACC HOOK [--yes]
                                 make a new signing secret and print it once (asks first)
`, run: ops.WebhookRotateSecret},
	{name: "webhook test", route: "POST /api/v1/accounts/{acc}/webhooks/{hook}/test",
		help: `  webhook test --account ACC HOOK
                                 queue a test event for the webhook
`, run: ops.WebhookTest},
	{name: "webhook deliveries", route: "GET /api/v1/accounts/{acc}/webhooks/{hook}/deliveries",
		help: `  webhook deliveries --account ACC HOOK [--all]
                                 the webhook's delivery log
`, run: ops.WebhookDeliveries},
	{name: "webhook retry", route: "POST /api/v1/accounts/{acc}/webhooks/{hook}/deliveries/{dlv}/retry",
		help: `  webhook retry --account ACC HOOK DELIVERY
                                 queue a failed delivery again
`, run: ops.WebhookRetry},
	{name: "import sources", route: "GET /api/v1/imports/sources",
		help: `  import sources                 the import sources, and whether the account has each on
`, run: ops.ImportSources},
	{name: "import show", route: "GET /api/v1/imports/{imp}",
		help: `  import show IMPORT             an import's state and counts
`, run: ops.ImportShow},
	{name: "import items", route: "GET /api/v1/imports/{imp}/items",
		help: `  import items IMPORT [--after SEQ] [--limit N] [--all]
                                 the items of an import, in order
`, run: ops.ImportItems},
	{name: "import pause", route: "POST /api/v1/imports/{imp}/pause",
		help: `  import pause IMPORT            stop a queued or running import at its next checkpoint
`, run: ops.ImportPause},
	{name: "import archive set", route: "PUT /api/v1/accounts/{acc}/imports/archive",
		help: `  import archive set --account ACC on|off
                                 turn the archive import source on or off for an account
`, run: ops.ImportArchiveSet},
	{name: "job show", route: "GET /api/v1/jobs/{job}",
		help: `  job show JOB [--wait [--wait-timeout DURATION]]
                                 a job's state; --wait follows it to its end
`, run: ops.JobShow},
	{name: "account create", route: "POST /api/v1/accounts",
		help: `  account create [--external-id ID] [--quota SIZE] NAME
  account create --owner-email EMAIL --owner-verification email|link|none [--owner-name NAME] [--owner-locale TAG] NAME
                                 make an account, and with the owner flags its first owner
`, run: manage.AccountCreate},
	{name: "account ls", route: "GET /api/v1/accounts",
		help: `  account ls [--all] [--status active|suspended] [--external-id ID] [--search TEXT]
                                 the accounts
`, run: manage.AccountLs},
	{name: "account show", route: "GET /api/v1/accounts/{acc}",
		help: `  account show [--account ACCOUNT]
                                 one account
`, run: manage.AccountShow},
	{name: "account update", route: "PATCH /api/v1/accounts/{acc}", reads: []string{"GET /api/v1/accounts/{acc}"},
		help: `  account update [--account ACCOUNT] [--name NAME] [--external-id ID] [--quota SIZE] [--status active|suspended] [--yes]
                                 change what is given; suspending asks first
`, run: manage.AccountUpdate},
	{name: "account rm", route: "DELETE /api/v1/accounts/{acc}", reads: []string{"GET /api/v1/accounts/{acc}"},
		help: `  account rm [--account ACCOUNT] [--yes]
                                 remove an account and everything in it (asks first)
`, run: manage.AccountRm},
	{name: "account usage", route: "GET /api/v1/accounts/{acc}/usage",
		help: `  account usage [--account ACCOUNT]
                                 an account's usage and limits
`, run: manage.AccountUsage},
	{name: "account audit export", route: "GET /api/v1/accounts/{acc}/audit/export",
		help: `  account audit export [--account ACCOUNT] [--since TIME] [--until TIME] [--action ACTION] [--actor ID] [-o FILE] [--force]
                                 the audit log as CSV, streamed to standard output or a file
`, run: manage.AccountAuditExport},
	{name: "account audit", route: "GET /api/v1/accounts/{acc}/audit",
		help: `  account audit [--account ACCOUNT] [--all] [--action ACTION] [--actor ID] [--since TIME] [--until TIME]
                                 an account's audit log, newest first
`, run: manage.AccountAudit},
	{name: "account key create", route: "POST /api/v1/accounts/{acc}/keys",
		help: `  account key create --account ACC [--expires TIME] NAME
                                 make an account key and print it once (needs an admin key)
`, run: ops.AccountKeyCreate},
	{name: "account key ls", route: "GET /api/v1/accounts/{acc}/keys",
		help: `  account key ls --account ACC   an account's keys (needs an admin key)
`, run: ops.AccountKeyLs},
	{name: "account key revoke", route: "DELETE /api/v1/accounts/{acc}/keys/{key}",
		help: `  account key revoke --account ACC KEY [--yes]
                                 revoke a key now (asks first; needs an admin key)
`, run: ops.AccountKeyRevoke},
	{name: "account quota-warning show", route: "GET /api/v1/accounts/{acc}/quota-warning",
		help: `  account quota-warning show --account ACC
                                 the share of the quota at which quota.warning is sent
`, run: ops.AccountQuotaWarningShow},
	{name: "account quota-warning set", route: "PUT /api/v1/accounts/{acc}/quota-warning",
		help: `  account quota-warning set --account ACC PERCENT
                                 warn at PERCENT, a whole number from 1 to 99
`, run: ops.AccountQuotaWarningSet},
	{name: "account quota-warning clear", route: "DELETE /api/v1/accounts/{acc}/quota-warning",
		help: `  account quota-warning clear --account ACC
                                 set the warning back to the default
`, run: ops.AccountQuotaWarningClear},
	{name: "storage policy show", route: "GET /api/v1/accounts/{acc}/storage-policy",
		help: `  storage policy show [--account ACC] [--json]
                                 the account's default storage limit for each user
`, run: manage.StoragePolicyShow},
	{name: "storage policy set", route: "PATCH /api/v1/accounts/{acc}/storage-policy",
		help: `  storage policy set [--account ACC] --user-quota SIZE [--json]
                                 set each user's default limit; 0 is no limit
`, run: manage.StoragePolicySet},
	{name: "storage usage", route: "GET /api/v1/accounts/{acc}/storage",
		help: `  storage usage [--account ACC] [--users-limit N] [--all] [--json]
                                 the account's storage, its folders, and its users' totals
`, run: manage.StorageUsage},
	{name: "storage largest", route: "GET /api/v1/accounts/{acc}/storage/largest",
		help: `  storage largest [--account ACC] [--folder FOLDER] [--all] [--json]
                                 the largest files in the account's team spaces
`, run: manage.StorageLargest},
	// The label field commands (cli9b4). A field is defined by the account's owner or key. Archiving or restoring a
	// choice by its id reads the field's choices first, to send each choice's name, which the update route requires.
	{name: "label field add", route: "POST /api/v1/accounts/{acc}/label-fields",
		help: `  label field add [--account ACC] --type TYPE [--restricted] [--choice NAME]... NAME
                                 define a label field (TYPE: text, number, date, user or choice)
`, run: manage.LabelFieldAdd},
	{name: "label field update", route: "PATCH /api/v1/accounts/{acc}/label-fields/{lbf}",
		reads: []string{"GET /api/v1/label-fields"},
		help: `  label field update [--account ACC] FIELD [--name NAME] [--type TYPE] [--restricted true|false]
                     [--add-choice NAME]... [--rename-choice ID=NAME]... [--archive-choice ID]... [--restore-choice ID]...
                                 change what is given; an archived choice keeps the values that use it
`, run: manage.LabelFieldUpdate},
	{name: "label field rm", route: "DELETE /api/v1/accounts/{acc}/label-fields/{lbf}",
		help: `  label field rm [--account ACC] FIELD [--yes]
                                 remove a label field and every value it holds on files (asks first)
`, run: manage.LabelFieldRm},
	{name: "label field ls", route: "GET /api/v1/label-fields",
		help: `  label field ls [--json]        the account's label fields, their choices and, with an account key, how many values each holds
`, run: manage.LabelFieldList},
	// The node label commands (cli11f).
	{name: "label show", route: "GET /api/v1/nodes/{nod}/labels",
		help: `  label show NODE [--json]       the label values of a node
`, run: files.LabelShow},
	{name: "label set", route: "PUT /api/v1/nodes/{nod}/labels/{lbf}",
		reads: []string{"GET /api/v1/nodes/{nod}/labels"},
		help: `  label set NODE FIELD VALUE     set a label field's value on a node (FIELD is its lbf_ id)
`, run: files.LabelSet},
	{name: "label clear", route: "DELETE /api/v1/nodes/{nod}/labels/{lbf}",
		help: `  label clear NODE FIELD [--yes] remove a label field's value from a node (asks first)
`, run: files.LabelClear},
	// The sharing policy commands (cli9b4; the external-sharing switch is xs4).
	{name: "sharing policy show", route: "GET /api/v1/accounts/{acc}/sharing-policy",
		help: `  sharing policy show [--account ACC]
                                 the account's switches for public links, comments, who viewed and external sharing
`, run: manage.SharingPolicyShow},
	{name: "sharing policy set", route: "PATCH /api/v1/accounts/{acc}/sharing-policy",
		help: `  sharing policy set [--account ACC] [--public-links true|false] [--comments true|false]
                     [--who-viewed true|false] [--external-sharing true|false] [--yes]
                                 change the switches given; turning public links off asks first
`, run: manage.SharingPolicySet},
	// The embed site commands.
	{name: "embed show", route: "GET /api/v1/accounts/{acc}/embed",
		help: `  embed show [--account ACC] [--json]
                                 the sites that may show the account's pages in a frame
`, run: manage.EmbedShow},
	{name: "embed set", route: "PUT /api/v1/accounts/{acc}/embed",
		help: `  embed set [--account ACC] ORIGIN... | --clear [--yes]
                                 replace the account's embed sites; clearing asks first
`, run: manage.EmbedSet},
	{name: "star", route: "PUT /api/v1/nodes/{nod}/star",
		notProbed: "needs a device token; internal/cli/files records its calls",
		help: `  star NODE...                   star one or more nodes
`, run: files.Star},
	{name: "unstar", route: "DELETE /api/v1/nodes/{nod}/star",
		notProbed: "needs a device token; internal/cli/files records its calls",
		help: `  unstar NODE...                 remove the star from one or more nodes
`, run: files.Unstar},
	{name: "starred", route: "GET /api/v1/starred",
		notProbed: "needs a device token; internal/cli/files records its calls",
		help: `  starred [--all] [--type TYPE] [--modified-after TIME] [--modified-before TIME]
                                 the person's starred nodes, newest star first
`, run: files.Starred},
	{name: "recent", route: "GET /api/v1/recent",
		notProbed: "needs a device token; internal/cli/files records its calls",
		help: `  recent [--all] [--type TYPE] [--modified-after TIME] [--modified-before TIME]
                                 the nodes the person viewed or edited last, newest first
`, run: files.Recent},
	{name: "changes", route: "GET /api/v1/changes/start", more: []string{"GET /api/v1/changes"},
		help: `  changes [--space FOLDER] [--cursor TOKEN] [--limit N] [--follow]
                                 what changed in a space (or the whole account) since a cursor; --follow waits for
                                 each next change until interrupted
`, run: files.Changes},
	{name: "comment ls", route: "GET /api/v1/nodes/{nod}/comments",
		help: `  comment ls NODE [--all] [--replies CMT]
                                 a node's comments, newest first, or one comment's replies
`, run: files.CommentLs},
	{name: "comment add", route: "POST /api/v1/nodes/{nod}/comments",
		notProbed: "needs a device token; internal/cli/files records its calls",
		help: `  comment add NODE (--text TEXT | --text-file FILE) [--reply-to CMT]
                                 comment on a node, or reply to a top-level comment
`, run: files.CommentAdd},
	{name: "activity", route: "GET /api/v1/nodes/{nod}/activity",
		help: `  activity NODE [--all] [--kind KIND]
                                 a node's audit trail, newest first; KIND is content, comment, access or label
`, run: files.Activity},

	{name: "search", route: "GET /api/v1/search",
		help: `  search [QUERY] [--in name|content] [--kind file|dir|shortcut] [--type TYPE] [--ext LIST]
         [--modified-after TIME] [--modified-before TIME] [--created-after TIME] [--created-before TIME]
         [--size-min SIZE] [--size-max SIZE] [--label FIELD:VALUE]... [--scope NODE]
         [--newest] [--starred] [--shared] [--limit N] [--all]
                                 find nodes by name or content, and by their filters
`, run: files.Search},
	{name: "people find", route: "GET /api/v1/directory",
		help: `  people find [QUERY] [--kind user|group|all]
                                 the account's people and groups
`, run: manage.PeopleFind},
	{name: "tag ls", route: "GET /api/v1/nodes/{nod}/tags", more: []string{"GET /api/v1/media/tags"},
		help: `  tag ls NODE...                 an audio file's title, artist, album and duration
`, run: files.TagLs},

	{name: "doc new", route: "POST /api/v1/nodes/{nod}/documents",
		help: `  doc new DIR (--type TYPE | --template TEMPLATE) [--name NAME]
                                 a new document in a directory, from a type or a template
`, run: files.DocNew},
	{name: "template ls", route: "GET /api/v1/templates",
		help: `  template ls --kind KIND [--limit N] [--all]
                                 the built-in and account templates of a kind
`, run: files.TemplateLs},
	{name: "template folder show", route: "GET /api/v1/accounts/{acc}/templates",
		help: `  template folder show [--account ACC]
                                 the folder whose files this account may use as templates
`, run: manage.TemplateFolderShow},
	{name: "template folder set", route: "PUT /api/v1/accounts/{acc}/templates",
		help: `  template folder set (DIR | --clear) [--account ACC]
                                 choose or clear the folder whose files an account may use as templates
`, run: manage.TemplateFolderSet},

	{name: "version ls", route: "GET /api/v1/nodes/{nod}/versions",
		help: `  version ls NODE [--json]       a file's versions, the current content first
`, run: files.VersionLs},
	{name: "version get", route: "GET /api/v1/nodes/{nod}/versions/{ver}/content",
		more:  []string{"GET /api/v1/nodes/{nod}/versions"},
		reads: []string{"GET /api/v1/nodes/{nod}"},
		help: `  version get NODE VER [DEST] [--overwrite] [transfer flags]
                                 download one version, resuming a part file as get does
`, run: files.VersionGet},
	{name: "version label", route: "PATCH /api/v1/nodes/{nod}/versions/{ver}",
		help: `  version label NODE VER [--label TEXT] [--keep|--no-keep]
                                 change a version's label, or whether the file keeps it for good
`, run: files.VersionLabel},
	{name: "version restore", route: "POST /api/v1/nodes/{nod}/versions/{ver}/restore",
		reads: []string{"GET /api/v1/nodes/{nod}"},
		help: `  version restore NODE VER       make a version the file's current content (the replaced content is kept)
`, run: files.VersionRestore},
	{name: "version rm", route: "DELETE /api/v1/nodes/{nod}/versions/{ver}",
		help: `  version rm NODE VER [--yes]    remove one version from the server (asks first)
`, run: files.VersionRm},

	{name: "thumbnail", route: "GET /api/v1/nodes/{nod}/thumbnail",
		help: `  thumbnail NODE DEST [--size PIXELS] [--wait-timeout DURATION] [--force]
                                 the server's preview of a file, written to DEST; a pending one is waited for
`, run: files.Thumbnail},
	{name: "export", route: "POST /api/v1/nodes/{nod}/exports",
		more: []string{"GET /api/v1/nodes/{nod}/exports/{drv}"},
		help: `  export NODE --format FORMAT [DEST] [--wait-timeout DURATION] [--force] [--piece-size SIZE]
                                 [--stall-timeout DURATION]
                                 convert a file to another format and download it
`, run: files.Export},
}

// remote runs the remote command whose words start args. It reports false when no command matches.
func remote(args []string, stdout, stderr io.Writer) (int, bool) {
	for _, c := range remoteCommands {
		words := strings.Fields(c.name)
		if len(args) < len(words) {
			continue
		}
		match := true
		for i, w := range words {
			if args[i] != w {
				match = false
				break
			}
		}
		if match {
			return c.run(args[len(words):], stdout, stderr), true
		}
	}
	return 0, false
}

// isRemoteCommand reports whether args name a remote command other than update, without running it.
func isRemoteCommand(args []string) bool {
	for _, c := range remoteCommands {
		if c.name == "update" {
			continue
		}
		words := strings.Fields(c.name)
		if len(args) < len(words) {
			continue
		}
		match := true
		for i, w := range words {
			if args[i] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
