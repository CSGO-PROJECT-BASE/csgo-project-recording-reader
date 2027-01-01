package main

// THE STARTING VALUES OF A MATCH (11 Oct 2026).
//
// Every kind of object the server sends (an AK, a dead body, a smoke) is sent
// as a change from a "starting value" the server made for that kind the first
// time it needed one. Those values live in the game's "instancebaseline"
// table, and every recording has to carry them.
//
// A player's own recording sometimes has that table saved with the names but
// none of the details. Any starting value the server made between the player
// joining and the recording starting is then lost, and the game playing the
// recording back stops the first time it needs it ("GetDynamicBaseline:
// FindStringIndex(42-CCSRagdoll) failed."). The server's own recording of the
// match (this file) always has them. So they are read out here and sent to
// the host with the match's figures; a player's launcher asks for them when
// its own recording is missing some, checks them against the values it does
// have (byte for byte, which proves it is the same match), and fills the gaps.
//
// THE PLAYER LIST TOO (26 Oct 2026). The same broken recordings lose the
// player list ("userinfo") the same way: every player who joined while the
// player was connecting (in matchmaking, nearly everyone) has no name in the
// recording, so their kills and deaths cannot be told apart, and a player's
// ace looked like a 2k. So each slot's first player list entry in the
// server's recording is sent as well ("players"), and the launcher fills the
// empty slots of a broken recording from it.
//
// This reads the recording's frames itself, without demoinfocs, because only
// two kinds of message matter: the table being made (svc_CreateStringTable,
// 12) and changed (svc_UpdateStringTable, 13), plus the saved table list.
// The packing is the game's own (CNetworkStringTable::ParseUpdate and
// WriteStringTable); the same reading is in the launcher (clip_maker.cpp).

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
)

// Baseline is one starting value as it is sent to the host.
type Baseline struct {
	Name string `json:"name"` // the class number, "42"
	Data string `json:"data"` // its details, base64
}

// BaselinesDocument is what POST /v1/stats/analysis_baselines takes.
// Players (26 Oct 2026): each slot's player list entry; Name is the slot
// number, as the game names the entry ("3"). A host from before then ignores
// it and stores the starting values alone.
type BaselinesDocument struct {
	File      string     `json:"file"`
	Baselines []Baseline `json:"baselines"`
	Players   []Baseline `json:"players,omitempty"`
}

type bitReader struct {
	data []byte
	at   int
	bad  bool
}

func (b *bitReader) read(count int) uint32 {
	var value uint32
	for i := 0; i < count; i++ {
		if b.at >= len(b.data)*8 {
			b.bad = true
			return 0
		}
		value |= uint32((b.data[b.at>>3]>>(uint(b.at)&7))&1) << uint(i)
		b.at++
	}
	return value
}

func (b *bitReader) name() string {
	var out []byte
	for {
		c := b.read(8)
		if b.bad || c == 0 {
			return string(out)
		}
		if len(out) < 4096 {
			out = append(out, byte(c))
		}
	}
}

func (b *bitReader) bytes(bits int) []byte {
	out := make([]byte, (bits+7)/8)
	for i := 0; i < bits && !b.bad; i++ {
		if b.read(1) != 0 {
			out[i>>3] |= 1 << (uint(i) & 7)
		}
	}
	return out
}

func varint(data []byte, at int) (uint64, int, bool) {
	var value uint64
	for shift := uint(0); shift < 64 && at < len(data); shift += 7 {
		c := data[at]
		at++
		value |= uint64(c&0x7F) << shift
		if c&0x80 == 0 {
			return value, at, true
		}
	}
	return 0, at, false
}

