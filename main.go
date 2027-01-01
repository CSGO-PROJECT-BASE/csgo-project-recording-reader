// cs-demo-stats: the CS:GO Project match analysis reader.
//
//	cs-demo-stats parse <recording.dem>      print the analysis as JSON
//	cs-demo-stats summary <recording.dem>    print a readable scoreboard
//	cs-demo-stats scan <settings.txt>        read every new finished recording
//	                                         in the game server folders and
//	                                         send each analysis to the host
//	cs-demo-stats watch <settings.txt>       the same, again every ten seconds
//	                                         for just under two minutes
//	cs-demo-stats baselines <recording.dem>  print the starting values the
//	                                         recording has, as sent to the host
//	                                         (11 Oct 2026, see baselines.go)
//	cs-demo-stats rescore <settings.txt>     read every recording still on the
//	                                         box again with this version and
//	                                         send it (old matches get the new
//	                                         figures; see rescoreOld)
//
// Re-scoring: a recording that was sent by an
// older version of this reader is read again and sent again, a couple at a
// time in each scan, newest first, so old matches get the new figures as
// long as their recording is still on the box. The host replaces the old
// figures with the new ones.
//
// "watch" is what the game server box starts every two minutes, so there is
// always one looking (7 Oct 2026). Before that the box ran "scan" once every
// two minutes and only took a recording that had not been touched for three
// minutes, so a match's figures reached the players three to five minutes
// after the last round. Now a recording counts as finished as soon as no
// program has it open and it has been still for SETTLE_SECONDS, and it is
// looked for every ten seconds: the figures arrive well inside a minute.
//
// The settings file has name=value lines:
//
//	HOST_URL=http://127.0.0.1:3100     the CS:GO Project host
//	SERVER_DIRS=/servers/server1 /servers/server2 /servers/server3
//	SETTLE_SECONDS=20                     a recording no program has open, untouched
//	                                      this long, is finished
//	MIN_AGE_MINUTES=3                     so is one untouched this long, whatever
//	                                      has it open (the old rule, kept as a net)
//	MAX_AGE_DAYS=14                       older recordings are left alone
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func openDemo(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(strings.ToLower(path), ".gz") {
		z, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
		if err != nil {
			f.Close()
			return nil, err
		}
		return struct {
			io.Reader
			io.Closer
		}{z, f}, nil
	}
	return f, nil
}

