package search

import (
	"encoding/json"
	"testing"
	"xdcc-cli/xdcc"
)

const rocksFixture = `{"responsecode":200,"state":"OK","page":1,"maxpages":2,"results":[
 {"servername":"Rizon","serverhost":"irc.rizon.net","serverport":6667,"channels":[
  {"channelname":"#Linux","bots":[
   {"botname":"IsoBot","files":[
    {"packnumber":4,"outdated":false,"file":{"filename":"debian-12-amd64-netinst.iso","filesize":"628M","filesizeinbytes":6.58505728E8}},
    {"packnumber":7,"outdated":true,"file":{"filename":"debian-12-arm64-netinst.iso","filesize":"530M","filesizeinbytes":5.55745280E8}}]}]}]},
 {"servername":"Other","serverhost":"irc.other.net","serverport":7000,"channels":[
  {"channelname":"files","bots":[
   {"botname":"B","files":[
    {"packnumber":1,"outdated":false,"file":{"filename":"x.iso","filesize":"1K","filesizeinbytes":1024}}]}]}]}]}`

func TestRocksFiles(t *testing.T) {
	r := &rocksResponse{}
	if err := json.Unmarshal([]byte(rocksFixture), r); err != nil {
		t.Fatal(err)
	}
	files := r.files()
	if len(files) != 3 {
		t.Fatalf("got %d files", len(files))
	}
	want := []string{
		"irc://irc.rizon.net/#Linux/IsoBot/4",
		"irc://irc.rizon.net/#Linux/IsoBot/7",
		"irc://irc.other.net:7000/#files/B/1",
	}
	for i, f := range files {
		if f.URL.String() != want[i] {
			t.Errorf("file %d: url %s, want %s", i, f.URL.String(), want[i])
		}
	}
	if files[0].Name != "debian-12-amd64-netinst.iso" || files[0].Size != 658505728 {
		t.Errorf("file 0: %+v", files[0])
	}
}

func TestPackKeyIgnoresCase(t *testing.T) {
	a := xdcc.IRCFile{Network: "irc.Rizon.net", Channel: "#Linux", UserName: "IsoBot", Slot: 4}
	b := xdcc.IRCFile{Network: "irc.rizon.net", Channel: "#linux", UserName: "isobot", Slot: 4}
	if packKey(a) != packKey(b) {
		t.Errorf("same pack with different case should match")
	}
	b.Slot = 5
	if packKey(a) == packKey(b) {
		t.Errorf("different packs should not match")
	}
}

func TestMatchesAll(t *testing.T) {
	name := "YesLogic.Prince.v17.0.Linux.Ubuntu.x64"
	if !MatchesAll(name, []string{"ubuntu", "yes"}) {
		t.Error("keywords in any order should match")
	}
	if MatchesAll(name, []string{"ubuntu", "arm64"}) {
		t.Error("missing keyword should not match")
	}
}
