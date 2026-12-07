// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/names"
)

// validNodeID reports whether an id has the shape the node routes and the cache paths need.
func validNodeID(s string) bool { return id.Valid("nod", s) }

// maxNameBytes is the longest name the mount shows. A directory entry and a block path both stay within it.
const maxNameBytes = 255

// truncateBytes cuts s to at most n bytes, without leaving half a rune.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n < 1 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// idPart is the random part of a node id, after its "nod_" prefix.
func idPart(nodeID string) string { return strings.TrimPrefix(nodeID, "nod_") }

// leftOutReason says why a node cannot be shown at all, or "" when it can.
func leftOutReason(n Node) string {
	switch {
	case !validNodeID(n.ID):
		return "its id is not valid"
	case !utf8.ValidString(n.Name):
		return "its name is not valid UTF-8"
	case n.Name == "" || n.Name == "." || n.Name == "..":
		return "its name cannot be shown"
	case strings.ContainsAny(n.Name, "/\x00"):
		return "its name cannot be shown"
	}
	return ""
}

// assignNames gives every node its shown name. Real names are placed first and never change; a name over the limit, or
// a duplicate real name, takes a "~<id>" suffix before its extension, and the id part grows until the name is unique.
// It processes the nodes in id order, so the result does not depend on the listing order.
func assignNames(nodes []Node) map[string]string {
	sorted := append([]Node(nil), nodes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	shown := make(map[string]string, len(sorted))
	taken := make(map[string]bool, len(sorted))
	needsSuffix := make(map[string]bool)
	for _, n := range sorted {
		if len(n.Name) > maxNameBytes || taken[n.Name] {
			needsSuffix[n.ID] = true
			continue
		}
		taken[n.Name] = true
		shown[n.ID] = n.Name
	}
	for _, n := range sorted {
		if needsSuffix[n.ID] {
			shown[n.ID] = suffixedName(n.Name, idPart(n.ID), taken)
		}
	}
	return shown
}

// suffixedName builds a name that is not in taken: the base cut to fit, "~", as many id characters as it takes, and
// the extension when it is a plausible one.
func suffixedName(name, random string, taken map[string]bool) string {
	ext := ""
	if e := filepath.Ext(name); len(e) >= 2 && len(e) <= 32 {
		ext = e
	}
	base := strings.TrimSuffix(name, ext)
	for l := 8; l <= len(random); l++ {
		cand := buildName(base, random[:l], ext)
		if !taken[cand] {
			taken[cand] = true
			return cand
		}
	}
	// The whole random part is not enough only when a real name already holds it; a counter then tells it apart.
	suffix := "~" + random + ext
	for i := 2; ; i++ {
		extra := "~" + strconv.Itoa(i)
		budget := maxNameBytes - len(suffix) - len(extra)
		if budget < 0 {
			budget = 0
		}
		cand := truncateBytes(base, budget) + suffix + extra
		if !taken[cand] {
			taken[cand] = true
			return cand
		}
	}
}

// buildName cuts base to leave room for "~", the id characters and the extension within the name limit.
func buildName(base, random, ext string) string {
	suffix := "~" + random + ext
	budget := maxNameBytes - len(suffix)
	if budget < 0 {
		budget = 0
	}
	return truncateBytes(base, budget) + suffix
}

// uniqueName appends " (2)", " (3)", … until the name's cleaned key is one no sibling holds, as davUniqueName does.
func uniqueName(name string, taken map[string]bool) string {
	_, key, err := names.Clean(name)
	if err != nil {
		return name
	}
	cand, candKey := name, key
	for i := 2; taken[candKey]; i++ {
		suffix := fmt.Sprintf(" (%d)", i)
		base := strings.TrimRight(truncateBytes(name, maxNameBytes-len(suffix)), " ")
		cand = base + suffix
		if _, candKey, err = names.Clean(cand); err != nil {
			return name
		}
	}
	taken[candKey] = true
	return cand
}