func analyzeFile(path string) (*Result, error) {
	r, err := openDemo(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	res := Analyze(r)
	res.File = filepath.Base(path)
	if res.Replay != nil {
		res.Replay.File = res.File
	}
	return res, nil
}

func logf(format string, args ...any) {
	fmt.Printf("%s %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}

// Reads the options, reads the recording and writes the result.
func main() {
	takeOurGameFlag() // the launcher's word for "made by our own game" (clip_end_before_film.go)
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: cs-demo-stats parse|summary <recording.dem>   or   cs-demo-stats scan|watch <settings.txt>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "parse":
		res, err := analyzeFile(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		out := json.NewEncoder(os.Stdout)
		if len(os.Args) > 3 && os.Args[3] == "pretty" {
			out.SetIndent("", " ")
		}
		out.Encode(res)
		if !res.OK {
			os.Exit(1)
		}
	case "baselines":
		r, err := openDemo(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		list, players, err := ReadMatchTables(r)
		r.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		json.NewEncoder(os.Stdout).Encode(BaselinesDocument{File: filepath.Base(os.Args[2]), Baselines: list, Players: players})
	case "replay":
		// The 2D replay document on its own, as it is sent to the host.
		res, err := analyzeFile(os.Args[2])
		if err != nil || res.Replay == nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		json.NewEncoder(os.Stdout).Encode(res.Replay)
	case "clip":
		// cs-clip clip <recording.dem> <steam id> <answer.json> [username]
		//
		// 10 Nov 2026: the launcher's Demos page can make a clip from any
		// recording, not only the player's own. The player is looked for by
		// Steam id first; when the recording has nobody with that id, by
		// their launcher username (the name the game servers force on every
		// player), so a recording someone else sent, or one with a broken
		// player list, still finds them.
		//
		// Run by the launcher on the player's own PC against the recording
		// their game made: finds that player's best highlight and says where
		// it is in the recording, in the recording's own ticks, so the game
		// can be told to jump there and film it. The answer goes to a file
		// because the launcher starts this without a console.
		if len(os.Args) < 5 {
			fmt.Fprintln(os.Stderr, "usage: clip <recording.dem> <steam id> <answer.json> [username]")
			os.Exit(2)
		}
		answer := map[string]any{"ok": false}
		res, err := analyzeFile(os.Args[2])
		switch {
		case err != nil:
			answer["error"] = err.Error()
		case !res.OK:
			answer["error"] = res.Error
		default:
			username := ""
			if len(os.Args) >= 6 {
				username = os.Args[5]
			}
			p, by := clipPlayer(res.Players, os.Args[3], username)
			switch {
			case p == nil:
				answer["error"] = "You are not in this recording (nobody in it has your Steam account or your username)."
			case p.Highlight == nil:
				answer["error"] = "No highlight was found for you in this recording."
			default:
				answer = map[string]any{"ok": true, "map": res.Map, "tickRate": res.TickRate, "highlight": p.Highlight,
					// 22 Oct 2026: the player's name and every kill they made in the
					// highlight's round, with the recording tick and what the kill was.
					// The launcher writes these next to the clip for the Content App,
					// which then knows the exact kill times and weapons instead of
					// reading them off the kill feed.
					"player": p.Name, "kills": highlightKills(res, p.SteamID, p.Highlight),
					// 10 Nov 2026: "steamId" or "name", how the player was found.
					"foundBy": by,
					// 25 Dec 2026: where the end-of-match film starts (0: none).
					"filmTick": res.FilmTick, "filmMoveTick": res.FilmMoveTick}
			}
		}
		out, _ := json.Marshal(answer)
		if err := os.WriteFile(os.Args[4], out, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "montage":
		// cs-clip montage <recording.dem> <steam id> <answer.json> [username]
		//
		// THE MONTAGE MAKER (28 Nov 2026): every kill the player made in the
		// whole recording, with the recording tick and what the kill was, and
		// every stretch they had a scope up. The launcher's Montage page lists
		// the kills for the player to pick from, and films the picked ones.
		// The player is found the same way as for "clip".
		if len(os.Args) < 5 {
			fmt.Fprintln(os.Stderr, "usage: montage <recording.dem> <steam id> <answer.json> [username]")
			os.Exit(2)
		}
		answer := map[string]any{"ok": false}
		res, err := analyzeFile(os.Args[2])
		switch {
		case err != nil:
			answer["error"] = err.Error()
		case !res.OK:
			answer["error"] = res.Error
		default:
			username := ""
			if len(os.Args) >= 6 {
				username = os.Args[5]
			}
			p, by := clipPlayer(res.Players, os.Args[3], username)
			if p == nil {
				answer["error"] = "You are not in this recording (nobody in it has your Steam account or your username)."
			} else {
				scopes := res.Scopes[p.SteamID]
				if scopes == nil {
					scopes = [][2]int{}
				}
				fovs := res.Fovs[p.SteamID]
				if fovs == nil {
					fovs = [][2]int{}
				}
				answer = map[string]any{"ok": true, "map": res.Map, "tickRate": res.TickRate, "player": p.Name,
					"foundBy": by, "rounds": len(res.Rounds), "kills": montageKills(res, p.SteamID), "scopes": scopes,
					// 28 Nov 2026, later the same day: the player's field of view
					// changes (for smooth scope zooms) and their Steam id (for
					// watching through their eyes in a server's recording).
					"fovs": fovs, "steamId": p.SteamID,
					// 17 Dec 2026: every gunshot and reload of the player, as
					// [tick, "shot" or "reload", gun], for the frag movie's
					// sound sync (a sniper's bolt or a reload on the beat).
					"sounds": montageSounds(res.GunSounds[p.SteamID]),
					// 25 Dec 2026: where the end-of-match film starts (0: none).
					"filmTick": res.FilmTick, "filmMoveTick": res.FilmMoveTick}
			}
		}
		out, _ := json.Marshal(answer)
		if err := os.WriteFile(os.Args[4], out, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "camera":
		// cs-clip camera <map> <request.json> <answer.json> [--maps=<folder>]
		// Where the camera goes for the montage maker's camera shots (camera.go).
		os.Exit(cameraCommand(os.Args[2:]))
	case "summary":
		res, err := analyzeFile(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		printSummary(res)
	case "scan":
		os.Exit(scan(os.Args[2]))
	case "watch":
		os.Exit(watch(os.Args[2]))
	case "rescore":
		rescoreAll = true
		os.Exit(scan(os.Args[2]))
	default:
		fmt.Fprintln(os.Stderr, "unknown command "+os.Args[1])
		os.Exit(2)
	}
}

// ClipKill is one of the player's kills in the clip's round, as the launcher
// gets it: the recording tick (so it can be placed in the filmed pieces) and
// what the kill was, for the Content App's commentary.
type ClipKill struct {
	Tick       int     `json:"tick"`
	Time       float64 `json:"t"` // seconds since the round went live
	Victim     string  `json:"victim,omitempty"`
	Weapon     string  `json:"weapon"`
	Headshot   bool    `json:"hs,omitempty"`
	Wallbang   bool    `json:"wallbang,omitempty"`
	Smoke      bool    `json:"smoke,omitempty"`
	NoScope    bool    `json:"noscope,omitempty"`
	Blind      bool    `json:"blind,omitempty"`
	Air        bool    `json:"air,omitempty"`
	AfterPlant bool    `json:"afterPlant,omitempty"`
	Underdog   bool    `json:"underdog,omitempty"`
	HP         int     `json:"hp,omitempty"`
	Place      string  `json:"place,omitempty"` // where the victim was, by the map's own place names
}

// MontageKill is one of the player's kills anywhere in the recording, for the
// launcher's Montage page (28 Nov 2026).
type MontageKill struct {
	ClipKill
	Round int `json:"round"`
	// How many kills the player made in that round, and which one this was
	// (1 is the first), so the page can show "2 of 4".
	Of     int `json:"of"`
	Number int `json:"n"`
	// The round was a clutch the player won (alone against this many).
	Versus int `json:"versus,omitempty"`
	// Where the player and the victim stood, and the victim's Steam id ("" for
	// a bot), for camera shots filmed from a server's recording.
	KX       int    `json:"kx"`
	KY       int    `json:"ky"`
	KZ       int    `json:"kz"`
	VX       int    `json:"vx"`
	VY       int    `json:"vy"`
	VZ       int    `json:"vz"`
	VictimID string `json:"victimId,omitempty"`
}

// montageSounds turns a player's gunshots and reloads into the montage
// answer's [tick, kind, gun] lists (17 Dec 2026).
func montageSounds(list []GunSound) [][]any {
	out := [][]any{}
	for _, s := range list {
		out = append(out, []any{s.Tick, s.Kind, s.Weapon})
	}
	return out
}

// victimID is a victim's Steam id, or "" for a bot.
func victimID(key string) string {
	if strings.HasPrefix(key, "bot:") {
		return ""
	}
	return key
}

// montageKills lists every kill a player made in the recording, in order.
// Team kills are left out.
func montageKills(res *Result, steamID string) []MontageKill {
	out := []MontageKill{}
	if res == nil {
		return out
	}
	names := map[string]string{}
	clutches := map[int]int{}
	for _, p := range res.Players {
		names[p.SteamID] = p.Name
		if p.SteamID == steamID {
			for _, c := range p.Clutches {
				if c.Won {
					clutches[c.Round] = c.Against
				}
			}
		}
	}
	for _, r := range res.Rounds {
		first := len(out)
		for _, k := range r.Kills {
			if k.Killer != steamID || k.TeamKill {
				continue
			}
			victim := names[k.Victim]
			if victim == "" && strings.HasPrefix(k.Victim, "bot:") {
				victim = strings.TrimPrefix(k.Victim, "bot:")
			}
			out = append(out, MontageKill{ClipKill: ClipKill{Tick: k.Tick, Time: k.Time, Victim: victim, Weapon: k.Weapon,
				Headshot: k.Headshot, Wallbang: k.Wallbang, Smoke: k.Smoke, NoScope: k.NoScope, Blind: k.Blind, Air: k.Air,
				AfterPlant: k.AfterPlant, Underdog: k.Underdog, HP: k.HP, Place: k.VPlace}, Round: r.Number,
				Versus: clutches[r.Number], KX: k.KX, KY: k.KY, KZ: k.KZ, VX: k.VX, VY: k.VY, VZ: k.VZ,
				VictimID: victimID(k.Victim)})
		}
		sort.Slice(out[first:], func(i, j int) bool { return out[first+i].Tick < out[first+j].Tick })
		for i := first; i < len(out); i++ {
			out[i].Of = len(out) - first
			out[i].Number = i - first + 1
		}
	}
	return out
}

// highlightKills lists the kills a player made in their highlight's round,
// in order, with the victims' names instead of their ids. Team kills are
// left out: the clip is not of those.
func highlightKills(res *Result, steamID string, h *HighlightOut) []ClipKill {
	out := []ClipKill{}
	if res == nil || h == nil {
		return out
	}
	names := map[string]string{}
	for _, p := range res.Players {
		names[p.SteamID] = p.Name
	}
	for _, r := range res.Rounds {
		if r.Number != h.Round {
			continue
		}
		for _, k := range r.Kills {
			if k.Killer != steamID || k.TeamKill {
				continue
			}
			victim := names[k.Victim]
			if victim == "" && strings.HasPrefix(k.Victim, "bot:") {
				victim = strings.TrimPrefix(k.Victim, "bot:")
			}
			out = append(out, ClipKill{Tick: k.Tick, Time: k.Time, Victim: victim, Weapon: k.Weapon, Headshot: k.Headshot,
				Wallbang: k.Wallbang, Smoke: k.Smoke, NoScope: k.NoScope, Blind: k.Blind, Air: k.Air, AfterPlant: k.AfterPlant,
				Underdog: k.Underdog, HP: k.HP, Place: k.VPlace})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tick < out[j].Tick })
	return out
}

// Writes a short summary on the screen.
func printSummary(res *Result) {
	if !res.OK {
		fmt.Println("Not readable:", res.Error)
		return
	}
	fmt.Printf("%s  %s  tick rate %.0f  rounds %d\n", res.Map, res.ServerName, res.TickRate, len(res.Rounds))
	for i, t := range res.Teams {
		fmt.Printf("\nTeam %d (started %s): %d rounds\n", i+1, t.StartSide, t.Score)
		fmt.Printf("  %-22s %3s %3s %3s %5s %5s %5s %6s %5s %5s %5s %6s %6s\n", "player", "K", "D", "A", "ADR",
			"KAST", "HS%", "rating", "acc%", "head%", "stop%", "react", "aim")
		players := []PlayerOut{}
		for _, p := range res.Players {
			if p.Team == i {
				players = append(players, p)
			}
		}
		sort.Slice(players, func(x, y int) bool { return players[x].Metrics["rating"] > players[y].Metrics["rating"] })
		for _, p := range players {
			m := p.Metrics
			fmt.Printf("  %-22.22s %3.0f %3.0f %3.0f %5.1f %5.1f %5.1f %6.2f %5.1f %5.1f %5.1f %6.0f %6.2f\n", p.Name,
				m["kills"], m["deaths"], m["assists"], m["adr"], m["kast"], m["headshotPct"], m["rating"],
				m["accuracy"], m["headAccuracy"], m["counterStrafe"], m["reactionMs"], m["crosshairDegrees"])
		}
	}
	for _, w := range res.Warnings {
		fmt.Println("note:", w)
	}
}

// ------------------------------------------------------------------ scan --

type settings struct {
	hostURL    string
	serverDirs []string
	settle     time.Duration
	minAge     time.Duration
	maxAge     time.Duration
}

// openRecordings lists every recording some program on the box has open
// right now, by reading what each program has open from /proc. A game
// server keeps its recording open until it stops recording, so a recording
// that is not in this list has been closed. ok is false when /proc could not
// be read at all (not Linux, or not allowed): the caller then falls back to
// the old "untouched for three minutes" rule.
func openRecordings() (open map[string]bool, ok bool) {
	open = map[string]bool{}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return open, false
	}
	for _, proc := range procs {
		if !proc.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(proc.Name()); err != nil {
			continue
		}
		dir := filepath.Join("/proc", proc.Name(), "fd")
		fds, err := os.ReadDir(dir)
		if err != nil {
			continue // the program ended meanwhile, or is not ours to look at
		}
		ok = true
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(dir, fd.Name()))
			if err != nil {
				continue
			}
			target = strings.TrimSuffix(target, " (deleted)")
			if strings.HasSuffix(target, ".dem") {
				open[target] = true
			}
		}
	}
	return open, ok
}

// Recordings that could not be sent are not read again straight away: the
// watch looks every ten seconds, and reading a whole recording that often
// while the host is not ready for it would be work for nothing.
var retryAfter = map[string]time.Time{}

const retryWait = 45 * time.Second

// A recording from a match that has only just ended is tried again soon: the
// host usually learns of the match a few seconds later. An older one that
// still cannot be sent is left for the next watch, two minutes on, which is
// how often it was tried before.
func retryWaitFor(age time.Duration) time.Duration {
	if age > 10*time.Minute {
		return time.Hour
	}
	return retryWait
}

// watch runs scan again and again for just under two minutes. The box
// starts one every two minutes, so one is always looking.
func watch(settingsPath string) int {
	const every = 10 * time.Second
	stopAt := time.Now().Add(110 * time.Second)
	code := 0
	for {
		code = scan(settingsPath)
		if time.Now().Add(every).After(stopAt) {
			return code
		}
		time.Sleep(every)
	}
}

// Reads the settings file.
func readSettings(path string) (settings, error) {
	s := settings{settle: 20 * time.Second, minAge: 3 * time.Minute, maxAge: 14 * 24 * time.Hour}
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		switch name {
		case "HOST_URL":
			s.hostURL = strings.TrimRight(value, "/")
		case "SERVER_DIRS":
			s.serverDirs = strings.Fields(value)
		case "SETTLE_SECONDS":
			if n, err := strconv.Atoi(value); err == nil && n >= 5 {
				s.settle = time.Duration(n) * time.Second
			}
		case "MIN_AGE_MINUTES":
			if n, err := strconv.Atoi(value); err == nil && n >= 1 {
				s.minAge = time.Duration(n) * time.Minute
			}
		case "MAX_AGE_DAYS":
			if n, err := strconv.Atoi(value); err == nil && n >= 1 {
				s.maxAge = time.Duration(n) * 24 * time.Hour
			}
		}
	}
	if s.hostURL == "" {
		return s, fmt.Errorf("HOST_URL is missing from %s", path)
	}
	if len(s.serverDirs) == 0 {
		// Every game server folder on the box: /servers/server1, server2 ...
		found, _ := filepath.Glob("/servers/server*")
		s.serverDirs = found
	}
	return s, nil
}

// The list of recordings already dealt with, one "name<TAB>result" per line.
func readDone(path string) map[string]string {
	done := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return done
	}
	for _, line := range strings.Split(string(data), "\n") {
		name, result, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if name != "" {
			done[name] = result
		}
	}
	return done
}

func appendDone(path, name, result string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s\t%s\n", name, result)
}

// send posts one analysis. It returns the HTTP status (0 when the host could
// not be reached at all).
func send(hostURL, action string, document any) (int, string) {
	status, why, _ := sendAnswer(hostURL, action, document)
	return status, why
}

// sendAnswer is send, also handing back the host's whole answer when it was
// stored (26 Oct 2026: the starting values route says how many player list
// entries it kept).
func sendAnswer(hostURL, action string, document any) (int, string, map[string]any) {
	body, err := json.Marshal(document)
	if err != nil {
		return 0, err.Error(), nil
	}
	client := &http.Client{Timeout: 60 * time.Second}
	req, err := http.NewRequest("POST", hostURL+"/v1/stats/"+action, bytes.NewReader(body))
	if err != nil {
		return 0, err.Error(), nil
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error(), nil
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	text := strings.TrimSpace(string(answer))
	// The host answers 200 with {"ok":false,...} for a refusal on this route.
	var parsed struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Retry bool   `json:"retry"`
	}
	if resp.StatusCode == 200 && json.Unmarshal(answer, &parsed) == nil {
		if parsed.OK {
			whole := map[string]any{}
			_ = json.Unmarshal(answer, &whole)
			return 200, "", whole
		}
		if parsed.Retry {
			return 409, parsed.Error, nil
		}
		return 400, parsed.Error, nil
	}
	if resp.StatusCode == 200 {
		// 11 Oct 2026: a host from before a route answers 200 with nothing.
		// That is not "stored".
		return 502, "the host gave no answer (it may be older than this reader)", nil
	}
	return resp.StatusCode, text, nil
}

func scan(settingsPath string) int {
	onGameServer = true // every recording here is our own (see stopAfterMatch)
	here := filepath.Dir(settingsPath)
	// One copy at a time.
	lock, err := os.OpenFile(filepath.Join(here, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		if !lockFile(lock) {
			lock.Close() // another copy is at work; do not keep the file open
			return 0
		}
		defer lock.Close()
	}
	s, err := readSettings(settingsPath)
	if err != nil {
		logf("%v", err)
		return 1
	}
	donePath := filepath.Join(here, "analysed.txt")
	done := readDone(donePath)
	baselinesPath := filepath.Join(here, "baselines.txt")
	baselinesDone := readDone(baselinesPath)
	baselinesSent := 0
	failed := 0
	rescored := 0
	now := time.Now()
	open, openKnown := openRecordings()
	for _, dir := range s.serverDirs {
		demos := filepath.Join(dir, "csgo", "demos")
		entries, err := os.ReadDir(demos)
		if err != nil {
			continue
		}
		// Newest first, so recent matches are the first to be read again.
		times := map[string]time.Time{}
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil {
				times[entry.Name()] = info.ModTime()
			}
		}
		sort.SliceStable(entries, func(i, j int) bool { return times[entries[i].Name()].After(times[entries[j].Name()]) })
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".dem") {
				continue
			}
			if result, ok := done[name]; ok {
				// 11 Oct 2026: the starting values of recordings sent before
				// this version, a few a scan, newest first.
				if strings.HasPrefix(result, "sent") && baselinesSent < baselinesPerScan &&
					baselinesDue(baselinesDone[name], now) {
					baselinesSent++
					sendBaselines(s.hostURL, filepath.Join(demos, name), name, baselinesPath, baselinesDone)
				}
				if !needsRescore(result) {
					continue
				}
				if !rescoreAll && rescored >= rescorePerScan {
					continue
				}
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			if at, waiting := retryAfter[name]; waiting && now.Before(at) {
				continue // it could not be sent a moment ago; not yet
			}
			age := now.Sub(info.ModTime())
			path := filepath.Join(demos, name)
			if age < s.minAge {
				// Finished early: no program has it open any more and it has
				// been still for a little while (the server renames a
				// recording a couple of seconds after closing it).
				closed := false
				if openKnown && age >= s.settle {
					closed = !open[path]
					if real, err := filepath.EvalSymlinks(path); err == nil && open[real] {
						closed = false
					}
				}
				if !closed {
					continue // the match may still be running
				}
			}
			_, again := done[name]
			if age > s.maxAge && !again {
				appendDone(donePath, name, "too old")
				continue
			}
			if again && age > rescoreMaxAge {
				appendDone(donePath, name, sentMark+" (too old to read again)")
				continue
			}
			if again {
				rescored++
			}
			started := time.Now()
			res, err := analyzeFile(path)
			if err != nil {
				logf("%s could not be opened: %v", name, err)
				retryAfter[name] = time.Now().Add(retryWaitFor(age))
				failed++
				continue
			}
			if !res.OK {
				logf("%s has nothing to analyse: %s", name, res.Error)
				appendDone(donePath, name, "empty")
				continue
			}
			status, why := send(s.hostURL, "analysis", res)
			if status == 200 && res.Replay != nil && len(res.Replay.Rounds) > 0 {
				// The 2D replay goes second, once the host knows the match.
				// If it fails the whole recording is sent again next time.
				status, why = send(s.hostURL, "analysis_replay", res.Replay)
			}
			switch {
			case status == 200:
				appendDone(donePath, name, sentMark)
				logf("%s analysed in %.1fs and sent (%s, %d rounds, %d players)", name,
					time.Since(started).Seconds(), res.Map, len(res.Rounds), len(res.Players))
				if baselinesDue(baselinesDone[name], now) {
					sendBaselines(s.hostURL, path, name, baselinesPath, baselinesDone)
				}
			case again && status == 409:
				// Busy, or not stored this time: try again later, not never.
				logf("%s: the host could not take it read again yet (%s); trying again later", name, why)
				retryAfter[name] = time.Now().Add(time.Hour)
			case again && status == 400:
				appendDone(donePath, name, sentMark+" (refused when read again: "+strings.ReplaceAll(why, "\t", " ")+")")
				logf("%s: the host would not take it read again (%s)", name, why)
			case status == 409 && age < 48*time.Hour:
				// The host does not know this recording's match yet.
				logf("%s: the host is not ready for it (%s); trying again later", name, why)
				retryAfter[name] = time.Now().Add(retryWaitFor(age))
				failed++
			case status == 409 || status == 400:
				appendDone(donePath, name, "refused")
				logf("%s: the host refused it (%s); not trying again", name, why)
			default:
				logf("%s: sending failed (%d %s); trying again shortly", name, status, why)
				retryAfter[name] = time.Now().Add(retryWaitFor(age))
				failed++
			}
		}
	}
	if failed > 0 {
		return 2
	}
	return 0
}

// sentMark is what a recording sent by this version is marked with in
// analysed.txt. Older versions wrote just "sent".
var sentMark = fmt.Sprintf("sent v%d", AnalysisVersion)

// How many recordings sent by an older version are read again in each scan
// (a scan runs every ten seconds), and how old one may be.
const (
	rescorePerScan = 1
	rescoreMaxAge  = 120 * 24 * time.Hour
)

var rescoreAll bool

// needsRescore says whether a recording marked with this result in
// analysed.txt was sent by an older version and should be read again.
func needsRescore(result string) bool {
	if result == "sent" {
		return true // before versions were written down
	}
	if !strings.HasPrefix(result, "sent v") {
		return false // empty, refused, too old: nothing to send
	}
	n := 0
	for _, c := range strings.TrimPrefix(result, "sent v") {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n < AnalysisVersion
}

// ------------------------------------------------------------- baselines --

// How many recordings already sent get their starting values sent in each
// scan (a scan runs every ten seconds; reading one takes a second or two).
const baselinesPerScan = 2

// baselinesDue says whether a recording's starting values still have to be
// sent, from its line in baselines.txt: nothing yet, or "later <unix time>"
// that has passed. 26 Oct 2026: a plain "sent" was sent before the player
// list went with it, so it is sent once more ("sent with players" is done).
func baselinesDue(result string, now time.Time) bool {
	if result == "" || result == "sent" {
		return true
	}
	if after, ok := strings.CutPrefix(result, "later "); ok {
		at, err := strconv.ParseInt(strings.Fields(after + " 0")[0], 10, 64)
		return err != nil || now.Unix() >= at
	}
	return false
}

// sendBaselines reads one recording's starting values and sends them to the
// host. The answer goes in baselines.txt, so a recording is read once: "sent",
// "none" (nothing to send), "refused", or "later <unix time>" to try again
// then (the host was not ready, or is older than this reader). Because each
// watch is a new program, that waiting is kept in the file, not in memory.
func sendBaselines(hostURL, path, name, listPath string, list map[string]string) {
	mark := func(result string) {
		list[name] = result
		appendDone(listPath, name, result)
	}
	r, err := openDemo(path)
	if err != nil {
		mark(fmt.Sprintf("later %d", time.Now().Add(time.Hour).Unix()))
		return
	}
	baselines, players, err := ReadMatchTables(r)
	r.Close()
	if err != nil {
		logf("%s: no starting values to send (%v)", name, err)
		mark("none")
		return
	}
	status, why, answer := sendAnswer(hostURL, "analysis_baselines",
		BaselinesDocument{File: name, Baselines: baselines, Players: players})
	switch {
	case status == 200 && answer["players"] == nil && len(players) > 0:
		// A host from before 26 Oct 2026 kept the starting values but not
		// the player list. Send again later, once it has been updated.
		mark(fmt.Sprintf("later %d", time.Now().Add(6*time.Hour).Unix()))
		logf("%s: %d starting values sent; the host is too old to keep the %d player list entries, trying again in 6 hours",
			name, len(baselines), len(players))
	case status == 200:
		mark("sent with players")
		logf("%s: %d starting values and %d player list entries sent", name, len(baselines), len(players))
	case status == 400:
		mark("refused")
		logf("%s: the host refused the starting values (%s)", name, why)
	default:
		mark(fmt.Sprintf("later %d", time.Now().Add(time.Hour).Unix()))
		logf("%s: the starting values could not be sent yet (%d %s); trying again in an hour", name, status, why)
	}
}

// clipPlayer finds the player a clip is for (10 Nov 2026): the one with this
// Steam id, or failing that the one whose in-game name is the launcher
// username. The game servers force each player's name to their username, at
// times with a clan tag in front or their rating after it, so a name counts
// when it IS the username, or holds it as a whole word. Only one player may
// match: when two do, nobody is picked rather than the wrong one. Bots never
// count. Returns how the player was found ("steamId" or "name").
func clipPlayer(players []PlayerOut, steamID, username string) (*PlayerOut, string) {
	for i := range players {
		if !players[i].Bot && steamID != "" && steamID != "0" && players[i].SteamID == steamID {
			return &players[i], "steamId"
		}
	}
	want := strings.ToLower(strings.TrimSpace(username))
	if len([]rune(want)) < 2 {
		return nil, ""
	}
	best, bestScore, tied := -1, 0, false
	for i := range players {
		if players[i].Bot {
			continue
		}
		score := nameMatch(strings.ToLower(strings.TrimSpace(players[i].Name)), want)
		switch {
		case score > bestScore:
			best, bestScore, tied = i, score, false
		case score > 0 && score == bestScore:
			tied = true
		}
	}
	if best < 0 || tied {
		return nil, ""
	}
	return &players[best], "name"
}

// nameMatch says how well an in-game name fits a username: 3 the same, 2 it
// starts with the username as a whole word ("name [A2]"), 1 the username is a
// whole word somewhere in it ("[TAG] name"), 0 not at all.
func nameMatch(name, want string) int {
	if name == want {
		return 3
	}
	wordEdge := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	at := 0
	for {
		i := strings.Index(name[at:], want)
		if i < 0 {
			return 0
		}
		i += at
		end := i + len(want)
		beforeOK := i == 0
		if !beforeOK {
			r, _ := utf8.DecodeLastRuneInString(name[:i])
			beforeOK = wordEdge(r)
		}
		afterOK := end == len(name)
		if !afterOK {
			r, _ := utf8.DecodeRuneInString(name[end:])
			afterOK = wordEdge(r)
		}
		if beforeOK && afterOK {
			if i == 0 {
				return 2
			}
			return 1
		}
		at = i + 1
		if at >= len(name) {
			return 0
		}
	}
}
