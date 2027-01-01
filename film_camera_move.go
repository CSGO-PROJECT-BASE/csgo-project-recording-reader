package main

// Where the picture first changes after the win (25 Dec 2026, launcher-tools).
//
// The montage now holds its last piece for 1 second after the film moment
// (filmTick), instead of cutting right on it, so a match-winning kill does not
// feel cut off. But the end-of-match film moves the players: they are put
// back where the film starts, and in the film they shoot and die. Through the
// player's eyes that is the camera jumping. In the test films of 25 Dec 2026
// (Inferno, a server recording) it came about 1.9 seconds after the winning
// kill; the reader's own notes put the film's first death at about 2 seconds.
// The rule (the lead, 25 Dec 2026): hold 1 second, or up to just before the
// picture first changes, whichever is sooner.
//
// "filmMoveTick" in the clip and montage answers is that first change: the
// first tick after filmTick on which a player who was alive at the win is
// suddenly far from where they were a frame before (put somewhere else), or
// dies. 0 when there was no win, or nothing changed before the reading
// stopped (stopAfterMatch reads 5 seconds past the win). The launcher then
// holds nothing past filmTick, as before: without it, it cannot know.
//
// Nothing else reads this: the figures and the answers' other fields are
// exactly as before.

import "github.com/golang/geo/r3"

// A step bigger than this from one frame to the next is not running or
// falling: it is being put somewhere else. Running is about 250 units a
// second, so even 8 ticks apart at 64 a second is about 31 units.
const filmMoveJumpUnits = 128.0

type filmMoveWatch struct {
	started bool
	last    map[int]r3.Vector // alive players' positions, by user id (bots have no Steam id)
	changes []int             // ticks a watched player jumped or died, in order
}

// noteFilmMove is called every frame (onFrame). After the win it compares
// every player who was alive at the win with the frame before.
func (a *analyzer) noteFilmMove() {
	w := &a.filmMove
	if a.decidedTick <= 0 || len(w.changes) >= 64 {
		return
	}
	now := a.p.GameState().IngameTick()
	if now < a.decidedTick {
		return
	}
	players := a.p.GameState().Participants().Playing()
	if !w.started {
		w.started = true
		w.last = map[int]r3.Vector{}
		for _, p := range players {
			if p != nil && p.Entity != nil && p.IsAlive() {
				w.last[p.UserID] = p.Position()
			}
		}
		return
	}
	for _, p := range players {
		if p == nil {
			continue
		}
		before, watched := w.last[p.UserID]
		if !watched {
			continue
		}
		if p.Entity == nil || !p.IsAlive() {
			w.changes = append(w.changes, now)
			delete(w.last, p.UserID)
			continue
		}
		here := p.Position()
		if here.Sub(before).Norm() > filmMoveJumpUnits {
			w.changes = append(w.changes, now)
		}
		w.last[p.UserID] = here
	}
}

// filmMoveTick is the tick the picture first changes after the film moment,
// or 0. Changes on or before filmTick itself are the match-winning kill (its
// victim dying), which can come a few ticks after the win on a recording made
// on the player's PC (clip_end_before_film.go), so they do not count.
func (a *analyzer) filmMoveTick() int {
	film := a.filmTick()
	if film <= 0 {
		return 0
	}
	for _, tick := range a.filmMove.changes {
		if tick > film {
			return tick
		}
	}
	return 0
}
