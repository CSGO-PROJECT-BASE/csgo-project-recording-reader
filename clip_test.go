// Test of finding a player's clips from their kills.

package main

import "testing"

func killsAt(rate float64, times ...float64) []KillOut {
	var out []KillOut
	for _, t := range times {
		out = append(out, KillOut{Time: t, Tick: 10000 + int(t*rate)})
	}
	return out
}

func TestClipSegments(t *testing.T) {
	const rate = 128.0
	// Kills close together: one piece, nothing cut.
	if got := clipSegments(killsAt(rate, 10, 14, 19), rate); len(got) != 1 {
		t.Fatalf("close kills: want 1 piece, got %d", len(got))
	}
	// A 4K spread over a round: four pieces, in order, never overlapping,
	// each holding its kill with a run-up and a tail.
	kills := killsAt(rate, 5, 30, 60, 85)
	got := clipSegments(kills, rate)
	if len(got) != 4 {
		t.Fatalf("spread kills: want 4 pieces, got %d", len(got))
	}
	total := 0.0
	for i, piece := range got {
		if piece.FromTick >= piece.ToTick || piece.FromTick < 1 {
			t.Fatalf("piece %d is empty or starts before the recording", i)
		}
		if i > 0 && piece.FromTick <= got[i-1].ToTick {
			t.Fatalf("piece %d overlaps the one before", i)
		}
		if kills[i].Tick < piece.FromTick+int(2*rate) || kills[i].Tick > piece.ToTick-int(rate) {
			t.Fatalf("piece %d does not hold its kill with room either side", i)
		}
		total += float64(piece.ToTick-piece.FromTick) / rate
	}
	if total > 25 {
		t.Fatalf("spread kills: the clip runs %.1f seconds, want 25 or less", total)
	}
	// A kill in the first second of the recording never asks for a tick below 1.
	early := []KillOut{{Time: 1, Tick: 100}, {Time: 30, Tick: 100 + int(29*rate)}}
	if got := clipSegments(early, rate); got[0].FromTick != 1 {
		t.Fatalf("early kill: want the first piece to start at tick 1, got %d", got[0].FromTick)
	}
	// Five kills each 10 seconds apart would run 50 seconds straight through;
	// the tighter cut brings it under the limit.
	long := clipSegments(killsAt(rate, 10, 20, 30, 40, 50), rate)
	total = 0
	for _, piece := range long {
		total += float64(piece.ToTick-piece.FromTick) / rate
	}
	if total > clipLongest {
		t.Fatalf("long highlight: runs %.1f seconds, want %.0f or less", total, clipLongest)
	}
}
