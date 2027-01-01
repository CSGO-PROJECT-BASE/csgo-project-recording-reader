// CS:GO Project match analysis.
//
// Reads one match recording (a GOTV .dem file from the game servers) with
// the demoinfocs library and turns it into the numbers the launcher shows on
// a match's Analysis page: rating, aim, utility, trades, opening duels,
// clutches, a round by round timeline and a per weapon breakdown.
//
// How the counting works: every round keeps a small table of counters for
// each player ("kills", "shots", "heDamage" ...). A round is only kept once
// it ends with a winner, and a round that is played again (a restart, a
// restored backup) replaces the earlier one. The match figures are the kept
// rounds added together, which is also what makes the T side and CT side
// splits possible.
package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/golang/geo/r3"
	dem "github.com/markus-wa/demoinfocs-golang/v4/pkg/demoinfocs"
	common "github.com/markus-wa/demoinfocs-golang/v4/pkg/demoinfocs/common"
	events "github.com/markus-wa/demoinfocs-golang/v4/pkg/demoinfocs/events"
	st "github.com/markus-wa/demoinfocs-golang/v4/pkg/demoinfocs/sendtables"
)

// AnalysisVersion goes up whenever the meaning of a figure changes, so the
// host can tell old results from new ones.
const AnalysisVersion = 10

// Version 10 (25 Dec 2026): on our own servers recordings nothing is counted
// after the win, so the end-of-match film adds no shots, hits or deaths.
// See after_the_win.go.

// THE PERSONAL COACH (version 9, 22 Dec 2026): seven figures the launcher's
// after-match coach needs, per round and per moment. Older recordings simply
// lack them and the coach skips the advice that needs them.
//
//	N1 main weapon per player per round          RoundPlayerOut.MainWeapon ("mw")
//	N2 nearest living team-mate at each death     KillOut.VMate / KMate ("vmd", "kmd")
//	N3 how each side of a first duel was moving   KillOut.KPeek / VPeek ("kpk", "vpk")
//	N4 which team-mate killed off each flash       NadeOut.Led ("led")
//	N5 where a player stood 20 s in, when they left RoundPlayerOut.Place20, Left ("p20", "left")
//	N6 first contact (seen, was seen or damage)     RoundPlayerOut.FirstContact ("fc")
//	N7 every missed trade as a review item          ReviewOut kind "missedTrade" (+ "place")
const (
	coachBuySeconds = 20.0  // main weapon counted from the end of buy time
	coachPlaceAt    = 20.0  // where a player stood this many seconds in
	coachLeftUnits  = 700.0 // further than this from that spot counts as having left it
	coachStillSpeed = 40.0  // slower than this when the shot went off: standing still
	coachFastSpeed  = 160.0 // faster than this: a wide, fast peek
)

// The rules behind the figures. They are printed in the launcher's help
// text, so change the wording there when changing a number here.
const (
	tradeWindowSeconds   = 5.0    // a kill on your teammate's killer within this is a trade
	tradeDistanceUnits   = 1000.0 // a teammate this close to a death had the chance to trade it
	flashMinSeconds      = 1.1    // shorter blinds are not counted as a flash
	sprayGapSeconds      = 0.22   // shots closer together than this are one spray
	sprayMinBullets      = 3      // a spray is this many bullets or more
	counterStrafeShare   = 0.34   // moving slower than this share of top speed counts as stopped
	reactionMaxSeconds   = 1.0    // slower "first seen to first hit" times are left out
	placementMaxSeconds  = 2.0    // crosshair placement uses fights that start within this
	spottedGraceSeconds  = 0.75   // losing sight for less than this is the same fight
	clutchMinEnemies     = 1
	replayPerSecond      = 4      // positions kept for the 2D replay, per second
	replayTailSeconds    = 3.0    // the replay runs this long past the end of a round
	teamFlashSeconds     = 2.0    // blinding a teammate this long is listed as a mistake
	teamDamageMistake    = 40.0   // damage to teammates in one round listed as a mistake
	unusedUtilityMistake = 600    // dying with this much in grenades is listed as a mistake
	isolatedDistance     = 1500.0 // no teammate this close when you died: you were on your own
	// Playstyle, timings and habits on the Stats page.
	mateDistanceAfter    = 15.0  // seconds into the round before the distance to teammates is measured
	mateDistancePerSec   = 4.0   // how often it is measured
	timeToKillMax        = 5.0   // a kill longer than this after the first hit is two fights, not one
	ecoBrokenEquipment   = 2500  // equipment worth this much on a round the team saved is a buy
	quickScopeSeconds    = 0.35  // a sniper kill with the scope up for less than this is a quick scope
	frenzySeconds        = 5.0   // three headshot kills inside this is a headshot frenzy
	jumpSpeed            = 150.0 // moving up or down faster than this (units a second) is a jump or a fall
	lowHealthHero        = 10    // kills made on this much health or less are "one HP" kills
	killChainSwingKiller = 0.5   // share of a kill's round swing that goes to the killer
	killChainSwingDamage = 0.3   // share split by damage done to the victim
	killChainSwingFlash  = 0.2   // share for the flash assist (killer keeps it if none)
)

// ---------------------------------------------------------------- output --

type Counters map[string]float64

type KillOut struct {
	Time       float64 `json:"t"` // seconds since the round went live
	Killer     string  `json:"killer"`
	Victim     string  `json:"victim"`
	Assister   string  `json:"assister,omitempty"`
	Weapon     string  `json:"weapon"`
	VWeapon    string  `json:"vw,omitempty"` // what the victim was holding (version 3)
	Headshot   bool    `json:"hs,omitempty"`
	Wallbang   bool    `json:"wallbang,omitempty"`
	Smoke      bool    `json:"smoke,omitempty"`
	NoScope    bool    `json:"noscope,omitempty"`
	Blind      bool    `json:"blind,omitempty"`
	FlashAsst  bool    `json:"flashAssist,omitempty"`
	Opening    bool    `json:"opening,omitempty"`
	Trade      bool    `json:"trade,omitempty"`
	TeamKill   bool    `json:"teamKill,omitempty"`
	KillerSide string  `json:"killerSide,omitempty"`
	KX         int     `json:"kx"`
	KY         int     `json:"ky"`
	KZ         int     `json:"kz"`
	KPlace     string  `json:"kp,omitempty"` // where the killer stood, by the map's own place names
	VPlace     string  `json:"vp,omitempty"`
	VX         int     `json:"vx"`
	VY         int     `json:"vy"`
	VZ         int     `json:"vz"`
	Tick       int     `json:"tick"`  // the recording's own tick, for jumping to it in the game
	Swing      float64 `json:"swing"` // change in the killer's team's chance to win the round, 0..1
	// What the highlight names are worked out from (version 5).
	Air        bool    `json:"air,omitempty"`        // the killer was off the ground
	HP         int     `json:"hp,omitempty"`         // the killer's health at that moment
	Scope      float64 `json:"scope,omitempty"`      // sniper kills: seconds the scope had been up
	Shot       int     `json:"shot,omitempty"`       // which bullet of the spray it was (1 is the first)
	Spray      int     `json:"spray,omitempty"`      // sprays are numbered: kills in one spray share a number
	AfterPlant bool    `json:"afterPlant,omitempty"` // the bomb was already down
	Underdog   bool    `json:"underdog,omitempty"`   // a pistol against somebody holding a rifle or sniper
	// Version 9 (the personal coach). VMate and KMate: units to the victim's and the
	// killer's nearest living team-mate at the kill, -1 when none was alive.
	// KPeek and VPeek, first duels only: "still", "step" or "fast".
	VMate int    `json:"vmd,omitempty"`
	KMate int    `json:"kmd,omitempty"`
	KPeek string `json:"kpk,omitempty"`
	VPeek string `json:"vpk,omitempty"`
}

// NadeOut is one grenade: where it was thrown from, where it went off and
// what it did.
type NadeOut struct {
	Type    string  `json:"type"` // flash, he, smoke, fire, decoy
	By      string  `json:"by"`
	Side    string  `json:"side"`
	T       float64 `json:"t"`  // thrown, seconds since the round went live
	X0      int     `json:"x0"` // thrown from
	Y0      int     `json:"y0"`
	Z0      int     `json:"z0"`
	T1      float64 `json:"t1,omitempty"` // went off
	X       int     `json:"x"`            // went off at
	Y       int     `json:"y"`
	Z       int     `json:"z"`
	Seconds float64 `json:"seconds,omitempty"` // how long the smoke or fire lasted
	Enemies int     `json:"enemies,omitempty"` // blinded
	Mates   int     `json:"mates,omitempty"`
	Blind   float64 `json:"blind,omitempty"` // seconds of enemy blindness
	Damage  int     `json:"damage,omitempty"`
	// Version 9: the team-mate whose kill on a blinded enemy came off this flash.
	Led  string `json:"led,omitempty"`
	done bool
	led  bool // a kill on somebody it blinded has already been counted
}

// ReviewOut is one moment worth looking at again: a mistake or a highlight.
type ReviewOut struct {
	Round int     `json:"round"`
	T     float64 `json:"t"`
	Kind  string  `json:"kind"`
	Good  bool    `json:"good,omitempty"`
	N     int     `json:"n,omitempty"`
	Other string  `json:"other,omitempty"`
	Place string  `json:"place,omitempty"` // version 9: where it happened (missedTrade)
}

// HighlightOut is a player's best moment of the map: the round, when it
// starts and ends (seconds since the round went live) and what it was.
type HighlightOut struct {
	Round  int     `json:"round"`
	From   float64 `json:"from"`
	To     float64 `json:"to"`
	Kills  int     `json:"kills"`
	Kind   string  `json:"kind"` // ace, multiKill, clutch
	Versus int     `json:"versus,omitempty"`
	Score  float64 `json:"score"`
	// What the clip's title card says (version 5): the headline, such as
	// "HEADSHOT FRENZY" or "4K", and up to three short extras under it.
	Title string   `json:"title,omitempty"`
	Tags  []string `json:"tags,omitempty"`
	// The same moment in the recording's own ticks: from the start of the
	// first piece to the end of the last.
	FromTick int `json:"fromTick"`
	ToTick   int `json:"toTick"`
	// The pieces the clip is filmed in (version 6). A highlight is every
	// kill the player made in the round. Kills close together are one piece;
	// a long quiet stretch between two kills is cut out, so the clip jumps
	// from one fight to the next. Always at least one piece, in order, never
	// overlapping.
	Segments []SegmentOut `json:"segments,omitempty"`
}

// SegmentOut is one piece of a highlight, in the recording's own ticks.
type SegmentOut struct {
	FromTick int `json:"fromTick"`
	ToTick   int `json:"toTick"`
}

// How a highlight is cut into pieces (version 6). Printed nowhere; change
// freely.
const (
	clipLead      = 4.0  // seconds shown before the first kill
	clipLeadLater = 3.0  // seconds shown before a kill that follows a cut
	clipTail      = 2.0  // seconds shown after a kill before a cut, and at the end
	clipJoinGap   = 11.0 // kills no further apart than this stay in one piece
	clipLongest   = 40.0
)

// clipSegments cuts a round's kills (in order) into the pieces to film. Kills
// no more than joinGap seconds apart are filmed in one go; a longer wait is
// skipped. If the whole thing would run past clipLongest seconds, the
// run-ups are shortened and more of the waiting is cut.
func clipSegments(kills []KillOut, rate float64) []SegmentOut {
	build := func(lead, leadLater, tail, joinGap float64) ([]SegmentOut, float64) {
		var out []SegmentOut
		total := 0.0
		for i, kill := range kills {
			if i > 0 && kill.Time-kills[i-1].Time <= joinGap {
				out[len(out)-1].ToTick = kill.Tick + int(tail*rate)
				continue
			}
			before := lead
			if i > 0 {
				before = leadLater
			}
			from := kill.Tick - int(before*rate)
			if len(out) > 0 && from <= out[len(out)-1].ToTick {
				from = out[len(out)-1].ToTick + 1
			}
			if from < 1 {
				from = 1
			}
			out = append(out, SegmentOut{FromTick: from, ToTick: kill.Tick + int(tail*rate)})
		}
		for _, piece := range out {
			total += float64(piece.ToTick-piece.FromTick) / rate
		}
		return out, total
	}
	pieces, total := build(clipLead, clipLeadLater, clipTail, clipJoinGap)
	if total > clipLongest {
		pieces, _ = build(3, 2, 1.5, 5)
	}
	return pieces
}

// The 2D replay: where everybody was, a few times a second, round by round.
// Positions are whole map units; x and y are stored as the first value and
// then the change from the frame before, which keeps the numbers short.
type ReplayPlayer struct {
	ID     string   `json:"id"`
	Side   string   `json:"side"`
	First  int      `json:"first"` // the frame this player's lists start at
	X      []int    `json:"x"`
	Y      []int    `json:"y"`
	Z      []int    `json:"z,omitempty"` // only on maps with two floors
	Yaw    []int    `json:"yaw"`         // which way they look, in steps of 3 degrees
	HP     [][2]int `json:"hp"`          // [frame, health] whenever it changes
	Weapon [][]any  `json:"weapon"`      // [frame, name] whenever it changes
	Blind  [][2]int `json:"blind"`       // [frame, frames blinded]
	lastX  int
	lastY  int
	lastZ  int
	lastHP int
	lastW  string
}

type ReplayNade struct {
	Type  string `json:"type"`
	By    string `json:"by"`
	First int    `json:"first"`
	Path  []int  `json:"path"` // x, y for every frame it was in the air
}

type ReplayRound struct {
	N       int             `json:"n"`
	Frames  int             `json:"frames"`
	Players []*ReplayPlayer `json:"players"`
	Nades   []*ReplayNade   `json:"nades"`
	// [frame, kind, a, b]: kind 0 carried by player number a, 1 lying at (a, b),
	// 2 planted at (a, b), 3 defused, 4 exploded.
	Bomb    [][4]int `json:"bomb"`
	EndsAt  int      `json:"endsAt"` // the frame the round was decided
	byID    map[string]*ReplayPlayer
	flying  map[int64]*ReplayNade
	next    int
	bombKey string
}

type ReplayOut struct {
	Version   int            `json:"version"`
	File      string         `json:"file,omitempty"`
	Map       string         `json:"map"`
	PerSecond int            `json:"perSecond"`
	Rounds    []*ReplayRound `json:"rounds"`
}

type RoundPlayerOut struct {
	Side     string  `json:"side"`
	Kills    int     `json:"k"`
	Deaths   int     `json:"d"`
	Assists  int     `json:"a"`
	Damage   int     `json:"dmg"`
	Survived bool    `json:"survived"`
	Equip    int     `json:"equip"`
	Swing    float64 `json:"swing"`
	// Version 9 (the personal coach): the gun held most from the end of buy
	// time, the first contact (seconds), the place 20 s in and when they left it.
	MainWeapon   string  `json:"mw,omitempty"`
	FirstContact float64 `json:"fc,omitempty"`
	Place20      string  `json:"p20,omitempty"`
	Left         float64 `json:"left,omitempty"`
}

