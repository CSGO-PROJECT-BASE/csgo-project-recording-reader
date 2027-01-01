package main

// The names on a highlight clip's title card (12 Oct 2026).
//
// What was wrong before:
//   - A won clutch threw everything else away. A 4K where the last fight
//     was a 1v1 came out as "1v1 CLUTCH", and three one taps in a 1v3 came
//     out as "1v3 CLUTCH", because the clutch was checked first and nothing
//     else got a look in.
//   - Every kind of clip had exactly one name, so the same few came up
//     again and again.
//
// How it works now:
//   - The most special thing in the clip still wins the headline, but a
//     clutch or an ace no longer hides it: the two are put together
//     ("ONE TAP CLUTCH", "DEAGLE ACE"). The clutch odds always stay on the
//     card, in the headline or as the first extra under it.
//   - A clutch where the player got more kills than the clutch itself
//     (a 4K that ended as a 1v1) is named for the kills: "4K CLUTCH",
//     with "Won the 1v1" under it.
//   - Every kind of clip has several names. Which one a clip gets is worked
//     out from the player, the round and the kills, so the same highlight
//     always gets the same name (the Review tab, the title card and the file
//     name all agree), while different rounds get different names.

import (
	"fmt"
	"hash/fnv"
	"math"
	"strings"
)

// A special thing a highlight can have, most special first. `word` is the
// short form used beside CLUTCH or ACE ("ONE TAP CLUTCH"); `names` are the
// headlines it can have on its own; `tags` are its extras.
type highlightSpecial struct {
	word  string
	names []string
	tags  []string
	// False for the ones that only make sense on their own (SITE OPENER
	// beside CLUTCH says nothing).
	joins bool
}

// pickName chooses one of `names` for this highlight. The same highlight
// always gets the same one.
func pickName(seed uint32, salt string, names []string) string {
	if len(names) == 0 {
		return ""
	}
	h := fnv.New32a()
	fmt.Fprintf(h, "%d:%s", seed, salt)
	return names[h.Sum32()%uint32(len(names))]
}

func isShotgun(weapon string) bool {
	return weapon == "Nova" || weapon == "XM1014" || weapon == "MAG-7" || weapon == "Sawed-Off"
}

func isHeavy(weapon string) bool {
	return weapon == "Negev" || weapon == "M249"
}

func isGrenadeKill(weapon string) bool {
	return weapon == "HE Grenade" || weapon == "Molotov" || weapon == "Incendiary Grenade"
}

