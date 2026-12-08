package xdcc

import "testing"

func TestParseDCCSend(t *testing.T) {
	cases := []struct {
		in      string
		name    string
		ip      string
		port    int
		size    int64
		passive bool
		wantErr bool
	}{
		{in: "SEND file.iso 3232235777 5000 123456", name: "file.iso", ip: "192.168.1.1", port: 5000, size: 123456},
		{in: `SEND "name with spaces.mkv" 3232235777 5000 9000000000`, name: "name with spaces.mkv", ip: "192.168.1.1", port: 5000, size: 9000000000},
		{in: "SEND file.iso 3232235777 0 123456 42", name: "file.iso", ip: "192.168.1.1", port: 0, size: 123456, passive: true},
		{in: "SEND file.iso 2001:db8::1 5000 10", name: "file.iso", ip: "2001:db8::1", port: 5000, size: 10},
		{in: "SEND file.iso 3232235777 5000", name: "file.iso", ip: "192.168.1.1", port: 5000, size: -1},
		{in: "RESUME file.iso 5000 100", wantErr: true},
		{in: `SEND "unterminated 1 2 3`, wantErr: true},
		{in: "SEND file.iso", wantErr: true},
		{in: "SEND file.iso abc 5000 10", wantErr: true},
	}
	for _, c := range cases {
		res, err := parseDCCSend(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("%q: expected error, got %+v", c.in, res)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: unexpected error %v", c.in, err)
			continue
		}
		if res.FileName != c.name || res.IP.String() != c.ip || res.Port != c.port || res.FileSize != c.size || res.Passive() != c.passive {
			t.Errorf("%q: got %+v (passive=%v)", c.in, res, res.Passive())
		}
	}
}

func TestSafeFileName(t *testing.T) {
	cases := map[string]string{
		"file.iso":               "file.iso",
		"../../.bashrc":          "_.bashrc",
		"/etc/passwd":            "passwd",
		`..\..\windows\x.exe`:    "x.exe",
		"..":                     "download.bin",
		"":                       "download.bin",
		"odd\x00name\n.txt":      "oddname.txt",
		"Movie (2026) [ENG].mkv": "Movie (2026) [ENG].mkv",
	}
	for in, want := range cases {
		if got := safeFileName(in); got != want {
			t.Errorf("safeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseURLSlot(t *testing.T) {
	for _, u := range []string{"irc://irc.example.net/chan/Bot/12", "irc://irc.example.net/chan/Bot/#12"} {
		f, err := ParseURL(u)
		if err != nil || f.Slot != 12 || f.Channel != "#chan" {
			t.Errorf("ParseURL(%q) = %+v, %v", u, f, err)
		}
	}
}