type RoundOut struct {
	Number    int                       `json:"n"`
	Winner    string                    `json:"winner"` // "T" or "CT"
	WinTeam   int                       `json:"winTeam"`
	Reason    string                    `json:"reason"`
	Seconds   float64                   `json:"seconds"`
	TEquip    int                       `json:"tEquip"`
	CTEquip   int                       `json:"ctEquip"`
	TBuy      string                    `json:"tBuy"`
	CTBuy     string                    `json:"ctBuy"`
	TTeam     int                       `json:"tTeam"`            // which of the two teams was on T
	Weight    float64                   `json:"weight,omitempty"` // how much the round mattered (1 is average)
	Planted   bool                      `json:"planted,omitempty"`
	Site      string                    `json:"site,omitempty"`
	PlantTime float64                   `json:"plantTime,omitempty"`
	Kills     []KillOut                 `json:"kills"`
	Nades     []*NadeOut                `json:"nades"`
	Players   map[string]RoundPlayerOut `json:"players"`
}

type WeaponOut struct {
	Weapon    string `json:"weapon"`
	Kills     int    `json:"kills"`
	Headshots int    `json:"headshots"`
	Shots     int    `json:"shots"`
	Hits      int    `json:"hits"`
	Damage    int    `json:"damage"`
	// Where this weapon's hits landed (version 3).
	Head    int `json:"head,omitempty"`
	Chest   int `json:"chest,omitempty"`
	Stomach int `json:"stomach,omitempty"`
	Arms    int `json:"arms,omitempty"`
	Legs    int `json:"legs,omitempty"`
}

type ClutchOut struct {
	Round   int  `json:"round"`
	Against int  `json:"against"`
	Won     bool `json:"won"`
	Kills   int  `json:"kills"`
}

type PlayerOut struct {
	SteamID   string             `json:"steamId"`
	Name      string             `json:"name"`
	Bot       bool               `json:"bot,omitempty"`
	Team      int                `json:"team"`
	Metrics   map[string]float64 `json:"metrics"`
	T         map[string]float64 `json:"t"`
	CT        map[string]float64 `json:"ct"`
	Weapons   []WeaponOut        `json:"weapons"`
	Clutches  []ClutchOut        `json:"clutches"`
	Review    []ReviewOut        `json:"review"`
	Highlight *HighlightOut      `json:"highlight,omitempty"`
}

type TeamOut struct {
	Name      string   `json:"name"`
	Score     int      `json:"score"`
	StartSide string   `json:"startSide"`
	Players   []string `json:"players"`
}

