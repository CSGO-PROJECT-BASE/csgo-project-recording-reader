package main

// The map's walls, for the montage maker's camera.
//
// To tell whether a smoke really cut a sight line, the reader has to know
// whether a wall was already in the way. A map file (.bsp) holds the solid
// shapes the game itself uses for "can this player see that one": convex
// blocks called brushes, sorted into a tree that splits the map into small
// cells. A sight line is checked by walking that tree from one eye to the
// other and testing the blocks in every cell the line passes through.
//
// Only the brushes are used. Props (crates, cars, barrels) and the bumpy
// ground pieces called displacements are not, so a crate can hide a player
// that this says is in plain view. The reader only uses this together with
// the game's own "spotted" marks, which do know about props, so that does
// little harm.
//
// Where the walls come from, in order:
//  1. walls/<map>.bsp next to the program: a copy of the real map file cut
//     down to the parts needed here (about 2 MB a map instead of hundreds).
//  2. Every folder named in CS_MAPS (separated by colons, or semicolons on Windows).
//  3. The game servers' own map folders (/servers/*/csgo/maps, and their
//     workshop folders).
// With no map file the reader still runs; the smoke checks then fall back to
// sight lines the game itself had marked.

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/golang/geo/r3"
)

const (
	contentsSolid  = 0x1
	contentsOpaque = 0x80
	sightMask      = contentsSolid | contentsOpaque
	wallEpsilon    = 0.03125
)

type bspPlane struct {
	n    r3.Vector
	d    float64
	kind int32
}

type bspNode struct {
	plane    int32
	children [2]int32
}

type bspLeaf struct {
	contents   int32
	firstBrush uint16
	numBrushes uint16
}

type bspBrush struct {
	firstSide int32
	numSides  int32
	contents  int32
}

// Walls is one map's solid shapes.
type Walls struct {
	planes     []bspPlane
	nodes      []bspNode
	leaves     []bspLeaf
	leafBrush  []uint16
	brushes    []bspBrush
	sidePlanes []uint16
	head       int32
	mu         sync.Mutex
	checked    []uint32 // the last trace each brush was tested in
	trace      uint32
}

// lumps the reader needs: planes, nodes, leaves, models, leaf brushes,
// brushes, brush sides.
const (
	lumpPlanes     = 1
	lumpNodes      = 5
	lumpLeaves     = 10
	lumpModels     = 14
	lumpLeafBrush  = 17
	lumpBrushes    = 18
	lumpBrushSides = 19
)

var errNotBSP = errors.New("not a map file this reader understands")