// The whole-number and block fields of one message, by field number.
func messageFields(body []byte) (map[int]uint64, map[int][]byte, bool) {
	numbers := map[int]uint64{}
	blocks := map[int][]byte{}
	at := 0
	for at < len(body) {
		key, next, ok := varint(body, at)
		if !ok {
			return nil, nil, false
		}
		at = next
		field := int(key >> 3)
		switch key & 7 {
		case 0:
			v, next, ok := varint(body, at)
			if !ok {
				return nil, nil, false
			}
			numbers[field], at = v, next
		case 2:
			n, next, ok := varint(body, at)
			if !ok || n > uint64(len(body)-next) {
				return nil, nil, false
			}
			blocks[field] = body[next : next+int(n)]
			at = next + int(n)
		case 5:
			at += 4
		case 1:
			at += 8
		default:
			return nil, nil, false
		}
	}
	return numbers, blocks, at == len(body)
}

type stringTable struct {
	name      string
	maxEntry  uint32
	fixed     bool
	fixedBits int
	names     map[uint32]string
}

// applyEntries reads a block of new or changed entries and hands each entry
// that has details to keep(name, details).
func applyEntries(t *stringTable, data []byte, count uint32, keep func(string, []byte)) {
	b := &bitReader{data: data}
	entryBits := 0
	for rest := t.maxEntry; rest > 1; rest >>= 1 {
		entryBits++
	}
	if b.read(1) != 0 {
		return // packed with a dictionary: not used by our game
	}
	var history []string
	index := int64(-1)
	for i := uint32(0); i < count && !b.bad; i++ {
		if b.read(1) != 0 {
			index++
		} else {
			index = int64(b.read(entryBits))
		}
		if b.read(1) != 0 {
			name := ""
			if b.read(1) != 0 {
				from := int(b.read(5))
				length := int(b.read(5))
				if from >= len(history) {
					return
				}
				prefix := history[from]
				if length < len(prefix) {
					prefix = prefix[:length]
				}
				name = prefix + b.name()
			} else {
				name = b.name()
			}
			t.names[uint32(index)] = name
		}
		if b.read(1) != 0 {
			var detail []byte
			if t.fixed {
				detail = b.bytes(t.fixedBits)
			} else {
				detail = b.bytes(int(b.read(14)) * 8)
			}
			if !b.bad && len(detail) > 0 {
				if name, ok := t.names[uint32(index)]; ok && name != "" {
					keep(name, detail)
				}
			}
		}
		history = append(history, t.names[uint32(index)])
		if len(history) > 32 {
			history = history[1:]
		}
	}
}

// savedList reads the starting values and player list entries out of a saved
// table list.
func savedList(block []byte, found map[string][]byte, keepPlayer func(string, []byte)) {
	b := &bitReader{data: block}
	tables := int(b.read(8))
	for t := 0; t < tables && !b.bad; t++ {
		table := b.name()
		entries := int(b.read(16))
		for i := 0; i < entries && !b.bad; i++ {
			name := b.name()
			if b.read(1) != 0 {
				detail := b.bytes(int(b.read(16)) * 8)
				if table == "instancebaseline" && !b.bad && len(detail) > 0 {
					found[name] = detail
				}
				if table == "userinfo" && !b.bad && len(detail) > 0 {
					keepPlayer(name, detail)
				}
			}
		}
		if b.read(1) != 0 {
			own := int(b.read(16))
			for i := 0; i < own && !b.bad; i++ {
				b.name()
				if b.read(1) != 0 {
					b.bytes(int(b.read(16)) * 8)
				}
			}
		}
	}
}

// ReadBaselines reads every starting value a recording has, from the start
// of the file to its end (the server makes new ones all match long).
func ReadBaselines(r io.Reader) ([]Baseline, error) {
	baselines, _, err := ReadMatchTables(r)
	return baselines, err
}

