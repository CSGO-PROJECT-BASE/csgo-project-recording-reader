# CS:GO Project recording reader: code guide

A Go program that reads a recording of a match (.dem) and writes what happened as JSON: stats for every player, the rounds, a 2D replay, and the best moments for clips. It uses demoinfocs, which does the hard part of reading the file.

Every file also says at the top what it does, and the bigger functions have a note above them. Three words in capitals have a fixed meaning in the code:

- **UNFINISHED** - not done. The code is commented out, and the note says what is missing.
- **NOT CONNECTED** - it works, but nothing in this release uses it. Most of it was called by our staff screens, which are not in here.
- **NOT USED** - old code that was replaced, kept because a test or another file still mentions it.

Dates in the notes are the day something was made or changed. "Review" means a second person read the change.

Some notes mention a file that is not in this release: our own plans (names in capitals that end in .md) and the scripts for our own servers. You don't need them.

## How it is built up

- **`main.go`** reads the options and the settings.
- **`analyze.go`** goes through the match and counts everything.
- **`highlight_names.go`** gives a good moment its name, and `camera.go` finds a camera path for it.
- **`walls.go`** reads the map, to know whether one player could see another.

## Where to change common things

| You want to | Go to |
| --- | --- |
| Count something new | `analyze.go`: add it in the function for that event, and in build at the end. `round_counts.go` is a small example |
| What makes a moment worth a clip | `analyze.go`, the function clipSegments, and `main.go`, the function highlightKills |
| Which recordings are read by itself | the settings file, see `main.go` |

## Every file

Pictures, fonts, other people's code and generated word lists are left out.

### The top folder

| File | What it does |
| --- | --- |
| after_the_win.go | Our servers' recordings only. |
| analyze.go | Reads one recording and works out every number for the match page. Version 10 (25 Dec): counts nothing after the win on our servers' recordings (after_the_win.go), and stops reading 5 seconds after it. |
| baselines.go | Reads the starting values and player list out of the server's recording, so a player's launcher can repair its own. |
| camera.go | Where players were, for the Montage Maker's camera shots. |
| clip_end_before_film.go | Our servers' recordings, or the player's own when the launcher adds --our-game; never before the winning kill; figures unchanged. |
| clip_test.go | Test of finding a player's clips from their kills. |
| clipplayer_test.go | Test of finding the right player by name. |
| film_camera_move.go | Says the first tick after the film moment where a player who was alive at the win jumps far or dies (filmMoveTick in the clip and montage answers), so the montage hold stops before the film moves the picture. |
| go.mod | The name of the Go program and what it needs. |
| highlight_names.go | The name on a clip's title card. |
| lock_unix.go | Only one copy of the reader at a time, on the box. |
| lock_windows.go | The same on Windows, where nothing needs locking. |
| main.go | The recording reader's start: its commands, and finding finished recordings. |
| names_test.go | Test of the clip title names. |
| round_counts.go | A few counts the coach reads that need more than one event to work out: trades not taken, damage that finished nobody, guns saved, a bomb lost, and deaths while blinded by a teammate. |
| walls.go | Reads a map's walls, to know if a smoke really blocked a view. |