// LoadWalls reads the solid shapes out of a map file. Only the parts needed
// are read, so a map file of 500 MB is read in a few milliseconds.
func LoadWalls(path string) (*Walls, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	header := make([]byte, 1036)
	if _, err := io.ReadFull(f, header); err != nil {
		return nil, err
	}
	if string(header[:4]) != "VBSP" {
		return nil, errNotBSP
	}
	type lump struct{ offset, length, version, fourCC int32 }
	lumpAt := func(i int) lump {
		b := header[8+16*i:]
		return lump{int32(binary.LittleEndian.Uint32(b)), int32(binary.LittleEndian.Uint32(b[4:])),
			int32(binary.LittleEndian.Uint32(b[8:])), int32(binary.LittleEndian.Uint32(b[12:]))}
	}
	read := func(i int) ([]byte, int32, error) {
		l := lumpAt(i)
		if l.fourCC != 0 {
			return nil, 0, errors.New("the map file's walls are packed (compressed); not supported")
		}
		if l.length < 0 || l.offset < 0 || l.length > 64<<20 {
			return nil, 0, errNotBSP
		}
		data := make([]byte, l.length)
		if _, err := f.ReadAt(data, int64(l.offset)); err != nil {
			return nil, 0, err
		}
		return data, l.version, nil
	}
	le := binary.LittleEndian
	f32 := func(b []byte) float64 { return float64(math.Float32frombits(le.Uint32(b))) }
	w := &Walls{}

	data, _, err := read(lumpPlanes)
	if err != nil {
		return nil, err
	}
	for i := 0; i+20 <= len(data); i += 20 {
		b := data[i:]
		w.planes = append(w.planes, bspPlane{n: r3.Vector{X: f32(b), Y: f32(b[4:]), Z: f32(b[8:])}, d: f32(b[12:]),
			kind: int32(le.Uint32(b[16:]))})
	}
	if data, _, err = read(lumpNodes); err != nil {
		return nil, err
	}
	for i := 0; i+32 <= len(data); i += 32 {
		b := data[i:]
		w.nodes = append(w.nodes, bspNode{plane: int32(le.Uint32(b)),
			children: [2]int32{int32(le.Uint32(b[4:])), int32(le.Uint32(b[8:]))}})
	}
	data, version, err := read(lumpLeaves)
	if err != nil {
		return nil, err
	}
	size := 32 // CS:GO maps
	if version == 0 {
		size = 56 // older maps keep a light sample in every leaf
	}
	for i := 0; i+size <= len(data); i += size {
		b := data[i:]
		w.leaves = append(w.leaves, bspLeaf{contents: int32(le.Uint32(b)), firstBrush: le.Uint16(b[24:]),
			numBrushes: le.Uint16(b[26:])})
	}
	if data, _, err = read(lumpModels); err != nil {
		return nil, err
	}
	if len(data) >= 48 {
		w.head = int32(le.Uint32(data[36:]))
	}
	if data, _, err = read(lumpLeafBrush); err != nil {
		return nil, err
	}
	for i := 0; i+2 <= len(data); i += 2 {
		w.leafBrush = append(w.leafBrush, le.Uint16(data[i:]))
	}
	if data, _, err = read(lumpBrushes); err != nil {
		return nil, err
	}
	for i := 0; i+12 <= len(data); i += 12 {
		b := data[i:]
		w.brushes = append(w.brushes, bspBrush{firstSide: int32(le.Uint32(b)), numSides: int32(le.Uint32(b[4:])),
			contents: int32(le.Uint32(b[8:]))})
	}
	if data, _, err = read(lumpBrushSides); err != nil {
		return nil, err
	}
	for i := 0; i+8 <= len(data); i += 8 {
		w.sidePlanes = append(w.sidePlanes, le.Uint16(data[i:]))
	}
	if len(w.nodes) == 0 || len(w.planes) == 0 || len(w.leaves) == 0 {
		return nil, errNotBSP
	}
	w.checked = make([]uint32, len(w.brushes))
	return w, nil
}

// Clear says whether nothing solid stands between two points.
func (w *Walls) Clear(a, b r3.Vector) bool {
	if w == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.trace++
	if w.trace == 0 { // wrapped round: forget every old mark
		for i := range w.checked {
			w.checked[i] = 0
		}
		w.trace = 1
	}
	return !w.node(w.head, a, b, 0)
}

// node walks the tree; true means something solid was hit.
func (w *Walls) node(num int32, a, b r3.Vector, depth int) bool {
	if depth > 256 {
		return false
	}
	if num < 0 {
		return w.leaf(-1-num, a, b)
	}
	if int(num) >= len(w.nodes) {
		return false
	}
	n := w.nodes[num]
	if int(n.plane) >= len(w.planes) || n.plane < 0 {
		return false
	}
	p := w.planes[n.plane]
	var da, db float64
	switch p.kind {
	case 0:
		da, db = a.X-p.d, b.X-p.d
	case 1:
		da, db = a.Y-p.d, b.Y-p.d
	case 2:
		da, db = a.Z-p.d, b.Z-p.d
	default:
		da, db = a.Dot(p.n)-p.d, b.Dot(p.n)-p.d
	}
	switch {
	case da >= wallEpsilon && db >= wallEpsilon:
		return w.node(n.children[0], a, b, depth+1)
	case da < -wallEpsilon && db < -wallEpsilon:
		return w.node(n.children[1], a, b, depth+1)
	}
	// The line crosses this plane (or runs along it): both sides, the side
	// the line starts on first.
	near, far := 0, 1
	if da < 0 {
		near, far = 1, 0
	}
	if w.node(n.children[near], a, b, depth+1) {
		return true
	}
	return w.node(n.children[far], a, b, depth+1)
}