// ReadMatchTables reads every starting value, and the first player list
// entry each slot had (26 Oct 2026). The first is the one nearest the time
// the players joined, which is what a broken recording is missing.
func ReadMatchTables(r io.Reader) ([]Baseline, []Baseline, error) {
	const (
		headerBytes = 1072
		viewBytes   = 152 + 8
		longest     = 64 << 20
	)
	in := bufio.NewReaderSize(r, 1<<20)
	header := make([]byte, headerBytes)
	if _, err := io.ReadFull(in, header); err != nil {
		return nil, nil, err
	}
	if string(header[:7]) != "HL2DEMO" {
		return nil, nil, errors.New("not a recording")
	}
	found := map[string][]byte{}
	players := map[string][]byte{}
	keepBaseline := func(name string, detail []byte) { found[name] = detail }
	keepPlayer := func(name string, detail []byte) {
		if _, seen := players[name]; !seen {
			players[name] = detail
		}
	}
	var tables []*stringTable
	frames := 0
	defer func() {
		if os.Getenv("CS_BASELINES_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "%d frames read\n", frames)
		}
	}()
	head := make([]byte, 6)
	four := make([]byte, 4)
	for {
		if _, err := io.ReadFull(in, head); err != nil {
			break // the end, with or without its stop frame
		}
		frames++
		kind := head[0]
		if kind == 7 { // stop
			break
		}
		if kind == 3 { // sync tick
			continue
		}
		switch kind {
		case 1, 2:
			if _, err := in.Discard(viewBytes); err != nil {
				return nil, nil, err
			}
		case 5, 8:
			if _, err := in.Discard(4); err != nil {
				return nil, nil, err
			}
		case 4, 6, 9:
		default:
			return nil, nil, errors.New("a frame of a kind this does not know")
		}
		if _, err := io.ReadFull(in, four); err != nil {
			break
		}
		length := int(int32(binary.LittleEndian.Uint32(four)))
		if length < 0 || length > longest {
			return nil, nil, errors.New("a frame of an impossible length")
		}
		if kind != 1 && kind != 2 && kind != 9 {
			if _, err := in.Discard(length); err != nil {
				break
			}
			continue
		}
		block := make([]byte, length)
		if _, err := io.ReadFull(in, block); err != nil {
			break
		}
		if kind == 9 {
			savedList(block, found, keepPlayer)
			continue
		}
		for at := 0; at < len(block); {
			what, next, ok := varint(block, at)
			if !ok {
				break
			}
			size, next2, ok := varint(block, next)
			if !ok || size > uint64(len(block)-next2) {
				break
			}
			body := block[next2 : next2+int(size)]
			at = next2 + int(size)
			if what != 12 && what != 13 {
				continue
			}
			numbers, blocks, ok := messageFields(body)
			if !ok {
				continue
			}
			if what == 12 {
				t := &stringTable{name: string(blocks[1]), maxEntry: uint32(numbers[2]), fixed: numbers[4] != 0,
					fixedBits: int(numbers[6]), names: map[uint32]string{}}
				tables = append(tables, t)
				switch t.name {
				case "instancebaseline":
					applyEntries(t, blocks[8], uint32(numbers[3]), keepBaseline)
				case "userinfo":
					applyEntries(t, blocks[8], uint32(numbers[3]), keepPlayer)
				}
			} else if id := numbers[1]; id < uint64(len(tables)) {
				switch tables[id].name {
				case "instancebaseline":
					applyEntries(tables[id], blocks[3], uint32(numbers[2]), keepBaseline)
				case "userinfo":
					applyEntries(tables[id], blocks[3], uint32(numbers[2]), keepPlayer)
				}
			}
		}
	}
	if len(found) == 0 {
		return nil, nil, errors.New("no starting values in the recording")
	}
	return numbered(found), numbered(players), nil
}

// numbered lists entries named by numbers in number order, details in base64.
func numbered(entries map[string][]byte) []Baseline {
	names := make([]string, 0, len(entries))
	for name := range entries {
		if _, err := strconv.Atoi(name); err == nil {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		a, _ := strconv.Atoi(names[i])
		b, _ := strconv.Atoi(names[j])
		return a < b
	})
	out := make([]Baseline, 0, len(names))
	for _, name := range names {
		out = append(out, Baseline{Name: name, Data: base64.StdEncoding.EncodeToString(entries[name])})
	}
	return out
}
