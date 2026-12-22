package block

import (
	"net/netip"
	"slices"
	"testing"
)

func request(client, path string, status int) Request {
	return Request{Client: netip.MustParseAddr(client), Path: path, Status: status}
}

func TestWindowCounts(t *testing.T) {
	for name, c := range map[string]struct {
		requests []Request
		want     []Count // /login, /
	}{
		"client_errors_counted":       {[]Request{request("203.0.113.1", "/login", 400), request("203.0.113.1", "/login/sso", 499)}, []Count{{2, 2}, {2, 2}}},
		"server_errors_not_counted":   {[]Request{request("203.0.113.1", "/login", 500), request("203.0.113.1", "/login", 599)}, []Count{{2, 0}, {2, 0}}},
		"success_and_no_response":     {[]Request{request("203.0.113.1", "/login", 399), request("203.0.113.1", "/login", 0)}, []Count{{2, 0}, {2, 0}}},
		"path_boundary":               {[]Request{request("203.0.113.1", "/loginx", 401)}, []Count{{0, 0}, {1, 1}}},
		"unknown_path_counts_in_root": {[]Request{request("203.0.113.1", "", 401)}, []Count{{0, 0}, {1, 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := NewWindow([]string{"/login", "/"}, 32, 64, 10)
			for _, r := range c.requests {
				w.Add(r)
			}
			got := w.Clients()
			if len(got) != 1 || !slices.Equal(got[0].Counts, c.want) {
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestWindowGroups(t *testing.T) {
	w := NewWindow([]string{"/"}, 24, 64, 10)
	for _, ip := range []string{"2001:db8:0:1::1", "2001:db8:0:1:ffff::2", "2001:db8:0:2::1", "203.0.113.9", "203.0.113.200", "198.51.100.1"} {
		w.Add(request(ip, "/", 200))
	}
	var got []string
	for _, c := range w.Clients() {
		got = append(got, c.Prefix.String())
	}
	want := []string{"198.51.100.0/24", "203.0.113.0/24", "2001:db8:0:1::/64", "2001:db8:0:2::/64"}
	if !slices.Equal(got, want) || w.Overflow != 0 {
		t.Errorf("%v %d", got, w.Overflow)
	}
}

func TestWindowOverflow(t *testing.T) {
	w := NewWindow([]string{"/"}, 32, 64, 2)
	for _, ip := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.3", "203.0.113.1"} {
		w.Add(request(ip, "/", 200))
	}
	got := w.Clients()
	if len(got) != 2 || w.Overflow != 2 || got[0].Counts[0].Requests != 2 || got[1].Counts[0].Requests != 1 {
		t.Errorf("%+v %d", got, w.Overflow)
	}
}
