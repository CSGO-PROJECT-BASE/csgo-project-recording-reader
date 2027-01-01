package main

// THE MONTAGE MAKER'S CAMERA (28 Nov 2026).
//
// The launcher films camera shots of a kill from a game server's recording:
// an orbit round the player, a fly-in from behind them, a view from above,
// from the side, or from the victim's end looking back. This file works out
// where the camera goes for each kind of shot, and pulls it in wherever a
// wall would stand between the camera and what it is looking at, using the
// same reading of the map's walls the rating uses (walls.go).
//
//	cs-clip camera <map> <request.json> <answer.json> [--maps=<folder of .bsp files>]
//
// The request lists shots. Each names its kind, where the killer and the
// victim stood, and the player's settings (distance, height, sweep, side).
// The answer gives each shot as a row of points along its path, evenly
// spaced in time from the start of the footage to its end: where the camera
// is, and what it looks at. The launcher turns those into camera commands.
//
// "anchor" is how far through the footage the kill happens (0 to 1): the
// orbit passes directly behind the player at that moment, and the fly-in
// arrives at it.

import (
	"encoding/json"
	"math"
	"os"
	"strings"

	"github.com/golang/geo/r3"
)

// How many points each path is given as.
const cameraPoints = 49

type cameraShotIn struct {
	Kind     string     `json:"kind"`
	Killer   [3]float64 `json:"killer"`
	Victim   [3]float64 `json:"victim"`
	Anchor   float64    `json:"anchor"`
	Distance float64    `json:"distance"` // 1 is the usual distance; 0.5 half, 2 double
	Height   float64    `json:"height"`   // added to the usual height, in game units
	Sweep    float64    `json:"sweep"`    // orbit: degrees travelled over the whole footage
	Side     float64    `json:"side"`     // 1 the player's right, -1 their left
}

type cameraRequest struct {
	Shots []cameraShotIn `json:"shots"`
}

type cameraShotOut struct {
	// Each point: camera x, y, z, then what it looks at x, y, z.
	Points [][6]float64 `json:"points"`
	// How many of the points had to be pulled in because of a wall.
	Pulled int `json:"pulled"`
}

func vec(a [3]float64) r3.Vector { return r3.Vector{X: a[0], Y: a[1], Z: a[2]} }

func smooth01(x float64) float64 {
	x = math.Max(0, math.Min(1, x))
	return x * x * (3 - 2*x)
}

func lerpVec(a, b r3.Vector, t float64) r3.Vector {
	return r3.Vector{X: a.X + (b.X-a.X)*t, Y: a.Y + (b.Y-a.Y)*t, Z: a.Z + (b.Z-a.Z)*t}
}

// cameraPath is one shot before the walls are looked at: for each point, the
// camera and what it looks at.
func cameraPath(in cameraShotIn) (cams, looks []r3.Vector) {
	killer, victim := vec(in.Killer), vec(in.Victim)
	flat := r3.Vector{X: victim.X - killer.X, Y: victim.Y - killer.Y}
	apart := flat.Norm()
	dir := r3.Vector{X: 1}
	if apart > 1 {
		dir = flat.Mul(1 / apart)
	}
	side := 1.0
	if in.Side < 0 {
		side = -1
	}
	right := r3.Vector{X: dir.Y * side, Y: -dir.X * side}
	up := func(z float64) r3.Vector { return r3.Vector{Z: z} }
	distance := in.Distance
	if !(distance > 0) {
		distance = 1
	}
	distance = math.Max(0.4, math.Min(3, distance))
	height := math.Max(-60, math.Min(600, in.Height))
	anchor := in.Anchor
	if !(anchor > 0.05 && anchor < 0.95) {
		anchor = 2.0 / 3.0
	}
	chest := killer.Add(up(50))
	victimChest := victim.Add(up(50))
	middle := lerpVec(killer, victim, 0.5)

	for i := 0; i < cameraPoints; i++ {
		u := float64(i) / float64(cameraPoints-1)
		var cam, look r3.Vector
		switch in.Kind {
		case "flyin":
			// From well behind and above the player, down to just behind
			// their shoulder as the kill happens; then it holds, drifting on.
			start := killer.Sub(dir.Mul(480 * distance)).Add(up(200 + height))
			end := killer.Sub(dir.Mul(85 * distance)).Add(right.Mul(28)).Add(up(74 + height*0.3))
			if u <= anchor {
				cam = lerpVec(start, end, smooth01(u/anchor))
			} else {
				cam = end.Add(dir.Mul(14 * (u - anchor) / (1 - anchor)))
			}
			look = victimChest
		case "topdown":
			// High above the middle of the fight, set back a touch so the
			// player is at the bottom of the picture, sinking slowly.
			rise := math.Max(520, apart*1.0) * distance
			cam = middle.Sub(dir.Mul(60)).Add(up((rise + height) * (1.12 - 0.12*u)))
			look = middle.Add(up(36))
		case "side":
			// Side on to the line of fire, pushing in a little.
			away := math.Max(300, apart*0.8) * distance
			cam = middle.Add(right.Mul(away * (1.05 - 0.1*u))).Add(up(64 + height))
			look = middle.Add(up(40))
		case "reverse":
			// From behind the victim, looking back at the player.
			cam = victim.Add(dir.Mul(170 * distance)).Add(right.Mul(45)).Add(up(72 + height))
			cam = cam.Add(right.Mul(30 * (u - anchor)))
			look = chest
		default: // "orbit"
			// Round the player, passing directly behind them at the kill.
			sweep := in.Sweep
			if sweep == 0 {
				sweep = 140
			}
			sweep = math.Max(-720, math.Min(720, sweep))
			behind := math.Atan2(-dir.Y, -dir.X)
			angle := behind + sweep*math.Pi/180*(u-anchor)
			radius := 210 * distance
			cam = chest.Add(r3.Vector{X: math.Cos(angle) * radius, Y: math.Sin(angle) * radius}).Add(up(30 + height))
			look = chest.Add(dir.Mul(math.Min(apart, 200) * 0.35))
		}
		cams = append(cams, cam)
		looks = append(looks, look)
	}
	return cams, looks
}