// Goes down one branch of the map to see whether a wall is in the way.
func (w *Walls) leaf(i int32, a, b r3.Vector) bool {
	if int(i) >= len(w.leaves) {
		return false
	}
	l := w.leaves[i]
	for j := 0; j < int(l.numBrushes); j++ {
		at := int(l.firstBrush) + j
		if at >= len(w.leafBrush) {
			break
		}
		bi := int(w.leafBrush[at])
		if bi >= len(w.brushes) || w.checked[bi] == w.trace {
			continue
		}
		w.checked[bi] = w.trace
		br := w.brushes[bi]
		if br.contents&sightMask == 0 {
			continue
		}
		if w.hitsBrush(br, a, b) {
			return true
		}
	}
	return false
}

// hitsBrush clips the line against every face of one convex block.
func (w *Walls) hitsBrush(br bspBrush, a, b r3.Vector) bool {
	enter, leave := -1.0, 1.0
	startOut, endOut := false, false
	for s := 0; s < int(br.numSides); s++ {
		at := int(br.firstSide) + s
		if at >= len(w.sidePlanes) {
			return false
		}
		pi := int(w.sidePlanes[at])
		if pi >= len(w.planes) {
			return false
		}
		p := w.planes[pi]
		da, db := a.Dot(p.n)-p.d, b.Dot(p.n)-p.d
		if da > 0 {
			startOut = true
		}
		if db > 0 {
			endOut = true
		}
		if da > 0 && (db >= wallEpsilon || db >= da) {
			return false // wholly in front of this face: outside the block
		}
		if da <= 0 && db <= 0 {
			continue
		}
		if da > db { // going in
			if f := (da - wallEpsilon) / (da - db); f > enter {
				enter = f
			}
		} else { // coming out
			if f := (da + wallEpsilon) / (da - db); f < leave {
				leave = f
			}
		}
	}
	if !startOut {
		return true // the line starts inside the block
	}
	_ = endOut
	return enter < leave && enter > -1 && enter < 1
}

// ----------------------------------------------------------- finding maps --

var (
	wallsCache   = map[string]*Walls{}
	wallsCacheMu sync.Mutex
)

// wallsFor finds and loads the walls of a map by its name (as the recording
// gives it, perhaps "workshop/123/de_name"). Nil when no map file is found.
func wallsFor(mapName string) *Walls {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(mapName, "\\", "/")))
	if base == "" || base == "." {
		return nil
	}
	wallsCacheMu.Lock()
	defer wallsCacheMu.Unlock()
	if w, ok := wallsCache[base]; ok {
		return w
	}
	var w *Walls
	for _, path := range wallsPlaces(base) {
		if loaded, err := LoadWalls(path); err == nil {
			w = loaded
			break
		}
	}
	wallsCache[base] = w
	return w
}

func wallsPlaces(base string) []string {
	var out []string
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), "walls", base+".bsp"))
	}
	for _, dir := range filepath.SplitList(os.Getenv("CS_MAPS")) {
		if dir = strings.TrimSpace(dir); dir == "" {
			continue
		}
		out = append(out, filepath.Join(dir, base+".bsp"))
	}
	if found, _ := filepath.Glob("/servers/*/csgo/maps/" + base + ".bsp"); len(found) > 0 {
		out = append(out, found...)
	}
	if found, _ := filepath.Glob("/servers/*/csgo/maps/workshop/*/" + base + ".bsp"); len(found) > 0 {
		out = append(out, found...)
	}
	return out
}

// CanSee says whether a player whose eyes are at `eyes` has a clear line to
// any of three points on another player standing with their eyes at
// `target`: the head, the chest and the hips. The game's own spotting checks
// several points like this, so a player behind a low wall still counts.
func (w *Walls) CanSee(eyes, target r3.Vector) bool {
	if w == nil {
		return true
	}
	for _, drop := range []float64{0, 22, 40} {
		if w.Clear(eyes, r3.Vector{X: target.X, Y: target.Y, Z: target.Z - drop}) {
			return true
		}
	}
	return false
}
