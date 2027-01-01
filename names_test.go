package main

// Checks the clip title names (12 Oct 2026). Run:  go test -run Names -v .

import (
	"fmt"
	"strings"
	"testing"
)

func namedFor(kind string, versus int, kills []KillOut, rp *roundPlayer, won bool, side string, round int) HighlightOut {
	h := HighlightOut{Round: round, Kills: len(kills), Kind: kind, Versus: versus}
	nameHighlight(&h, kills, withEnemyFirst(kills), rp, won, side)
	return h
}

func plainKills(n int, weapon string) []KillOut {
	var out []KillOut
	for i := 0; i < n; i++ {
		out = append(out, KillOut{Killer: "76561198000000001", Weapon: weapon, Time: float64(10 + i*8), Tick: 1000 + i*1000, HP: 100})
	}
	return out
}

func TestNamesFourKillClutchIsNotJustOneVersusOne(t *testing.T) {
	// The 4K that ended as a 1v1: it must say 4K, and still show the 1v1.
	for round := 1; round <= 30; round++ {
		h := namedFor("clutch", 1, plainKills(4, "AK-47"), nil, true, "T", round)
		all := h.Title + " | " + strings.Join(h.Tags, " | ")
		if !strings.Contains(h.Title, "4K") {
			t.Fatalf("round %d: a 4K clutch was named %q", round, all)
		}
		if !strings.Contains(all, "1v1") {
			t.Fatalf("round %d: the 1v1 is missing from %q", round, all)
		}
	}
}

func TestNamesOneTapsInAClutchAreShown(t *testing.T) {
	kills := plainKills(3, "AK-47")
	for i := range kills {
		kills[i].Headshot, kills[i].Shot, kills[i].Spray = true, 1, i+1
	}
	h := namedFor("clutch", 3, kills, nil, true, "T", 7)
	if h.Title != "ONE TAP CLUTCH" {
		t.Fatalf("three one taps in a 1v3 were named %q", h.Title)
	}
	if len(h.Tags) == 0 || h.Tags[0] != "1v3 clutch" {
		t.Fatalf("the 1v3 should be the first extra, got %v", h.Tags)
	}
}

func TestNamesSameHighlightSameName(t *testing.T) {
	a := namedFor("multiKill", 0, plainKills(3, "M4A4"), nil, true, "CT", 12)
	b := namedFor("multiKill", 0, plainKills(3, "M4A4"), nil, true, "CT", 12)
	if a.Title != b.Title || strings.Join(a.Tags, "|") != strings.Join(b.Tags, "|") {
		t.Fatalf("the same highlight got two names: %q and %q", a.Title, b.Title)
	}
}

func TestNamesVariety(t *testing.T) {
	seen := map[string]bool{}
	for round := 1; round <= 24; round++ {
		seen[namedFor("multiKill", 0, plainKills(3, "AK-47"), nil, true, "T", round).Title] = true
	}
	if len(seen) < 4 {
		t.Fatalf("24 rounds of plain 3Ks only gave %d names: %v", len(seen), seen)
	}
}

func TestNamesPrintExamples(t *testing.T) {
	taps := plainKills(3, "AK-47")
	for i := range taps {
		taps[i].Headshot, taps[i].Shot, taps[i].Spray = true, 1, i+1
	}
	deag := plainKills(2, "Desert Eagle")
	for i := range deag {
		deag[i].Headshot = true
	}
	fast := plainKills(4, "AK-47")
	for i := range fast {
		fast[i].Time = 20 + float64(i)*0.7
	}
	low := plainKills(2, "Glock-18")
	low[1].HP = 4
	knife := plainKills(2, "USP-S")
	knife[1].Weapon = "Knife"
	nos := plainKills(2, "AWP")
	nos[0].NoScope = true
	lost := &roundPlayer{clutch: &ClutchOut{Against: 3, Kills: 2}}
	cases := []struct {
		what   string
		kind   string
		versus int
		kills  []KillOut
		rp     *roundPlayer
	}{
		{"4K ending in a 1v1", "clutch", 1, plainKills(4, "AK-47"), nil},
		{"3 one taps in a 1v3", "clutch", 3, taps, nil},
		{"plain 1v2", "clutch", 2, plainKills(2, "M4A1"), nil},
		{"1v2 on 4 HP", "clutch", 2, low, nil},
		{"Deagle 1v2", "clutch", 2, deag, nil},
		{"plain 2K", "multiKill", 0, plainKills(2, "AK-47"), nil},
		{"plain 3K", "multiKill", 0, plainKills(3, "M4A4"), nil},
		{"plain 4K", "multiKill", 0, plainKills(4, "AK-47"), nil},
		{"4K in under 3 seconds", "multiKill", 0, fast, nil},
		{"knife in a 2K", "multiKill", 0, knife, nil},
		{"AWP no scope", "multiKill", 0, nos, nil},
		{"lost 1v3 with 2 kills", "multiKill", 0, plainKills(2, "AK-47"), lost},
		{"plain ace", "ace", 0, plainKills(5, "AK-47"), nil},
		{"ace that ended as a 1v2", "clutch", 2, plainKills(5, "AK-47"), nil},
	}
	for _, c := range cases {
		for _, round := range []int{3, 11, 18} {
			kind := c.kind
			if len(c.kills) >= 5 && kind == "multiKill" {
				kind = "ace"
			}
			h := HighlightOut{Round: round, Kills: len(c.kills), Kind: kind, Versus: c.versus}
			if len(c.kills) >= 5 && kind == "clutch" {
				// what the reader does: the clutch kind wins over ace
				h.Kind = "clutch"
			}
			nameHighlight(&h, c.kills, withEnemyFirst(c.kills), c.rp, true, "T")
			fmt.Printf("%-26s round %2d   %-24s %s\n", c.what, round, h.Title, strings.Join(h.Tags, " / "))
		}
	}
}

// The round's kills with somebody else's kill first, so a clip is not taken
// for the round's opener unless a test means it to be.
func withEnemyFirst(kills []KillOut) []KillOut {
	return append([]KillOut{{Killer: "76561198000000099", Weapon: "AK-47", Tick: 1}}, kills...)
}
