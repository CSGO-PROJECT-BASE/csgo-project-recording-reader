package main

// Where the end-of-match film starts (25 Dec 2026).
//
// On our own servers the film starts on the tick the match is won. A clip or
// a montage piece whose last kill wins the match used to run on for 2 seconds
// after that kill, so it ended inside the film, with other players' shots
// cutting in. The reader now says where the film starts ("filmTick" in the
// clip and montage answers), and the launcher ends any piece just before it
// and holds the last clean picture instead (clip_end_before_film.cpp).
//
// Nothing else changes: the figures, the highlight and its pieces are exactly
// as before, so the host sees no difference. 0 means "no film": other people's
// recordings, and a recording where the match was never won.
//
// A recording the player's own game made says the server's address (or
// "localhost") as its server name, not ours, so ownRecording() cannot tell it
// apart (code reviewer, 25 Dec 2026). The launcher knows: it adds the word
// --our-game when the recording lies in the game's cs_recordings folder (or is
// the filled copy of one). Only filmTick() uses it; the figures and
// ownRecording() stay as they were.

import (
	"math"
	"os"
)

// ourGame is set by --our-game on the command line.
var ourGame bool

// takeOurGameFlag takes --our-game out of the command line (wherever it is,
// so it is never read as the username) and remembers it.
func takeOurGameFlag() {
	kept := os.Args[:0:0]
	for i, word := range os.Args {
		if i > 0 && word == "--our-game" {
			ourGame = true
			continue
		}
		kept = append(kept, word)
	}
	os.Args = kept
}

// filmTick is the tick the film starts on, or 0.
//
// In a recording made on the player's PC the match-winning kill can be dated a
// few ticks after the win (a real one, Inferno 18 Dec 2026: the win at 388229,
// the kill at 388234), and a kill filled in from the scoreboard is dated about
// a quarter of a second after it. Cutting at the win would then cut off the
// very kill the clip is for, so the film is taken to start no earlier than the
// last kill counted, at most 1 second after the win. On our servers'
// recordings film kills are never counted (after_the_win.go), but that rule
// goes by ownRecording(), so it is off for a recording made on the player's PC.
// There the 1 second limit is what keeps the film out: the film's first kill
// comes about 2 seconds after the win. Do not raise the limit towards 2 s
// (code reviewer, 25 Dec 2026).
func (a *analyzer) filmTick() int {
	if a.decidedTick <= 0 {
		return 0
	}
	if !onGameServer && !ourGame && !ownRecording(a.p.Header().ServerName) {
		return 0
	}
	film := a.decidedTick
	reach := a.decidedTick + int(math.Max(a.rate, 1))
	for _, r := range a.rounds {
		for _, kill := range r.kills {
			if kill.Tick > film && kill.Tick <= reach {
				film = kill.Tick
			}
		}
	}
	return film
}
