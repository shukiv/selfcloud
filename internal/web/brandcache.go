// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"image/color"
	"sync"
)

// The app icons and the link-preview picture depend only on the accent and the art: their validators are built from exactly
// these. Drawing them is most of the CPU a server spends building its brand, so a brand built again with the same accent and
// art (a Settings save that changes only the name, a restart of the handler, every server a test starts) takes the pictures
// drawn the first time. They are never changed once built, so they are shared as they are. Each key is drawn once even when
// several builds ask for it together.
type artKey struct {
	hex    string
	accent color.RGBA
	label  string
	sum    string
	bleed  bool
}

type artSlot struct {
	once  sync.Once
	icons map[string]icon
	og    ogImage
	err   error
}

// artCacheMax bounds the memory: the last few accents and pictures an installation used (each set is a few hundred kilobytes).
const artCacheMax = 4

var artCache struct {
	sync.Mutex
	order []artKey
	slots map[artKey]*artSlot
}

// drawnArt returns the icons and the preview picture for this accent and art, drawing them only the first time.
func drawnArt(b brandInfo, art iconArt) (map[string]icon, ogImage, error) {
	k := artKey{hex: b.hex, accent: b.accent, label: art.label, sum: art.sum, bleed: art.bleed}
	artCache.Lock()
	if artCache.slots == nil {
		artCache.slots = make(map[artKey]*artSlot)
	}
	s := artCache.slots[k]
	if s == nil {
		s = &artSlot{}
		if len(artCache.order) == artCacheMax {
			delete(artCache.slots, artCache.order[0])
			artCache.order = artCache.order[1:]
		}
		artCache.order = append(artCache.order, k)
		artCache.slots[k] = s
	}
	artCache.Unlock()
	s.once.Do(func() {
		icons, err := buildIcons(b, art)
		if err != nil {
			s.err = fmt.Errorf("web: cannot draw the app icons: %w", err)
			return
		}
		og, err := buildOGImage(b, art)
		if err != nil {
			s.err = fmt.Errorf("web: cannot draw the link-preview image: %w", err)
			return
		}
		s.icons, s.og = icons, og
	})
	return s.icons, s.og, s.err
}
