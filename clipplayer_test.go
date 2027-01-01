// Test of finding the right player by name.

package main

import "testing"

func TestClipPlayer(t *testing.T) {
	ps := []PlayerOut{
		{SteamID: "1", Name: "Kiwi [A2]"},
		{SteamID: "2", Name: "[CS] Nana"},
		{SteamID: "3", Name: "Kiwillon"},
		{SteamID: "4", Name: "BOT Kiwi", Bot: true},
		{SteamID: "5", Name: "zed"},
	}
	cases := []struct{ id, name, want, by string }{
		{"3", "kiwi", "3", "steamId"},
		{"9", "kiwi", "1", "name"},
		{"9", "Nana", "2", "name"},
		{"9", "ZED", "5", "name"},
		{"9", "pap", "", ""},
		{"9", "", "", ""},
		{"0", "kiwillon", "3", "name"},
	}
	for _, c := range cases {
		p, by := clipPlayer(ps, c.id, c.name)
		got := ""
		if p != nil {
			got = p.SteamID
		}
		if got != c.want || by != c.by {
			t.Errorf("%q/%q: got %q %q want %q %q", c.id, c.name, got, by, c.want, c.by)
		}
	}
	// Two whole-word matches of the same strength: nobody.
	tie := []PlayerOut{{SteamID: "1", Name: "[A] kev"}, {SteamID: "2", Name: "[B] kev"}}
	if p, _ := clipPlayer(tie, "9", "kev"); p != nil {
		t.Errorf("tie should pick nobody, got %s", p.SteamID)
	}
}
