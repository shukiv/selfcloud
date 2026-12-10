// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"reflect"
	"sync"
	"testing"
)

// mapID tells two icon maps apart by identity: a map drawn once and shared is the same map.
func mapID(m map[string]icon) uintptr { return reflect.ValueOf(m).Pointer() }

func markArt(t *testing.T, accent string) (brandInfo, iconArt) {
	t.Helper()
	info := newBrandInfo("Cache Test", accent, true)
	pick, err := pickIcons(nil, nil, nil, info)
	if err != nil {
		t.Fatal(err)
	}
	return info, pick.art
}

// TestDrawnArtIsDrawnOncePerAccentAndArt: builds with the same accent and art share one drawing, also when they ask together;
// another accent draws its own; and the oldest drawing is dropped past the cap. It is not parallel: the package's parallel
// tests build brands too, and could push its keys out of the small cache while it looks.
func TestDrawnArtIsDrawnOncePerAccentAndArt(t *testing.T) {
	info, art := markArt(t, "#1A2B3C")
	first, og, err := drawnArt(info, art)
	if err != nil || len(first) == 0 || len(og.data) == 0 {
		t.Fatalf("drawnArt = %d icons, %d preview bytes, %v", len(first), len(og.data), err)
	}
	// A different name with the same accent and art takes the same pictures: the name is not drawn.
	renamed := newBrandInfo("Another Name", "#1A2B3C", true)
	var wg sync.WaitGroup
	ids := make([]uintptr, 8)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, _, err := drawnArt(renamed, art)
			if err != nil {
				t.Error(err)
			}
			ids[i] = mapID(m)
		}()
	}
	wg.Wait()
	for i, id := range ids {
		if id != mapID(first) {
			t.Fatalf("build %d drew its own icons", i)
		}
	}

	other, otherArt := markArt(t, "#3C2B1A")
	m, _, err := drawnArt(other, otherArt)
	if err != nil || mapID(m) == mapID(first) {
		t.Fatalf("another accent shared the drawing (err %v)", err)
	}

	// artCacheMax more accents push the first one out, so it is drawn again, to the same bytes.
	for i := 0; i < artCacheMax; i++ {
		b, a := markArt(t, []string{"#101010", "#202020", "#303030", "#404040", "#505050", "#606060"}[i])
		if _, _, err := drawnArt(b, a); err != nil {
			t.Fatal(err)
		}
	}
	again, _, err := drawnArt(info, art)
	if err != nil || mapID(again) == mapID(first) {
		t.Fatalf("the oldest drawing was kept past the cap (err %v)", err)
	}
	if !reflect.DeepEqual(again, first) {
		t.Fatal("drawing the same accent and art again gave other bytes")
	}
}