// blockedPoints counts the points of a path that have something solid between
// the camera and what it looks at.
func blockedPoints(w *Walls, cams, looks []r3.Vector) int {
	blocked := 0
	for i := range cams {
		if !w.Clear(looks[i], cams[i]) {
			blocked++
		}
	}
	return blocked
}

// The closest the camera is ever brought to what it looks at, and the most
// its distance may change from one point of the path to the next (so it
// glides in and out of a tight spot instead of jumping).
const (
	cameraNearest = 70.0
	cameraMaxStep = 22.0
)

// pullIn moves each camera point toward what it looks at until nothing solid
// stands between them, then evens the distances out so the path stays smooth.
// Returns how many points had to move.
func pullIn(w *Walls, cams, looks []r3.Vector) int {
	if w == nil {
		return 0
	}
	n := len(cams)
	full := make([]float64, n) // the camera's distance from what it looks at
	dist := make([]float64, n) // ... and after the walls are allowed for
	pulled := 0
	for i := range cams {
		full[i] = cams[i].Sub(looks[i]).Norm()
		dist[i] = full[i]
		if full[i] <= cameraNearest || w.Clear(looks[i], cams[i]) {
			continue
		}
		pulled++
		dist[i] = cameraNearest
		for f := 0.92; f*full[i] > cameraNearest; f -= 0.06 {
			if w.Clear(looks[i], lerpVec(looks[i], cams[i], f)) {
				// A little short of the wall, so the camera is not pressed against it.
				dist[i] = math.Max(cameraNearest, f*full[i]*0.9)
				break
			}
		}
	}
	if pulled == 0 {
		return 0
	}
	// Evened out, forwards then backwards: no point is further out than its
	// neighbour plus one step.
	for i := 1; i < n; i++ {
		dist[i] = math.Min(dist[i], dist[i-1]+cameraMaxStep)
	}
	for i := n - 2; i >= 0; i-- {
		dist[i] = math.Min(dist[i], dist[i+1]+cameraMaxStep)
	}
	for i := range cams {
		if full[i] > 1 && dist[i] < full[i] {
			cams[i] = lerpVec(looks[i], cams[i], dist[i]/full[i])
		}
	}
	return pulled
}

// bestPath is the shot as asked for when the map leaves room for it. When it
// does not, the same shot is tried a little higher and a little closer, and
// the one with the fewest points behind a wall is used; what is still blocked
// after that is pulled in point by point.
func bestPath(w *Walls, in cameraShotIn) (cams, looks []r3.Vector, pulled int) {
	cams, looks = cameraPath(in)
	if w == nil {
		return cams, looks, 0
	}
	best := blockedPoints(w, cams, looks)
	if best > 0 {
		distance := in.Distance
		if !(distance > 0) {
			distance = 1
		}
		for _, change := range [][2]float64{{1, 70}, {0.8, 0}, {0.8, 70}, {1, 150}, {0.6, 0}, {0.6, 90}, {0.8, 150}, {0.45, 60}} {
			try := in
			try.Distance = distance * change[0]
			try.Height = in.Height + change[1]
			c, l := cameraPath(try)
			if blocked := blockedPoints(w, c, l); blocked < best {
				cams, looks, best = c, l, blocked
				if best == 0 {
					break
				}
			}
		}
	}
	return cams, looks, pullIn(w, cams, looks)
}

// cameraCommand answers one request file. Returns the process exit code.
func cameraCommand(args []string) int {
	var plain []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "--maps=") {
			os.Setenv("CS_MAPS", strings.TrimPrefix(arg, "--maps="))
			continue
		}
		plain = append(plain, arg)
	}
	if len(plain) < 3 {
		os.Stderr.WriteString("usage: camera <map> <request.json> <answer.json> [--maps=<folder>]\n")
		return 2
	}
	answer := map[string]any{"ok": false}
	raw, err := os.ReadFile(plain[1])
	var request cameraRequest
	if err == nil {
		err = json.Unmarshal(raw, &request)
	}
	if err != nil {
		answer["error"] = "The camera request could not be read."
	} else {
		walls := wallsFor(plain[0])
		shots := []cameraShotOut{}
		for _, in := range request.Shots {
			cams, looks, pulled := bestPath(walls, in)
			out := cameraShotOut{Pulled: pulled}
			for i := range cams {
				out.Points = append(out.Points, [6]float64{round2(cams[i].X), round2(cams[i].Y), round2(cams[i].Z),
					round2(looks[i].X), round2(looks[i].Y), round2(looks[i].Z)})
			}
			shots = append(shots, out)
		}
		// "walls" says whether the map's walls were found. Without them the
		// shots are the plain shapes, and may pass through a wall.
		answer = map[string]any{"ok": true, "walls": walls != nil, "shots": shots}
	}
	out, _ := json.Marshal(answer)
	if err := os.WriteFile(plain[2], out, 0o644); err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		return 1
	}
	return 0
}
