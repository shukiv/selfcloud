// SPDX-License-Identifier: AGPL-3.0-or-later

package sharing

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/shukiv/selfcloud/internal/cli/cmdkit"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/output"
)

// requestableRoles are the roles the API lets a request ask for, and a decision give.
var requestableRoles = []string{"viewer", "commenter", "editor"}

// AccessLs is `selfcloud access ls`: the access requests on a node, or with --pending the pending ones the caller may decide.
func AccessLs(args []string, stdout, stderr io.Writer) int {
	var pending, all bool
	r, code, ok := begin("access ls", args, stdout, stderr, func(set *flag.FlagSet) {
		set.BoolVar(&pending, "pending", false, "the pending requests, on every node the caller may share, instead of one node's")
		set.BoolVar(&all, "all", false, "follow the cursor and print every page")
	})
	if !ok {
		return code
	}
	path := "/api/v1/access-requests"
	switch {
	case pending && len(r.pos) == 0:
	case !pending && len(r.pos) == 1:
		nodeID, err := cmdkit.IDArg("nod", "a node", r.pos[0])
		if err != nil {
			return r.fail(err)
		}
		path = nodePath(nodeID, "/access-requests")
	default:
		return r.fail(exitcode.Usagef("access ls takes one node id, or --pending"))
	}
	c, err := r.connect()
	if err != nil {
		return r.fail(err)
	}
	items, next, err := files.ListPages(c, path, nil, all)
	if err != nil {
		return r.fail(err)
	}
	r.listNotice(next)
	return r.printList(items, []string{"ID", "NODE", "USER", "NAME", "ROLE", "STATUS", "CREATED"},
		[]string{"id", "node_id", "user_id", "user_name", "role", "status", "created_at"})
}

// AccessApprove is `selfcloud access approve`: gives the person the role asked for, or the one named with --role.
func AccessApprove(args []string, stdout, stderr io.Writer) int {
	var role string
	r, code, ok := begin("access approve", args, stdout, stderr, func(set *flag.FlagSet) {
		set.StringVar(&role, "role", "", "give this role instead of the one asked for: viewer, commenter or editor")
	})
	if !ok {
		return code
	}
	if role != "" && !validRole(role, requestableRoles) {
		return r.fail(exitcode.Usagef("--role is viewer, commenter or editor"))
	}
	var body any
	if role != "" {
		body = map[string]any{"role": role}
	}
	return r.decide("approve", body)
}

// AccessDeny is `selfcloud access deny`: refuses the requests.
func AccessDeny(args []string, stdout, stderr io.Writer) int {
	r, code, ok := begin("access deny", args, stdout, stderr, nil)
	if !ok {
		return code
	}
	return r.decide("deny", nil)
}

// decide approves or denies each request named, and reports each.
func (r *run) decide(verb string, body any) int {
	if len(r.pos) == 0 {
		return r.fail(exitcode.Usagef("access %s takes one or more request ids (arq_...)", verb))
	}
	for _, a := range r.pos {
		if _, err := cmdkit.IDArg("arq", "an access request", a); err != nil {
			return r.fail(err)
		}
	}
	c, err := r.connect()
	if err != nil {
		return r.fail(err)
	}
	outs := make([]outcome, 0, len(r.pos))
	for _, a := range r.pos {
		if _, err := files.Send(c, "POST", "/api/v1/access-requests/"+a+"/"+verb, nil, body); err != nil {
			outs = append(outs, failedOutcome(a, err))
			continue
		}
		outs = append(outs, doneOutcome(a))
	}
	return r.report(outs)
}

// Shared is `selfcloud shared`: what other people shared with the caller.
func Shared(args []string, stdout, stderr io.Writer) int {
	var recent, all, external bool
	r, code, ok := begin("shared", args, stdout, stderr, func(set *flag.FlagSet) {
		set.BoolVar(&recent, "recent", false, "the most recently shared first")
		set.BoolVar(&all, "all", false, "follow the cursor and print every page")
		set.BoolVar(&external, "external", false, "what other accounts shared with your email address")
	})
	if !ok {
		return code
	}
	if len(r.pos) != 0 {
		return r.fail(exitcode.Usagef("shared takes no arguments"))
	}
	if external && (recent || all) {
		return r.fail(exitcode.Usagef("shared --external takes no --recent or --all"))
	}
	if external {
		return r.sharedExternal()
	}
	c, err := r.connect()
	if err != nil {
		return r.fail(err)
	}
	items := []json.RawMessage{}
	cursor := ""
	var next string
	drive := files.Drive{C: c}
	for {
		page, err := drive.SharedWithMe(context.Background(), files.SharedQuery{Recent: recent}, cursor)
		if err != nil {
			return r.fail(err)
		}
		for _, item := range page.Items {
			items = append(items, item.Raw)
		}
		next = page.Next
		if !all || next == "" {
			break
		}
		if next == cursor {
			return r.fail(fmt.Errorf("the server gave the same cursor twice; the listing stopped"))
		}
		cursor = next
	}
	r.listNotice(next)
	return r.printList(items, []string{"ID", "KIND", "ROLE", "NAME", "SHARED", "PLACE"},
		[]string{"id", "kind", "role", "name", "shared_at", "place"})
}

// sharedExternal lists what other accounts shared with the caller's email address: one page. A terminal's device token
// reads the list as a session does (decision 203); an unproved address is told to prove it. Proving an address stays in
// the web interface.
func (r *run) sharedExternal() int {
	c, err := r.connect()
	if err != nil {
		return r.fail(err)
	}
	resp, err := files.Send(c, "GET", "/api/v1/shared/external", nil, nil)
	if err != nil {
		return r.fail(err)
	}
	if r.G.JSON {
		if err := output.Indented(r.out, resp.Body); err != nil {
			return r.fail(err)
		}
		return exitcode.OK
	}
	var doc struct {
		Items       []json.RawMessage `json:"items"`
		EmailProved bool              `json:"email_proved"`
	}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return r.fail(fmt.Errorf("the server's answer is not a document"))
	}
	if code := r.printList(doc.Items, []string{"ID", "KIND", "ROLE", "NAME", "ACCOUNT", "BY", "EXPIRES"},
		[]string{"id", "kind", "role", "name", "account_name", "shared_by_name", "expires_at"}); code != exitcode.OK {
		return code
	}
	if !doc.EmailProved {
		_, _ = fmt.Fprintln(r.err, "selfcloud: your email address is not proved; prove it in the web interface to see what other accounts shared with you")
	}
	return exitcode.OK
}