type Result struct {
	Version    int      `json:"version"`
	OK         bool     `json:"ok"`
	Error      string   `json:"error,omitempty"`
	Partial    bool     `json:"partial,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	File       string   `json:"file,omitempty"`
	Map        string   `json:"map"`
	ServerName string   `json:"serverName"`
	TickRate   float64  `json:"tickRate"`
	// Where the end-of-match film starts, for the clip and montage
	// answers only (clip_end_before_film.go). Not in the analysis.
	FilmTick     int     `json:"-"`
	FilmMoveTick int     `json:"-"` // film_camera_move.go
	Seconds      float64 `json:"seconds"`
	// How many rounds a half-and-half match has.
	MaxRounds int         `json:"maxRounds,omitempty"`
	Rounds    []RoundOut  `json:"rounds"`
	Teams     []TeamOut   `json:"teams"`
	Players   []PlayerOut `json:"players"`
	// The 2D replay is sent to the host on its own (it is big), so it is not
	// part of the analysis document.
	Replay *ReplayOut `json:"-"`
	// THE MONTAGE MAKER (28 Nov 2026): when each player had a scope up, as
	// [from tick, to tick] in the recording's own ticks, whole recording, in
	// order. Only the launcher's "montage" command uses it (so a wide field of
	// view can be switched off while the player is zoomed in); it is not sent
	// to the host.
	Scopes map[string][][2]int `json:"-"`
	// Every change of each player's field of view, as [tick, degrees], whole
	// recording, in order: 90 with no scope up, 40, 15 or 10 and the like
	// with one. The launcher eases a wide field of view down to the scope's
	// and back, so a scoped kill zooms smoothly. Not sent to the host.
	Fovs map[string][][2]int `json:"-"`
	// THE FRAG MOVIE'S SOUND SYNC (17 Dec 2026): every gunshot and every
	// reload each player made, whole recording, in order, as tick, what it
	// was ("shot" or "reload") and the gun. The launcher lines a sniper's
	// bolt and a reload's magazine up with the music's beat. Not sent to the host.
	GunSounds map[string][]GunSound `json:"-"`
}

// noteReloads finds every reload as it finishes (17 Dec 2026): the gun a
// player holds has more in its magazine than a frame ago. Server recordings
// leave most "weapon_reload" events out, so this is the one to trust.
func (a *analyzer) noteReloads() {
	now := a.p.GameState().IngameTick()
	for _, p := range a.p.GameState().Participants().Playing() {
		if p == nil || !p.IsAlive() {
			continue
		}
		w := p.ActiveWeapon()
		pk := key(p)
		if w == nil || !isGun(w) {
			delete(a.magNow, pk)
			continue
		}
		ammo := int64(w.AmmoInMagazine())
		id := w.UniqueID()
		before, seen := a.magNow[pk]
		if seen && before[0] == id && ammo > before[1] {
			a.gunSounds[pk] = append(a.gunSounds[pk], GunSound{Tick: now, Kind: "reloaded", Weapon: w.String()})
		}
		a.magNow[pk] = [2]int64{id, ammo}
	}
}

// GunSound is one gunshot or reload (17 Dec 2026, the frag movie).
type GunSound struct {
	Tick   int
	Kind   string
	Weapon string
}

// --------------------------------------------------------------- working --

type roundPlayer struct {
	side     common.Team
	c        Counters
	reaction []float64 // seconds from first seeing an enemy to first hitting them
	placing  []float64 // degrees the aim had to move in that time
	equip    int
	swing    float64
	clutch   *ClutchOut
	review   []ReviewOut
	contact  int            // tick of the first damage dealt or taken this round (0: none)
	hitOn    map[string]int // victim -> tick of this player's first gun hit on them
	money    int            // left in the bank when the round went live
	hasMoney bool
	// The scoreboard's kills and headshot kills when the round went live,
	// for filling in kills the recording left out (see recoverKills).
	boardKills, boardHS int
	hasBoard            bool
	// The personal coach (version 9).
	held      map[string]int // gun name -> frames held after buy time
	heldEarly map[string]int // the same before then, used when the round ended in buy time
	firstSeen int            // tick of the first sighting either way (0: none)
	at20      r3.Vector      // where they stood 20 s in
	place20   string
	has20     bool
	left      int // tick they first went far from that spot (0: never)
}

type killRecord struct {
	tick   int
	killer string
	victim string
	// who had the chance to trade this death (victim's living teammates nearby)
	chances map[string]bool
	traded  bool
	alone   bool // no living teammate anywhere near
	killerT common.Team
	victimT common.Team
}

type round struct {
	ghosts    []int // places in kills of filled-in deaths whose killer is not known yet
	number    int
	startTick int
	ended     bool
	endTick   int
	winner    common.Team
	reason    events.RoundEndReason
	players   map[string]*roundPlayer
	alive     map[string]common.Team
	kills     []KillOut
	deaths    []*killRecord
	damageTo  map[string]map[string]float64 // victim -> attacker -> damage this round
	opened    bool
	planted   bool
	site      string
	plantTick int
	exploded  bool
	defused   bool
	gunShots  int
	live      bool
	nades     []*NadeOut
	waiting   map[string][]*NadeOut // thrown, not gone off yet: by thrower and type
	lastNade  map[string]*NadeOut   // the last one that went off: by thrower and type
	replay    *ReplayRound
	tEquip    int
	ctEquip   int
	edge      float64 // what the buys are worth to the T side's chance
	counts    *roundCounts
}

type burst struct {
	id       int // sprays are numbered as they start
	weapon   common.EquipmentType
	lastTick int
	shots    int
	hits     int
	counts   bool // rifle or SMG: counted for spray accuracy
}

type shotMark struct {
	tick     int
	hit      bool
	headTick int
	first    bool // first bullet of a burst, fired with an enemy in sight
}

type sight struct {
	active   bool
	since    int
	lastSeen int
	yaw      float64
	pitch    float64
	used     bool
}

type flashMark struct {
	by    string
	team  common.Team
	until int
	nade  *NadeOut
}

type analyzer struct {
	p        dem.Parser
	rate     float64
	rounds   map[int]*round
	cur      *round
	names    map[string]string
	bots     map[string]bool
	bursts   map[string]*burst
	shots    map[string]*shotMark
	pending  map[string]int // attacker -> tick of a hit that arrived before its shot
	sights   map[string]*sight
	seeing   map[string]bool // player currently has an enemy in sight
	flashed  map[string]flashMark
	burstSeq int
	scopeUp  map[string]int // player -> the tick their scope went up
	// The montage maker's own scope times: kept for the whole recording, in
	// and out of rounds, apart from scopeUp above (which only runs in live rounds).
	zoomUp    map[string]int
	zooms     map[string][][2]int
	fovNow    map[string]int
	fovs      map[string][][2]int
	gunSounds map[string][]GunSound
	// the gun each player holds and its magazine, last frame (a magazine
	// that fills up again is a reload just finished)
	magNow    map[string][2]int64
	lastZ     map[string][2]float64 // player -> the tick and height last seen
	jumped    map[string]int        // player -> the last tick they were moving up or down fast
	scopeDown map[string][2]int     // player -> the tick it came down, and how many ticks it had been up
	warnings  []string
	twoFloors bool
	step      int // ticks between replay frames
	nextDist  int // tick of the next distance-to-teammates measurement
	// The game's own "who won this round" figure, noted when it changes and
	// dealt with at the end of that frame (see onWinStatus).
	winStatus int
	rules     st.Entity
	// A round the win figure or the score says is over, waiting a moment
	// for the recording's own messages to catch up (see noteRoundWon).
	wonSide  common.Team
	wonTick  int
	asOfTick int
	// The match in the recording has been won. Tournament recordings carry
	// on for a while after that with the server reset to 0:0, and those
	// empty rounds must not replace the real ones.
	over bool
	// 19 Dec 2026: the tick the match in the recording was decided on, 0 while
	// it is being played, and whether the reading has been stopped after it
	// (see stopAfterMatch).
	decidedTick int
	filmMove    filmMoveWatch // film_camera_move.go
	stopped     bool
	// Filling in kills the recording left out.
	scoreSide  common.Team    // a score that went up this frame, dealt with at its end
	lastHP     map[string]int // player -> health when last seen alive
	recovering bool
	recovered  int
	// Kills on players the recording never named (26 Oct 2026, see
	// onKillUnnamed): the kill waiting for its raw game event, and how many.
	unnamedKill *events.Kill
	unnamed     int
	resource    st.Entity
	match       matchRules
}

func key(p *common.Player) string {
	if p == nil {
		return ""
	}
	if p.IsBot || p.SteamID64 == 0 {
		return "bot:" + p.Name
	}
	return strconv.FormatUint(p.SteamID64, 10)
}

func sideName(t common.Team) string {
	switch t {
	case common.TeamTerrorists:
		return "T"
	case common.TeamCounterTerrorists:
		return "CT"
	}
	return ""
}

func isSide(t common.Team) bool {
	return t == common.TeamTerrorists || t == common.TeamCounterTerrorists
}

func isGun(e *common.Equipment) bool {
	if e == nil {
		return false
	}
	switch e.Class() {
	case common.EqClassPistols, common.EqClassSMG, common.EqClassHeavy, common.EqClassRifle:
		return true
	}
	return false
}

// Top running speed with each rifle, for the counter-strafing figure.
var rifleSpeed = map[common.EquipmentType]float64{
	common.EqAK47: 215, common.EqM4A4: 225, common.EqM4A1: 225, common.EqGalil: 215,
	common.EqFamas: 220, common.EqAUG: 220, common.EqSG553: 210,
}

var grenadePrice = map[common.EquipmentType]int{
	common.EqFlash: 200, common.EqSmoke: 300, common.EqHE: 300, common.EqMolotov: 400,
	common.EqIncendiary: 600, common.EqDecoy: 50,
}

func (a *analyzer) tick() int {
	if a.asOfTick > 0 {
		return a.asOfTick // settling a round that was won a moment ago (see settleRoundWon)
	}
	return a.p.GameState().IngameTick()
}

func (a *analyzer) secondsSince(tick int) float64 {
	if a.rate <= 0 {
		return 0
	}
	return float64(a.tick()-tick) / a.rate
}

func (a *analyzer) live() bool {
	gs := a.p.GameState()
	if a.over {
		if !gs.IsMatchStarted() {
			return false
		}
		a.over = false // a new match has started in the same recording
	}
	return !gs.IsWarmupPeriod()
}

// How much of a recording after the match is read, in seconds. The game
// servers' recordings used to end 5 seconds after the last round.
const afterMatchSeconds = 5.0

// matchDecided notes when the match in the recording was won. The game says so
// in two ways: the win panel, on the tick the last round ends, and its phase,
// about three seconds later. The phase is timed from the last round as well,
// so either one gives the same moment.
func (a *analyzer) matchDecided() {
	if a.decidedTick > 0 {
		return
	}
	a.decidedTick = a.p.GameState().IngameTick()
	if r := a.cur; r != nil && r.ended && r.endTick > 0 && r.endTick < a.decidedTick {
		a.decidedTick = r.endTick
	}
}

// onGameServer is set when this program is reading the recordings on the game
// server box (scan and watch), which are all our own.
var onGameServer bool

// ownRecording is true for a recording made by one of our game servers. On a
// player's PC it goes by the server's name, ".gg/your-invite | 5v5 - ..."
// and, in older recordings, "CS:GO Project Match ...".
func ownRecording(serverName string) bool {
	if onGameServer {
		return true
	}
	name := strings.ToLower(strings.NewReplacer("-", "", " ", "", "_", "").Replace(serverName))
	return strings.Contains(name, "csgoproject")
}

// stopAfterMatch ends the reading a few seconds after the match (19 Dec 2026).
//
// A game server can now keep recording until the players have gone, about 30
// seconds after the last round. What comes in that time is not the match: the
// end-of-match film really fires the players' guns, which brought their
// accuracy down, and the game may start the match again at 0:0, which would
// throw the real rounds away. Nothing after the first 5 seconds is read at
// all, so no figure can pick it up and nothing can start the counting again.
//
// Other people's recordings (tournament ones, say) are read to their end as
// before: see ownRecording.
func (a *analyzer) stopAfterMatch(res *Result) {
	if a.stopped || a.decidedTick <= 0 || a.rate <= 0 || !ownRecording(res.ServerName) {
		return
	}
	now := a.p.GameState().IngameTick()
	if float64(now-a.decidedTick) < afterMatchSeconds*a.rate {
		return
	}
	a.stopped = true
	a.p.Cancel()
}

// newRound opens the round about to be played. Its number comes from the
// score, so a round that is played twice lands on the same number.
func (a *analyzer) newRound() {
	gs := a.p.GameState()
	n := gs.TeamTerrorists().Score() + gs.TeamCounterTerrorists().Score() + 1
	for number := range a.rounds {
		if number >= n {
			delete(a.rounds, number)
		}
	}
	r := &round{
		number: n, startTick: a.tick(),
		players: map[string]*roundPlayer{}, alive: map[string]common.Team{},
		damageTo: map[string]map[string]float64{},
		waiting:  map[string][]*NadeOut{}, lastNade: map[string]*NadeOut{},
	}
	a.cur = r
	a.bursts = map[string]*burst{}
	a.shots = map[string]*shotMark{}
	a.pending = map[string]int{}
	a.sights = map[string]*sight{}
	a.seeing = map[string]bool{}
	a.flashed = map[string]flashMark{}
	a.snapshot()
}

// snapshot notes who is playing, on which side and with what equipment.
func (a *analyzer) snapshot() {
	r := a.cur
	if r == nil {
		return
	}
	gs := a.p.GameState()
	r.tEquip, r.ctEquip = 0, 0
	tPlayers, ctPlayers := 0, 0
	for _, p := range gs.Participants().Playing() {
		if p == nil || !isSide(p.Team) {
			continue
		}
		rp := a.rp(p)
		if rp == nil {
			continue
		}
		rp.side = p.Team
		rp.equip = p.EquipmentValueCurrent()
		if p.IsAlive() {
			r.alive[key(p)] = p.Team
		}
		if p.Team == common.TeamTerrorists {
			r.tEquip += rp.equip
			tPlayers++
		} else {
			r.ctEquip += rp.equip
			ctPlayers++
		}
	}
	r.edge = equipmentEdge(r.tEquip, tPlayers, r.ctEquip, ctPlayers)
}

func (a *analyzer) rp(p *common.Player) *roundPlayer {
	r := a.cur
	if r == nil || p == nil || !isSide(p.Team) {
		return nil
	}
	k := key(p)
	if k == "" {
		return nil
	}
	a.names[k] = p.Name
	a.bots[k] = p.IsBot || p.SteamID64 == 0
	rp, ok := r.players[k]
	if !ok {
		rp = &roundPlayer{side: p.Team, c: Counters{}}
		r.players[k] = rp
	}
	return rp
}

func speed2D(p *common.Player) (v float64, ok bool) {
	defer func() {
		if recover() != nil {
			v, ok = 0, false
		}
	}()
	vel := p.Velocity()
	return math.Hypot(vel.X, vel.Y), true
}

func angleBetween(yaw1, pitch1, yaw2, pitch2 float64) float64 {
	toVec := func(yaw, pitch float64) r3.Vector {
		y, p := yaw*math.Pi/180, pitch*math.Pi/180
		return r3.Vector{X: math.Cos(p) * math.Cos(y), Y: math.Cos(p) * math.Sin(y), Z: -math.Sin(p)}
	}
	d := toVec(yaw1, pitch1).Dot(toVec(yaw2, pitch2))
	if d > 1 {
		d = 1
	} else if d < -1 {
		d = -1
	}
	return math.Acos(d) * 180 / math.Pi
}

// winChance is the T side's chance of taking the round from here. It is our
// own simple model (players alive on each side and whether the bomb is
// down), used to share out credit for each kill.
//
// edge is what the two teams bought (version 4): see equipmentEdge. The game
// coordinator's round-end graph (GC client_winchance.cpp) uses the same sums.
func winChance(tAlive, ctAlive int, planted bool, edge float64) float64 {
	if ctAlive <= 0 {
		return 1
	}
	if tAlive <= 0 {
		if planted {
			return 0.25 // the bomb still has to be defused
		}
		return 0
	}
	x := 0.85*float64(tAlive-ctAlive) - 0.08 + edge
	if planted {
		x += 1.3
	}
	return 1 / (1 + math.Exp(-x))
}

// equipmentEdge turns what each side had when the round went live into a
// push on the T side's chance. It works on the average per player, so a
// side that is a player short is not counted as poorer for it. A full buy
// against a pistol-only side is worth about as much as being one player up.
func equipmentEdge(tValue, tPlayers, ctValue, ctPlayers int) float64 {
	if tPlayers <= 0 || ctPlayers <= 0 || (tValue <= 0 && ctValue <= 0) {
		return 0
	}
	d := (float64(tValue)/float64(tPlayers) - float64(ctValue)/float64(ctPlayers)) / 2500
	if d > 1.5 {
		d = 1.5
	}
	if d < -1.5 {
		d = -1.5
	}
	return 0.6 * d
}

func (r *round) aliveCounts() (t, ct int) {
	for _, side := range r.alive {
		if side == common.TeamTerrorists {
			t++
		} else if side == common.TeamCounterTerrorists {
			ct++
		}
	}
	return
}

func (a *analyzer) closeBurst(k string) {
	b := a.bursts[k]
	if b == nil {
		return
	}
	delete(a.bursts, k)
	if a.cur == nil {
		return
	}
	if rp := a.cur.players[k]; rp != nil && b.counts && b.shots >= sprayMinBullets {
		rp.c["sprayShots"] += float64(b.shots)
		rp.c["sprayHits"] += float64(b.hits)
	}
}

// ---------------------------------------------------------------- events --

func (a *analyzer) onFreezeEnd() {
	if !a.live() {
		// WHY EVERY MATCH WAS ONE ROUND SHORT (7 Oct 2026): the game sends
		// this message once more on the very tick the match is won, when the
		// match already counts as over. The final round had just been ended
		// properly on that same tick, and dropping it here threw it away: a
		// 16-4 match showed as 15-4 with 19 rounds. A round that has been
		// decided is filed; only one still being played is dropped.
		// A round the win figure has only just marked as won (it waits a
		// quarter of a second for the recording's own "round over" message)
		// is settled first, so it counts as decided here too.
		a.settleRoundWon(true)
		if a.cur != nil && a.cur.ended {
			a.finishRound()
		}
		a.cur = nil
		return
	}
	// Tournament recordings repeat this message on the very tick the match
	// is won. It is not a new round, and the score has not caught up yet, so
	// treating it as one would throw the final round away.
	if a.cur != nil && a.cur.ended && float64(a.tick()-a.cur.endTick) < a.rate {
		return
	}
	if a.cur != nil && a.cur.live && !a.cur.ended {
		return // the same thing, arriving just before the round is marked won
	}
	if a.cur == nil || a.cur.ended {
		a.finishRound()
		a.newRound()
	}
	// The score is only reset a moment after a restart's round start, so the
	// round's number is settled here, when the round goes live. This is what
	// throws away a knife round once the real first round begins.
	gs := a.p.GameState()
	n := gs.TeamTerrorists().Score() + gs.TeamCounterTerrorists().Score() + 1
	for number := range a.rounds {
		if number >= n {
			delete(a.rounds, number)
		}
	}
	a.cur.number = n
	a.cur.startTick = a.tick()
	a.cur.live = true
	a.cur.replay = &ReplayRound{N: n, byID: map[string]*ReplayPlayer{}, flying: map[int64]*ReplayNade{},
		next: a.tick(), Players: []*ReplayPlayer{}, Nades: []*ReplayNade{}, Bomb: [][4]int{}}
	a.snapshot()
	a.countsRoundLive()
	// What each player kept in the bank after buying.
	for _, p := range gs.Participants().Playing() {
		if p == nil || !isSide(p.Team) {
			continue
		}
		if rp := a.cur.players[key(p)]; rp != nil {
			rp.money, rp.hasMoney = p.Money(), true
			if kills, ok := boardKills(p); ok {
				rp.boardKills, rp.boardHS, rp.hasBoard = kills, a.boardHeadshots(p), true
			}
		}
	}
}

func (a *analyzer) onRoundStart() {
	a.finishRound()
	if !a.live() {
		a.cur = nil
		return
	}
	a.newRound()
}

func (a *analyzer) ensure() *round {
	if a.afterTheWin() && !a.recovering {
		return nil // see after_the_win.go
	}
	if a.cur == nil && a.live() && a.p.GameState().IsMatchStarted() {
		a.newRound()
	}
	return a.cur
}

// A shot: was the player standing still, and was it the first of a burst.
func (a *analyzer) onWeaponFire(e events.WeaponFire) {
	if e.Shooter != nil && e.Weapon != nil && isGun(e.Weapon) {
		pk := key(e.Shooter)
		a.gunSounds[pk] = append(a.gunSounds[pk], GunSound{Tick: a.p.GameState().IngameTick(), Kind: "shot", Weapon: e.Weapon.String()})
	}
	r := a.ensure()
	if r == nil || e.Shooter == nil || e.Weapon == nil {
		return
	}
	rp := a.rp(e.Shooter)
	if rp == nil {
		return
	}
	k := key(e.Shooter)
	if e.Weapon.Class() == common.EqClassGrenade {
		if r.ended {
			return
		}
		switch e.Weapon.Type {
		case common.EqFlash:
			rp.c["flashesThrown"]++
		case common.EqHE:
			rp.c["heThrown"]++
		case common.EqSmoke:
			rp.c["smokesThrown"]++
		case common.EqMolotov, common.EqIncendiary:
			rp.c["firesThrown"]++
		case common.EqDecoy:
			rp.c["decoysThrown"]++
		}
		return
	}
	if !isGun(e.Weapon) {
		return
	}
	now := a.tick()
	name := e.Weapon.String()
	r.gunShots++
	rp.c["shots"]++
	rp.c["w:"+name+":shots"]++
	seeing := a.seeing[k]
	if seeing {
		rp.c["spottedShots"]++
	}
	firstBullet := false

	b := a.bursts[k]
	if b == nil || b.weapon != e.Weapon.Type || float64(now-b.lastTick)/a.rate > sprayGapSeconds {
		a.closeBurst(k)
		cls := e.Weapon.Class()
		_, isRifle := rifleSpeed[e.Weapon.Type]
		a.burstSeq++
		b = &burst{id: a.burstSeq, weapon: e.Weapon.Type, counts: isRifle || cls == common.EqClassSMG}
		a.bursts[k] = b
		firstBullet = seeing
		// First bullet of a burst with a rifle: was the player stopped?
		if top, ok := rifleSpeed[e.Weapon.Type]; ok {
			if v, known := speed2D(e.Shooter); known {
				rp.c["strafeShots"]++
				if v < top*counterStrafeShare {
					rp.c["strafeGood"]++
				}
			}
		}
	}
	b.lastTick = now
	b.shots++

	mark := &shotMark{tick: now, first: firstBullet}
	if firstBullet {
		rp.c["firstBulletShots"]++
	}
	a.shots[k] = mark
	if a.pending[k] == now {
		a.markHit(k, rp, name, seeing)
		delete(a.pending, k)
	}
}

func (a *analyzer) markHit(k string, rp *roundPlayer, weapon string, seeing bool) {
	mark := a.shots[k]
	if mark == nil || mark.hit {
		return
	}
	mark.hit = true
	if mark.first {
		rp.c["firstBulletHits"]++
	}
	rp.c["hits"]++
	rp.c["w:"+weapon+":hits"]++
	if seeing {
		rp.c["spottedHits"]++
	}
	if b := a.bursts[k]; b != nil {
		b.hits++
	}
}

// Somebody was hit.
func (a *analyzer) onHurt(e events.PlayerHurt) {
	r := a.ensure()
	if r != nil && e.Player != nil {
		a.countsHurt(e.Player, e.Attacker, e.Health, clamp(float64(e.HealthDamageTaken), 0, 100))
	}
	if r == nil || e.Player == nil || e.Attacker == nil || e.Attacker == e.Player {
		return
	}
	att := a.rp(e.Attacker)
	vic := a.rp(e.Player)
	if att == nil || vic == nil {
		return
	}
	dmg := float64(e.HealthDamageTaken)
	if dmg < 0 {
		dmg = 0
	}
	if dmg > 100 {
		dmg = 100
	}
	if e.Attacker.Team == e.Player.Team {
		att.c["teamDamage"] += dmg
		return
	}
	ak, vk := key(e.Attacker), key(e.Player)
	att.c["damage"] += dmg
	vic.c["damageTaken"] += dmg
	// The first damage dealt or taken is the player's first contact.
	if r.live && !r.ended {
		if att.contact == 0 {
			att.contact = a.tick()
		}
		if vic.contact == 0 {
			vic.contact = a.tick()
		}
	}
	if r.damageTo[vk] == nil {
		r.damageTo[vk] = map[string]float64{}
	}
	r.damageTo[vk][ak] += dmg

	if e.Weapon != nil {
		name := e.Weapon.String()
		switch e.Weapon.Type {
		case common.EqHE:
			att.c["heDamage"] += dmg
			att.c["utilityDamage"] += dmg
			if n := r.lastNade[ak+"|he"]; n != nil {
				n.Damage += int(dmg)
			}
		case common.EqMolotov, common.EqIncendiary:
			att.c["fireDamage"] += dmg
			att.c["utilityDamage"] += dmg
			if n := r.lastNade[ak+"|fire"]; n != nil {
				n.Damage += int(dmg)
			}
		}
		if e.Weapon.Class() != common.EqClassGrenade {
			att.c["w:"+name+":damage"] += dmg
		}
		if isGun(e.Weapon) {
			now := a.tick()
			if e.Weapon.Type != common.EqAWP {
				att.c["bodyHits"]++
				if e.HitGroup == events.HitGroupHead {
					att.c["headHits"]++
				}
			}
			// Counted for the player as a whole and again for the weapon,
			// so the in-game stats screen can show where each kind of
			// weapon lands.
			switch e.HitGroup {
			case events.HitGroupHead, events.HitGroupNeck:
				att.c["hitHead"]++
				att.c["w:"+name+":head"]++
			case events.HitGroupChest:
				att.c["hitChest"]++
				att.c["w:"+name+":chest"]++
			case events.HitGroupStomach:
				att.c["hitStomach"]++
				att.c["w:"+name+":stomach"]++
			case events.HitGroupLeftArm, events.HitGroupRightArm:
				att.c["hitArms"]++
				att.c["w:"+name+":arms"]++
			case events.HitGroupLeftLeg, events.HitGroupRightLeg:
				att.c["hitLegs"]++
				att.c["w:"+name+":legs"]++
			}
			if mark := a.shots[ak]; mark != nil && mark.tick == now {
				a.markHit(ak, att, name, a.seeing[ak])
			} else {
				a.pending[ak] = now
			}
			if !r.ended {
				a.firstHit(ak, vk, att, e.Attacker)
				if att.hitOn == nil {
					att.hitOn = map[string]int{}
				}
				if _, hit := att.hitOn[vk]; !hit {
					att.hitOn[vk] = now
				}
			}
		}
	}
}

// firstHit closes a "saw them, then hit them" moment for reaction time and
// crosshair placement.
func (a *analyzer) firstHit(ak, vk string, att *roundPlayer, attacker *common.Player) {
	s := a.sights[ak+">"+vk]
	if s == nil || !s.active || s.used {
		return
	}
	s.used = true
	seconds := float64(a.tick()-s.since) / a.rate
	if seconds < 0 {
		return
	}
	if seconds <= reactionMaxSeconds {
		att.reaction = append(att.reaction, seconds)
	}
	if seconds <= placementMaxSeconds {
		moved := angleBetween(s.yaw, s.pitch, float64(attacker.ViewDirectionX()), float64(attacker.ViewDirectionY()))
		att.placing = append(att.placing, moved)
	}
}

// noteZooms keeps when every player's scope goes up and comes down, for the
// whole recording (28 Nov 2026, the montage maker).
func (a *analyzer) noteZooms() {
	now := a.p.GameState().IngameTick()
	for _, p := range a.p.GameState().Participants().Playing() {
		if p == nil || p.Entity == nil {
			continue
		}
		pk := key(p)
		// The field of view the game itself is using for this player: nought
		// in the recording means the usual 90.
		if value, ok := p.Entity.PropertyValue("m_iFOV"); ok {
			fov := value.Int()
			if fov <= 0 || !p.IsAlive() {
				fov = 90
			}
			if last, seen := a.fovNow[pk]; !seen || last != fov {
				if seen || fov != 90 {
					a.fovs[pk] = append(a.fovs[pk], [2]int{now, fov})
				}
				a.fovNow[pk] = fov
			}
		}
		up, was := a.zoomUp[pk]
		scoped := p.IsAlive() && p.IsScoped()
		if scoped && !was {
			a.zoomUp[pk] = now
		} else if !scoped && was {
			if now > up {
				a.zooms[pk] = append(a.zooms[pk], [2]int{up, now})
			}
			delete(a.zoomUp, pk)
		}
	}
}

// Every tick: how players move and what they see.
func (a *analyzer) onFrame() {
	a.noteFilmMove() // film_camera_move.go
	a.noteZooms()
	a.noteReloads()
	if a.winStatus != 0 {
		status := a.winStatus
		a.winStatus = 0
		a.onWinStatus(status)
	}
	if side := a.scoreSide; side != common.TeamUnassigned {
		a.scoreSide = common.TeamUnassigned
		a.noteRoundWon(side)
	}
	a.settleRoundWon(false)
	r := a.cur
	if r == nil || a.rate <= 0 {
		return
	}
	a.replayFrame()
	if r.ended {
		return
	}
	gs := a.p.GameState()
	now := a.tick()
	var ts, cts []*common.Player
	for _, p := range gs.Participants().Playing() {
		if p == nil || p.Entity == nil || !p.IsAlive() {
			continue
		}
		pk := key(p)
		// Moving up or down fast: a jump or a fall, not stairs or a slope.
		// (Whether a player is "on the ground" is only recorded reliably
		// for the player who made the recording, so this is checked too.)
		z := p.Position().Z
		if last, ok := a.lastZ[pk]; ok && float64(now) > last[0] {
			if math.Abs(z-last[1])/((float64(now)-last[0])/a.rate) > jumpSpeed {
				a.jumped[pk] = now
			}
		}
		a.lastZ[pk] = [2]float64{float64(now), z}
		a.lastHP[pk] = p.Health()
		// When each scope goes up and comes down, for quick scopes.
		if up, was := a.scopeUp[pk]; p.IsScoped() {
			if !was {
				a.scopeUp[pk] = now
			}
		} else if was {
			a.scopeDown[pk] = [2]int{now, now - up}
			delete(a.scopeUp, pk)
		}
		if p.Team == common.TeamTerrorists {
			ts = append(ts, p)
		} else if p.Team == common.TeamCounterTerrorists {
			cts = append(cts, p)
		}
		if r.live {
			a.coachFrame(r, p, now)
		}
	}
	// The same order every time: when two teammates spot an enemy on the
	// same tick, the first in this order is the one credited, and the
	// game's own list comes out in a different order on every read.
	sort.Slice(ts, func(i, j int) bool { return key(ts[i]) < key(ts[j]) })
	sort.Slice(cts, func(i, j int) bool { return key(cts[i]) < key(cts[j]) })
	look := func(viewers, targets []*common.Player) {
		for _, v := range viewers {
			vk := key(v)
			any := false
			for _, t := range targets {
				id := vk + ">" + key(t)
				s := a.sights[id]
				if t.IsSpottedBy(v) {
					any = true
					if s == nil {
						s = &sight{}
						a.sights[id] = s
					}
					if !s.active {
						a.coachSeen(r, vk, key(t), now)
						s.active, s.used, s.since = true, false, now
						s.yaw, s.pitch = float64(v.ViewDirectionX()), float64(v.ViewDirectionY())
					}
					s.lastSeen = now
				} else if s != nil && s.active && float64(now-s.lastSeen)/a.rate > spottedGraceSeconds {
					s.active = false
				}
			}
			a.seeing[vk] = any
		}
	}
	look(ts, cts)
	look(cts, ts)

	// How far each living player is from their nearest living teammate.
	if r.live && now >= a.nextDist && float64(now-r.startTick)/a.rate >= mateDistanceAfter {
		a.nextDist = now + int(a.rate/mateDistancePerSec)
		spread := func(team []*common.Player) {
			if len(team) < 2 {
				return
			}
			for i, p := range team {
				nearest := math.MaxFloat64
				for j, q := range team {
					if i == j {
						continue
					}
					if d := p.Position().Sub(q.Position()).Norm(); d < nearest {
						nearest = d
					}
				}
				if rp := r.players[key(p)]; rp != nil {
					rp.c["mateDistSum"] += nearest
					rp.c["mateDistN"]++
				}
			}
		}
		spread(ts)
		spread(cts)
	}
}

// Somebody was blinded.
func (a *analyzer) onFlashed(e events.PlayerFlashed) {
	r := a.ensure()
	if r == nil || r.ended || e.Player == nil || e.Attacker == nil || !e.Player.IsAlive() {
		return
	}
	att := a.rp(e.Attacker)
	if att == nil || !isSide(e.Player.Team) {
		return
	}
	seconds := e.FlashDuration().Seconds()
	if r.replay != nil && seconds >= 0.3 {
		if rp := r.replay.byID[key(e.Player)]; rp != nil {
			rp.Blind = append(rp.Blind, [2]int{r.replay.Frames, int(seconds*replayPerSecond + 0.5)})
		}
	}
	if seconds < flashMinSeconds {
		return
	}
	nade := r.lastNade[key(e.Attacker)+"|flash"]
	switch {
	case e.Player == e.Attacker:
		att.c["selfFlashed"]++
	case e.Player.Team == e.Attacker.Team:
		att.c["teamFlashed"]++
		att.c["teamBlindSeconds"] += seconds
		if nade != nil {
			nade.Mates++
		}
		if seconds >= teamFlashSeconds {
			a.note(att, ReviewOut{Kind: "teamFlash", N: 1, Other: key(e.Player)}, true)
		}
	default:
		att.c["enemiesFlashed"]++
		att.c["enemyBlindSeconds"] += seconds
		if nade != nil {
			if nade.Enemies == 0 {
				att.c["flashesHit"]++ // this flashbang blinded at least one enemy
			}
			nade.Enemies++
			nade.Blind = round2(nade.Blind + seconds)
		}
		a.flashed[key(e.Player)] = flashMark{by: key(e.Attacker), team: e.Attacker.Team,
			until: a.tick() + int(seconds*a.rate), nade: nade}
	}
}

// KILLS ON PLAYERS THE RECORDING NEVER NAMED (26 Oct 2026).
//
// The game sometimes saves a player's own recording without the names of the
// players who joined while that player was connecting (in matchmaking that is
// nearly everybody, because all ten join together). demoinfocs then cannot
// say who died, and the kill used to be dropped altogether: a player's
// Deagle ace showed as a 2k, because three of the five players he killed had
// no name, and no clip could be made of it.
//
// The game's own death message still says the victim's user id. So a kill
// with a named killer and an unnamed victim is counted for the killer: his
// kills, headshots and the round's kill list, so his highlight is found.
// Nothing is counted for the victim, since who they were is not known. The
// victim's side is not known either, so the kill is taken to be on an enemy.
//
// demoinfocs sends the kill first and the raw death message straight after,
// so onKill keeps the kill and onDeathEvent finishes it.
func (a *analyzer) onDeathEvent(e events.GenericGameEvent) {
	pending := a.unnamedKill
	a.unnamedKill = nil
	if pending == nil || e.Data["userid"] == nil {
		return
	}
	a.onKillUnnamed(*pending, int(e.Data["userid"].GetValShort()))
}

// A kill whose killer is not known.
func (a *analyzer) onKillUnnamed(e events.Kill, userID int) {
	r := a.ensure()
	if r == nil || e.Killer == nil || !isSide(e.Killer.Team) {
		return
	}
	kp := a.rp(e.Killer)
	if kp == nil {
		return
	}
	kk := key(e.Killer)
	now := a.tick()
	weapon := "World"
	if e.Weapon != nil {
		weapon = e.Weapon.String()
	}
	kpos := e.Killer.Position()
	out := KillOut{
		Time: float64(now-r.startTick) / math.Max(a.rate, 1), Killer: kk, KillerSide: sideName(e.Killer.Team),
		Victim: fmt.Sprintf("unnamed:%d", userID), Weapon: weapon,
		Headshot: e.IsHeadshot, Wallbang: e.IsWallBang(), Smoke: e.ThroughSmoke, NoScope: e.NoScope,
		Blind: e.AttackerBlind, KX: int(kpos.X), KY: int(kpos.Y), KZ: int(kpos.Z),
		KPlace: e.Killer.LastPlaceName(), Tick: now,
	}
	kp.c["kills"]++
	kp.c["w:"+weapon+":kills"]++
	if e.IsHeadshot {
		kp.c["headshotKills"]++
		kp.c["w:"+weapon+":headshots"]++
	}
	a.unnamed++
	if r.ended {
		return // after the round is decided only the scoreboard figures move
	}
	kp.c["roundKills"]++
	if at, ok := a.jumped[kk]; ok && e.Killer.IsAirborne() && float64(now-at)/a.rate <= 0.4 {
		out.Air = true
	}
	out.HP = e.Killer.Health()
	out.AfterPlant = r.planted
	if e.Weapon != nil {
		if b := a.bursts[kk]; b != nil && b.weapon == e.Weapon.Type && float64(now-b.lastTick)/a.rate <= sprayGapSeconds {
			out.Shot, out.Spray = b.shots, b.id
		}
	}
	if e.IsWallBang() {
		kp.c["wallbangKills"]++
	}
	if e.ThroughSmoke {
		kp.c["smokeKills"]++
	}
	if e.NoScope {
		kp.c["noScopeKills"]++
	}
	if !r.opened {
		r.opened = true
		out.Opening = true
		kp.c["openingKills"]++
	}
	r.kills = append(r.kills, out)
}

func (a *analyzer) onKill(e events.Kill) {
	r := a.ensure()
	if r != nil && e.Victim == nil && e.Killer != nil && !a.recovering {
		// Finished by onDeathEvent straight after, which knows the victim's
		// user id (26 Oct 2026).
		pending := e
		a.unnamedKill = &pending
	}
	if r == nil || e.Victim == nil {
		return
	}
	vic := a.rp(e.Victim)
	if vic == nil {
		return
	}
	vk := key(e.Victim)
	now := a.tick()
	weapon := "World"
	if e.Weapon != nil {
		weapon = e.Weapon.String()
	}
	vic.c["deaths"]++
	vpos := e.Victim.Position()
	out := KillOut{
		Time: float64(now-r.startTick) / math.Max(a.rate, 1), Victim: vk, Weapon: weapon,
		Headshot: e.IsHeadshot, Wallbang: e.IsWallBang(), Smoke: e.ThroughSmoke, NoScope: e.NoScope,
		Blind: e.AttackerBlind, VX: int(vpos.X), VY: int(vpos.Y), VZ: int(vpos.Z),
		VPlace: e.Victim.LastPlaceName(), Tick: now,
	}
	if held := e.Victim.ActiveWeapon(); held != nil {
		out.VWeapon = held.String()
	}

	// Grenades the victim never used.
	if !r.ended && !a.recovering {
		value := 0
		for _, w := range e.Victim.Weapons() {
			if w != nil {
				value += grenadePrice[w.Type]
			}
		}
		vic.c["unusedUtility"] += float64(value)
		vic.c["utilityDeaths"]++
		if value >= unusedUtilityMistake && out.Time > 20 {
			a.note(vic, ReviewOut{Kind: "unusedUtility", N: value}, false)
		}
	}

	tBefore, ctBefore := r.aliveCounts()
	_, wasAlive := r.alive[vk]
	delete(r.alive, vk)

	real := e.Killer != nil && e.Killer != e.Victim && isSide(e.Killer.Team) && e.Killer.Team != e.Victim.Team
	if e.Killer != nil && e.Killer != e.Victim && e.Killer.Team == e.Victim.Team {
		if kp := a.rp(e.Killer); kp != nil {
			kp.c["teamKills"]++
			if !r.ended {
				a.note(kp, ReviewOut{Kind: "teamKill", Other: vk}, false)
			}
		}
		out.Killer, out.TeamKill = key(e.Killer), true
	}
	if !real {
		if !r.ended {
			r.kills = append(r.kills, out)
		}
		a.countsKill(e.Victim, e.Killer)
		return
	}

	kp := a.rp(e.Killer)
	kk := key(e.Killer)
	kpos := e.Killer.Position()
	out.Killer, out.KillerSide = kk, sideName(e.Killer.Team)
	out.KX, out.KY, out.KZ = int(kpos.X), int(kpos.Y), int(kpos.Z)
	out.KPlace = e.Killer.LastPlaceName()
	kp.c["kills"]++
	kp.c["w:"+weapon+":kills"]++
	if e.IsHeadshot {
		kp.c["headshotKills"]++
		kp.c["w:"+weapon+":headshots"]++
	}
	if r.ended {
		return // after the round is decided only the scoreboard figures move
	}
	kp.c["roundKills"]++
	// What the highlight names are worked out from.
	if at, ok := a.jumped[kk]; ok && e.Killer.IsAirborne() && float64(now-at)/a.rate <= 0.4 {
		out.Air = true
	}
	out.HP = e.Killer.Health()
	out.AfterPlant = r.planted
	if e.Weapon != nil {
		if b := a.bursts[kk]; b != nil && b.weapon == e.Weapon.Type && float64(now-b.lastTick)/a.rate <= sprayGapSeconds {
			out.Shot, out.Spray = b.shots, b.id
		}
		if held := e.Victim.ActiveWeapon(); held != nil && e.Weapon.Class() == common.EqClassPistols &&
			held.Class() == common.EqClassRifle {
			out.Underdog = true
		}
		if isSniper(weapon) && !e.NoScope {
			if up, ok := a.scopeUp[kk]; ok {
				out.Scope = round2(math.Max(float64(now-up)/a.rate, 0.01))
			} else if down, ok := a.scopeDown[kk]; ok && now-down[0] <= int(a.rate/8)+2 {
				// The scope drops as the shot leaves; the kill can land a moment after.
				out.Scope = round2(math.Max(float64(down[1])/a.rate, 0.01))
			}
		}
	}
	if e.IsWallBang() {
		kp.c["wallbangKills"]++
		a.note(kp, ReviewOut{Kind: "wallbang", Good: true, Other: vk}, false)
	}
	if e.ThroughSmoke {
		kp.c["smokeKills"]++
		a.note(kp, ReviewOut{Kind: "smokeKill", Good: true, Other: vk}, false)
	}
	if e.NoScope {
		kp.c["noScopeKills"]++
		a.note(kp, ReviewOut{Kind: "noScope", Good: true, Other: vk}, false)
	}
	if e.AttackerBlind {
		kp.c["blindKills"]++
	}
	if out.Underdog {
		kp.c["underdogKills"]++
	}
	if out.AfterPlant {
		kp.c["afterPlantKills"]++
	}

	// Assist, or flash assist.
	var flashHelper string
	if e.Assister != nil && e.Assister != e.Killer && e.Assister.Team == e.Killer.Team {
		if ap := a.rp(e.Assister); ap != nil {
			out.Assister = key(e.Assister)
			if e.AssistedFlash {
				ap.c["flashAssists"]++
				out.FlashAsst = true
				flashHelper = out.Assister
			} else {
				ap.c["assists"]++
			}
		}
	}
	// A kill on somebody still blinded by one of the killer's team's flashes.
	if mark, ok := a.flashed[vk]; ok && mark.until >= now && mark.team == e.Killer.Team {
		if fp := r.players[mark.by]; fp != nil {
			fp.c["flashKills"]++
			if mark.nade != nil && !mark.nade.led {
				mark.nade.led = true
				mark.nade.Led = kk
				fp.c["flashesLedToKill"]++ // counted once for each flashbang
			}
		}
	}
	// Time to kill: from the killer's first gun hit on this player to the kill.
	if first, hit := kp.hitOn[vk]; hit {
		if seconds := float64(now-first) / a.rate; seconds >= 0 && seconds <= timeToKillMax {
			kp.c["ttkSum"] += seconds
			kp.c["ttkN"]++
		}
	}
	if kp.contact == 0 {
		kp.contact = now
	}
	if vic.contact == 0 {
		vic.contact = now
	}

	// Opening duel.
	if !r.opened {
		r.opened = true
		out.Opening = true
		kp.c["openingKills"]++
		vic.c["openingDeaths"]++
		out.KPeek, out.VPeek = peekType(e.Killer), peekType(e.Victim)
	}

	// Trades: was this kill the answer to one of the victim's recent kills?
	var tradedNow []*killRecord
	for _, d := range r.deaths {
		if d.traded || d.killer != vk || d.victimT != e.Killer.Team {
			continue
		}
		if float64(now-d.tick)/a.rate > tradeWindowSeconds {
			continue
		}
		d.traded = true
		tradedNow = append(tradedNow, d)
		out.Trade = true
		if !d.chances[kk] {
			d.chances[kk] = true
			kp.c["tradeChances"]++
		}
		kp.c["tradeKills"]++
		if dp := r.players[d.victim]; dp != nil {
			dp.c["tradedDeaths"]++
			if len(d.chances) == 1 { // nobody was near: still a death that could be traded
				dp.c["tradeableDeaths"]++
			}
		}
	}
	a.countsKill(e.Victim, e.Killer)
	// And this death: who was close enough to trade it?
	rec := &killRecord{tick: now, killer: kk, victim: vk, chances: map[string]bool{},
		killerT: e.Killer.Team, victimT: e.Victim.Team}
	matesAlive, matesNear := 0, 0
	out.VMate = a.nearestMate(r, e.Victim, vpos)
	out.KMate = a.nearestMate(r, e.Killer, kpos)
	for _, mate := range a.p.GameState().Participants().Playing() {
		if mate == nil || mate == e.Victim || mate.Team != e.Victim.Team {
			continue
		}
		mk := key(mate)
		if _, alive := r.alive[mk]; !alive {
			continue
		}
		matesAlive++
		if mate.Position().Sub(vpos).Norm() <= isolatedDistance {
			matesNear++
		}
		if mate.Position().Sub(vpos).Norm() <= tradeDistanceUnits {
			rec.chances[mk] = true
			if mp := a.rp(mate); mp != nil {
				mp.c["tradeChances"]++
			}
		}
	}
	if len(rec.chances) > 0 {
		vic.c["tradeableDeaths"]++
	}
	rec.alone = matesAlive >= 2 && matesNear == 0
	r.deaths = append(r.deaths, rec)

	// Round swing: how much this kill moved the round.
	if wasAlive {
		tAfter, ctAfter := r.aliveCounts()
		before := winChance(tBefore, ctBefore, r.planted, r.edge)
		after := winChance(tAfter, ctAfter, r.planted, r.edge)
		swing := after - before
		if e.Killer.Team == common.TeamCounterTerrorists {
			swing = -swing
		}
		if swing < 0 {
			swing = 0
		}
		out.Swing = math.Round(swing*1000) / 1000
		vic.swing -= swing
		killerShare := killChainSwingKiller
		if flashHelper != "" {
			if fp := r.players[flashHelper]; fp != nil {
				fp.swing += swing * killChainSwingFlash
			}
		} else {
			killerShare += killChainSwingFlash
		}
		kp.swing += swing * killerShare
		total := 0.0
		for _, d := range r.damageTo[vk] {
			total += d
		}
		if total > 0 {
			for who, d := range r.damageTo[vk] {
				if dp := r.players[who]; dp != nil {
					dp.swing += swing * killChainSwingDamage * d / total
				}
			}
		} else {
			kp.swing += swing * killChainSwingDamage
		}
	}
	r.kills = append(r.kills, out)

	// Clutch: one player left against one or more.
	tNow, ctNow := r.aliveCounts()
	check := func(side common.Team, mine, theirs int) {
		if mine != 1 || theirs < clutchMinEnemies {
			return
		}
		for who, s := range r.alive {
			if s != side {
				continue
			}
			if cp := r.players[who]; cp != nil && cp.clutch == nil {
				cp.clutch = &ClutchOut{Round: r.number, Against: theirs, Kills: -int(cp.c["roundKills"])}
			}
		}
	}
	check(common.TeamTerrorists, tNow, ctNow)
	check(common.TeamCounterTerrorists, ctNow, tNow)
}

// The two bolt-action snipers: the only guns a quick scope is counted for.
func isSniper(weapon string) bool {
	return weapon == "AWP" || weapon == "SSG 08"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// nameHighlight (the clip title names) lives in highlight_names.go (12 Oct 2026).

func (a *analyzer) onRoundEnd(e events.RoundEnd) {
	r := a.cur
	if r == nil || r.ended {
		return
	}
	a.wonSide = common.TeamUnassigned // the recording's own message settles it
	if !isSide(e.Winner) {
		a.cur = nil // a draw or a restart: not a played round
		return
	}
	a.endRound(e.Winner, e.Reason)
}

// Some recordings (tournament GOTV ones above all) leave the "round over"
// message out for many rounds. Two other things in the file say the same:
// the game's own round winner figure, which changes on the exact tick, and
// the score going up by one a moment later. Whichever comes first ends the
// round; the others then find it already ended and do nothing. (The win
// figure and the score do not end it on the spot: see noteRoundWon.)

// onWinStatus runs at the end of a frame in which the game's round winner
// figure changed: 1 is a draw, 2 the terrorists, 3 the counter-terrorists.
func (a *analyzer) onWinStatus(status int) {
	r := a.cur
	if r == nil || !r.live || r.ended {
		return
	}
	switch status {
	case 2:
		a.noteRoundWon(common.TeamTerrorists)
	case 3:
		a.noteRoundWon(common.TeamCounterTerrorists)
	case 1:
		a.wonSide = common.TeamUnassigned
		a.cur = nil // a draw: not a played round
	}
}

// How long a round the win figure says is over is kept open for the
// recording's own messages, in seconds.
const roundWonGrace = 0.25

// noteRoundWon marks the round as won without ending it yet (6 Oct 2026).
//
// The win figure changes on the exact tick the round is decided. In a
// recording made by a player's own game, the message for the kill that
// decided it arrives a few ticks AFTER that, and so does the "round over"
// message. Ending the round on the win figure straight away threw that last
// kill out: a player's round-winning kill went missing from their figures
// and from their highlights. So the round stays open for a quarter of a
// second. A "round over" message inside that time ends it the usual way.
// If none comes (tournament recordings leave it out), the round is ended
// then, as of the tick the win figure changed, and any kill the recording
// left out is filled in from the scoreboard as before.
func (a *analyzer) noteRoundWon(side common.Team) {
	r := a.cur
	if r == nil || !r.live || r.ended || !isSide(side) || isSide(a.wonSide) {
		return
	}
	a.wonSide, a.wonTick = side, a.tick()
}

// settleRoundWon ends a round noteRoundWon marked, once it has waited long
// enough, or at once when something is about to start a new round.
func (a *analyzer) settleRoundWon(now bool) {
	side := a.wonSide
	if !isSide(side) {
		return
	}
	r := a.cur
	if r == nil || !r.live || r.ended {
		a.wonSide = common.TeamUnassigned
		return
	}
	if !now && float64(a.tick()-a.wonTick) < roundWonGrace*a.rate {
		return
	}
	a.wonSide = common.TeamUnassigned
	// Ended as of the tick it was won, so the round's length and any kill
	// filled in from the scoreboard carry that moment, not this one.
	a.asOfTick = a.wonTick
	a.endRound(side, a.guessReason(side))
	a.asOfTick = 0
}

func (a *analyzer) onScore(e events.ScoreUpdated) {
	r := a.cur
	if r == nil || !r.live || r.ended || e.TeamState == nil || e.NewScore != e.OldScore+1 {
		return
	}
	if side := e.TeamState.Team(); isSide(side) {
		a.scoreSide = side // ended at the end of this frame, in onFrame
	}
}

// boardKills reads a player's kills off the scoreboard.
func boardKills(p *common.Player) (kills int, ok bool) {
	defer func() {
		if recover() != nil {
			kills, ok = 0, false
		}
	}()
	return p.Kills(), true
}

// boardHeadshots reads a player's headshot kills off the scoreboard, or 0
// when the recording does not carry them.
func (a *analyzer) boardHeadshots(p *common.Player) (n int) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	if a.resource == nil {
		for _, entity := range a.p.GameState().Entities() {
			if entity != nil && entity.ServerClass() != nil && entity.ServerClass().Name() == "CCSPlayerResource" {
				a.resource = entity
				break
			}
		}
	}
	if a.resource == nil || p == nil {
		return 0
	}
	if v, exists := a.resource.PropertyValue(fmt.Sprintf("m_iMatchStats_HeadShotKills_Total.%03d", p.EntityID)); exists {
		return v.Int()
	}
	return 0
}

// recoverKills fills in kills the recording left out. Tournament recordings
// skip a few ticks at the moment a round is won, and the kill that won it is
// often in those ticks: no kill message, but the player is dead and the
// killer's scoreboard kills have gone up. Each such death is put through the
// same counting as a real kill message, with the killer taken from the
// scoreboard. A recording with nothing left out is not changed by this.
func (a *analyzer) recoverKills() {
	r := a.cur
	if r == nil || !r.live || r.ended || a.recovering {
		return
	}
	byKey := map[string]*common.Player{}
	for _, p := range a.p.GameState().Participants().Playing() {
		if p != nil && isSide(p.Team) {
			byKey[key(p)] = p
		}
	}
	missing := func(k string) int {
		p, rp := byKey[k], r.players[k]
		if p == nil || rp == nil || !rp.hasBoard {
			return 0
		}
		kills, ok := boardKills(p)
		if !ok {
			return 0
		}
		return kills - rp.boardKills - int(rp.c["kills"])
	}
	var dead []string
	for vk := range r.alive {
		if p := byKey[vk]; p != nil && p.Entity != nil && !p.IsAlive() {
			dead = append(dead, vk)
		}
	}
	sort.Strings(dead)
	for _, vk := range dead {
		victim := byKey[vk]
		var keys []string
		for k := range byKey {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		best, bestN := "", 0
		for _, k := range keys {
			if byKey[k].Team == victim.Team {
				continue
			}
			if n := missing(k); n > bestN {
				best, bestN = k, n
			}
		}
		e := events.Kill{Victim: victim}
		if best != "" {
			killer, kp := byKey[best], r.players[best]
			e.Killer = killer
			e.Weapon = killer.ActiveWeapon()
			e.IsHeadshot = a.boardHeadshots(killer)-kp.boardHS-int(kp.c["headshotKills"]) > 0
			// The damage of the shot that did it is left out too: the
			// victim's health when last seen stands in for it.
			if hp := float64(a.lastHP[vk]); hp > 0 {
				if hp > 100 {
					hp = 100
				}
				if vp := a.rp(victim); vp != nil {
					kp.c["damage"] += hp
					vp.c["damageTaken"] += hp
					if r.damageTo[vk] == nil {
						r.damageTo[vk] = map[string]float64{}
					}
					r.damageTo[vk][best] += hp
					if e.Weapon != nil && e.Weapon.Class() != common.EqClassGrenade {
						kp.c["w:"+e.Weapon.String()+":damage"] += hp
					}
				}
			}
		}
		before := len(r.kills)
		a.recovering = true
		a.onKill(e)
		a.recovering = false
		a.recovered++
		if e.Killer == nil && len(r.kills) == before+1 {
			r.ghosts = append(r.ghosts, before)
		}
	}
}

// guessReason works out how a round was won when the message that says so
// is missing: first from the game's own figure, then from what happened.
func (a *analyzer) guessReason(winner common.Team) events.RoundEndReason {
	r := a.cur
	if a.rules != nil {
		if prop := a.rules.Property("cs_gamerules_data.m_eRoundWinReason"); prop != nil {
			reason := events.RoundEndReason(prop.Value().Int())
			if _, known := reasonNames[reason]; known {
				if ctReason := reason != events.RoundEndReasonTargetBombed && reason != events.RoundEndReasonTerroristsWin &&
					reason != events.RoundEndReasonCTSurrender; ctReason == (winner == common.TeamCounterTerrorists) {
					return reason
				}
			}
		}
	}
	t, ct := r.aliveCounts()
	if winner == common.TeamTerrorists {
		if r.exploded || (r.planted && ct > 0) {
			return events.RoundEndReasonTargetBombed
		}
		return events.RoundEndReasonTerroristsWin
	}
	switch {
	case r.defused:
		return events.RoundEndReasonBombDefused
	case t == 0 || r.planted:
		return events.RoundEndReasonCTWin
	}
	return events.RoundEndReasonTargetSaved
}

// lastRound deals with a recording that stops in the middle of a round. The
// servers stop recording on the very tick the match is won, so the final
// round's "round over" message is usually not in the file. When what is in
// the file shows who won it (a team wiped out, the bomb going off or being
// defused) the round is kept; otherwise it is left out and a note says so.
func (a *analyzer) lastRound() (kept bool, open bool) {
	a.settleRoundWon(true)
	r := a.cur
	if r == nil || r.ended {
		return false, false
	}
	if len(r.kills) == 0 && !r.planted {
		return false, false // nothing happened yet: not a played round
	}
	t, ct := r.aliveCounts()
	switch {
	case r.defused:
		a.endRound(common.TeamCounterTerrorists, events.RoundEndReasonBombDefused)
	case r.exploded:
		a.endRound(common.TeamTerrorists, events.RoundEndReasonTargetBombed)
	case ct == 0 && t > 0:
		a.endRound(common.TeamTerrorists, events.RoundEndReasonTerroristsWin)
	case t == 0 && ct > 0 && !r.planted:
		a.endRound(common.TeamCounterTerrorists, events.RoundEndReasonCTWin)
	default:
		return false, true
	}
	return true, true
}

// The round is over: adds up what belongs to a whole round.
func (a *analyzer) endRound(winner common.Team, reason events.RoundEndReason) {
	a.recoverKills()
	r := a.cur
	r.ended = true
	r.endTick = a.tick()
	r.winner = winner
	r.reason = reason
	for k := range a.bursts {
		a.closeBurst(k)
	}
	for k, rp := range r.players {
		rp.c["rounds"] = 1
		if rp.side == r.winner {
			rp.c["roundsWon"] = 1
		}
		_, alive := r.alive[k]
		if alive {
			rp.c["survived"] = 1
		}
		if rp.c["roundKills"] > 0 || rp.c["assists"] > 0 || rp.c["flashAssists"] > 0 || alive || rp.c["tradedDeaths"] > 0 {
			rp.c["kast"] = 1
		}
		switch int(rp.c["roundKills"]) {
		case 0, 1:
		case 2:
			rp.c["k2"]++
		case 3:
			rp.c["k3"]++
		case 4:
			rp.c["k4"]++
		default:
			rp.c["k5"]++
		}
		if rp.c["openingKills"] > 0 && rp.side == r.winner {
			rp.c["openingKillRoundsWon"]++
		}
		if rp.clutch != nil {
			rp.clutch.Kills += int(rp.c["roundKills"])
			rp.clutch.Won = rp.side == r.winner
			rp.c["clutches"]++
			if rp.clutch.Won {
				rp.c["clutchesWon"]++
				rp.review = append(rp.review, ReviewOut{Round: r.number, T: a.roundTime(), Kind: "clutchWon", Good: true, N: rp.clutch.Against})
			}
		}
		if kills := int(rp.c["roundKills"]); kills >= 3 {
			rp.review = append(rp.review, ReviewOut{Round: r.number, T: a.roundTime(), Kind: "multiKill", Good: true, N: kills})
		}
		if rp.c["teamDamage"] >= teamDamageMistake {
			rp.review = append(rp.review, ReviewOut{Round: r.number, T: a.roundTime(), Kind: "teamDamage", N: int(rp.c["teamDamage"])})
		}
		rp.c["equipment"] = float64(rp.equip)
		rp.c["swing"] = rp.swing
		if rp.contact > 0 {
			rp.c["contactN"] = 1
			rp.c["contactSum"] = math.Max(0, float64(rp.contact-r.startTick)/a.rate)
		}
	}
	// Deaths with nobody near and nobody to answer them.
	for _, d := range r.deaths {
		if d.alone && !d.traded {
			if rp := r.players[d.victim]; rp != nil {
				rp.c["isolatedDeaths"]++
				rp.review = append(rp.review, ReviewOut{Round: r.number,
					T: round2(float64(d.tick-r.startTick) / a.rate), Kind: "isolatedDeath", Other: d.killer})
			}
		}
	}
	if r.replay != nil {
		r.replay.EndsAt = r.replay.Frames
	}
	a.countsRoundEnd()
}

func (a *analyzer) roundTime() float64 {
	if a.cur == nil || a.rate <= 0 {
		return 0
	}
	return round2(float64(a.tick()-a.cur.startTick) / a.rate)
}

// note files a moment for the player's review list. With merge, a second
// one of the same kind in the same instant (one flash blinding two
// teammates) is counted on the first.
func (a *analyzer) note(rp *roundPlayer, item ReviewOut, merge bool) {
	if a.cur == nil || rp == nil {
		return
	}
	item.Round = a.cur.number
	item.T = a.roundTime()
	if merge && len(rp.review) > 0 {
		last := &rp.review[len(rp.review)-1]
		if last.Kind == item.Kind && math.Abs(last.T-item.T) < 0.5 {
			last.N += item.N
			return
		}
	}
	rp.review = append(rp.review, item)
}

// ------------------------------------------------------------- grenades --

func nadeType(t common.EquipmentType) string {
	switch t {
	case common.EqFlash:
		return "flash"
	case common.EqHE:
		return "he"
	case common.EqSmoke:
		return "smoke"
	case common.EqMolotov, common.EqIncendiary:
		return "fire"
	case common.EqDecoy:
		return "decoy"
	}
	return ""
}

// A grenade was thrown.
func (a *analyzer) onNadeThrown(e events.GrenadeProjectileThrow) {
	r := a.cur
	if r == nil || r.ended || !r.live || e.Projectile == nil || e.Projectile.Thrower == nil ||
		e.Projectile.WeaponInstance == nil {
		return
	}
	kind := nadeType(e.Projectile.WeaponInstance.Type)
	thrower := e.Projectile.Thrower
	if kind == "" || !isSide(thrower.Team) {
		return
	}
	pos := thrower.Position()
	n := &NadeOut{Type: kind, By: key(thrower), Side: sideName(thrower.Team), T: a.roundTime(),
		X0: int(pos.X), Y0: int(pos.Y), Z0: int(pos.Z)}
	r.nades = append(r.nades, n)
	id := n.By + "|" + kind
	r.waiting[id] = append(r.waiting[id], n)
	if r.replay != nil {
		r.replay.flying[e.Projectile.UniqueID()] = &ReplayNade{Type: kind, By: n.By, First: r.replay.Frames, Path: []int{}}
	}
}

// onNadeWentOff matches a grenade going off to the oldest one that player
// threw of that kind and has not gone off yet.
func (a *analyzer) onNadeWentOff(kind string, e events.GrenadeEvent) {
	r := a.cur
	if r == nil || !r.live {
		return
	}
	var n *NadeOut
	if e.Thrower != nil {
		id := key(e.Thrower) + "|" + kind
		if list := r.waiting[id]; len(list) > 0 {
			n, r.waiting[id] = list[0], list[1:]
		}
	} else {
		// Old recordings do not say who threw a fire grenade: take the one
		// thrown longest ago that has not gone off.
		bestID := ""
		for id, list := range r.waiting {
			if strings.HasSuffix(id, "|"+kind) && len(list) > 0 && (n == nil || list[0].T < n.T) {
				n, bestID = list[0], id
			}
		}
		if n != nil {
			r.waiting[bestID] = r.waiting[bestID][1:]
		}
	}
	if n == nil {
		return
	}
	n.T1 = a.roundTime()
	n.X, n.Y, n.Z = int(e.Position.X), int(e.Position.Y), int(e.Position.Z)
	n.done = true
	r.lastNade[n.By+"|"+kind] = n

}

// onNadeExpired notes how long a smoke or a fire lasted: the nearest one of
// that kind still burning.
func (a *analyzer) onNadeExpired(kind string, e events.GrenadeEvent) {
	r := a.cur
	if r == nil {
		return
	}
	var best *NadeOut
	bestDistance := 0.0
	for _, n := range r.nades {
		if n.Type != kind || !n.done || n.Seconds > 0 {
			continue
		}
		d := math.Hypot(float64(n.X)-e.Position.X, float64(n.Y)-e.Position.Y)
		if best == nil || d < bestDistance {
			best, bestDistance = n, d
		}
	}
	if best != nil {
		best.Seconds = round2(a.roundTime() - best.T1)
	}
}

// --------------------------------------------------------------- replay --

// replayFrame notes where everybody and everything is, replayPerSecond
// times a second, from the moment the round goes live until a few seconds
// after it is decided.
func (a *analyzer) replayFrame() {
	r := a.cur
	if r == nil || r.replay == nil || !r.live || a.step <= 0 {
		return
	}
	rr := r.replay
	now := a.tick()
	if now < rr.next {
		return
	}
	if r.ended && float64(now-r.endTick)/a.rate > replayTailSeconds {
		return
	}
	rr.next += a.step
	if rr.next <= now {
		rr.next = now + a.step
	}
	frame := rr.Frames
	gs := a.p.GameState()
	seen := map[string]bool{}
	for _, p := range gs.Participants().Playing() {
		if p == nil || p.Entity == nil || !isSide(p.Team) {
			continue
		}
		k := key(p)
		rp := rr.byID[k]
		pos := p.Position()
		x, y, z := int(pos.X), int(pos.Y), int(pos.Z)
		if rp == nil {
			rp = &ReplayPlayer{ID: k, Side: sideName(p.Team), First: frame, X: []int{}, Y: []int{}, Yaw: []int{},
				HP: [][2]int{}, Weapon: [][]any{}, Blind: [][2]int{}, lastHP: -1}
			rr.byID[k] = rp
			rr.Players = append(rr.Players, rp)
			rp.X, rp.Y = append(rp.X, x), append(rp.Y, y)
			if a.twoFloors {
				rp.Z = append(rp.Z, z)
			}
		} else {
			rp.X, rp.Y = append(rp.X, x-rp.lastX), append(rp.Y, y-rp.lastY)
			if a.twoFloors {
				rp.Z = append(rp.Z, z-rp.lastZ)
			}
		}
		rp.lastX, rp.lastY, rp.lastZ = x, y, z
		yaw := int(p.ViewDirectionX()/3) % 120
		if yaw < 0 {
			yaw += 120
		}
		rp.Yaw = append(rp.Yaw, yaw)
		hp := 0
		if p.IsAlive() {
			hp = p.Health()
		}
		if hp != rp.lastHP {
			rp.HP = append(rp.HP, [2]int{frame, hp})
			rp.lastHP = hp
		}
		weapon := ""
		if w := p.ActiveWeapon(); w != nil && hp > 0 {
			weapon = w.String()
		}
		if weapon != rp.lastW {
			rp.Weapon = append(rp.Weapon, []any{frame, weapon})
			rp.lastW = weapon
		}
		seen[k] = true
	}
	// Somebody who left mid-round stays where they were, so the lists keep
	// one entry per frame.
	for _, rp := range rr.Players {
		if !seen[rp.ID] && rp.First+len(rp.X) <= frame {
			rp.X, rp.Y, rp.Yaw = append(rp.X, 0), append(rp.Y, 0), append(rp.Yaw, 0)
			if a.twoFloors {
				rp.Z = append(rp.Z, 0)
			}
			if rp.lastHP != 0 {
				rp.HP = append(rp.HP, [2]int{frame, 0})
				rp.lastHP = 0
			}
		}
	}
	// Grenades in the air.
	inAir := map[int64]bool{}
	for _, g := range gs.GrenadeProjectiles() {
		if g == nil {
			continue
		}
		if fly := rr.flying[g.UniqueID()]; fly != nil {
			pos := g.Position()
			fly.Path = append(fly.Path, int(pos.X), int(pos.Y))
			inAir[g.UniqueID()] = true
		}
	}
	for id, fly := range rr.flying {
		if !inAir[id] {
			if len(fly.Path) >= 4 {
				rr.Nades = append(rr.Nades, fly)
			}
			delete(rr.flying, id)
		}
	}
	// The bomb.
	if bomb := gs.Bomb(); bomb != nil && !r.exploded && !r.defused {
		entry := [4]int{frame, 1, int(bomb.LastOnGroundPosition.X), int(bomb.LastOnGroundPosition.Y)}
		if r.planted {
			entry[1] = 2
		} else if bomb.Carrier != nil {
			index := -1
			for i, rp := range rr.Players {
				if rp.ID == key(bomb.Carrier) {
					index = i
				}
			}
			entry = [4]int{frame, 0, index, 0}
		}
		state := fmt.Sprint(entry[1:])
		if state != rr.bombKey {
			rr.bombKey = state
			rr.Bomb = append(rr.Bomb, entry)
		}
	}
	rr.Frames++
}

func (a *analyzer) replayBombEnd(kind int) {
	if a.cur != nil && a.cur.replay != nil {
		a.cur.replay.Bomb = append(a.cur.replay.Bomb, [4]int{a.cur.replay.Frames, kind, 0, 0})
	}
}

// finishRound files the current round once the next one starts (or the
// recording ends), so kills after the round was decided are still counted.
// nameGhostKillers runs when the next round is about to start. A filled-in
// death whose killer the scoreboard did not show yet at the moment the round
// was won is given its killer now that the scoreboard has caught up.
func (a *analyzer) nameGhostKillers() {
	r := a.cur
	if r == nil || len(r.ghosts) == 0 {
		return
	}
	byKey := map[string]*common.Player{}
	var keys []string
	for _, p := range a.p.GameState().Participants().Playing() {
		if p != nil && isSide(p.Team) {
			byKey[key(p)] = p
			keys = append(keys, key(p))
		}
	}
	sort.Strings(keys)
	for _, at := range r.ghosts {
		if at >= len(r.kills) || r.kills[at].Killer != "" {
			continue
		}
		vp := r.players[r.kills[at].Victim]
		if vp == nil {
			continue
		}
		for _, k := range keys {
			kp := r.players[k]
			if kp == nil || !kp.hasBoard || kp.side == vp.side {
				continue
			}
			kills, ok := boardKills(byKey[k])
			if !ok || kills-kp.boardKills-int(kp.c["kills"]) <= 0 {
				continue
			}
			kp.c["kills"]++
			kp.c["kast"] = 1
			if a.boardHeadshots(byKey[k])-kp.boardHS-int(kp.c["headshotKills"]) > 0 {
				kp.c["headshotKills"]++
				r.kills[at].Headshot = true
			}
			r.kills[at].Killer, r.kills[at].KillerSide = k, sideName(kp.side)
			break
		}
	}
	r.ghosts = nil
}

func (a *analyzer) finishRound() {
	a.settleRoundWon(true)
	a.nameGhostKillers()
	r := a.cur
	// A round with kills but not one gun fired is a knife round for sides.
	if r != nil && r.ended && !(r.gunShots == 0 && len(r.kills) > 0) {
		for k := range a.bursts {
			a.closeBurst(k)
		}
		a.rounds[r.number] = r
	}
	a.cur = nil
}

func (a *analyzer) onBombPlanted(e events.BombPlanted) {
	r := a.cur
	if r == nil || r.ended {
		return
	}
	r.planted = true
	r.plantTick = a.tick()
	if e.Site == events.BombsiteA {
		r.site = "A"
	} else if e.Site == events.BombsiteB {
		r.site = "B"
	}
	if rp := a.rp(e.Player); rp != nil {
		rp.c["plants"]++
	}
}

func (a *analyzer) onBombDefused(e events.BombDefused) {
	if a.cur == nil {
		return
	}
	a.cur.defused = true
	a.replayBombEnd(3)
	if rp := a.rp(e.Player); rp != nil {
		rp.c["defuses"]++
	}
}

// ---------------------------------------------------------------- derive --

func ratio(a, b float64) float64 {
	if b <= 0 {
		return 0
	}
	return a / b
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	s := append([]float64(nil), values...)
	sort.Float64s(s)
	m := len(s) / 2
	if len(s)%2 == 1 {
		return s[m]
	}
	return (s[m-1] + s[m]) / 2
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	t := 0.0
	for _, v := range values {
		t += v
	}
	return t / float64(len(values))
}

// derive turns added-up counters into the figures the launcher shows.
// Percentages are 0 to 100. A figure with nothing behind it (no flashes
// thrown, no rifle shots) is left out rather than shown as zero.
func derive(c Counters, reaction, placing []float64) map[string]float64 {
	m := map[string]float64{}
	rounds := c["rounds"]
	set := func(name string, v float64) { m[name] = round2(v) }
	pct := func(name string, a, b float64) {
		if b > 0 {
			set(name, 100*a/b)
		}
	}
	for _, name := range []string{"rounds", "roundsWon", "kills", "deaths", "assists", "flashAssists", "headshotKills",
		"damage", "k2", "k3", "k4", "k5", "openingKills", "openingDeaths", "openingKillRoundsWon", "clutches",
		"clutchesWon", "tradeKills", "tradeChances", "tradedDeaths", "tradeableDeaths", "flashesThrown",
		"enemiesFlashed", "teamFlashed", "selfFlashed", "flashKills", "heThrown", "heDamage", "firesThrown",
		"fireDamage", "smokesThrown", "utilityDamage", "shots", "hits", "plants", "defuses", "wallbangKills",
		"smokeKills", "noScopeKills", "blindKills", "teamKills", "teamDamage", "survived", "hitHead", "hitChest",
		"hitStomach", "hitArms", "hitLegs", "isolatedDeaths", "damageTaken",
		// Version 5: sums and counts the host adds up over many maps.
		"contactSum", "contactN", "mateDistSum", "mateDistN", "flashesHit", "flashesLedToKill", "ttkSum", "ttkN",
		"firstBulletShots", "firstBulletHits", "ecoRounds", "ecoBroken", "unspentSum", "unspentN",
		"unspentLostSum", "unspentLostN",
		// Version 8: the counts the coach reads (round_counts.go).
		"missedTrades", "damageUnfinished", "gunsSaved", "bombLost", "teamBlindDeaths"} {
		m[name] = c[name]
	}
	if rounds <= 0 {
		return m
	}
	kpr, dpr, apr := c["kills"]/rounds, c["deaths"]/rounds, (c["assists"]+c["flashAssists"])/rounds
	adr := c["damage"] / rounds
	kast := 100 * c["kast"] / rounds
	impact := 2.13*kpr + 0.42*apr - 0.41
	set("kpr", kpr)
	set("dpr", dpr)
	set("adr", adr)
	set("kast", kast)
	set("impact", impact)
	set("rating", 0.0073*kast+0.3591*kpr-0.5329*dpr+0.2372*impact+0.0032*adr+0.1587)
	set("kd", ratio(c["kills"], math.Max(c["deaths"], 1)))
	set("swing", 100*c["swing"]/rounds)
	set("equipment", c["equipment"]/rounds)
	pct("survivedPct", c["survived"], rounds)
	pct("headshotPct", c["headshotKills"], c["kills"])
	pct("accuracy", c["hits"], c["shots"])
	pct("headAccuracy", c["headHits"], c["bodyHits"])
	pct("spottedAccuracy", c["spottedHits"], c["spottedShots"])
	if c["sprayShots"] >= 10 {
		pct("sprayAccuracy", c["sprayHits"], c["sprayShots"])
	}
	if c["strafeShots"] >= 5 {
		pct("counterStrafe", c["strafeGood"], c["strafeShots"])
	}
	if len(reaction) >= 3 {
		set("reactionMs", 1000*median(reaction))
	}
	if len(placing) >= 3 {
		set("crosshairDegrees", mean(placing))
	}
	if c["flashesThrown"] > 0 {
		set("enemiesPerFlash", c["enemiesFlashed"]/c["flashesThrown"])
		set("teamPerFlash", c["teamFlashed"]/c["flashesThrown"])
		set("blindPerFlash", c["enemyBlindSeconds"]/c["flashesThrown"])
	}
	set("enemyBlindSeconds", c["enemyBlindSeconds"])
	set("utilityAdr", c["utilityDamage"]/rounds)
	if c["heThrown"] > 0 {
		set("damagePerHe", c["heDamage"]/c["heThrown"])
	}
	if c["utilityDeaths"] > 0 {
		set("unusedUtility", c["unusedUtility"]/c["utilityDeaths"])
	}
	pct("tradeKillPct", c["tradeKills"], c["tradeChances"])
	pct("tradedDeathPct", c["tradedDeaths"], c["tradeableDeaths"])
	pct("openingWinPct", c["openingKills"], c["openingKills"]+c["openingDeaths"])
	pct("openingAttemptPct", c["openingKills"]+c["openingDeaths"], rounds)
	pct("clutchWinPct", c["clutchesWon"], c["clutches"])
	return m
}

func buyName(equip, players int, pistol bool) string {
	if pistol {
		return "pistol"
	}
	if players <= 0 {
		return "eco"
	}
	each := equip / players
	switch {
	case each < 1500:
		return "eco"
	case each < 3500:
		return "force"
	}
	return "full"
}

var reasonNames = map[events.RoundEndReason]string{
	events.RoundEndReasonTargetBombed: "bomb", events.RoundEndReasonBombDefused: "defuse",
	events.RoundEndReasonCTWin: "kills", events.RoundEndReasonTerroristsWin: "kills",
	events.RoundEndReasonTargetSaved: "time", events.RoundEndReasonTerroristsSurrender: "surrender",
	events.RoundEndReasonCTSurrender: "surrender",
}

// ----------------------------------------------------------------- parse --

// Analyze reads a whole recording. A recording that stops early still gives
// its finished rounds, marked partial.
func Analyze(reader io.Reader) (res *Result) {
	res = &Result{Version: AnalysisVersion}
	p := dem.NewParserWithConfig(reader, dem.ParserConfig{
		MsgQueueBufferSize:             dem.DefaultParserConfig.MsgQueueBufferSize,
		IgnoreErrBombsiteIndexNotFound: true,
	})
	defer p.Close()
	a := &analyzer{p: p, rounds: map[int]*round{}, names: map[string]string{}, bots: map[string]bool{},
		bursts: map[string]*burst{}, shots: map[string]*shotMark{}, pending: map[string]int{},
		sights: map[string]*sight{}, seeing: map[string]bool{}, flashed: map[string]flashMark{},
		scopeUp: map[string]int{}, zoomUp: map[string]int{}, zooms: map[string][][2]int{}, fovNow: map[string]int{}, fovs: map[string][][2]int{}, gunSounds: map[string][]GunSound{}, magNow: map[string][2]int64{}, lastHP: map[string]int{}, lastZ: map[string][2]float64{}, jumped: map[string]int{}, scopeDown: map[string][2]int{}}

	var parseErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				parseErr = fmt.Errorf("the recording could not be read past this point: %v", r)
			}
		}()
		header, err := p.ParseHeader()
		if err != nil {
			parseErr = err
			return
		}
		res.Map = header.MapName
		a.match.maxRounds = 30
		res.ServerName = header.ServerName
		res.Seconds = header.PlaybackTime.Seconds()
		a.twoFloors = strings.Contains(header.MapName, "nuke") || strings.Contains(header.MapName, "vertigo")
		a.rate = p.TickRate()
		setStep := func() {
			if a.rate > 0 {
				a.step = int(a.rate/replayPerSecond + 0.5)
			}
		}
		setStep()
		p.RegisterEventHandler(func(events.TickRateInfoAvailable) {
			if r := p.TickRate(); r > 0 {
				a.rate = r
				setStep()
			}
		})
		p.RegisterEventHandler(func(events.RoundStart) { a.onRoundStart() })
		p.RegisterEventHandler(func(events.RoundFreezetimeEnd) { a.onFreezeEnd() })
		p.RegisterEventHandler(func(e events.RoundEnd) { a.onRoundEnd(e) })
		p.RegisterEventHandler(func(e events.ScoreUpdated) { a.onScore(e) })
		p.RegisterEventHandler(func(e events.GamePhaseChanged) {
			if e.NewGamePhase == common.GamePhaseGameEnded {
				a.over = true
				a.matchDecided()
			}
		})
		p.RegisterEventHandler(func(events.DataTablesParsed) {
			class := p.ServerClasses().FindByName("CCSGameRulesProxy")
			if class == nil {
				return
			}
			class.OnEntityCreated(func(entity st.Entity) {
				a.rules = entity
				if prop := entity.Property("cs_gamerules_data.m_iRoundWinStatus"); prop != nil {
					prop.OnUpdate(func(v st.PropertyValue) { a.winStatus = v.Int() })
				}
			})
		})
		p.RegisterEventHandler(func(e events.WeaponFire) { a.onWeaponFire(e) })
		p.RegisterEventHandler(func(e events.WeaponReload) {
			if e.Player == nil {
				return
			}
			weapon := ""
			if w := e.Player.ActiveWeapon(); w != nil {
				weapon = w.String()
			}
			pk := key(e.Player)
			a.gunSounds[pk] = append(a.gunSounds[pk], GunSound{Tick: a.p.GameState().IngameTick(), Kind: "reload", Weapon: weapon})
		})
		p.RegisterEventHandler(func(e events.PlayerHurt) { a.onHurt(e) })
		p.RegisterEventHandler(func(e events.Kill) { a.onKill(e) })
		p.RegisterEventHandler(func(e events.GenericGameEvent) {
			switch e.Name {
			case "player_death":
				a.onDeathEvent(e)
			case "cs_win_panel_match":
				a.matchDecided()
			}
		})
		p.RegisterEventHandler(func(e events.PlayerFlashed) { a.onFlashed(e) })
		p.RegisterEventHandler(func(e events.BombPlanted) { a.onBombPlanted(e) })
		p.RegisterEventHandler(func(e events.BombDefused) { a.onBombDefused(e) })
		p.RegisterEventHandler(func(events.BombExplode) {
			if a.cur != nil {
				a.cur.exploded = true
				a.replayBombEnd(4)
			}
		})
		p.RegisterEventHandler(func(e events.BombDropped) { a.countsBombDropped(e.Player) })
		p.RegisterEventHandler(func(e events.BombPickup) { a.countsBombPickup() })
		p.RegisterEventHandler(func(e events.GrenadeProjectileThrow) { a.onNadeThrown(e) })
		p.RegisterEventHandler(func(e events.HeExplode) { a.onNadeWentOff("he", e.GrenadeEvent) })
		p.RegisterEventHandler(func(e events.FlashExplode) { a.onNadeWentOff("flash", e.GrenadeEvent) })
		p.RegisterEventHandler(func(e events.SmokeStart) { a.onNadeWentOff("smoke", e.GrenadeEvent) })
		p.RegisterEventHandler(func(e events.DecoyStart) { a.onNadeWentOff("decoy", e.GrenadeEvent) })
		p.RegisterEventHandler(func(e events.FireGrenadeStart) { a.onNadeWentOff("fire", e.GrenadeEvent) })
		p.RegisterEventHandler(func(e events.SmokeExpired) { a.onNadeExpired("smoke", e.GrenadeEvent) })
		p.RegisterEventHandler(func(e events.FireGrenadeExpired) { a.onNadeExpired("fire", e.GrenadeEvent) })
		p.RegisterEventHandler(func(events.FrameDone) {
			a.onFrame()
			a.stopAfterMatch(res)
		})
		parseErr = p.ParseToEnd()
		if a.stopped && errors.Is(parseErr, dem.ErrCancelled) {
			// Stopped on purpose: everything wanted has been read. A real fault
			// from earlier in the recording is still reported.
			parseErr = nil
		}
	}()
	if a.rate <= 0 {
		a.rate = 128
	}
	res.TickRate = a.rate
	res.FilmTick = a.filmTick()
	res.FilmMoveTick = a.filmMoveTick()
	// Scopes still up when the recording ends are closed at its last tick.
	if last := p.GameState().IngameTick(); true {
		for pk, up := range a.zoomUp {
			if last > up {
				a.zooms[pk] = append(a.zooms[pk], [2]int{up, last})
			}
		}
		a.zoomUp = map[string]int{}
	}
	res.Scopes = a.zooms
	res.Fovs = a.fovs
	res.GunSounds = a.gunSounds
	if parseErr != nil {
		res.Partial = true
		if errors.Is(parseErr, dem.ErrUnexpectedEndOfDemo) {
			res.Warnings = append(res.Warnings, "The recording stops early; only finished rounds are counted.")
		} else {
			res.Warnings = append(res.Warnings, parseErr.Error())
		}
	}
	if a.unnamed > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%d kills on players the recording never named were counted for the killer only.", a.unnamed))
	}
	if a.recovered > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%d kills at the very end of rounds were missing from the recording and were filled in from the scoreboard.", a.recovered))
	}
	if kept, open := a.lastRound(); open && !kept {
		res.Warnings = append(res.Warnings, "The recording stops before the last round was decided, so that round is not counted.")
	}
	a.finishRound()
	a.build(res)
	if len(res.Rounds) == 0 {
		res.OK = false
		if parseErr != nil {
			res.Error = parseErr.Error()
		} else {
			res.Error = "No finished rounds were found in this recording."
		}
		return res
	}
	res.OK = true
	return res
}

// Puts the whole result together.
func (a *analyzer) build(res *Result) {
	numbers := make([]int, 0, len(a.rounds))
	for n := range a.rounds {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)

	// Which of the two teams each player belongs to. Sides swap at half
	// time, so each round's sides are matched to the teams by the players
	// already known.
	team := map[string]int{}
	tTeamOf := map[int]int{}
	for _, n := range numbers {
		r := a.rounds[n]
		votes := 0 // positive: T side is team 0
		for k, rp := range r.players {
			if t, ok := team[k]; ok {
				onT := rp.side == common.TeamTerrorists
				if (t == 0) == onT {
					votes++
				} else {
					votes--
				}
			}
		}
		tTeam := 0
		if votes < 0 {
			tTeam = 1
		}
		tTeamOf[n] = tTeam
		for k, rp := range r.players {
			if _, ok := team[k]; !ok {
				if rp.side == common.TeamTerrorists {
					team[k] = tTeam
				} else {
					team[k] = 1 - tTeam
				}
			}
		}
	}

	teams := []TeamOut{{StartSide: "T"}, {StartSide: "CT"}}
	total := map[string]Counters{}
	bySide := map[string]map[common.Team]Counters{}
	reaction := map[string]map[common.Team][]float64{}
	placing := map[string]map[common.Team][]float64{}
	clutches := map[string][]ClutchOut{}
	reviews := map[string][]ReviewOut{}
	highlights := map[string]*HighlightOut{}
	lastTTeam := -1
	teamSize := 0
	res.MaxRounds = a.match.maxRounds
	res.Replay = &ReplayOut{Version: AnalysisVersion, Map: res.Map, PerSecond: replayPerSecond, Rounds: []*ReplayRound{}}

	for _, n := range numbers {
		r := a.rounds[n]
		tTeam := tTeamOf[n]
		winTeam := tTeam
		if r.winner == common.TeamCounterTerrorists {
			winTeam = 1 - tTeam
		}
		teams[winTeam].Score++
		pistol := tTeam != lastTTeam
		lastTTeam = tTeam
		tCount, ctCount := 0, 0
		out := RoundOut{Number: n, Winner: sideName(r.winner), WinTeam: winTeam, Reason: reasonNames[r.reason],
			Seconds: round2(float64(r.endTick-r.startTick) / a.rate), TEquip: r.tEquip, CTEquip: r.ctEquip,
			TTeam: tTeam, Planted: r.planted, Site: r.site, Kills: r.kills, Nades: r.nades,
			Players: map[string]RoundPlayerOut{}}
		if out.Nades == nil {
			out.Nades = []*NadeOut{}
		}
		if r.replay != nil && r.replay.Frames > 0 {
			for _, fly := range r.replay.flying {
				if len(fly.Path) >= 4 {
					r.replay.Nades = append(r.replay.Nades, fly)
				}
			}
			if r.replay.EndsAt == 0 {
				r.replay.EndsAt = r.replay.Frames
			}
			res.Replay.Rounds = append(res.Replay.Rounds, r.replay)
		}
		// Each player's best moment of this round, for the highlight.
		byKiller := map[string][]KillOut{}
		for _, kill := range r.kills {
			if kill.Killer != "" && !kill.TeamKill {
				byKiller[kill.Killer] = append(byKiller[kill.Killer], kill)
			}
		}
		for k, kills := range byKiller {
			rp := r.players[k]
			if rp == nil || len(kills) < 2 {
				continue
			}
			// The clip is every kill the player made in the round (6 Oct
			// 2026). It used to be only the best 20 seconds, so a 4K spread
			// over a round lost to a quick 2K. Now the quiet stretches
			// between kills are cut out instead (see clipSegments), and the
			// round with the most kills wins.
			whole := len(kills)
			pieces := clipSegments(kills, a.rate)
			if len(pieces) == 0 {
				continue
			}
			h := HighlightOut{Round: n, From: math.Max(0, kills[0].Time-clipLead), To: kills[len(kills)-1].Time + clipTail,
				Kills: len(kills), Kind: "multiKill",
				FromTick: pieces[0].FromTick, ToTick: pieces[len(pieces)-1].ToTick, Segments: pieces}
			// More kills is the better clip, with more on the line. A cut
			// costs a little, so of two rounds with the same kills the one
			// that plays straight through is preferred, but never enough to
			// put fewer kills ahead of more.
			h.Score = float64(len(kills))*10 - 1.5*float64(len(pieces)-1)
			if len(pieces) == 1 {
				span := kills[len(kills)-1].Time - kills[0].Time
				h.Score += math.Max(0, 3-span/4)
			}
			for _, kill := range kills {
				h.Score += kill.Swing * 10
				if kill.Headshot {
					h.Score++
				}
				if kill.Wallbang || kill.Smoke || kill.NoScope {
					h.Score += 2
				}
			}
			if len(kills) >= 5 {
				h.Kind = "ace"
				h.Score += 15
			}
			if rp.clutch != nil && rp.clutch.Won && len(kills) == whole {
				h.Kind, h.Versus = "clutch", rp.clutch.Against
				h.Score += 6 * float64(rp.clutch.Against)
			}
			var realKills []KillOut
			for _, kill := range r.kills {
				if kill.Killer != "" && !kill.TeamKill {
					realKills = append(realKills, kill)
				}
			}
			nameHighlight(&h, kills, realKills, rp, rp.side == r.winner, sideName(rp.side))
			if best := highlights[k]; best == nil || h.Score > best.Score {
				copyOf := h
				copyOf.Score = round2(h.Score)
				highlights[k] = &copyOf
			}
		}
		if out.Reason == "" {
			out.Reason = "other"
		}
		if out.Kills == nil {
			out.Kills = []KillOut{}
		}
		if r.planted {
			out.PlantTime = round2(float64(r.plantTick-r.startTick) / a.rate)
		}
		for k, rp := range r.players {
			if rp.side == common.TeamTerrorists {
				tCount++
			} else {
				ctCount++
			}
			out.Players[k] = RoundPlayerOut{Side: sideName(rp.side), Kills: int(rp.c["kills"]), Deaths: int(rp.c["deaths"]),
				Assists: int(rp.c["assists"] + rp.c["flashAssists"]), Damage: int(rp.c["damage"]),
				Survived: rp.c["survived"] > 0, Equip: rp.equip, Swing: math.Round(rp.swing*1000) / 1000}
			a.coachRoundOut(r, rp, k, out.Players)
			if total[k] == nil {
				total[k] = Counters{}
				bySide[k] = map[common.Team]Counters{common.TeamTerrorists: {}, common.TeamCounterTerrorists: {}}
				reaction[k] = map[common.Team][]float64{}
				placing[k] = map[common.Team][]float64{}
			}
			for name, v := range rp.c {
				total[k][name] += v
				bySide[k][rp.side][name] += v
			}
			reaction[k][rp.side] = append(reaction[k][rp.side], rp.reaction...)
			placing[k][rp.side] = append(placing[k][rp.side], rp.placing...)
			if rp.clutch != nil {
				clutches[k] = append(clutches[k], *rp.clutch)
			}
			reviews[k] = append(reviews[k], rp.review...)
		}
		out.TBuy = buyName(r.tEquip, tCount, pistol)
		out.CTBuy = buyName(r.ctEquip, ctCount, pistol)
		// Money habits, now the round's buys are known: buying when the
		// team saved, and what was left in the bank on a round the team
		// bought for.
		for k, rp := range r.players {
			buy := out.TBuy
			if rp.side != common.TeamTerrorists {
				buy = out.CTBuy
			}
			add := func(name string, v float64) {
				total[k][name] += v
				bySide[k][rp.side][name] += v
			}
			switch buy {
			case "eco":
				add("ecoRounds", 1)
				if rp.equip >= ecoBrokenEquipment {
					add("ecoBroken", 1)
				}
			case "force", "full":
				if rp.hasMoney {
					add("unspentSum", float64(rp.money))
					add("unspentN", 1)
					if rp.side != r.winner {
						add("unspentLostSum", float64(rp.money))
						add("unspentLostN", 1)
					}
				}
			}
		}
		if tCount > teamSize {
			teamSize = tCount
		}
		if ctCount > teamSize {
			teamSize = ctCount
		}
		res.Rounds = append(res.Rounds, out)
	}
	keys := make([]string, 0, len(total))
	for k := range total {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		c := total[k]
		tS, ctS := common.TeamTerrorists, common.TeamCounterTerrorists
		all := append(append([]float64(nil), reaction[k][tS]...), reaction[k][ctS]...)
		allP := append(append([]float64(nil), placing[k][tS]...), placing[k][ctS]...)
		po := PlayerOut{SteamID: k, Name: a.names[k], Bot: a.bots[k], Team: team[k],
			Metrics: derive(c, all, allP),
			T:       derive(bySide[k][tS], reaction[k][tS], placing[k][tS]),
			CT:      derive(bySide[k][ctS], reaction[k][ctS], placing[k][ctS]),
			Weapons: []WeaponOut{}, Clutches: clutches[k], Review: reviews[k], Highlight: highlights[k]}
		if po.Clutches == nil {
			po.Clutches = []ClutchOut{}
		}
		if po.Review == nil {
			po.Review = []ReviewOut{}
		}
		sort.SliceStable(po.Review, func(i, j int) bool {
			if po.Review[i].Round != po.Review[j].Round {
				return po.Review[i].Round < po.Review[j].Round
			}
			return po.Review[i].T < po.Review[j].T
		})
		weapons := map[string]*WeaponOut{}
		for name, v := range c {
			if !strings.HasPrefix(name, "w:") {
				continue
			}
			parts := strings.Split(name, ":")
			if len(parts) != 3 {
				continue
			}
			w := weapons[parts[1]]
			if w == nil {
				w = &WeaponOut{Weapon: parts[1]}
				weapons[parts[1]] = w
			}
			switch parts[2] {
			case "kills":
				w.Kills = int(v)
			case "headshots":
				w.Headshots = int(v)
			case "shots":
				w.Shots = int(v)
			case "hits":
				w.Hits = int(v)
			case "damage":
				w.Damage = int(v)
			case "head":
				w.Head = int(v)
			case "chest":
				w.Chest = int(v)
			case "stomach":
				w.Stomach = int(v)
			case "arms":
				w.Arms = int(v)
			case "legs":
				w.Legs = int(v)
			}
		}
		for _, w := range weapons {
			po.Weapons = append(po.Weapons, *w)
		}
		sort.Slice(po.Weapons, func(i, j int) bool {
			if po.Weapons[i].Kills != po.Weapons[j].Kills {
				return po.Weapons[i].Kills > po.Weapons[j].Kills
			}
			if po.Weapons[i].Damage != po.Weapons[j].Damage {
				return po.Weapons[i].Damage > po.Weapons[j].Damage
			}
			return po.Weapons[i].Weapon < po.Weapons[j].Weapon
		})
		teams[team[k]].Players = append(teams[team[k]].Players, k)
		res.Players = append(res.Players, po)
	}
	if len(numbers) > 0 && tTeamOf[numbers[0]] == 1 {
		teams[0].StartSide, teams[1].StartSide = "CT", "T"
	}
	for i := range teams {
		if teams[i].Players == nil {
			teams[i].Players = []string{}
		}
	}
	res.Teams = teams
}

// ------------------------------------------------- the personal coach (v9) --

// coachFrame notes, each frame of a live round, the gun a player holds, where
// they stood 20 seconds in and when they first went far from that spot.
func (a *analyzer) coachFrame(r *round, p *common.Player, now int) {
	rp := r.players[key(p)]
	if rp == nil || a.rate <= 0 {
		return
	}
	seconds := float64(now-r.startTick) / a.rate
	if w := p.ActiveWeapon(); isGun(w) {
		if seconds >= coachBuySeconds {
			if rp.held == nil {
				rp.held = map[string]int{}
			}
			rp.held[w.String()]++
		} else {
			if rp.heldEarly == nil {
				rp.heldEarly = map[string]int{}
			}
			rp.heldEarly[w.String()]++
		}
	}
	pos := p.Position()
	if !rp.has20 && seconds >= coachPlaceAt {
		rp.has20, rp.at20, rp.place20 = true, pos, p.LastPlaceName()
	} else if rp.has20 && rp.left == 0 && pos.Sub(rp.at20).Norm() > coachLeftUnits {
		rp.left = now
	}
}

// coachSeen notes the first time this round each of two players saw the other.
func (a *analyzer) coachSeen(r *round, viewer, target string, now int) {
	for _, k := range []string{viewer, target} {
		if rp := r.players[k]; rp != nil && rp.firstSeen == 0 {
			rp.firstSeen = now
		}
	}
}

// nearestMate is how far the nearest living team-mate of p was, in units,
// or -1 when none was alive.
func (a *analyzer) nearestMate(r *round, p *common.Player, at r3.Vector) int {
	best := -1.0
	for _, mate := range a.p.GameState().Participants().Playing() {
		if mate == nil || mate == p || mate.Team != p.Team || !mate.IsAlive() {
			continue
		}
		if _, alive := r.alive[key(mate)]; !alive {
			continue
		}
		if d := mate.Position().Sub(at).Norm(); best < 0 || d < best {
			best = d
		}
	}
	if best < 0 {
		return -1
	}
	return int(math.Max(1, math.Round(best)))
}

// peekType is how a player was moving when a first duel was decided.
func peekType(p *common.Player) string {
	v, ok := speed2D(p)
	switch {
	case !ok:
		return ""
	case v < coachStillSpeed:
		return "still"
	case v >= coachFastSpeed:
		return "fast"
	}
	return "step"
}

// coachRoundOut adds the version 9 figures to a player's line of a round.
func (a *analyzer) coachRoundOut(r *round, rp *roundPlayer, k string, players map[string]RoundPlayerOut) {
	out := players[k]
	held := rp.held
	if len(held) == 0 {
		held = rp.heldEarly
	}
	best, bestN := "", 0
	for name, n := range held {
		if n > bestN || (n == bestN && name < best) {
			best, bestN = name, n
		}
	}
	out.MainWeapon = best
	first := rp.firstSeen
	if rp.contact > 0 && (first == 0 || rp.contact < first) {
		first = rp.contact
	}
	if first > 0 && a.rate > 0 {
		out.FirstContact = math.Max(0.01, round2(float64(first-r.startTick)/a.rate))
	}
	if rp.has20 {
		out.Place20 = rp.place20
		if out.Place20 == "" {
			out.Place20 = "-"
		}
		if rp.left > 0 && a.rate > 0 {
			out.Left = round2(float64(rp.left-r.startTick) / a.rate)
		}
	}
	players[k] = out
}
