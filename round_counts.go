package main

// A few counts the coach reads that need more than one event to work out:
// trades not taken, damage that finished nobody, guns saved, a bomb lost, and
// deaths while blinded by a teammate. Everything else is counted in analyze.go.

import (
	"math"

	common "github.com/markus-wa/demoinfocs-golang/v4/pkg/demoinfocs/common"
)

type roundCounts struct {
	hurt     map[string]map[string]float64 // attacker -> victim -> damage
	bombDrop string                        // who died with the bomb, "" once it is picked up
}

// matchRules is what the recording says about the match, for the summary.
type matchRules struct {
	maxRounds int
}

var gunPrice = map[common.EquipmentType]int{
	common.EqAK47: 2700, common.EqM4A4: 3100, common.EqM4A1: 2900, common.EqAWP: 4750, common.EqAUG: 3300,
	common.EqSG553: 3000, common.EqFamas: 2050, common.EqGalil: 1800, common.EqSSG08: 1700,
	common.EqG3SG1: 5000, common.EqScar20: 5000, common.EqP90: 2350, common.EqUMP: 1200, common.EqMP7: 1500,
	common.EqMP5: 1500, common.EqMac10: 1050, common.EqMP9: 1250, common.EqBizon: 1400, common.EqNova: 1050,
	common.EqXM1014: 2000, common.EqSawedOff: 1100, common.EqMag7: 1300, common.EqNegev: 1700, common.EqM249: 5200,
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func (a *analyzer) count(who, name string, v float64) {
	if a.cur == nil {
		return
	}
	if rp := a.cur.players[who]; rp != nil {
		rp.c[name] += v
	}
}

func (a *analyzer) countsRoundLive() {
	a.cur.counts = &roundCounts{hurt: map[string]map[string]float64{}}
	if v, ok := a.p.GameState().Rules().ConVars()["mp_maxrounds"]; ok {
		n := 0
		for _, c := range v {
			if c < '0' || c > '9' {
				return
			}
			n = n*10 + int(c-'0')
		}
		if n > 0 {
			a.match.maxRounds = n
		}
	}
}

func (a *analyzer) countsHurt(victim, attacker *common.Player, healthAfter int, dmg float64) {
	r := a.cur
	if r == nil || r.counts == nil || !r.live || r.ended || healthAfter <= 0 || attacker == nil || victim == nil ||
		attacker.Team == victim.Team || !isSide(attacker.Team) {
		return
	}
	ak := key(attacker)
	if r.counts.hurt[ak] == nil {
		r.counts.hurt[ak] = map[string]float64{}
	}
	r.counts.hurt[ak][key(victim)] += dmg
}

// countsKill: a death while a teammate's flashbang still blinds the victim.
func (a *analyzer) countsKill(victim, killer *common.Player) {
	r := a.cur
	if r == nil || r.counts == nil || r.ended || victim == nil || killer == nil {
		return
	}
	if mark, ok := a.flashed[key(victim)]; ok && mark.until >= a.tick() && mark.team == victim.Team {
		a.count(mark.by, "teamBlindDeaths", 1)
	}
}

func (a *analyzer) countsBombDropped(p *common.Player) {
	if r := a.cur; r != nil && r.counts != nil && !r.ended && p != nil && !p.IsAlive() {
		r.counts.bombDrop = key(p)
	}
}

func (a *analyzer) countsBombPickup() {
	if r := a.cur; r != nil && r.counts != nil && !r.ended {
		r.counts.bombDrop = ""
	}
}

// Counts what each player did in the round.
func (a *analyzer) countsRoundEnd() {
	r := a.cur
	if r == nil || r.counts == nil {
		return
	}
	for _, d := range r.deaths {
		if d.traded {
			continue
		}
		for mate := range d.chances {
			if _, alive := r.alive[mate]; alive {
				a.count(mate, "missedTrades", 1)
				a.noteMissedTrade(mate, d.victim, d.tick)
			}
		}
	}
	for ak, victims := range r.counts.hurt {
		for vk, dmg := range victims {
			if _, alive := r.alive[vk]; alive {
				a.count(ak, "damageUnfinished", dmg)
			}
		}
	}
	if r.counts.bombDrop != "" && !r.planted && r.winner == common.TeamCounterTerrorists {
		a.count(r.counts.bombDrop, "bombLost", 1)
	}
	for _, p := range a.p.GameState().Participants().Playing() {
		if p == nil || !p.IsAlive() || !isSide(p.Team) || p.Team == r.winner {
			continue
		}
		for _, w := range p.Weapons() {
			if gunPrice[w.Type] >= 1000 {
				a.count(key(p), "gunsSaved", 1)
				break
			}
		}
	}
}

// noteMissedTrade files a missed trade as a review moment: the round, when,
// the teammate who died and where.
func (a *analyzer) noteMissedTrade(who, mate string, tick int) {
	r := a.cur
	if r == nil || a.rate <= 0 {
		return
	}
	rp := r.players[who]
	if rp == nil {
		return
	}
	place := ""
	for i := range r.kills {
		if r.kills[i].Victim == mate && r.kills[i].Tick == tick {
			place = r.kills[i].VPlace
			break
		}
	}
	rp.review = append(rp.review, ReviewOut{Round: r.number, T: round2(math.Max(0, float64(tick-r.startTick)/a.rate)),
		Kind: "missedTrade", Other: mate, Place: place})
}
