package main

// Nothing counts after the win (25 Dec 2026).
//
// On our own servers the end-of-match film starts on the same tick as the
// match is won, and the players in it really shoot, hit and kill. The
// recording runs on for about 5 seconds after the win, and stopAfterMatch only
// stops the reading at the end of those 5 seconds, so a real recording (Nuke,
// 18 Dec 2026, overtime 19-16) gave one player 14 shots too many and had two
// deaths in it from the film.
//
// So once the match has been decided, no shot, hit, flash, kill or death is
// counted: ensure() gives no round, and every one of those handlers stops
// there. The win itself, and everything on its tick, still counts. So does a
// kill filled in from the scoreboard (a.recovering): when the recording has no
// message for the last kill or for the round being over, that round is settled
// about a quarter of a second after the win, and the match-winning kill and
// its death must not be lost (code reviewer, 25 Dec 2026). The film's first
// death comes about 2 seconds after the win, long after that settling.
// stopAfterMatch stays as it is, so a match starting again later in the same
// recording is still never read.
//
// Only our own servers' recordings (see ownRecording): other people's
// recordings and those from players' own PCs read exactly as before.

// afterTheWin is true from the first tick after the match was decided, on our
// own servers' recordings.
func (a *analyzer) afterTheWin() bool {
	if a.decidedTick <= 0 {
		return false
	}
	if a.p.GameState().IngameTick() <= a.decidedTick {
		return false
	}
	return onGameServer || ownRecording(a.p.Header().ServerName)
}