// nameHighlight gives a highlight its title card: a headline and up to three
// short extras. `kills` are the kills in the clip, in order; `roundKills` is
// every real kill of the round, for telling who opened it.
//
// The specials, most special first (the first that fits is used):
//
//	COLLATERAL          two kills with one bullet
//	NO SCOPE            a sniper kill without the scope
//	QUICK SCOPE         two or more sniper kills, scope up for under 0.35 seconds each
//	KNIFE               a knife kill
//	ZEUS                a Zeus kill
//	ONE TAP             three or more kills, each a headshot with the first bullet
//	HEADSHOT            three or more headshot kills inside five seconds
//	GRENADE             two or more kills with grenades or fire
//	SPRAY               three or more kills in one spray
//	DEAGLE              two or more Desert Eagle headshot kills
//	REVOLVER            two or more R8 kills
//	SCOUT               two or more SSG 08 kills
//	ECO                 three or more pistol kills on players holding rifles
//	AIRBORNE            two or more kills while off the ground
//	WALLBANG            two or more kills through a wall
//	SMOKE               two or more kills through smoke
//	BLIND               two or more kills while flashed
//	LOW HP              two or more kills on 10 health or less (or a clutch won on 10 or less)
//	LIGHTNING           three or more kills inside three seconds
//	AWP                 three or more kills, all with the AWP
//	NEGEV / M249        three or more kills, all with the one machine gun
//	SHOTGUN             three or more kills, all with the one shotgun
//	RETAKE              three or more kills as CT after the plant, round won
//	SITE OPENER         the first three kills of the round
//
// Then the headline is:
//
//	an ace              special + ACE ("ONE TAP ACE"), or an ace name
//	a won clutch        special + CLUTCH ("ONE TAP CLUTCH"), or "4K CLUTCH"
//	                    when the kills outnumber the clutch, or a clutch name
//	a lost 1v2 or more  a "so close" name, when nothing special happened
//	anything else       the special's own name, or a 2K / 3K / 4K name
func nameHighlight(h *HighlightOut, kills []KillOut, roundKills []KillOut, rp *roundPlayer, wonRound bool, side string) {
	n := len(kills)
	if n == 0 {
		return
	}
	count := func(test func(KillOut) bool) int {
		c := 0
		for _, k := range kills {
			if test(k) {
				c++
			}
		}
		return c
	}
	headshots := count(func(k KillOut) bool { return k.Headshot })
	quick := count(func(k KillOut) bool { return k.Scope > 0 && k.Scope < quickScopeSeconds })
	noScopes := count(func(k KillOut) bool { return k.NoScope })
	taps := count(func(k KillOut) bool { return k.Headshot && k.Shot == 1 })
	deags := count(func(k KillOut) bool { return k.Headshot && k.Weapon == "Desert Eagle" })
	revolver := count(func(k KillOut) bool { return k.Weapon == "R8 Revolver" })
	scout := count(func(k KillOut) bool { return k.Weapon == "SSG 08" })
	knife := count(func(k KillOut) bool { return k.Weapon == "Knife" })
	zeus := count(func(k KillOut) bool { return k.Weapon == "Zeus x27" })
	nades := count(func(k KillOut) bool { return isGrenadeKill(k.Weapon) })
	underdog := count(func(k KillOut) bool { return k.Underdog })
	air := count(func(k KillOut) bool { return k.Air })
	walls := count(func(k KillOut) bool { return k.Wallbang })
	smokes := count(func(k KillOut) bool { return k.Smoke })
	blind := count(func(k KillOut) bool { return k.Blind })
	lowHP := count(func(k KillOut) bool { return k.HP > 0 && k.HP <= lowHealthHero })
	afterPlant := count(func(k KillOut) bool { return k.AfterPlant })

	// Two kills from one bullet: the same tick, the same spray, the same bullet of it.
	collateral := false
	for i := 1; i < n; i++ {
		a, b := kills[i-1], kills[i]
		if a.Tick == b.Tick && a.Weapon == b.Weapon && a.Spray != 0 && a.Spray == b.Spray && a.Shot == b.Shot {
			collateral = true
		}
	}
	// The most kills in any one spray.
	perSpray, bestSpray := map[int]int{}, 0
	for _, k := range kills {
		if k.Spray != 0 {
			perSpray[k.Spray]++
			if perSpray[k.Spray] > bestSpray {
				bestSpray = perSpray[k.Spray]
			}
		}
	}
	// The most headshot kills inside the frenzy window.
	frenzy := 0
	var heads []float64
	for _, k := range kills {
		if k.Headshot {
			heads = append(heads, k.Time)
		}
	}
	for i := range heads {
		j := i
		for j+1 < len(heads) && heads[j+1]-heads[i] <= frenzySeconds {
			j++
		}
		if j-i+1 > frenzy {
			frenzy = j - i + 1
		}
	}
	// The first three kills of the round, all this player's.
	opener := n >= 3 && len(roundKills) >= 3
	for i := 0; opener && i < 3; i++ {
		if roundKills[i].Killer != kills[0].Killer || roundKills[i].Tick != kills[i].Tick {
			opener = false
		}
	}
	weapon := kills[0].Weapon
	for _, k := range kills {
		if k.Weapon != weapon {
			weapon = ""
		}
	}
	span := kills[n-1].Time - kills[0].Time
	lastHP := kills[n-1].HP

	clutchWon := h.Kind == "clutch"
	versus := h.Versus
	ace := h.Kind == "ace" || n >= 5
	lostClutch := rp != nil && rp.clutch != nil && !rp.clutch.Won && rp.clutch.Against >= 2 && rp.clutch.Kills >= 2

	// The seed for picking names: the same player, round and kills give the
	// same name whether it is read from the server's recording or the
	// player's own.
	sh := fnv.New32a()
	fmt.Fprintf(sh, "%s:%d:%d", kills[0].Killer, h.Round, n)
	seed := sh.Sum32()

	// The one special this clip has, if any.
	var sp *highlightSpecial
	switch {
	case collateral:
		sp = &highlightSpecial{word: "COLLATERAL", joins: true,
			names: []string{"COLLATERAL", "TWO FOR ONE", "LINED UP", "ONE BULLET, TWO DOWN"},
			tags:  []string{"2 kills, 1 bullet"}}
	case noScopes >= 1:
		sp = &highlightSpecial{word: "NO SCOPE", joins: true,
			names: []string{"NO SCOPE", "WHO NEEDS A SCOPE", "HIP FIRE HERO", "NO SCOPE, NO PROBLEM"},
			tags:  []string{plural(noScopes, "no scope", "no scopes")}}
	case quick >= 2:
		sp = &highlightSpecial{word: "QUICK SCOPE", joins: true,
			names: []string{"QUICK SCOPER", "FLICK MASTER", "FAST HANDS", "IN AND OUT"},
			tags:  []string{plural(quick, "quick scope", "quick scopes")}}
	case knife >= 1:
		sp = &highlightSpecial{word: "KNIFE", joins: true,
			names: []string{"KNIFED", "SLICED", "UP CLOSE", "BLADE WORK"},
			tags:  []string{plural(knife, "knife kill", "knife kills")}}
	case zeus >= 1:
		sp = &highlightSpecial{word: "ZEUS", joins: true,
			names: []string{"ZAPPED", "SHOCKING", "LIGHTS OUT"},
			tags:  []string{plural(zeus, "Zeus kill", "Zeus kills")}}
	case n >= 3 && taps >= 3:
		sp = &highlightSpecial{word: "ONE TAP", joins: true,
			names: []string{"ONE TAP MACHINE", "TAP TAP TAP", "FIRST BULLET, EVERY TIME", "CLICKING HEADS"},
			tags:  []string{plural(taps, "one tap", "one taps")}}
	case frenzy >= 3:
		sp = &highlightSpecial{word: "HEADSHOT", joins: true,
			names: []string{"HEADSHOT FRENZY", "HEADS ONLY", "HEAD HUNTER", "AIM ON A STRING"},
			tags:  []string{plural(frenzy, "headshot", "headshots")}}
	case nades >= 2:
		sp = &highlightSpecial{word: "GRENADE", joins: true,
			names: []string{"NADE KING", "UTILITY DAMAGE", "FIRE IN THE HOLE", "BOOM"},
			tags:  []string{plural(nades, "grenade kill", "grenade kills")}}
	case bestSpray >= 3:
		sp = &highlightSpecial{word: "SPRAY", joins: true,
			names: []string{"SPRAY TRANSFER", "ONE SPRAY", "SPRAY DOWN", "HOLD THE TRIGGER"},
			tags:  []string{fmt.Sprintf("%d kills, one spray", bestSpray)}}
	case deags >= 2:
		sp = &highlightSpecial{word: "DEAGLE", joins: true,
			names: []string{"JUAN DEAG", "HAND CANNON", "DEAGLE DEMON", "DESERT STORM"},
			tags:  []string{plural(deags, "Deagle headshot", "Deagle headshots")}}
	case revolver >= 2:
		sp = &highlightSpecial{word: "REVOLVER", joins: true,
			names: []string{"HIGH NOON", "COWBOY", "SIX SHOOTER"},
			tags:  []string{plural(revolver, "R8 kill", "R8 kills")}}
	case scout >= 2:
		sp = &highlightSpecial{word: "SCOUT", joins: true,
			names: []string{"SCOUT'S HONOUR", "LIGHT AND DEADLY", "SCOUT MASTER"},
			tags:  []string{plural(scout, "Scout kill", "Scout kills")}}
	case underdog >= 3:
		sp = &highlightSpecial{word: "ECO", joins: true,
			names: []string{"ECO HERO", "PISTOL POWER", "NO MONEY, NO PROBLEM", "BROKE BUT DANGEROUS"},
			tags:  []string{plural(underdog, "kill", "kills") + ", pistol against rifles"}}
	case air >= 2:
		sp = &highlightSpecial{word: "AIRBORNE", joins: true,
			names: []string{"AIRBORNE", "SKY HIGH", "JUMP SHOT", "FLYING"},
			tags:  []string{fmt.Sprintf("%d kills in mid-air", air)}}
	case walls >= 2:
		sp = &highlightSpecial{word: "WALLBANG", joins: true,
			names: []string{"WALLBANG", "THROUGH THE WALL", "NOWHERE TO HIDE", "NO COVER"},
			tags:  []string{fmt.Sprintf("%d through the wall", walls)}}
	case smokes >= 2:
		sp = &highlightSpecial{word: "SMOKE", joins: true,
			names: []string{"THROUGH THE SMOKE", "SMOKE CRIMINAL", "SEES THROUGH SMOKE"},
			tags:  []string{fmt.Sprintf("%d through smoke", smokes)}}
	case blind >= 2:
		sp = &highlightSpecial{word: "BLIND", joins: true,
			names: []string{"BLIND FIRE", "FLASHED, STILL FINE", "EYES CLOSED", "NO EYES NEEDED"},
			tags:  []string{fmt.Sprintf("%d kills while flashed", blind)}}
	case lowHP >= 2 || (clutchWon && lastHP > 0 && lastHP <= lowHealthHero):
		lowNames := []string{"LOW HP HERO", "HANGING ON", "STILL STANDING", "ON A THREAD"}
		if lastHP == 1 {
			lowNames = []string{"ONE HP HERO", "1 HP AND COUNTING", "ON A THREAD"}
		}
		sp = &highlightSpecial{word: fmt.Sprintf("%d HP", lastHP), joins: true, names: lowNames,
			tags: []string{fmt.Sprintf("%d HP left", lastHP)}}
	case n >= 3 && span <= 3:
		secs := int(math.Max(1, math.Ceil(span)))
		sp = &highlightSpecial{word: "LIGHTNING", joins: true,
			names: []string{"LIGHTNING", "BLINK AND YOU MISS IT", "NO TIME TO REACT", fmt.Sprintf("%dK IN %s", n, plural(secs, "SECOND", "SECONDS"))},
			tags:  []string{plural(secs, "second", "seconds")}}
	case n >= 3 && weapon == "AWP":
		sp = &highlightSpecial{word: "AWP", joins: true,
			names: []string{"AWP SHOW", "THE BIG GREEN", "PICKED OFF", "LONG RANGE"},
			tags:  []string{plural(n, "AWP kill", "AWP kills")}}
	case n >= 3 && isHeavy(weapon):
		sp = &highlightSpecial{word: strings.ToUpper(weapon), joins: true,
			names: []string{"BULLET HOSE", "SPRAY AND PRAY", "WALL OF LEAD"}}
	case n >= 3 && isShotgun(weapon):
		sp = &highlightSpecial{word: "SHOTGUN", joins: true,
			names: []string{"SHOTGUN SHOWDOWN", "CLOSE QUARTERS", "BOOMSTICK"}}
	case side == "CT" && afterPlant >= 3 && wonRound:
		sp = &highlightSpecial{word: "RETAKE", joins: true,
			names: []string{"RETAKE HERO", "NOT ON MY SITE", "SITE TAKEN BACK", "GET OFF MY SITE"},
			tags:  []string{fmt.Sprintf("%d kills after the plant", afterPlant)}}
	case opener:
		sp = &highlightSpecial{word: "", joins: false,
			names: []string{"SITE OPENER", "ENTRY KING", "FIRST THROUGH THE DOOR", "DOOR KICKER"},
			tags:  []string{"First 3 kills of the round"}}
	}

	var tags []string
	add := func(tag string) {
		if tag == "" || len(tags) >= 3 || strings.Contains(h.Title, strings.ToUpper(tag)) {
			return // nothing, full, or the headline already says it
		}
		for _, have := range tags {
			if strings.EqualFold(have, tag) {
				return
			}
		}
		tags = append(tags, tag)
	}
	addSpecial := func() {
		if sp != nil {
			for _, tag := range sp.tags {
				add(tag)
			}
		}
	}
	// The weapon, unless the headline already says it.
	addWeapon := func(title string) {
		if weapon == "" || strings.Contains(strings.ToUpper(title), strings.ToUpper(weapon)) {
			return
		}
		for _, have := range tags {
			if strings.Contains(strings.ToUpper(have), strings.ToUpper(weapon)) {
				return // "3 AWP kills" already says AWP
			}
		}
		add(weapon)
	}
	joined := sp != nil && sp.joins && sp.word != ""

	switch {
	case ace:
		switch {
		case clutchWon && versus >= 4:
			h.Title = pickName(seed, "ace1v", []string{fmt.Sprintf("1v%d ACE", versus), "THE IMPOSSIBLE", "ONE MAN ARMY"})
		case clutchWon:
			if joined {
				h.Title = sp.word + " ACE"
			} else {
				h.Title = pickName(seed, "aceclutch", []string{"ACE CLUTCH", "ACE TO CLOSE IT", "ACE AND THE ROUND"})
			}
		case joined:
			h.Title = sp.word + " ACE"
		default:
			h.Title = pickName(seed, "ace", []string{"ACE", "TEAM WIPE", "ONE MAN ARMY", "CLEAN SWEEP", "FIVE STRIKES", "FULL HOUSE", "NOBODY LEFT"})
		}
		if !strings.Contains(h.Title, "ACE") {
			add("Ace")
		}
		if clutchWon && !strings.Contains(h.Title, "1v") {
			add(fmt.Sprintf("Won the 1v%d", versus))
		}
		addSpecial()
		addWeapon(h.Title)
		if headshots >= 2 {
			add(plural(headshots, "headshot", "headshots"))
		}
		if span <= 20 {
			add(plural(int(math.Ceil(span)), "second", "seconds"))
		}
	case clutchWon:
		odds := fmt.Sprintf("1v%d", versus)
		switch {
		case joined:
			h.Title = sp.word + " CLUTCH"
		case n > versus:
			h.Title = pickName(seed, "kclutch", []string{
				fmt.Sprintf("%dK CLUTCH", n), fmt.Sprintf("%dK TO CLOSE IT", n), fmt.Sprintf("%dK, LAST ONE STANDING", n)})
		default:
			var names []string
			switch versus {
			case 1:
				names = []string{"1v1 CLUTCH", "ONE ON ONE", "LAST DUEL", "HEAD TO HEAD", "ICE IN THE VEINS"}
			case 2:
				names = []string{"1v2 CLUTCH", "TWO ON ONE, NO PROBLEM", "NERVES OF STEEL", "STRIKE BACK", "COLD BLOODED"}
			case 3:
				names = []string{"1v3 CLUTCH", "AGAINST THE ODDS", "ICE COLD", "LAST ONE STANDING"}
			case 4:
				names = []string{"1v4 CLUTCH", "ONE MAN STAND", "UNBREAKABLE", "THE COMEBACK"}
			default:
				names = []string{odds + " CLUTCH", "THE IMPOSSIBLE", "ONE MAN STAND"}
			}
			h.Title = pickName(seed, "clutch", names)
		}
		// The odds always show: in the headline, or first thing under it.
		if !strings.Contains(h.Title, odds) {
			if n > versus {
				add("Won the " + odds)
			} else {
				add(odds + " clutch")
			}
		}
		if n > versus && !strings.Contains(h.Title, fmt.Sprintf("%dK", n)) {
			add(plural(n, "kill", "kills"))
		}
		addSpecial()
		if !strings.Contains(h.Title, "HP") && lastHP > 0 && lastHP <= 30 {
			add(fmt.Sprintf("%d HP left", lastHP))
		}
		addWeapon(h.Title)
		if n <= versus {
			add("Round won") // "Won the 1v1" already says it
		}
	case sp != nil:
		h.Title = pickName(seed, "special", sp.names)
		if n > 2 && !strings.Contains(h.Title, fmt.Sprintf("%dK", n)) {
			add(plural(n, "kill", "kills"))
		}
		addSpecial()
		addWeapon(h.Title)
	case lostClutch:
		h.Title = pickName(seed, "close", []string{"SO CLOSE", "NEARLY HAD IT", "ALMOST", "TOO CLOSE TO CALL"})
		add(fmt.Sprintf("1v%d", rp.clutch.Against))
		add(fmt.Sprintf("%d kills, round lost", rp.clutch.Kills))
		addWeapon(h.Title)
	default:
		var names []string
		switch n {
		case 2:
			names = []string{"2K", "DOUBLE", "TWO DOWN", "BACK TO BACK", "DOUBLE STRIKE"}
		case 3:
			names = []string{"3K", "TRIPLE", "HAT TRICK", "THREE DOWN", "STRIKE THREE"}
		case 4:
			names = []string{"4K", "QUAD", "FOUR DOWN", "ALMOST AN ACE", "ONE SHORT"}
		default:
			names = []string{fmt.Sprintf("%dK", n)}
		}
		h.Title = pickName(seed, "plain", names)
		if !strings.Contains(h.Title, fmt.Sprintf("%dK", n)) {
			add(plural(n, "kill", "kills"))
		}
		addWeapon(h.Title)
		if headshots >= 2 {
			add(plural(headshots, "headshot", "headshots"))
		}
	}
	// A highlight with something special in it makes the better clip. Only
	// the specials that were there before 12 Oct 2026 count here, so the new
	// names never change WHICH round becomes a player's clip, only what it
	// is called.
	special := collateral || quick >= 2 || (n >= 3 && taps >= 3) || frenzy >= 3 || bestSpray >= 3 || deags >= 2 ||
		underdog >= 3 || air >= 2 || walls >= 2 || smokes >= 2 || blind >= 2 || lowHP >= 2 ||
		(side == "CT" && afterPlant >= 3 && wonRound) || opener || lostClutch
	if special && h.Kind == "multiKill" {
		h.Score += 8
	}
	h.Tags = tags
}
